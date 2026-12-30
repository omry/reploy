package dockerdeploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/deploy"
)

type AppCommandOptions struct {
	Dir                    string
	CommandArgs            []string
	DeployedOnly           bool
	OutputDir              string
	OutputFile             string
	RunIDFile              string
	Wait                   bool
	Stdout                 io.Writer
	Stderr                 io.Writer
	DockerPreflightTimeout time.Duration
}

type AppCommandListOptions struct {
	Dir          string
	DeployedOnly bool
}

type ShellOptions struct {
	Dir                    string
	Wait                   bool
	ReadOnly               bool
	Stdin                  io.Reader
	Stdout                 io.Writer
	Stderr                 io.Writer
	DockerPreflightTimeout time.Duration
}

type AppCommandListResult struct {
	AppID    string                `json:"app_id"`
	Commands []AppCommandListEntry `json:"commands"`
}

type AppCommandListEntry struct {
	Trigger      []string `json:"trigger"`
	Name         string   `json:"name"`
	ForwardArgs  bool     `json:"forward_args"`
	ForwardFlags []string `json:"forward_flags,omitempty"`
}

var runCurrentAppCommand = RunCurrentAppCommandV1
var runCurrentShell = RunCurrentShellV1
var colorRuntimeGOOS = runtime.GOOS

type temporaryCommandRunner func(CommandSpec, RunOptions) error

// A host interrupt ended the attached command.
var (
	errCommandInterruptedV1       = errors.New("interrupted")
	errNativeCommandInterruptedV1 = fmt.Errorf("native app command %w", errCommandInterruptedV1)
)

type temporaryContainerCleanupFailureV1 struct {
	runErr     error
	cleanupErr error
}

func (failure *temporaryContainerCleanupFailureV1) Error() string {
	return fmt.Sprintf("%v; cleanup failed: %v", failure.runErr, failure.cleanupErr)
}

func (failure *temporaryContainerCleanupFailureV1) Unwrap() []error {
	return []error{failure.runErr, failure.cleanupErr}
}

func Shell(options ShellOptions) error {
	if options.Dir == "" {
		options.Dir = DefaultDeploymentDir
	}
	stateSchema, err := runtimeStateSchema(options.Dir)
	if err != nil {
		return err
	}
	if stateSchema != deploy.StateSchemaV1 {
		return fmt.Errorf("shell state schema %q is unsupported; expected %q", stateSchema, deploy.StateSchemaV1)
	}
	runtime, err := CurrentStagedProviderBuildRuntimeV1()
	if err != nil {
		return err
	}
	terminalOutput := options.Stdout
	if terminalOutput == nil {
		terminalOutput = os.Stdout
	}
	stdin, _, tty := shellCommandIO(options.Stdin, terminalOutput)
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return runCurrentShell(ctx, CurrentShellRunInputV1{
		DeploymentDir: options.Dir, Wait: options.Wait, ReadOnly: options.ReadOnly, Runtime: runtime, TTY: tty,
		RunOptions: RunOptions{Stdin: stdin, Stdout: options.Stdout, Stderr: options.Stderr, DockerPreflightTimeout: options.DockerPreflightTimeout},
	})
}

func shellCommandIO(input io.Reader, output io.Writer) (io.Reader, bool, bool) {
	if input == nil {
		input = os.Stdin
	}
	return input, true, readerLooksTerminal(input) && writerLooksTerminal(output)
}

func AppCommand(options AppCommandOptions) error {
	if options.Dir == "" {
		options.Dir = DefaultDeploymentDir
	}
	terminalOutput := options.Stdout
	if terminalOutput == nil {
		terminalOutput = os.Stdout
	}
	stdin, _, tty := shellCommandIO(os.Stdin, terminalOutput)
	stateSchema, err := runtimeStateSchema(options.Dir)
	if err != nil {
		return err
	}
	if stateSchema != deploy.StateSchemaV1 {
		return fmt.Errorf("app command state schema %q is unsupported; expected %q", stateSchema, deploy.StateSchemaV1)
	}
	if err := validateCurrentAppCommandRequestV1(options.Dir, options.CommandArgs, options.DeployedOnly); err != nil {
		return err
	}
	runtime, err := CurrentStagedProviderBuildRuntimeV1()
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	return runCurrentAppCommand(ctx, CurrentAppCommandRunInputV1{
		DeploymentDir: options.Dir, Arguments: append([]string(nil), options.CommandArgs...),
		DeployedOnly: options.DeployedOnly, OutputDir: options.OutputDir, OutputFile: options.OutputFile,
		RunIDFile: options.RunIDFile, Wait: options.Wait, Runtime: runtime, TTY: tty,
		RunOptions: RunOptions{Stdin: stdin, Stdout: options.Stdout, Stderr: options.Stderr, DockerPreflightTimeout: options.DockerPreflightTimeout},
	})
}

func validateCurrentAppCommandRequestV1(dir string, arguments []string, deployedOnly bool) error {
	content, err := os.ReadFile(filepath.Join(dir, StateFileName))
	if err != nil {
		return fmt.Errorf("read app command state: %w", err)
	}
	state, err := deploy.DecodeStateV1(content)
	if err != nil {
		return err
	}
	document, err := unmappedRuntimeDocumentV1(state)
	if err != nil {
		return fmt.Errorf("app command blueprint: %w", err)
	}
	_, _, err = MatchEnvironmentCommand(document, arguments, deployedOnly)
	return err
}

func appCommandError(err error) error {
	return fmt.Errorf("app command failed: %w", err)
}

func runTemporaryContainerCommand(run temporaryCommandRunner, runSpec CommandSpec, cleanupSpec CommandSpec, runOptions RunOptions) error {
	return runTemporaryContainerCommandWithCleanupHookV1(run, runSpec, cleanupSpec, runOptions, nil)
}

func runTemporaryContainerCommandWithCleanupHookV1(
	run temporaryCommandRunner,
	runSpec CommandSpec,
	cleanupSpec CommandSpec,
	runOptions RunOptions,
	beforeCleanup func(error, func(context.Context) error),
) error {
	parent := runOptions.Context
	if parent == nil {
		parent = context.Background()
	}
	// A native application's attached CLI must survive host cancellation long
	// enough for the engine to stop its init and the app to finalize output.
	attachedParent := parent
	if runOptions.gracefulCancellation {
		attachedParent = context.WithoutCancel(parent)
	}
	ctx, cancel := context.WithCancel(attachedParent)
	defer cancel()
	temporaryRunOptions := runOptions
	temporaryRunOptions.Context = ctx
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	done := make(chan error, 1)
	go func() { done <- run(runSpec, temporaryRunOptions) }()
	var runErr error
	parentDone := parent.Done()
	if !runOptions.gracefulCancellation {
		parentDone = nil
	}
	select {
	case runErr = <-done:
		// The attached engine CLI can also receive a terminal's process-group
		// signal, or fail before the host cancellation notification is handled.
		// Its failure does not prove that the container has stopped.
		// A caller with its own hook first checks whether the app still runs.
		if runErr != nil && runOptions.gracefulCancellation && beforeCleanup == nil {
			runErr = errors.Join(runErr, stopNativeCommandContainerV1(run, cleanupSpec, runOptions, parent))
		}
	case sig := <-signals:
		if runOptions.gracefulCancellation {
			runErr = stopInterruptedNativeCommandV1(run, cleanupSpec, runOptions, parent, cancel, done)
		} else {
			cancel()
			if err := <-done; err != nil {
				runErr = fmt.Errorf("%w by %s: %w", errCommandInterruptedV1, sig, err)
			} else {
				runErr = fmt.Errorf("%w by %s", errCommandInterruptedV1, sig)
			}
		}
	case <-parentDone:
		runErr = stopInterruptedNativeCommandV1(run, cleanupSpec, runOptions, parent, cancel, done)
	}
	var cleanupErr error
	var cleanup func(context.Context) error
	if cleanupSpec.Name != "" && runErr != nil {
		cleanup = func(cleanupContext context.Context) error {
			cleanupOptions := runOptions
			cleanupOptions.Context, cleanupOptions.Stdin, cleanupOptions.Stdout, cleanupOptions.Stderr = cleanupContext, nil, nil, nil
			cleanupErr := run(cleanupSpec, cleanupOptions)
			if cleanupErr != nil && isMissingContainerCleanupError(cleanupErr) {
				return nil
			}
			return cleanupErr
		}
		if beforeCleanup != nil {
			beforeCleanup(runErr, cleanup)
		} else {
			cleanupContext := context.Background()
			if runOptions.gracefulCancellation {
				var stop context.CancelFunc
				cleanupContext, stop = context.WithTimeout(context.WithoutCancel(parent), defaultDockerPreflightTimeout)
				defer stop()
			}
			cleanupErr = cleanup(cleanupContext)
		}
	}
	if runErr != nil && cleanupErr != nil {
		return &temporaryContainerCleanupFailureV1{runErr: runErr, cleanupErr: cleanupErr}
	}
	if runErr != nil {
		return runErr
	}
	return cleanupErr
}

// Use the existing engine stop policy (including its configured signal and
// grace), capped by a host deadline if the engine does not respond. Forced
// removal still follows, and its failures retain normal live-run recovery.
func stopInterruptedNativeCommandV1(run temporaryCommandRunner, cleanupSpec CommandSpec, options RunOptions, parent context.Context, cancel context.CancelFunc, done <-chan error) error {
	stopErr := stopNativeCommandContainerV1(run, cleanupSpec, options, parent)
	cancel()
	attachedErr := <-done
	return errors.Join(errNativeCommandInterruptedV1, stopErr, attachedErr)
}

func stopNativeCommandContainerV1(run temporaryCommandRunner, cleanupSpec CommandSpec, options RunOptions, parent context.Context) error {
	var stopErr error
	if len(cleanupSpec.Args) > 0 && reflectDockerCleanupCommandV1(cleanupSpec, cleanupSpec.Args[len(cleanupSpec.Args)-1]) {
		stopSpec := cleanupSpec
		stopSpec.Args = TemporaryContainerStopCommand(cleanupSpec.Args[len(cleanupSpec.Args)-1]).Args
		stopContext, stop := context.WithTimeout(context.WithoutCancel(parent), 30*time.Second)
		options.Context, options.Stdin, options.Stdout, options.Stderr = stopContext, nil, nil, nil
		options.waitDelay = dockerProbeWaitDelayV1
		stopErr = run(stopSpec, options)
		stop()
		if stopErr != nil && isMissingContainerCleanupError(stopErr) {
			stopErr = nil
		}
	}
	if stopErr != nil {
		stopErr = fmt.Errorf("graceful native command stop: %w", stopErr)
	}
	return stopErr
}

func AppCommandList(options AppCommandListOptions) (AppCommandListResult, error) {
	if options.Dir == "" {
		options.Dir = DefaultDeploymentDir
	}
	stateSchema, err := runtimeStateSchema(options.Dir)
	if err != nil {
		return AppCommandListResult{}, err
	}
	if stateSchema != deploy.StateSchemaV1 {
		return AppCommandListResult{}, fmt.Errorf("app command list state schema %q is unsupported; expected %q", stateSchema, deploy.StateSchemaV1)
	}
	content, err := os.ReadFile(filepath.Join(options.Dir, StateFileName))
	if err != nil {
		return AppCommandListResult{}, fmt.Errorf("read app command list state: %w", err)
	}
	state, err := deploy.DecodeStateV1(content)
	if err != nil {
		return AppCommandListResult{}, err
	}
	document, err := blueprint.DecodeResolvedDocumentV1(state.Blueprint)
	if err != nil {
		return AppCommandListResult{}, err
	}
	return currentAppCommandListV1(document, options.DeployedOnly), nil
}

func terminalLooksColorCapable() bool {
	term := strings.TrimSpace(os.Getenv("TERM"))
	return term != "dumb" && (term != "" || colorRuntimeGOOS == "windows")
}

func writerLooksTerminal(output io.Writer) bool {
	if passthrough, ok := output.(interface{ TerminalOutput() io.Writer }); ok {
		return writerLooksTerminal(passthrough.TerminalOutput())
	}
	file, ok := output.(*os.File)
	return ok && fileLooksTerminal(file)
}

func readerLooksTerminal(input io.Reader) bool {
	file, ok := input.(*os.File)
	return ok && fileLooksTerminal(file)
}

func fileLooksTerminal(file *os.File) bool {
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func TemporaryContainerCleanupCommand(containerName string) CommandSpec {
	return CommandSpec{Name: "docker", Args: []string{"container", "rm", "--force", "--volumes", containerName}}
}

func TemporaryContainerStopCommand(containerName string) CommandSpec {
	return CommandSpec{Name: "docker", Args: []string{"container", "stop", containerName}}
}

func withComposeRunName(spec CommandSpec, containerName string) CommandSpec {
	spec.Args = appendComposeRunOption(spec.Args, "--name", containerName)
	return spec
}

func appendComposeRunOption(args []string, values ...string) []string {
	serviceIndex := len(args) - 1
	if serviceIndex < 0 {
		return args
	}
	withOption := make([]string, 0, len(args)+len(values))
	withOption = append(withOption, args[:serviceIndex]...)
	withOption = append(withOption, values...)
	withOption = append(withOption, args[serviceIndex:]...)
	return withOption
}

func appendComposeRunEnv(args []string, values ...string) []string {
	serviceIndex := len(args) - 1
	if serviceIndex < 0 {
		return args
	}
	withEnv := make([]string, 0, len(args)+len(values)*2)
	withEnv = append(withEnv, args[:serviceIndex]...)
	for _, value := range values {
		withEnv = append(withEnv, "-e", value)
	}
	withEnv = append(withEnv, args[serviceIndex:]...)
	return withEnv
}

func quietComposeCommand(spec CommandSpec) CommandSpec {
	spec.Env = append(spec.Env, "COMPOSE_PROGRESS=quiet", "COMPOSE_ANSI=never")
	return spec
}

func temporaryConfigCheckProjectName() string {
	return fmt.Sprintf("reploy-config-check-%d-%d", os.Getpid(), time.Now().UnixNano())
}

func temporaryAppCommandProjectName() string {
	return fmt.Sprintf("reploy-app-command-%d-%d", os.Getpid(), time.Now().UnixNano())
}

func temporaryOneOffContainerName(projectName string, label string) string {
	projectName = strings.TrimSpace(projectName)
	if projectName == "" {
		projectName = "reploy"
	}
	return fmt.Sprintf("%s-%s-%d-%d", projectName, label, os.Getpid(), time.Now().UnixNano())
}

func isMissingContainerCleanupError(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "no such container")
}
