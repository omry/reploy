package dockerdeploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/providers"
	"github.com/omry/reploy/internal/providerstore"
)

func TestRunCurrentAppCommandV1OrdersStaleCheckOutputGateAndContainer(t *testing.T) {
	t.Setenv("REPLOY_COLOR", "never")
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	planned := CurrentRuntimePlanV1{Docker: DockerExecutionPlan{ContainerName: "demo"}}
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, planned, &order)
	originalExecution := backend.execution
	backend.execution = func(plan DockerExecutionPlan, command ResolvedEnvironmentCommand, output *transientOutputMount, owner deploy.AppInvocationV1, interactive bool, tty bool) (TransientContainerExecutionV1, error) {
		if output == nil || !interactive || !tty {
			t.Fatalf("execution input = %#v, interactive=%t, tty=%t", output, interactive, tty)
		}
		return originalExecution(plan, command, output, owner, interactive, tty)
	}
	var stdout bytes.Buffer

	err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{
		DeploymentDir: dir, Arguments: []string{"export", "--format", "json"},
		Runtime: StagedProviderBuildRuntimeV1{Host: "linux", UID: 1000, GID: 1000},
		TTY:     true, RunOptions: RunOptions{Stdin: strings.NewReader("input"), Stdout: &stdout},
	}, backend)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"acquire", "store", "state", "current", "plan runtime", "match", "plan command", "prepare output", "invocation", "concurrency", "run id", "admit", "final gate", "execution", "run admitted", "publish output"}
	if !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if stdout.String() != "command output\n" {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestRunCurrentAppCommandV1SelectsGracefulCancellationOnlyForNativeCommands(t *testing.T) {
	for _, native := range []bool{false, true} {
		dir := t.TempDir()
		current, _ := runtimeCurrentBuildFixture(t)
		var order []string
		backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{}, &order)
		backend.planCommand = func(CurrentRuntimePlanV1, []providers.RealizedOutput, []string, bool) (ResolvedEnvironmentCommand, error) {
			return ResolvedEnvironmentCommand{Name: "export", Native: native, Argv: []string{"/opt/demo"}}, nil
		}
		original := backend.runAdmitted
		backend.runAdmitted = func(ctx context.Context, dir string, operation *deploy.OperationLock, owner deploy.AppInvocationV1, execution TransientContainerExecutionV1, options RunOptions) (bool, error) {
			if options.gracefulCancellation != native {
				t.Fatalf("native=%t graceful cancellation=%t", native, options.gracefulCancellation)
			}
			return original(ctx, dir, operation, owner, execution, options)
		}
		if err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}, RunOptions: RunOptions{Stdin: strings.NewReader("input"), Stdout: io.Discard}}, backend); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRunCurrentAppCommandV1PreservesTerminalStreamsAndLabelsOtherOutput(t *testing.T) {
	t.Setenv("REPLOY_COLOR", "never")
	for _, tc := range []struct {
		name  string
		stdin bool
		tty   bool
	}{
		{"interactive terminal", true, true},
		{"piped input", true, false},
		{"no input", false, false},
		{"tty without input", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			current, _ := runtimeCurrentBuildFixture(t)
			order := []string{}
			backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{}, &order)
			stdout, err := os.CreateTemp(t.TempDir(), "stdout")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stdout.Close() })
			stderr, err := os.CreateTemp(t.TempDir(), "stderr")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stderr.Close() })
			var stdin io.Reader
			if tc.stdin {
				stdin = strings.NewReader("keyboard input")
			}
			terminal := tc.stdin && tc.tty
			const content = "\x1b[?1049h\x1b[2J\x1b[Hscreen\rupdated\n\x1b[?1049l\n"
			backend.runAdmitted = func(_ context.Context, _ string, _ *deploy.OperationLock, _ deploy.AppInvocationV1, _ TransientContainerExecutionV1, options RunOptions) (bool, error) {
				if options.Stdin != stdin {
					t.Fatal("stdin was replaced")
				}
				if terminal && (options.Stdout != stdout || options.Stderr != stderr) {
					t.Fatal("interactive output lost its original file descriptors")
				}
				for _, output := range []io.Writer{options.Stdout, options.Stderr} {
					if _, err := io.WriteString(output, content); err != nil {
						return false, err
					}
				}
				return false, nil
			}
			if err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{
				DeploymentDir: dir, Arguments: []string{"export"}, TTY: tc.tty,
				RunOptions: RunOptions{Stdin: stdin, Stdout: stdout, Stderr: stderr},
			}, backend); err != nil {
				t.Fatal(err)
			}
			want := content
			if !terminal {
				want = "[STAGING : demo] " + strings.ReplaceAll(strings.TrimSuffix(content, "\n"), "\n", "\n[STAGING : demo] ") + "\n"
			}
			for _, output := range []*os.File{stdout, stderr} {
				got, err := os.ReadFile(output.Name())
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != want {
					t.Errorf("%s = %q, want %q", output.Name(), got, want)
				}
			}
		})
	}
}

func TestRunCurrentAppCommandV1UsesEffectiveMountsForAdmissionAndExecution(t *testing.T) {
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	planned := CurrentRuntimePlanV1{
		Document: blueprint.Document{Environment: blueprint.Environment{
			AllowConcurrent: blueprint.ConcurrentRunAuto,
			Commands: map[string]blueprint.Command{"export": {
				Mounts: map[string]blueprint.CommandMountOverride{"config": {Writable: true}},
			}},
		}},
		Docker: DockerExecutionPlan{
			ContainerName: "demo",
			Mounts:        []MountExecutionPlan{{Name: "config", Target: "/config", ReadOnly: true}},
		},
	}
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, planned, &order)
	assertWritable := func(stage string, plan DockerExecutionPlan) {
		t.Helper()
		if len(plan.Mounts) != 1 || plan.Mounts[0].ReadOnly {
			t.Fatalf("%s plan = %#v", stage, plan.Mounts)
		}
	}
	backend.invocation = func(plan DockerExecutionPlan, _ string, _ *transientOutputMount) (RuntimeInvocationV1, error) {
		order = append(order, "invocation")
		assertWritable("invocation", plan)
		return RuntimeInvocationV1{PlanID: runtimeCommandPlanID("export", true)}, nil
	}
	backend.concurrency = func(document blueprint.Document, plan DockerExecutionPlan, output *transientOutputMount) (LiveRunConcurrencyDecisionV1, error) {
		order = append(order, "concurrency")
		assertWritable("concurrency", plan)
		return PlanLiveRunConcurrencyV1(document, plan, output)
	}
	backend.await = func(_ context.Context, _ string, operation *deploy.OperationLock, candidate deploy.LiveRunV1, _ bool, _ io.Writer) (*deploy.OperationLock, error) {
		order = append(order, "admit")
		if !candidate.Exclusive || candidate.WritableMount != "config" || !reflect.DeepEqual(candidate.WritablePaths, []string{"/config"}) {
			t.Fatalf("candidate = %#v", candidate)
		}
		return operation, nil
	}
	backend.runPublished = func(ctx context.Context, input PublishedRuntimeContainerInput, run PublishedRuntimeContainerRunnerV1) error {
		order = append(order, "final gate")
		if len(input.DockerPlan.Mounts) != 1 || !input.DockerPlan.Mounts[0].ReadOnly {
			t.Fatalf("published base plan = %#v", input.DockerPlan.Mounts)
		}
		return run(ctx, current)
	}
	backend.execution = func(plan DockerExecutionPlan, _ ResolvedEnvironmentCommand, _ *transientOutputMount, _ deploy.AppInvocationV1, _ bool, _ bool) (TransientContainerExecutionV1, error) {
		order = append(order, "execution")
		assertWritable("execution", plan)
		return TransientContainerExecutionV1{Container: "demo-run-0000000000000001"}, nil
	}
	if err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{
		DeploymentDir: dir, Arguments: []string{"export"},
		RunOptions: RunOptions{Stdin: strings.NewReader(""), Stdout: io.Discard},
	}, backend); err != nil {
		t.Fatal(err)
	}
}

func TestRunCurrentAppCommandV1DoesNotReserveOutputForStaleBuild(t *testing.T) {
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{}, &order)
	backend.matches = func(CurrentBuild, DockerExecutionPlan) (bool, error) {
		order = append(order, "match")
		return false, nil
	}
	err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}}, backend)
	if err == nil || !strings.Contains(err.Error(), "reploy build") {
		t.Fatalf("stale build error = %v", err)
	}
	if containsRuntimeObservationStep(order, "plan command", "prepare output", "final gate", "temporary") {
		t.Fatalf("stale build reached output or runtime work: %v", order)
	}
}

func TestRunCurrentAppCommandV1RequiresExplicitBuildWhenCurrentGenerationIsMissing(t *testing.T) {
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	current.State.Current = nil
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{}, &order)
	backend.loadCurrent = func(context.Context, *deploy.OperationLock, providerstore.Store, string, string) (CurrentBuild, bool, error) {
		order = append(order, "current")
		return CurrentBuild{}, false, nil
	}

	err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{
		DeploymentDir: dir, Arguments: []string{"export"},
	}, backend)
	if err == nil || !strings.Contains(err.Error(), "runtime build is missing; run `reploy build`") {
		t.Fatalf("missing build error = %v", err)
	}
	if containsRuntimeObservationStep(order, "plan runtime", "prepare output", "admit", "execution", "run admitted") {
		t.Fatalf("missing build reached runtime work: %v", order)
	}
}

func TestRunCurrentAppCommandV1RejectsDeployedOnlyAgainstStagingState(t *testing.T) {
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{}, &order)
	err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{
		DeploymentDir: dir, Arguments: []string{"export"}, DeployedOnly: true,
	}, backend)
	if err == nil || !strings.Contains(err.Error(), "installed deployment") {
		t.Fatalf("deployed-only staging error = %v", err)
	}
	if containsRuntimeObservationStep(order, "current", "plan runtime", "prepare output", "final gate") {
		t.Fatalf("deployed-only staging reached runtime work: %v", order)
	}
}

func TestRunCurrentAppCommandV1AbortsReservedOutputAfterContainerFailure(t *testing.T) {
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{Docker: DockerExecutionPlan{ContainerName: "demo"}}, &order)
	want := errors.New("container failed")
	backend.runAdmitted = func(context.Context, string, *deploy.OperationLock, deploy.AppInvocationV1, TransientContainerExecutionV1, RunOptions) (bool, error) {
		order = append(order, "run admitted")
		return false, want
	}
	err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}}, backend)
	if err == nil || !strings.Contains(err.Error(), "app command failed") {
		t.Fatalf("container error = %v", err)
	}
	if !containsRuntimeObservationStep(order, "abort output") || containsRuntimeObservationStep(order, "publish output") {
		t.Fatalf("failed output lifecycle = %v", order)
	}
}

func TestRunCurrentAppCommandV1DoesNotPublishOutputAfterIntentionalStop(t *testing.T) {
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{Docker: DockerExecutionPlan{ContainerName: "demo"}}, &order)
	backend.runAdmitted = func(context.Context, string, *deploy.OperationLock, deploy.AppInvocationV1, TransientContainerExecutionV1, RunOptions) (bool, error) {
		order = append(order, "run admitted")
		return false, ErrLiveRunStoppedV1
	}
	err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}}, backend)
	if !errors.Is(err, ErrLiveRunStoppedV1) {
		t.Fatalf("intentional stop error = %v", err)
	}
	if !containsRuntimeObservationStep(order, "abort output") || containsRuntimeObservationStep(order, "publish output") {
		t.Fatalf("stopped output lifecycle = %v", order)
	}
}

func TestRunCurrentAppCommandV1PreservesFinalGateCorrection(t *testing.T) {
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{Docker: DockerExecutionPlan{ContainerName: "demo"}}, &order)
	want := errors.New("runtime host-source check: mount changed; run `reploy build`")
	backend.runPublished = func(context.Context, PublishedRuntimeContainerInput, PublishedRuntimeContainerRunnerV1) error {
		order = append(order, "final gate")
		return want
	}
	err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}}, backend)
	if !errors.Is(err, want) || strings.Contains(err.Error(), "app command failed") {
		t.Fatalf("final gate error = %v", err)
	}
	if !containsRuntimeObservationStep(order, "abort output") || containsRuntimeObservationStep(order, "temporary", "publish output") {
		t.Fatalf("final gate output lifecycle = %v", order)
	}
}

func TestRunCurrentAppCommandV1RejectsGenerationChangeAfterAdmission(t *testing.T) {
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{Docker: DockerExecutionPlan{ContainerName: "demo"}}, &order)
	originalAwait := backend.await
	backend.await = func(ctx context.Context, gotDir string, operation *deploy.OperationLock, candidate deploy.LiveRunV1, wait bool, notice io.Writer) (*deploy.OperationLock, error) {
		if !wait {
			t.Fatal("wait option was not forwarded to admission")
		}
		return originalAwait(ctx, gotDir, operation, candidate, wait, notice)
	}
	backend.runPublished = func(ctx context.Context, input PublishedRuntimeContainerInput, run PublishedRuntimeContainerRunnerV1) error {
		order = append(order, "final gate")
		changed := current
		changed.Generation.Reference = "reploy/env/demo:g-reinstalled"
		return run(ctx, changed)
	}
	err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}, Wait: true}, backend)
	if err == nil || !strings.Contains(err.Error(), "generation changed") || !strings.Contains(err.Error(), "retry") {
		t.Fatalf("generation change error = %v", err)
	}
	if !containsRuntimeObservationStep(order, "abort output") || containsRuntimeObservationStep(order, "execution", "run admitted", "publish output") {
		t.Fatalf("generation change lifecycle = %v", order)
	}
	live, retired := appCommandRunFactsV1(t, dir)
	if run := retired["run-0000000000000001"].Run; len(live) != 0 || !slices.Equal(run.ReasonCodes, []string{"generation-changed"}) {
		t.Fatalf("live %+v, recorded %+v", live, run)
	}
}

// appCommandRunFactsV1 reads the runs that a finished app command left.
func appCommandRunFactsV1(t *testing.T, dir string) (map[string]deploy.AppInvocationV1, map[string]deploy.RunHistoryRecordV1) {
	t.Helper()
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	return appRunFactsV1(t, operation)
}

// The real runner and the command's error handling must agree: the CLI maps the
// exit code and an interruption from this error.
func TestRunCurrentAppCommandV1KeepsTheClientResult(t *testing.T) {
	for _, test := range []struct {
		name   string
		client error
		code   int
		want   error
	}{
		{"exit code", dockerExitErrorV1(7), 7, nil},
		{"interruption", fmt.Errorf("docker failed: %w", context.Canceled), -1, context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir, daemon := t.TempDir(), newAppDaemonV1(t)
			current, _ := runtimeCurrentBuildFixture(t)
			order := []string{}
			backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{}, &order)
			backend.await = AwaitLiveRunAdmissionWithNoticeV1
			backend.execution = func(_ DockerExecutionPlan, command ResolvedEnvironmentCommand, _ *transientOutputMount, owner deploy.AppInvocationV1, interactive bool, tty bool) (TransientContainerExecutionV1, error) {
				plan := DockerExecutionPlan{DeploymentDir: dir, ContainerName: "demo", Image: "demo:image",
					Sandbox: newApplicationSandboxPlanV1(RuntimeUserPlan{UID: 1000, GID: 1000, DockerUser: "1000:1000"})}
				return PlanAppContainerExecutionV1(plan, command, nil, owner, interactive, tty)
			}
			backend.runAdmitted = func(ctx context.Context, dir string, operation *deploy.OperationLock, owner deploy.AppInvocationV1, execution TransientContainerExecutionV1, options RunOptions) (bool, error) {
				return runAdmittedAppContainerV1(ctx, dir, operation, owner, execution, options, appRunBackendV1{
					acquire: deploy.AcquireOperationLock,
					resolve: func(context.Context, CommandSpec, time.Duration) (string, string, error) {
						return daemon.endpoint, daemon.id, nil
					},
					run: func(spec CommandSpec, options RunOptions) error {
						err := daemon.run(spec, options)
						if spec.Args[0] == "start" {
							return test.client
						}
						return err
					},
					discoveryTimeout: 20 * time.Second, completionTimeout: 20 * time.Second,
				})
			}
			err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}}, backend)
			var exit *exec.ExitError
			if errors.As(err, &exit) != (test.code >= 0) || exit != nil && exit.ExitCode() != test.code || test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("command error = %v", err)
			}
		})
	}
}

func TestRunCurrentAppCommandV1RetiresUnadmittedRun(t *testing.T) {
	const id, other = "run-0000000000000001", "run-0000000000000002"
	for _, test := range []struct {
		name, reason, want string
		wait               bool
		// queued runs while the app command waits in the queue.
		queued func(*testing.T, string, context.CancelFunc)
	}{
		{name: "conflict", reason: "admission-conflict", want: "--wait"},
		{name: "canceled wait", reason: "canceled-before-create", want: "canceled queued app command", wait: true,
			queued: func(_ *testing.T, _ string, cancel context.CancelFunc) { cancel() }},
		{name: "stopped in the queue", reason: "canceled-before-create", want: "may have been stopped", wait: true,
			queued: func(t *testing.T, dir string, _ context.CancelFunc) {
				backend := liveRunsBackendV1{acquire: deploy.AcquireOperationLock, removeContainer: func(CommandSpec, RunOptions) error { return nil }}
				if result, err := stopLiveRunV1(t.Context(), dir, id, 0, backend); err != nil || !result.Found {
					t.Errorf("stop = %+v, %v", result, err)
				}
			}},
		{name: "deployment is busy again", want: "refused"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			current, _ := runtimeCurrentBuildFixture(t)
			order := []string{}
			backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{}, &order)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var busy *deploy.OperationLock
			backend.await = func(ctx context.Context, dir string, operation *deploy.OperationLock, candidate deploy.LiveRunV1, wait bool, notice io.Writer) (*deploy.OperationLock, error) {
				if test.reason == "" {
					_ = operation.Unlock()
					var err error
					if busy, err = deploy.AcquireOperationLock(ctx, dir); err != nil {
						t.Fatal(err)
					}
					return nil, errors.New("refused")
				}
				active := liveRunAdmissionFixtureV1(other, true)
				holdLiveRunLeaseV1(t, operation, other)
				if _, err := operation.AdmitLiveRunV1(active, false); err != nil {
					t.Fatal(err)
				}
				return awaitLiveRunAdmissionV1(ctx, dir, operation, candidate, wait, notice, liveRunAdmissionBackendV1{
					acquire: deploy.AcquireOperationLock,
					wait: func(ctx context.Context) error {
						test.queued(t, dir, cancel)
						return ctx.Err()
					},
				})
			}
			err := runCurrentAppCommandV1(ctx, CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}, Wait: test.wait}, backend)
			if err == nil || !strings.Contains(err.Error(), test.want) || !containsRuntimeObservationStep(order, "abort output") {
				t.Fatalf("command error = %v, steps %v", err, order)
			}
			if test.reason == "" {
				// The owner and its released lease file stay for recovery.
				snapshot, err := busy.ReadAppRunSnapshotV1()
				_ = busy.Unlock()
				if err != nil || len(snapshot.Queue.AppInvocations) != 1 || snapshot.Leases[id] != deploy.QueueEntryLeaseReleasedV1 {
					t.Fatalf("snapshot = %+v, %v", snapshot, err)
				}
				return
			}
			live, retired := appCommandRunFactsV1(t, dir)
			run := retired[id].Run
			if len(live) != 0 || run.Phase != deploy.AppRunPhaseCanceledV1 || !slices.Equal(run.ReasonCodes, []string{test.reason}) {
				t.Fatalf("live %+v, recorded %+v", live, run)
			}
		})
	}
}

func TestRunCurrentAppCommandV1RefusesMappedDeploymentBeforeItsRunIDFile(t *testing.T) {
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{}, &order)
	state := mappedEntryPlanFixtureV1(t, "exact").Current.State
	backend.readState = func(*deploy.OperationLock) (deploy.StateV1, bool, error) { return state, true, nil }
	_, want := unmappedRuntimeDocumentForEntryV1(state, mappedApplicationCommandV1)
	target := filepath.Join(t.TempDir(), "run.id")
	if err := os.WriteFile(target, []byte("claimed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}, RunIDFile: target}, backend)
	if want == nil || err == nil || !strings.Contains(err.Error(), want.Error()) || containsRuntimeObservationStep(order, "current", "run id") {
		t.Fatalf("mapped refusal = %v, want %v, steps %v", err, want, order)
	}
}

func TestRunCurrentAppCommandV1PublishesRunIDBeforeAdmission(t *testing.T) {
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{}, &order)
	target := filepath.Join(t.TempDir(), "run.id")
	originalAwait := backend.await
	backend.await = func(ctx context.Context, gotDir string, operation *deploy.OperationLock, candidate deploy.LiveRunV1, wait bool, notice io.Writer) (*deploy.OperationLock, error) {
		if content, err := os.ReadFile(target); err != nil || string(content) != candidate.ID+"\n" {
			t.Errorf("run ID file before admission = %q, %v", content, err)
		}
		live, _ := appRunFactsV1(t, operation)
		if owner := live[candidate.ID]; owner.Phase != deploy.AppRunPhaseAdmittingV1 || owner.CommandName != "export" ||
			owner.GenerationReference != current.Generation.Reference || owner.BuildIdentity != string(current.Generation.BuildLockDigest) {
			t.Errorf("owner before admission = %+v", owner)
		}
		return originalAwait(ctx, gotDir, operation, candidate, wait, notice)
	}
	input := CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}, RunIDFile: target,
		RunOptions: RunOptions{Stdin: strings.NewReader("input"), Stdout: io.Discard}}
	if err := runCurrentAppCommandV1(t.Context(), input, backend); err != nil {
		t.Fatal(err)
	}

	// The same path cannot name a second run, and refusing it has no effect.
	order = nil
	err := runCurrentAppCommandV1(t.Context(), input, backend)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("reused run ID file error = %v", err)
	}
	if want := []string{"acquire", "store", "state"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("refusal order = %v, want %v", order, want)
	}
}

func TestRunCurrentAppCommandV1CancelsRunWhoseIDFileCannotBePublished(t *testing.T) {
	dir := t.TempDir()
	current, _ := runtimeCurrentBuildFixture(t)
	order := []string{}
	backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{}, &order)
	target := filepath.Join(t.TempDir(), "run.id")
	backend.newRunID = func(*deploy.OperationLock) (string, error) {
		// Another caller claims the path after the first check.
		return "run-0000000000000001", os.WriteFile(target, []byte("claimed\n"), 0o600)
	}
	err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}, RunIDFile: target}, backend)
	if err == nil || !strings.Contains(err.Error(), "publish run ID file") {
		t.Fatalf("publication error = %v", err)
	}
	if !containsRuntimeObservationStep(order, "abort output") || containsRuntimeObservationStep(order, "admit", "run admitted", "publish output") {
		t.Fatalf("publication failure lifecycle = %v", order)
	}
	live, retired := appCommandRunFactsV1(t, dir)
	run := retired["run-0000000000000001"].Run
	if len(live) != 0 || run.Phase != deploy.AppRunPhaseCanceledV1 || !slices.Contains(run.ReasonCodes, deploy.AppRunReasonIDFilePublicationFailedV1) {
		t.Fatalf("live %+v, recorded %+v", live, run)
	}
	if content, err := os.ReadFile(target); err != nil || string(content) != "claimed\n" {
		t.Fatalf("caller file = %q, %v", content, err)
	}
}

func TestRunCurrentAppCommandV1KeepsLeaseFileOnlyWithOwnership(t *testing.T) {
	for _, retained := range []bool{false, true} {
		dir := t.TempDir()
		current, _ := runtimeCurrentBuildFixture(t)
		order := []string{}
		backend := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{}, &order)
		backend.runAdmitted = func(context.Context, string, *deploy.OperationLock, deploy.AppInvocationV1, TransientContainerExecutionV1, RunOptions) (bool, error) {
			return retained, nil
		}
		if err := runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{DeploymentDir: dir, Arguments: []string{"export"}}, backend); err != nil {
			t.Fatal(err)
		}
		operation, err := deploy.AcquireOperationLock(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := operation.ReadAppRunSnapshotV1()
		_ = operation.Unlock()
		want := deploy.QueueEntryLeaseMissingV1
		if retained {
			want = deploy.QueueEntryLeaseReleasedV1
		}
		if err != nil || snapshot.Leases["run-0000000000000001"] != want {
			t.Fatalf("retained=%t leases = %v, %v", retained, snapshot.Leases, err)
		}
	}
}

func currentAppCommandRunTestBackend(
	t *testing.T,
	dir string,
	current CurrentBuild,
	planned CurrentRuntimePlanV1,
	order *[]string,
) currentAppCommandRunBackendV1 {
	t.Helper()
	if planned.Document.Environment.Commands == nil {
		planned.Document.Environment.Commands = map[string]blueprint.Command{}
	}
	if _, found := planned.Document.Environment.Commands["export"]; !found {
		planned.Document.Environment.Commands["export"] = blueprint.Command{}
	}
	return currentAppCommandRunBackendV1{
		acquire: func(ctx context.Context, got string) (*deploy.OperationLock, error) {
			*order = append(*order, "acquire")
			if got != filepath.Clean(dir) {
				t.Fatalf("deployment dir = %q", got)
			}
			return deploy.AcquireOperationLock(ctx, got)
		},
		newStore: func(string) (providerstore.Store, error) {
			*order = append(*order, "store")
			return providerstore.Store{}, nil
		},
		readState: func(*deploy.OperationLock) (deploy.StateV1, bool, error) {
			*order = append(*order, "state")
			return current.State, true, nil
		},
		loadCurrent: func(context.Context, *deploy.OperationLock, providerstore.Store, string, string) (CurrentBuild, bool, error) {
			*order = append(*order, "current")
			return current, true, nil
		},
		planRuntime: func(CurrentRuntimePlanInputV1) (CurrentRuntimePlanV1, error) {
			*order = append(*order, "plan runtime")
			return planned, nil
		},
		matches: func(CurrentBuild, DockerExecutionPlan) (bool, error) {
			*order = append(*order, "match")
			return true, nil
		},
		planCommand: func(CurrentRuntimePlanV1, []providers.RealizedOutput, []string, bool) (ResolvedEnvironmentCommand, error) {
			*order = append(*order, "plan command")
			return ResolvedEnvironmentCommand{Name: "export", Argv: []string{"/opt/demo", "export"}}, nil
		},
		prepareOutput: func(_ string, _ string, runtimeUser RuntimeUserPlan) (*oneShotOutputSession, error) {
			*order = append(*order, "prepare output")
			if !reflect.DeepEqual(runtimeUser, planned.Docker.Sandbox.RuntimeUser) {
				t.Fatalf("output runtime user = %#v, want %#v", runtimeUser, planned.Docker.Sandbox.RuntimeUser)
			}
			return &oneShotOutputSession{mount: &transientOutputMount{
				HostDirectory: dir, Variable: runtimeOutputDirectoryVariable, ContainerPath: runtimeOutputRoot,
			}}, nil
		},
		abortOutput: func(*oneShotOutputSession) error {
			*order = append(*order, "abort output")
			return nil
		},
		publishOutput: func(*oneShotOutputSession) error {
			*order = append(*order, "publish output")
			return nil
		},
		invocation: func(DockerExecutionPlan, string, *transientOutputMount) (RuntimeInvocationV1, error) {
			*order = append(*order, "invocation")
			return RuntimeInvocationV1{PlanID: "command:export:output"}, nil
		},
		concurrency: func(_ blueprint.Document, _ DockerExecutionPlan, output *transientOutputMount) (LiveRunConcurrencyDecisionV1, error) {
			*order = append(*order, "concurrency")
			if output == nil {
				t.Fatal("concurrency plan did not receive output mount")
			}
			return LiveRunConcurrencyDecisionV1{WritableMount: "--output-dir"}, nil
		},
		newRunID: func(*deploy.OperationLock) (string, error) {
			*order = append(*order, "run id")
			return "run-0000000000000001", nil
		},
		acquireLease: func(operation *deploy.OperationLock, id string) (*deploy.QueueEntryLeaseV1, error) {
			return operation.AcquireLiveRunLeaseV1(id)
		},
		await: func(_ context.Context, gotDir string, operation *deploy.OperationLock, candidate deploy.LiveRunV1, wait bool, _ io.Writer) (*deploy.OperationLock, error) {
			*order = append(*order, "admit")
			if gotDir != filepath.Clean(dir) || candidate.ID != "run-0000000000000001" || candidate.Kind != deploy.LiveRunKindAppV1 || candidate.Name != "export" || candidate.GenerationReference != current.Generation.Reference || !candidate.Exclusive || candidate.WritableMount != "--output-dir" {
				t.Fatalf("admission input = %q, %#v, wait=%t", gotDir, candidate, wait)
			}
			return operation, nil
		},
		runPublished: func(ctx context.Context, input PublishedRuntimeContainerInput, run PublishedRuntimeContainerRunnerV1) error {
			*order = append(*order, "final gate")
			if err := input.Operation.RequireHeld(); err != nil {
				t.Fatalf("operation lock was not held: %v", err)
			}
			return run(ctx, current)
		},
		execution: func(_ DockerExecutionPlan, _ ResolvedEnvironmentCommand, _ *transientOutputMount, owner deploy.AppInvocationV1, _ bool, _ bool) (TransientContainerExecutionV1, error) {
			*order = append(*order, "execution")
			return TransientContainerExecutionV1{Container: "demo-" + owner.RunID}, nil
		},
		runAdmitted: func(_ context.Context, gotDir string, operation *deploy.OperationLock, owner deploy.AppInvocationV1, execution TransientContainerExecutionV1, options RunOptions) (bool, error) {
			*order = append(*order, "run admitted")
			if gotDir != filepath.Clean(dir) || owner.RunID != "run-0000000000000001" || execution.Container != "demo-"+owner.RunID {
				t.Fatalf("admitted execution = %q, %q, %#v", gotDir, owner.RunID, execution)
			}
			if err := operation.RequireHeld(); err != nil {
				t.Fatalf("admitted operation lock = %v", err)
			}
			if options.Context == nil || options.Stdin == nil {
				t.Fatalf("run options = %#v", options)
			}
			_, err := io.WriteString(options.Stdout, "command output\n")
			return false, err
		},
	}
}
