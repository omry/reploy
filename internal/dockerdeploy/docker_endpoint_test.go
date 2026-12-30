package dockerdeploy

import (
	"context"
	"errors"
	"net"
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
	for _, endpoint := range []string{"unix:///run/docker.sock", "npipe:////./pipe/dockerDesktopLinuxEngine"} {
		t.Run(endpoint, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			calls := 0
			run := func(spec CommandSpec, opts RunOptions) error {
				calls++
				if !pinnedDockerEndpointV1(spec) || commandEnvironmentValueV1(spec, "DOCKER_HOST") != endpoint ||
					spec.Name != "docker" || strings.Join(spec.Args, " ") != "info --format {{.ID}}" || opts.Context != ctx {
					t.Fatalf("unexpected probe %+v, context %v", spec, opts.Context)
				}
				_, err := opts.Stdout.Write([]byte("daemon-one\r\n"))
				return err
			}
			e, err := openAppEngineV1(ctx, endpoint, run)
			if err != nil || e.daemonID != "daemon-one" {
				t.Fatalf("open: %v, %v", e, err)
			}
			if err := e.confirm(); err != nil || calls != 2 {
				t.Fatalf("confirm: %v, calls %d", err, calls)
			}
			cancel()
			if err := e.confirm(); err != context.Canceled || calls != 2 {
				t.Fatalf("canceled probe: %v, calls %d", err, calls)
			}
		})
	}
}

func TestResolveAppEngineV1ProbesThroughCallerExecutable(t *testing.T) {
	selectedDir := t.TempDir()
	failingDir := t.TempDir()
	workDir := t.TempDir()
	logPath := filepath.Join(selectedDir, "calls.log")
	endpoint := "unix:///run/selected.sock"
	if runtime.GOOS == "windows" {
		endpoint = "npipe:////./pipe/selected"
	}
	writeFakeCommand(t, failingDir, "docker", "#!/bin/sh\nexit 42\n", "@echo off\r\nexit /b 42\r\n")
	dockerPath := writeFakeCommand(
		t,
		selectedDir,
		"docker",
		"#!/bin/sh\n"+
			"printf 'argv=%s\\n' \"$*\" >> \"$DOCKER_CALL_LOG\"\n"+
			"printf 'env=%s|%s|%s\\n' \"$DOCKER_HOST\" \"$DOCKER_CONTEXT\" \"$DOCKER_CALLER_MARK\" >> \"$DOCKER_CALL_LOG\"\n"+
			"pwd >> \"$DOCKER_CALL_LOG\"\n"+
			"case \"$1\" in context) printf '%s\\n' \"$DOCKER_CONTEXT_ENDPOINT\";; *) printf 'daemon-one\\n';; esac\n",
		"@echo off\r\n"+
			"echo argv=%*>> \"%DOCKER_CALL_LOG%\"\r\n"+
			"echo env=%DOCKER_HOST%^|%DOCKER_CONTEXT%^|%DOCKER_CALLER_MARK%>> \"%DOCKER_CALL_LOG%\"\r\n"+
			"cd >> \"%DOCKER_CALL_LOG%\"\r\n"+
			"if \"%1\"==\"context\" (echo %DOCKER_CONTEXT_ENDPOINT%) else (echo daemon-one)\r\n",
	)
	// A docker on PATH must not serve either command.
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
	if len(lines) != 9 {
		t.Fatalf("selected executable calls = %q", content)
	}
	wantDir, err := filepath.EvalSymlinks(workDir)
	if err != nil {
		t.Fatal(err)
	}
	for index, wantCall := range []struct{ argv, env string }{
		{"argv=context inspect", "env=tcp://caller.example:2376|caller-context|reached"},
		{"argv=info --format {{.ID}}", "env=" + endpoint + "||reached"},
		{"argv=info --format {{.ID}}", "env=" + endpoint + "||reached"},
	} {
		call := lines[index*3:][:3]
		gotDir, err := filepath.EvalSymlinks(call[2])
		if err != nil || gotDir != wantDir {
			t.Fatalf("call %d directory = %q, want %q (%v)", index, call[2], wantDir, err)
		}
		if !strings.HasPrefix(call[0], wantCall.argv) || call[1] != wantCall.env {
			t.Fatalf("call %d = %q, want %s ... %s", index, call, wantCall.argv, wantCall.env)
		}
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
	pinned.Env = []string{"DOCKER_HOST=unix:///run/docker.sock"}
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
	const local = "unix:///run/docker.sock"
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
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses shell process IDs")
	}
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "unix:///run/docker.sock")
	for _, test := range []struct{ name, script, want string }{
		{"unstable ID", "echo id-$$", "app commands need local Podman on Linux or an engine with a stable ID"},
		{"engine error", "echo 'permission denied: docker.sock' >&2; exit 1", "permission denied: docker.sock"},
		{"no answer", "exec sleep 8", "did not respond within 300ms"},
	} {
		spec := CommandSpec{Name: writeFakeCommand(t, t.TempDir(), "docker", "#!/bin/sh\n"+test.script+"\n", "")}
		if _, _, err := resolveAppEngineV1(t.Context(), spec, 300*time.Millisecond); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v", test.name, err)
		}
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
	daemon.version = func(w http.ResponseWriter, r *http.Request) {
		if version == "" {
			<-r.Context().Done()
		}
		_, _ = w.Write([]byte(version))
	}
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", daemon.endpoint)
	// Like Podman, the client prints a new ID for each request.
	spec := CommandSpec{Name: writeFakeCommand(t, t.TempDir(), "docker", `#!/bin/sh
case "$*" in
'info --format {{.ID}}') echo "id-$$" ;;
'info --format podman-storage:{{.DockerRootDir}}') echo "podman-storage:$APP_TEST_STORAGE" ;;
*) exit 1 ;;
esac
`, "")}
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
		t.Setenv("APP_TEST_STORAGE", test.storage)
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
		"identity": func() error { _, _, err := resolveAppEngineV1(t.Context(), pinned, 10*time.Second); return err },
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
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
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
	for _, raw := range []string{"", "\n", " ", " daemon", "-flag", "<no value>\n", "a\x00b", "a\xff", "a\nb", "a\n\r\n", strings.Repeat("x", 1025), strings.Repeat("x", 20000)} {
		run := func(_ CommandSpec, opts RunOptions) error {
			_, err := opts.Stdout.Write([]byte(raw))
			return err
		}
		if engine, err := openAppEngineV1(ctx, local, run); err == nil || engine != nil {
			t.Fatalf("accepted malformed daemon ID of length %d", len(raw))
		}
	}
}

func TestAppEngineV1PinnedSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a Unix domain socket and shell")
	}
	dir, err := os.MkdirTemp("", "app-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "engine.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	owner := appInspectionOwnerV1()
	owner.Endpoint = "unix://" + path
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/containers/"+owner.ContainerID+"/json" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"No such container: ` + owner.ContainerID + `"}`))
	})}
	go server.Serve(listener)
	defer server.Close()
	writeFakeCommand(t, dir, "docker", `#!/bin/sh
test "$DOCKER_HOST" = "$APP_TEST_SOCKET" && test -z "$DOCKER_CONTEXT" || exit 1
test "$*" = 'info --format {{.ID}}' || exit 1
echo daemon-one
`, "")
	t.Setenv("PATH", dir)
	t.Setenv("APP_TEST_SOCKET", owner.Endpoint)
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
	t.Setenv("APP_TEST_SOCKET", "unavailable")
	if ep, id, err := resolveAppEngineV1(ctx, spec, time.Second); err == nil || ep != "" || id != "" {
		t.Fatal("accepted failed identity preflight")
	}
}

func TestAppEngineV1ProbeCanceledDuringResponse(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	const ep = "unix:///run/docker.sock"
	if _, err := openAppEngineV1(ctx, ep, nil); err == nil {
		t.Fatal("accepted nil runner")
	}
	got, err := openAppEngineV1(ctx, ep, func(_ CommandSpec, o RunOptions) error {
		_, _ = o.Stdout.Write([]byte("daemon-one"))
		cancel()
		return nil
	})
	if got != nil || err != context.Canceled {
		t.Fatalf("late probe returned %v %v", got, err)
	}
}
