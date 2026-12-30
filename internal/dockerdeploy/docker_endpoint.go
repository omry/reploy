package dockerdeploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const dockerContextHostFormatV1 = "{{.Endpoints.docker.Host}}"
const dockerContextTargetFormatV1 = "{{.Name}}\t{{.Endpoints.docker.Host}}"

type verifiedDockerTargetV1 struct {
	Endpoint string
	Context  string
}

// A docker wrapper's child can keep the output open after the wrapper is
// killed. This bounds how long a probe or an app stop or remove command then
// outlives its deadline.
const dockerProbeWaitDelayV1 = 250 * time.Millisecond

// runWithOutputWaitV1 runs command and stops waiting for its output after
// waitDelay. A wrapper can exit successfully while a child still holds the
// output. That is a success unless the answer stops inside a line, because the
// child may then still be writing it.
func runWithOutputWaitV1(command *exec.Cmd, waitDelay time.Duration) error {
	command.WaitDelay = waitDelay
	if err := command.Run(); !errors.Is(err, exec.ErrWaitDelay) || outputEndsInsideLineV1(command.Stdout) {
		return err
	}
	return nil
}

func outputEndsInsideLineV1(output io.Writer) bool {
	var content []byte
	switch output := output.(type) {
	case *bytes.Buffer:
		content = output.Bytes()
	case *boundedPortableToolProbeOutput:
		content = output.content.Bytes()
	}
	return len(content) != 0 && content[len(content)-1] != '\n'
}

var (
	errAppOwnershipMismatchV1 = errors.New("app container ownership mismatch")
	errAppEngineUnreachableV1 = errors.New("Docker engine is unreachable")
)

// One request or settlement phase owns this binding. Multiple inspections of
// the same endpoint share the initial probe and the caller's absolute deadline.
type appEngineV1 struct {
	ctx      context.Context
	endpoint string
	daemonID string
	storage  bool // daemonID is a Podman storage directory
	run      commandRunner
	grace    time.Duration // how long a stopped app may take to end by itself
}

// Resolve before create. Only the endpoint and ID survive preflight.
func resolveAppEngineV1(ctx context.Context, spec CommandSpec, timeout time.Duration) (string, string, error) {
	probe, cancel := context.WithTimeout(ctx, effectiveDockerPreflightTimeout(timeout))
	defer cancel()
	endpoint, err := verifiedLocalDockerEndpointV1(probe, spec, timeout)
	if err != nil {
		return "", "", err
	}
	// The identity probe uses the executable, directory and environment that
	// selected the endpoint. The pin from openAppEngineV1 comes last and wins.
	run := func(command CommandSpec, options RunOptions) error {
		command.Name, command.Dir = spec.Name, spec.Dir
		if command.Name == "" {
			command.Name = "docker"
		}
		command.Env = append(slices.Clone(spec.Env), command.Env...)
		detail := newBoundedPortableToolProbeOutput(commandOutputErrorLimit, nil)
		options.Stderr = detail
		err := runCommandWithoutDockerPreflight(command, options)
		if text := trimmedCommandOutput(detail.content.String()); err != nil && text != "" {
			err = fmt.Errorf("%w\ncommand output:\n%s", err, text)
		}
		return err
	}
	engine, err := openAppEngineV1(probe, endpoint, run)
	if err == nil {
		// Podman has no engine ID and reports a random one for each request. Its
		// storage directory is the stable value that tells its engines apart.
		if err = engine.confirm(); errors.Is(err, errAppOwnershipMismatchV1) {
			var client *podmanHealthcheckClient
			if client, err = identifyPodmanHealthcheckClient(probe, endpoint); client != nil {
				client.http.CloseIdleConnections()
				engine, err = openRecordedAppEngineV1(probe, endpoint, appStorageIDPrefixV1, run)
			} else {
				err = errors.Join(errors.New("the container engine reports a different ID for each request; app commands need local Podman on Linux or an engine with a stable ID"), err)
			}
		}
	}
	if err != nil && errors.Is(probe.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("docker daemon did not respond within %s: %w", effectiveDockerPreflightTimeout(timeout), err)
	}
	if err != nil {
		return "", "", err
	}
	return endpoint, engine.daemonID, nil
}

// appStorageIDPrefixV1 marks a recorded Podman storage directory. Docker IDs
// never contain a slash.
const appStorageIDPrefixV1 = "podman-storage:/"

func openAppEngineV1(ctx context.Context, endpoint string, run commandRunner) (*appEngineV1, error) {
	return openRecordedAppEngineV1(ctx, endpoint, "", run)
}

// openRecordedAppEngineV1 asks for the kind of identity that recordedID holds.
func openRecordedAppEngineV1(ctx context.Context, endpoint, recordedID string, run commandRunner) (*appEngineV1, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		return nil, errors.New("app engine observations require a deadline")
	}
	// The CLI and the local API dialer must address the same path. A URL
	// escape, query or fragment can otherwise change the dialer's path.
	if (!strings.HasPrefix(endpoint, "unix:///") && !strings.HasPrefix(endpoint, "npipe:////./pipe/")) ||
		strings.ContainsAny(endpoint, "%?#") || strings.TrimSpace(endpoint) != endpoint {
		return nil, errors.New("app container requires a local Docker socket or named pipe")
	}
	pinned, err := commandRunnerForPinnedDockerEndpointV1(endpoint, run)
	if err != nil {
		return nil, err
	}
	engine := &appEngineV1{ctx: ctx, endpoint: endpoint, run: pinned, storage: strings.HasPrefix(recordedID, appStorageIDPrefixV1)}
	engine.daemonID, err = engine.identity()
	if err != nil {
		return nil, err
	}
	return engine, nil
}

func (engine *appEngineV1) identity() (string, error) {
	if err := engine.ctx.Err(); err != nil {
		return "", err
	}
	output := newBoundedPortableToolProbeOutput(1026, nil)
	field, name := "{{.ID}}", "ID"
	if engine.storage {
		field, name = "podman-storage:{{.DockerRootDir}}", "storage directory"
	}
	cmd := CommandSpec{Name: "docker", Args: []string{"info", "--format", field}}
	err := engine.run(cmd, RunOptions{Context: engine.ctx, Stdout: output, Stderr: io.Discard, waitDelay: dockerProbeWaitDelayV1})
	if cause := engine.ctx.Err(); cause != nil {
		return "", cause
	}
	if err != nil {
		return "", fmt.Errorf("%w: query Docker daemon identity: %w", errAppEngineUnreachableV1, err)
	}
	id, newline := strings.CutSuffix(output.content.String(), "\n")
	if newline {
		id = strings.TrimSuffix(id, "\r")
	}
	// With its daemon down, an older Docker CLI prints an empty field and succeeds.
	if id == "" || id == "podman-storage:" {
		return "", fmt.Errorf("%w: it did not return its %s", errAppEngineUnreachableV1, name)
	}
	if output.Truncated() || len(id) > 1024 || !utf8.ValidString(id) ||
		strings.TrimSpace(id) != id || strings.HasPrefix(id, "-") || id == "<no value>" ||
		strings.IndexFunc(id, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return "", errors.New("Docker did not return a usable daemon ID")
	}
	if engine.storage && !strings.HasPrefix(id, appStorageIDPrefixV1) {
		return "", errors.New("Podman did not return its storage directory")
	}
	return id, nil
}

func (engine *appEngineV1) confirm() error {
	id, err := engine.identity()
	if err != nil {
		return err
	}
	if id != engine.daemonID {
		return errAppOwnershipMismatchV1
	}
	return nil
}

func requireDefaultLocalDockerEndpointV1(ctx context.Context) error {
	return requireLocalDockerEndpointV1(ctx, CommandSpec{Name: "docker"}, defaultDockerPreflightTimeout)
}

func requireLocalDockerEndpointV1(ctx context.Context, spec CommandSpec, timeout time.Duration) error {
	_, err := verifiedLocalDockerEndpointV1(ctx, spec, timeout)
	return err
}

func verifiedLocalDockerEndpointV1(ctx context.Context, spec CommandSpec, timeout time.Duration) (string, error) {
	endpoint, source, err := effectiveDockerEndpointV1(ctx, spec, timeout)
	if err != nil {
		return "", err
	}
	if localDockerEndpointV1(endpoint) {
		return endpoint, nil
	}
	return "", fmt.Errorf(
		"remote Docker endpoint %q selected by %s is not supported; switch to a local Docker Engine or Docker Desktop context",
		endpoint,
		source,
	)
}

func verifiedLocalDockerTargetV1(ctx context.Context, spec CommandSpec, timeout time.Duration) (verifiedDockerTargetV1, error) {
	if spec.Name == "" {
		spec.Name = "docker"
	}
	var target verifiedDockerTargetV1
	var source string
	var err error
	if contextName := commandEnvironmentValueV1(spec, "DOCKER_CONTEXT"); contextName != "" {
		target, err = inspectDockerContextTargetV1(ctx, spec, timeout, contextName)
		source = fmt.Sprintf("Docker context %q", contextName)
	} else if endpoint := commandEnvironmentValueV1(spec, "DOCKER_HOST"); endpoint != "" {
		target.Endpoint = endpoint
		source = "DOCKER_HOST"
	} else {
		target, err = inspectDockerContextTargetV1(ctx, spec, timeout, "")
		source = "the active Docker context"
	}
	if err != nil {
		return verifiedDockerTargetV1{}, err
	}
	if localDockerEndpointV1(target.Endpoint) {
		return target, nil
	}
	return verifiedDockerTargetV1{}, fmt.Errorf(
		"remote Docker endpoint %q selected by %s is not supported; switch to a local Docker Engine or Docker Desktop context",
		target.Endpoint,
		source,
	)
}

func pinDockerEndpointV1(spec CommandSpec, endpoint string) CommandSpec {
	environment := make([]string, 0, len(spec.Env)+2)
	for _, assignment := range spec.Env {
		if strings.HasPrefix(assignment, "DOCKER_HOST=") || strings.HasPrefix(assignment, "DOCKER_CONTEXT=") {
			continue
		}
		environment = append(environment, assignment)
	}
	spec.Env = append(environment, "DOCKER_HOST="+endpoint, "DOCKER_CONTEXT=")
	return spec
}

func effectiveDockerEndpointV1(ctx context.Context, spec CommandSpec, timeout time.Duration) (string, string, error) {
	if spec.Name == "" {
		spec.Name = "docker"
	}
	if contextName := commandEnvironmentValueV1(spec, "DOCKER_CONTEXT"); contextName != "" {
		endpoint, err := inspectDockerContextEndpointV1(ctx, spec, timeout, contextName)
		return endpoint, fmt.Sprintf("Docker context %q", contextName), err
	}
	if endpoint := commandEnvironmentValueV1(spec, "DOCKER_HOST"); endpoint != "" {
		return endpoint, "DOCKER_HOST", nil
	}
	endpoint, err := inspectDockerContextEndpointV1(ctx, spec, timeout, "")
	return endpoint, "the active Docker context", err
}

func inspectDockerContextEndpointV1(ctx context.Context, spec CommandSpec, timeout time.Duration, contextName string) (string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, effectiveDockerPreflightTimeout(timeout))
	defer cancel()
	args := []string{"context", "inspect", "--format", dockerContextHostFormatV1}
	if contextName != "" {
		args = append(args, contextName)
	}
	command := exec.CommandContext(probeCtx, spec.Name, args...)
	command.Dir = spec.Dir
	// Docker parses this ambient variable even for context inspection.
	command.Env = append(append(os.Environ(), "DOCKER_BUILDKIT=1"), spec.Env...)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := runWithOutputWaitV1(command, dockerProbeWaitDelayV1); err != nil {
		if probeCtx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("Docker context inspection did not respond within %s", effectiveDockerPreflightTimeout(timeout))
		}
		if text := trimmedCommandOutput(strings.Join([]string{stdout.String(), stderr.String()}, "\n")); text != "" {
			return "", fmt.Errorf("inspect Docker endpoint: %w\ncommand output:\n%s", err, text)
		}
		return "", fmt.Errorf("inspect Docker endpoint: %w", err)
	}
	endpoint := strings.TrimSpace(stdout.String())
	if endpoint == "" {
		return "", fmt.Errorf("Docker context did not report an endpoint")
	}
	return endpoint, nil
}

func inspectDockerContextTargetV1(ctx context.Context, spec CommandSpec, timeout time.Duration, contextName string) (verifiedDockerTargetV1, error) {
	probeCtx, cancel := context.WithTimeout(ctx, effectiveDockerPreflightTimeout(timeout))
	defer cancel()
	args := []string{"context", "inspect", "--format", dockerContextTargetFormatV1}
	if contextName != "" {
		args = append(args, contextName)
	}
	command := exec.CommandContext(probeCtx, spec.Name, args...)
	command.Dir = spec.Dir
	// Docker parses this ambient variable even for context inspection.
	command.Env = append(append(os.Environ(), "DOCKER_BUILDKIT=1"), spec.Env...)
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := runWithOutputWaitV1(command, dockerProbeWaitDelayV1); err != nil {
		if probeCtx.Err() == context.DeadlineExceeded {
			return verifiedDockerTargetV1{}, fmt.Errorf("Docker context inspection did not respond within %s", effectiveDockerPreflightTimeout(timeout))
		}
		if text := trimmedCommandOutput(strings.Join([]string{stdout.String(), stderr.String()}, "\n")); text != "" {
			return verifiedDockerTargetV1{}, fmt.Errorf("inspect Docker endpoint: %w\ncommand output:\n%s", err, text)
		}
		return verifiedDockerTargetV1{}, fmt.Errorf("inspect Docker endpoint: %w", err)
	}
	parts := strings.Split(strings.TrimSpace(stdout.String()), "\t")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return verifiedDockerTargetV1{}, fmt.Errorf("Docker context did not report its name and endpoint")
	}
	return verifiedDockerTargetV1{Context: parts[0], Endpoint: parts[1]}, nil
}

func commandEnvironmentValueV1(spec CommandSpec, name string) string {
	value := os.Getenv(name)
	prefix := name + "="
	for _, assignment := range spec.Env {
		if strings.HasPrefix(assignment, prefix) {
			value = strings.TrimPrefix(assignment, prefix)
		}
	}
	return strings.TrimSpace(value)
}

func localDockerEndpointV1(endpoint string) bool {
	scheme, _, found := strings.Cut(strings.TrimSpace(endpoint), ":")
	if !found {
		return false
	}
	switch strings.ToLower(scheme) {
	case "unix", "npipe":
		return true
	default:
		return false
	}
}
