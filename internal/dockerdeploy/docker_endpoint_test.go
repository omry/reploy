package dockerdeploy

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/omry/reploy/internal/deploy"
)

func TestLocalDockerEndpointV1(t *testing.T) {
	for _, test := range []struct {
		endpoint string
		want     bool
	}{
		{endpoint: "unix:///var/run/docker.sock", want: true},
		{endpoint: "unix:///home/user/.docker/desktop/docker.sock", want: true},
		{endpoint: "npipe:////./pipe/docker_engine", want: true},
		{endpoint: "npipe:////./pipe/dockerDesktopLinuxEngine", want: true},
		{endpoint: "ssh://builder.example", want: false},
		{endpoint: "tcp://builder.example:2376", want: false},
		{endpoint: "tcp://127.0.0.1:2375", want: false},
		{endpoint: "https://builder.example", want: false},
		{endpoint: "", want: false},
	} {
		if got := localDockerEndpointV1(test.endpoint); got != test.want {
			t.Fatalf("local Docker endpoint %q = %t, want %t", test.endpoint, got, test.want)
		}
	}
}

func TestRequireLocalDockerEndpointV1RejectsDockerHost(t *testing.T) {
	err := requireLocalDockerEndpointV1(
		context.Background(),
		CommandSpec{Name: "command-must-not-run", Env: []string{"DOCKER_HOST=ssh://builder.example", "DOCKER_CONTEXT="}},
		time.Second,
	)
	if err == nil {
		t.Fatal("remote DOCKER_HOST was accepted")
	}
	for _, want := range []string{"ssh://builder.example", "DOCKER_HOST", "not supported"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error missing %q: %v", want, err)
		}
	}
}

func TestRequireLocalDockerEndpointV1RejectsRemoteContext(t *testing.T) {
	dir := t.TempDir()
	dockerPath := writeFakeCommand(
		t,
		dir,
		"docker",
		"#!/bin/sh\nprintf 'ssh://builder.example\\n'\n",
		"@echo off\r\necho ssh://builder.example\r\n",
	)
	err := requireLocalDockerEndpointV1(
		context.Background(),
		CommandSpec{Name: dockerPath, Env: []string{"DOCKER_CONTEXT=remote", "DOCKER_HOST=tcp://ignored.example:2376"}},
		time.Second,
	)
	if err == nil {
		t.Fatal("remote Docker context was accepted")
	}
	if !strings.Contains(err.Error(), `Docker context "remote"`) {
		t.Fatalf("error does not identify context: %v", err)
	}
}

func TestEffectiveDockerEndpointV1InspectsActiveContext(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "argv.log")
	dockerPath := writeFakeCommand(
		t,
		dir,
		"docker",
		"#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$DOCKER_ARGV_LOG\"\nprintf 'unix:///var/run/docker.sock\\n'\n",
		"@echo off\r\necho %* > \"%DOCKER_ARGV_LOG%\"\r\necho npipe:////./pipe/docker_engine\r\n",
	)
	endpoint, source, err := effectiveDockerEndpointV1(
		context.Background(),
		CommandSpec{Name: dockerPath, Env: []string{"DOCKER_HOST=", "DOCKER_CONTEXT=", "DOCKER_ARGV_LOG=" + logPath}},
		time.Second,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !localDockerEndpointV1(endpoint) || source != "the active Docker context" {
		t.Fatalf("endpoint = %q from %q", endpoint, source)
	}
	content, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	want := "context inspect --format " + dockerContextHostFormatV1
	if strings.TrimSpace(string(content)) != want {
		t.Fatalf("Docker context argv = %q, want %q", strings.TrimSpace(string(content)), want)
	}
}

func TestEffectiveDockerEndpointV1IgnoresSuccessfulContextWarnings(t *testing.T) {
	dir := t.TempDir()
	dockerPath := writeFakeCommand(
		t,
		dir,
		"docker",
		"#!/bin/sh\nprintf 'configuration warning\\n' >&2\nprintf 'unix:///var/run/docker.sock\\n'\n",
		"@echo off\r\necho configuration warning 1>&2\r\necho npipe:////./pipe/docker_engine\r\n",
	)
	endpoint, source, err := effectiveDockerEndpointV1(
		context.Background(),
		CommandSpec{Name: dockerPath, Env: []string{"DOCKER_HOST=", "DOCKER_CONTEXT="}},
		time.Second,
	)
	if err != nil {
		t.Fatal(err)
	}
	if !localDockerEndpointV1(endpoint) || source != "the active Docker context" {
		t.Fatalf("endpoint = %q from %q", endpoint, source)
	}
}

func TestRequireDefaultLocalDockerEndpointV1RevalidatesActiveContext(t *testing.T) {
	dir := t.TempDir()
	endpointPath := filepath.Join(dir, "endpoint")
	writeFakeCommand(
		t,
		dir,
		"docker",
		"#!/bin/sh\ncat \"$DOCKER_ENDPOINT_FILE\"\n",
		"@echo off\r\ntype \"%DOCKER_ENDPOINT_FILE%\"\r\n",
	)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_ENDPOINT_FILE", endpointPath)

	if err := os.WriteFile(endpointPath, []byte("unix:///var/run/docker.sock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := requireDefaultLocalDockerEndpointV1(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(endpointPath, []byte("ssh://builder.example\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := requireDefaultLocalDockerEndpointV1(context.Background())
	if err == nil || !strings.Contains(err.Error(), "remote Docker endpoint") {
		t.Fatalf("changed active context was not rejected: %v", err)
	}
}

func TestAppEngineV1PinsRequestAndSharesDeadline(t *testing.T) {
	t.Setenv("DOCKER_CONTEXT", "other")
	t.Setenv("DOCKER_HOST", "tcp://other:2376")
	calls := 0
	endpoint := serveAppEngineV1(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "GET" || r.URL.Path != "/info" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		writeAppEngineInfoV1(w, "daemon-one")
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pinned := false
	e, err := openAppEngineV1(ctx, endpoint, func(spec CommandSpec, _ RunOptions) error {
		pinned = pinnedDockerEndpointV1(spec) && commandEnvironmentValueV1(spec, "DOCKER_HOST") == endpoint
		return nil
	})
	if err != nil || e.daemonID != "daemon-one" || pinned {
		t.Fatalf("open: %v, %v, ran a command: %t", e, err, pinned)
	}
	if err := e.confirm(); err != nil || calls != 2 {
		t.Fatalf("confirm: %v, calls %d", err, calls)
	}
	if err := e.run(CommandSpec{Name: "docker", Args: []string{"container", "stop"}}, RunOptions{}); err != nil || !pinned {
		t.Fatalf("command ran on another engine: %v", err)
	}
	cancel()
	if err := e.confirm(); err != context.Canceled || calls != 2 {
		t.Fatalf("canceled probe: %v, calls %d", err, calls)
	}
}

func TestResolveAppEngineV1ProbesThroughCallerExecutable(t *testing.T) {
	selectedDir := t.TempDir()
	failingDir := t.TempDir()
	workDir := t.TempDir()
	logPath := filepath.Join(selectedDir, "calls.log")
	endpoint := serveAppEngineV1(t, func(w http.ResponseWriter, _ *http.Request) { writeAppEngineInfoV1(w, "daemon-one") })
	writeFakeCommand(t, failingDir, "docker", "#!/bin/sh\nexit 42\n", "@echo off\r\nexit /b 42\r\n")
	dockerPath := writeFakeCommand(
		t,
		selectedDir,
		"docker",
		"#!/bin/sh\n"+
			"printf 'argv=%s\\n' \"$*\" >> \"$DOCKER_CALL_LOG\"\n"+
			"printf 'env=%s|%s|%s\\n' \"$DOCKER_HOST\" \"$DOCKER_CONTEXT\" \"$DOCKER_CALLER_MARK\" >> \"$DOCKER_CALL_LOG\"\n"+
			"pwd >> \"$DOCKER_CALL_LOG\"\n"+
			"printf '%s\\n' \"$DOCKER_CONTEXT_ENDPOINT\"\n",
		"@echo off\r\n"+
			"echo argv=%*>> \"%DOCKER_CALL_LOG%\"\r\n"+
			"echo env=%DOCKER_HOST%^|%DOCKER_CONTEXT%^|%DOCKER_CALLER_MARK%>> \"%DOCKER_CALL_LOG%\"\r\n"+
			"cd >> \"%DOCKER_CALL_LOG%\"\r\n"+
			"echo %DOCKER_CONTEXT_ENDPOINT%\r\n",
	)
	// A docker on PATH must not select the endpoint.
	t.Setenv("PATH", failingDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	env := make([]string, 0, 8)
	env = append(env,
		"DOCKER_HOST=tcp://caller.example:2376",
		"DOCKER_CONTEXT=caller-context",
		"DOCKER_CALLER_MARK=reached",
		"DOCKER_CALL_LOG="+logPath,
		"DOCKER_CONTEXT_ENDPOINT="+endpoint,
	)
	spec := CommandSpec{Name: dockerPath, Dir: workDir, Env: env}
	want := CommandSpec{Name: spec.Name, Dir: spec.Dir, Env: slices.Clone(env)}

	gotEndpoint, daemonID, err := resolveAppEngineV1(t.Context(), spec, time.Second)
	if err != nil || gotEndpoint != endpoint || daemonID != "daemon-one" {
		t.Fatalf("resolve = %q, %q, %v", gotEndpoint, daemonID, err)
	}
	content, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(string(content)), "\r", ""), "\n")
	if len(lines) != 3 {
		t.Fatalf("selected executable calls = %q", content)
	}
	wantDir, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatal(err)
	}
	gotDir, err := filepath.EvalSymlinks(lines[2])
	if err != nil || gotDir != wantDir {
		t.Fatalf("directory = %q, want %q (%v)", lines[2], wantDir, err)
	}
	if !strings.HasPrefix(lines[0], "argv=context inspect") || lines[1] != "env=tcp://caller.example:2376|caller-context|reached" {
		t.Fatalf("selected executable call = %q", lines)
	}
	if !reflect.DeepEqual(spec, want) || !slices.Equal(env[:cap(env)], append(slices.Clone(want.Env), "", "", "")) {
		t.Fatalf("caller command changed: %+v, backing %q", spec, env[:cap(env)])
	}
}

func TestDockerProbesBoundForkingWrapper(t *testing.T) {
	spec := CommandSpec{Name: writeFakeCommand(t, t.TempDir(), "docker", "#!/bin/sh\nsleep 8\necho late\n", "@echo off\r\nping -n 9 127.0.0.1\r\n")}
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "")
	const timeout = 200 * time.Millisecond
	pinned := spec
	pinned.Env = []string{"DOCKER_HOST=" + serveAppEngineV1(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })}
	for name, probe := range map[string]func() error{
		"endpoint":  func() error { _, _, err := resolveAppEngineV1(t.Context(), spec, timeout); return err },
		"identity":  func() error { _, _, err := resolveAppEngineV1(t.Context(), pinned, timeout); return err },
		"target":    func() error { _, err := verifiedLocalDockerTargetV1(t.Context(), spec, timeout); return err },
		"preflight": func() error { _, err := checkDockerResponsive(t.Context(), pinned, timeout); return err },
		"runtime":   func() error { _, err := detectDockerRuntime(t.Context(), pinned, timeout); return err },
	} {
		start := time.Now()
		if err, elapsed := probe(), time.Since(start); err == nil || elapsed > timeout+dockerProbeWaitDelayV1+2*time.Second {
			t.Errorf("%s probe returned %v after %s", name, err, elapsed)
		}
	}
}

func TestDockerProbesAcceptAnswerFromExitedWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture leaves a background shell child")
	}
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "")
	wrapper := func(answer string) CommandSpec {
		return CommandSpec{Name: writeFakeCommand(t, t.TempDir(), "docker", "#!/bin/sh\nsleep 3 &\nprintf '"+answer+"\\n'\n", "")}
	}
	local := serveAppEngineV1(t, func(w http.ResponseWriter, _ *http.Request) { writeAppEngineInfoV1(w, "daemon-one") })
	pinned := wrapper("27.0")
	pinned.Env = []string{"DOCKER_HOST=" + local}
	if _, _, err := resolveAppEngineV1(t.Context(), wrapper(local), 10*time.Second); err != nil {
		t.Errorf("engine probes: %v", err)
	}
	if target, err := verifiedLocalDockerTargetV1(t.Context(), wrapper(`default\t`+local), 10*time.Second); err != nil || target.Endpoint != local {
		t.Errorf("target probe = %+v, %v", target, err)
	}
	if _, err := checkDockerResponsive(t.Context(), pinned, 10*time.Second); err != nil {
		t.Errorf("preflight probe: %v", err)
	}
}

func TestResolveAppEngineV1ExplainsRefusal(t *testing.T) {
	requests := 0
	for _, test := range []struct {
		name, want string
		info       http.HandlerFunc
	}{
		{"unstable ID", "app commands need local Podman on Linux or an engine with a stable ID", func(w http.ResponseWriter, _ *http.Request) {
			requests++
			writeAppEngineInfoV1(w, fmt.Sprintf("id-%d", requests))
		}},
		{"engine error", "Docker engine is unreachable: identity query returned HTTP status 403: denied by policy", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"denied by policy"}`))
		}},
		{"connection lost during the answer", "Docker engine is unreachable: incomplete answer", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(`{"ID":"daemon-o`))
		}},
		{"no answer", "did not respond within 1s", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }},
	} {
		endpoint := serveAppEngineV1(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/info" {
				http.NotFound(w, r)
				return
			}
			test.info(w, r)
		})
		spec := CommandSpec{Name: "docker", Env: []string{"DOCKER_CONTEXT=", "DOCKER_HOST=" + endpoint}}
		if _, _, err := resolveAppEngineV1(t.Context(), spec, time.Second); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", test.name, err)
		}
	}
	listener, endpoint := listenAppEngineV1(t)
	_ = listener.Close()
	spec := CommandSpec{Name: "docker", Env: []string{"DOCKER_CONTEXT=", "DOCKER_HOST=" + endpoint}}
	if _, _, err := resolveAppEngineV1(t.Context(), spec, 5*time.Second); !errors.Is(err, errAppEngineUnreachableV1) {
		t.Errorf("no engine: %v", err)
	}
}

func TestResolveAppEngineV1RecordsPodmanStorage(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("local Podman requires Linux")
	}
	const podman = `{"Version":"6.1.4","Os":"linux","Components":[{"Name":"Podman Engine","Version":"6.1.4"}]}`
	const refusal = "app commands need local Podman on Linux or an engine with a stable ID"
	version := ""
	daemon := newAppDaemonV1(t)
	daemon.podman = true
	daemon.version = func(w http.ResponseWriter, r *http.Request) {
		if version == "" {
			<-r.Context().Done()
		}
		_, _ = w.Write([]byte(version))
	}
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", daemon.endpoint)
	spec := CommandSpec{Name: "docker"}
	for _, test := range []struct {
		name, storage string
		version       string
		want, refusal string
	}{
		{"Podman", "/srv/pod man/storage", podman, "podman-storage:/srv/pod man/storage", ""},
		{"no storage directory", "", podman, "", "did not return its storage directory"},
		{"relative storage directory", "storage", podman, "", "did not return its storage directory"},
		{"another engine", "/storage", `{"Version":"1.0.0","Os":"linux","Components":[{"Name":"Engine","Version":"1.0.0"}]}`, "", refusal},
		{"ambiguous engine", "/storage", `{"Version":"6.1.4","Os":"linux","Components":[{"Name":"Podman Engine","Version":"6.1.4"},{"Name":"Engine","Version":"1.0.0"}]}`, "", refusal},
		{"no version answer", "/storage", "", "", "did not respond within 1s"},
	} {
		version = test.version
		daemon.id = "podman-storage:" + test.storage
		timeout := 10 * time.Second
		if version == "" {
			timeout = time.Second
		}
		endpoint, id, err := resolveAppEngineV1(t.Context(), spec, timeout)
		if test.refusal != "" {
			if err == nil || !strings.Contains(err.Error(), test.refusal) || endpoint != "" || id != "" {
				t.Errorf("%s: resolve = %q, %q, %v", test.name, endpoint, id, err)
			}
			continue
		}
		if err != nil || endpoint != daemon.endpoint || id != test.want {
			t.Errorf("%s: resolve = %q, %q, %v", test.name, endpoint, id, err)
		}
	}
}

func TestDockerProbesRejectAnswerCutInsideLine(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture leaves a background shell child")
	}
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "")
	const local = "unix:///run/docker.sock"
	// The wrapper exits after a partial write while its child holds the output.
	wrapper := func(answer string) CommandSpec {
		return CommandSpec{Name: writeFakeCommand(t, t.TempDir(), "docker", "#!/bin/sh\nsleep 3 &\nprintf '"+answer+"'\n", "")}
	}
	pinned := wrapper("daemon-o")
	pinned.Env = []string{"DOCKER_HOST=" + local}
	for name, probe := range map[string]func() error{
		"endpoint": func() error {
			_, err := verifiedLocalDockerEndpointV1(t.Context(), wrapper("unix:///run/dock"), 10*time.Second)
			return err
		},
		"target": func() error {
			_, err := verifiedLocalDockerTargetV1(t.Context(), wrapper(`default\tunix:///run/dock`), 10*time.Second)
			return err
		},
		"create": func() error {
			run := func(spec CommandSpec, options RunOptions) error {
				spec.Name = pinned.Name
				return runCommandRaw(spec, options)
			}
			_, err := createAppContainerV1(t.Context(), run, CommandSpec{Name: "docker", Args: []string{"create"}}, RunOptions{})
			return err
		},
	} {
		if err := probe(); !errors.Is(err, exec.ErrWaitDelay) {
			t.Errorf("%s accepted a partial answer: %v", name, err)
		}
	}
}

func TestAppEngineV1RefusesUnverifiedBinding(t *testing.T) {
	const local = "unix:///run/docker.sock"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	unexpected := func(CommandSpec, RunOptions) error {
		t.Fatal("unexpected Docker probe")
		return nil
	}
	for _, endpoint := range []string{"", "tcp://localhost:2376", "npipe:////other/pipe/docker_engine", "unix:///tmp/a%20b"} {
		if _, err := openAppEngineV1(ctx, endpoint, unexpected); err == nil {
			t.Fatalf("accepted endpoint %q", endpoint)
		}
	}
	if _, err := openAppEngineV1(t.Context(), local, unexpected); err == nil {
		t.Fatal("accepted unbounded request")
	}
	spec := CommandSpec{Name: "docker", Env: []string{"DOCKER_CONTEXT=", "DOCKER_HOST=ssh://other"}}
	if endpoint, id, err := resolveAppEngineV1(ctx, spec, time.Second); err == nil || endpoint != "" || id != "" {
		t.Fatal("returned a binding for a remote endpoint")
	}
	answer := ""
	endpoint := serveAppEngineV1(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(answer)) })
	for _, answer = range []string{
		"", "[]", "{}", `{"ID":null}`, `{"ID":""}`, `{"ID":" "}`, `{"ID":" daemon"}`, `{"ID":"a\u0000b"}`, "{\"ID\":\"a\xff\"}", `{"ID":"a\nb"}`,
		`{"ID":"daemon-o`, `{"ID":"daemon"}{}`, `{"ID":"` + strings.Repeat("x", 1025) + `"}`, `{"ID":"daemon"}` + strings.Repeat(" ", 4<<20),
	} {
		if engine, err := openAppEngineV1(ctx, endpoint, unexpected); err == nil || engine != nil || errors.Is(err, errAppEngineUnreachableV1) {
			t.Fatalf("answer %.40q of length %d: %v", answer, len(answer), err)
		}
	}
}

func TestAppEngineV1PinnedSocket(t *testing.T) {
	owner, available := appInspectionOwnerV1(), true
	owner.Endpoint = serveAppEngineV1(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/info" && available:
			writeAppEngineInfoV1(w, owner.DaemonID)
		case r.Method == "GET" && r.URL.Path == "/containers/"+owner.ContainerID+"/json":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"No such container: ` + owner.ContainerID + `"}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	t.Setenv("DOCKER_CONTEXT", "foreign")
	t.Setenv("DOCKER_HOST", "unix:///other")
	spec := CommandSpec{Name: "docker", Env: []string{"DOCKER_CONTEXT=", "DOCKER_HOST=" + owner.Endpoint}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ep, id, err := resolveAppEngineV1(ctx, spec, time.Second)
	if err != nil || ep != owner.Endpoint || id != owner.DaemonID {
		t.Fatalf("resolve %q %q %v", ep, id, err)
	}
	engine, err := openAppEngineV1(ctx, ep, runCommandWithoutDockerPreflight)
	if err != nil {
		t.Fatal(err)
	}
	obs, err := engine.inspect([]deploy.AppInvocationV1{owner})
	if err != nil || len(obs) != 1 || obs[0].State != "absent" || obs[0].Err != nil {
		t.Fatalf("inspect %+v, %v", obs, err)
	}
	available = false
	if ep, id, err := resolveAppEngineV1(ctx, spec, time.Second); err == nil || ep != "" || id != "" {
		t.Fatal("accepted failed identity preflight")
	}
}

func TestAppEngineV1ProbeCanceledDuringResponse(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ep := serveAppEngineV1(t, func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		writeAppEngineInfoV1(w, "daemon-one")
	})
	if _, err := openAppEngineV1(ctx, ep, nil); err == nil {
		t.Fatal("accepted nil runner")
	}
	got, err := openAppEngineV1(ctx, ep, noEngineCommandV1)
	if got != nil || err != context.Canceled {
		t.Fatalf("late probe returned %v %v", got, err)
	}
}
