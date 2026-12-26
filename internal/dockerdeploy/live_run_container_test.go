package dockerdeploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omry/reploy/internal/deploy"
)

func admittedTransientFixtureV1(t *testing.T, dir string) (*deploy.OperationLock, deploy.LiveRunV1, TransientContainerExecutionV1) {
	t.Helper()
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	run := liveRunAdmissionFixtureV1("run-0000000000000001", false)
	if _, err := operation.AdmitLiveRunV1(run, false); err != nil {
		t.Fatal(err)
	}
	execution, err := PlanTransientContainerExecutionV1(
		DockerExecutionPlan{DeploymentDir: dir, ContainerName: "demo", Image: "demo:image", Sandbox: newApplicationSandboxPlanV1(RuntimeUserPlan{UID: 1000, GID: 1000, DockerUser: "1000:1000"})},
		ResolvedEnvironmentCommand{Argv: []string{"/bin/true"}}, nil, run.ID, false, false,
	)
	if err != nil {
		t.Fatal(err)
	}
	return operation, run, execution
}

func TestRunAdmittedTransientContainerV1ReleasesLockForExecutionAndCompletesQueue(t *testing.T) {
	dir := t.TempDir()
	operation, run, execution := admittedTransientFixtureV1(t, dir)
	waiter := liveRunAdmissionFixtureV1("run-0000000000000002", true)
	if status, err := operation.AdmitLiveRunV1(waiter, true); err != nil || status != deploy.LiveRunStatusWaitingV1 {
		t.Fatalf("waiter admission = %q, %v", status, err)
	}
	order := []string{}
	backend := admittedTransientContainerBackendV1{
		acquire: deploy.AcquireOperationLock,
		create: func(spec CommandSpec, options RunOptions) error {
			order = append(order, "create")
			if err := operation.RequireHeld(); err != nil {
				t.Fatalf("create lock = %v", err)
			}
			if !reflect.DeepEqual(spec, execution.Create) || options.Stdin != nil || options.Stdout != nil || options.Stderr != nil {
				t.Fatalf("create input = %#v, %#v", spec, options)
			}
			return nil
		},
		followup: func(CommandSpec, RunOptions) error { return nil },
		runTemporary: func(run temporaryCommandRunner, start CommandSpec, cleanup CommandSpec, options RunOptions) error {
			order = append(order, "execute")
			if err := operation.RequireHeld(); err == nil {
				t.Fatal("operation lock remained held during execution")
			}
			inspection, err := deploy.AcquireOperationLock(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			queue, found, err := inspection.ReadLiveRunQueueV1()
			if err != nil || !found || len(queue.Runs) != 2 || queue.Runs[0].Container != execution.Container || queue.Runs[1].Status != deploy.LiveRunStatusWaitingV1 {
				t.Fatalf("recorded queue = %#v, found=%t, error=%v", queue, found, err)
			}
			if err := inspection.Unlock(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(start, execution.Start) || !reflect.DeepEqual(cleanup, execution.Cleanup) || options.Stdin == nil {
				t.Fatalf("execution input = %#v, %#v, %#v", start, cleanup, options)
			}
			return nil
		},
	}
	err := runAdmittedTransientContainerV1(t.Context(), dir, operation, run.ID, execution, RunOptions{Stdin: strings.NewReader("input"), Stdout: io.Discard}, backend)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(order, []string{"create", "execute"}) {
		t.Fatalf("order = %v", order)
	}
	inspection, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer inspection.Unlock()
	queue, found, err := inspection.ReadLiveRunQueueV1()
	if err != nil || !found || len(queue.Runs) != 1 || queue.Runs[0].ID != waiter.ID || queue.Runs[0].Status != deploy.LiveRunStatusReadyV1 {
		t.Fatalf("promoted queue = %#v, found=%t, error=%v", queue, found, err)
	}
	if _, removed, err := inspection.RemoveLiveRunV1(waiter.ID); err != nil || !removed {
		t.Fatalf("remove promoted waiter = %t, %v", removed, err)
	}
}

func TestRunAdmittedTransientContainerV1UsesOneBoundDockerRunner(t *testing.T) {
	dir := t.TempDir()
	operation, run, execution := admittedTransientFixtureV1(t, dir)
	boundCalls := []CommandSpec{}
	bindCalls := 0
	backend := admittedTransientContainerBackendV1{
		acquire: deploy.AcquireOperationLock,
		bind: func(ctx context.Context, spec CommandSpec, timeout time.Duration) (commandRunner, error) {
			bindCalls++
			if ctx != t.Context() || !reflect.DeepEqual(spec, execution.Create) || timeout != 7*time.Second {
				t.Fatalf("bind input = %#v / %s", spec, timeout)
			}
			return func(spec CommandSpec, _ RunOptions) error {
				boundCalls = append(boundCalls, spec)
				return nil
			}, nil
		},
		create: func(CommandSpec, RunOptions) error {
			t.Fatal("unbound create runner used")
			return nil
		},
		followup: func(CommandSpec, RunOptions) error {
			t.Fatal("unbound follow-up runner used")
			return nil
		},
		runTemporary: func(run temporaryCommandRunner, start CommandSpec, cleanup CommandSpec, options RunOptions) error {
			if err := run(start, options); err != nil {
				return err
			}
			return run(cleanup, options)
		},
	}
	if err := runAdmittedTransientContainerV1(
		t.Context(), dir, operation, run.ID, execution,
		RunOptions{DockerPreflightTimeout: 7 * time.Second},
		backend,
	); err != nil {
		t.Fatal(err)
	}
	if bindCalls != 1 || !reflect.DeepEqual(boundCalls, []CommandSpec{execution.Create, execution.Start, execution.Cleanup}) {
		t.Fatalf("bind calls = %d, commands = %#v", bindCalls, boundCalls)
	}
}

func TestRunAdmittedTransientContainerV1CreateFailureCleansQueueAndLock(t *testing.T) {
	dir := t.TempDir()
	operation, run, execution := admittedTransientFixtureV1(t, dir)
	want := errors.New("create failed")
	cleanupCalls := 0
	backend := admittedTransientContainerBackendV1{
		acquire: deploy.AcquireOperationLock,
		create:  func(CommandSpec, RunOptions) error { return want },
		followup: func(spec CommandSpec, options RunOptions) error {
			cleanupCalls++
			if !reflect.DeepEqual(spec, execution.Cleanup) || options.Context == nil || options.Context.Err() != nil {
				t.Fatalf("cleanup input = %#v, %#v", spec, options)
			}
			return errors.New("No such container")
		},
		runTemporary: runTemporaryContainerCommand,
	}
	err := runAdmittedTransientContainerV1(t.Context(), dir, operation, run.ID, execution, RunOptions{}, backend)
	if !errors.Is(err, want) || cleanupCalls != 1 {
		t.Fatalf("create failure = %v, cleanup calls=%d", err, cleanupCalls)
	}
	if err := operation.RequireHeld(); err == nil {
		t.Fatal("create failure retained operation lock")
	}
	inspection, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer inspection.Unlock()
	queue, found, err := inspection.ReadLiveRunQueueV1()
	if err != nil || found || len(queue.Runs) != 0 {
		t.Fatalf("queue after create failure = %#v, found=%t, error=%v", queue, found, err)
	}
}

func TestRunAdmittedTransientContainerV1CreateAndCleanupFailureRetainsContainer(t *testing.T) {
	dir := t.TempDir()
	operation, run, execution := admittedTransientFixtureV1(t, dir)
	createErr := errors.New("Docker create response was lost")
	cleanupErr := errors.New("Docker daemon unavailable during cleanup")
	backend := admittedTransientContainerBackendV1{
		acquire: deploy.AcquireOperationLock,
		create:  func(CommandSpec, RunOptions) error { return createErr },
		followup: func(spec CommandSpec, _ RunOptions) error {
			if !reflect.DeepEqual(spec, execution.Cleanup) {
				t.Fatalf("cleanup command = %#v", spec)
			}
			return cleanupErr
		},
		runTemporary: runTemporaryContainerCommand,
	}
	err := runAdmittedTransientContainerV1(t.Context(), dir, operation, run.ID, execution, RunOptions{}, backend)
	if !errors.Is(err, createErr) || !errors.Is(err, cleanupErr) {
		t.Fatalf("create and cleanup failure = %v", err)
	}
	inspection, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer inspection.Unlock()
	queue, found, err := inspection.ReadLiveRunQueueV1()
	if err != nil || !found || len(queue.Runs) != 0 || len(queue.Cleanup) != 1 {
		t.Fatalf("queue after create and cleanup failure = %#v, found=%t, error=%v", queue, found, err)
	}
	if queue.Cleanup[0].Container != execution.Container ||
		queue.Cleanup[0].RunID != run.ID ||
		queue.Cleanup[0].Reason != deploy.LiveRunRecoveryCleanupFailedV1 {
		t.Fatalf("retained cleanup = %#v", queue.Cleanup[0])
	}
}

func TestRunAdmittedTransientContainerV1ExecutionFailureStillCompletesQueue(t *testing.T) {
	dir := t.TempDir()
	operation, run, execution := admittedTransientFixtureV1(t, dir)
	want := errors.New("start failed")
	backend := admittedTransientContainerBackendV1{
		acquire:  deploy.AcquireOperationLock,
		create:   func(CommandSpec, RunOptions) error { return nil },
		followup: func(CommandSpec, RunOptions) error { return nil },
		runTemporary: func(temporaryCommandRunner, CommandSpec, CommandSpec, RunOptions) error {
			return want
		},
	}
	err := runAdmittedTransientContainerV1(t.Context(), dir, operation, run.ID, execution, RunOptions{}, backend)
	if !errors.Is(err, want) {
		t.Fatalf("execution failure = %v", err)
	}
	inspection, err := deploy.AcquireOperationLock(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer inspection.Unlock()
	queue, found, err := inspection.ReadLiveRunQueueV1()
	if err != nil || found || len(queue.Runs) != 0 {
		t.Fatalf("queue after execution failure = %#v, found=%t, error=%v", queue, found, err)
	}
}

func TestRunAdmittedTransientContainerV1RetainsFailedCleanupForRetry(t *testing.T) {
	dir := t.TempDir()
	operation, run, execution := admittedTransientFixtureV1(t, dir)
	startErr := errors.New("Docker daemon stopped during execution")
	cleanupErr := errors.New("Docker daemon unavailable during cleanup")
	backend := admittedTransientContainerBackendV1{
		acquire: deploy.AcquireOperationLock,
		create:  func(CommandSpec, RunOptions) error { return nil },
		followup: func(spec CommandSpec, _ RunOptions) error {
			switch {
			case reflect.DeepEqual(spec, execution.Start):
				return startErr
			case reflect.DeepEqual(spec, execution.Cleanup):
				return cleanupErr
			default:
				t.Fatalf("unexpected transient command: %#v", spec)
				return nil
			}
		},
		runTemporary: runTemporaryContainerCommand,
	}
	err := runAdmittedTransientContainerV1(t.Context(), dir, operation, run.ID, execution, RunOptions{}, backend)
	if !errors.Is(err, startErr) || !errors.Is(err, cleanupErr) {
		t.Fatalf("execution and cleanup failure = %v", err)
	}
	inspection, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer inspection.Unlock()
	queue, found, err := inspection.ReadLiveRunQueueV1()
	if err != nil || !found || len(queue.Runs) != 0 || len(queue.Cleanup) != 1 {
		t.Fatalf("queue after failed cleanup = %#v, found=%t, error=%v", queue, found, err)
	}
	cleanup := queue.Cleanup[0]
	if cleanup.Container != execution.Container ||
		cleanup.RunID != run.ID ||
		cleanup.Reason != deploy.LiveRunRecoveryCleanupFailedV1 {
		t.Fatalf("retained cleanup = %#v", cleanup)
	}
}

func TestAbortAdmittedTransientAfterReleaseV1RetainsFailedCleanup(t *testing.T) {
	dir := t.TempDir()
	operation, run, execution := admittedTransientFixtureV1(t, dir)
	if err := operation.RecordLiveRunContainerV1(run.ID, execution.Container); err != nil {
		t.Fatal(err)
	}
	if err := operation.Unlock(); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("release operation lock failed")
	cleanupErr := errors.New("Docker daemon unavailable during cleanup")
	err := abortAdmittedTransientAfterReleaseV1(
		t.Context(),
		dir,
		run.ID,
		execution,
		RunOptions{},
		admittedTransientContainerBackendV1{
			acquire: deploy.AcquireOperationLock,
			followup: func(spec CommandSpec, _ RunOptions) error {
				if !reflect.DeepEqual(spec, execution.Cleanup) {
					t.Fatalf("cleanup command = %#v", spec)
				}
				return cleanupErr
			},
		},
		cause,
	)
	if !errors.Is(err, cause) || !errors.Is(err, cleanupErr) {
		t.Fatalf("release and cleanup failure = %v", err)
	}
	inspection, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer inspection.Unlock()
	queue, found, err := inspection.ReadLiveRunQueueV1()
	if err != nil || !found || len(queue.Runs) != 0 || len(queue.Cleanup) != 1 {
		t.Fatalf("queue after release and cleanup failure = %#v, found=%t, error=%v", queue, found, err)
	}
	if queue.Cleanup[0].Container != execution.Container ||
		queue.Cleanup[0].RunID != run.ID ||
		queue.Cleanup[0].Reason != deploy.LiveRunRecoveryCleanupFailedV1 {
		t.Fatalf("retained cleanup = %#v", queue.Cleanup[0])
	}
}

func TestRunAdmittedTransientContainerV1RecognizesIntentionalStop(t *testing.T) {
	dir := t.TempDir()
	operation, run, execution := admittedTransientFixtureV1(t, dir)
	backend := admittedTransientContainerBackendV1{
		acquire:  deploy.AcquireOperationLock,
		create:   func(CommandSpec, RunOptions) error { return nil },
		followup: func(CommandSpec, RunOptions) error { return nil },
		runTemporary: func(temporaryCommandRunner, CommandSpec, CommandSpec, RunOptions) error {
			stop, err := deploy.AcquireOperationLock(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, removed, err := stop.RemoveLiveRunV1(run.ID); err != nil || !removed {
				t.Fatalf("remove stopped run = %t, %v", removed, err)
			}
			if err := stop.Unlock(); err != nil {
				t.Fatal(err)
			}
			return errors.New("docker failed: exit status 137")
		},
	}
	err := runAdmittedTransientContainerV1(t.Context(), dir, operation, run.ID, execution, RunOptions{}, backend)
	if !errors.Is(err, ErrLiveRunStoppedV1) {
		t.Fatalf("intentional stop error = %v", err)
	}
	if strings.Contains(err.Error(), "137") {
		t.Fatalf("intentional stop leaked Docker status: %v", err)
	}
}

func TestRunAdmittedTransientContainerV1RecognizesIntentionalStopAfterCleanExit(t *testing.T) {
	dir := t.TempDir()
	operation, run, execution := admittedTransientFixtureV1(t, dir)
	backend := admittedTransientContainerBackendV1{
		acquire:  deploy.AcquireOperationLock,
		create:   func(CommandSpec, RunOptions) error { return nil },
		followup: func(CommandSpec, RunOptions) error { return nil },
		runTemporary: func(temporaryCommandRunner, CommandSpec, CommandSpec, RunOptions) error {
			stop, err := deploy.AcquireOperationLock(t.Context(), dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, removed, err := stop.RemoveLiveRunV1(run.ID); err != nil || !removed {
				t.Fatalf("remove stopped run = %t, %v", removed, err)
			}
			if err := stop.Unlock(); err != nil {
				t.Fatal(err)
			}
			return nil
		},
	}
	err := runAdmittedTransientContainerV1(t.Context(), dir, operation, run.ID, execution, RunOptions{}, backend)
	if !errors.Is(err, ErrLiveRunStoppedV1) {
		t.Fatalf("clean intentional stop error = %v", err)
	}
}

func TestRunAdmittedTransientContainerV1CanceledBeforeCreateRemovesAdmission(t *testing.T) {
	dir := t.TempDir()
	operation, run, execution := admittedTransientFixtureV1(t, dir)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := runAdmittedTransientContainerV1(ctx, dir, operation, run.ID, execution, RunOptions{}, admittedTransientContainerBackendV1{
		acquire:      deploy.AcquireOperationLock,
		create:       func(CommandSpec, RunOptions) error { t.Fatal("canceled run reached create"); return nil },
		followup:     func(CommandSpec, RunOptions) error { t.Fatal("canceled run reached Docker cleanup"); return nil },
		runTemporary: runTemporaryContainerCommand,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled run error = %v", err)
	}
	inspection, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer inspection.Unlock()
	queue, found, err := inspection.ReadLiveRunQueueV1()
	if err != nil || found || len(queue.Runs) != 0 {
		t.Fatalf("queue after pre-create cancellation = %#v, found=%t, error=%v", queue, found, err)
	}
}

type appInspectTransportV1 func(*http.Request) (*http.Response, error)

func (f appInspectTransportV1) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func appInspectionOwnerV1() deploy.AppInvocationV1 {
	return deploy.AppInvocationV1{
		RunID: "run-0000000000000001", Environment: "demo", GenerationReference: "g1",
		BuildIdentity: "sha256:" + strings.Repeat("a", 64), ContainerID: strings.Repeat("b", 64),
		ContainerName: "planned-app", Endpoint: "unix:///run/docker.sock", DaemonID: "daemon-one",
	}
}

func appInspectReplyV1(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestAppEngineV1InspectsVerifiedBatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	owner := appInspectionOwnerV1()
	discovery := owner
	discovery.ContainerID = ""
	probes := 0
	engine, err := openAppEngineV1(ctx, owner.Endpoint, func(_ CommandSpec, opts RunOptions) error {
		probes++
		_, err := io.WriteString(opts.Stdout, owner.DaemonID+"\n")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"Id":%q,"Name":"/planned-app","Config":{"Labels":{"io.reploy.app.run":%q,"io.reploy.app.environment":"demo","io.reploy.app.generation":"g1","io.reploy.app.build":%q}},"State":{"Status":"exited","Running":false,"ExitCode":27}}`, owner.ContainerID, owner.RunID, owner.BuildIdentity)
	change := func(from, to string) string {
		if !strings.Contains(body, from) {
			t.Fatalf("missing test replacement %q", from)
		}
		return strings.Replace(body, from, to, 1)
	}
	exited := appContainerObservationV1{ID: owner.ContainerID, State: "exited", ExitCode: "27"}
	unknownExit := appContainerObservationV1{ID: owner.ContainerID, State: "exited"}
	mismatch := appContainerObservationV1{State: "unknown", Err: errAppOwnershipMismatchV1}
	unverified := appContainerObservationV1{State: "unknown", Err: errors.New("any inspection error")}
	cases := []struct {
		name  string
		input deploy.AppInvocationV1
		code  int
		reply string
		want  appContainerObservationV1
	}{
		{"exact", owner, 200, body, exited},
		{"discovery", discovery, 200, body, exited},
		{"name mismatch", discovery, 200, change("/planned-app", "/other"), mismatch},
		{"short ID", discovery, 200, change(owner.ContainerID, "bbbb"), mismatch},
		{"upper case", discovery, 200, change(owner.ContainerID, strings.ToUpper(owner.ContainerID)), mismatch},
		{"wrong ID", owner, 200, change(owner.ContainerID, strings.Repeat("c", 64)), mismatch},
		{"created", owner, 200, change("exited", "created"), appContainerObservationV1{ID: owner.ContainerID, State: "created"}},
		{"running", owner, 200, change(`"exited","Running":false`, `"running","Running":true`), appContainerObservationV1{ID: owner.ContainerID, State: "running"}},
		{"contradiction", owner, 200, change("false", "true"), unverified},
		{"paused", owner, 200, change(`"exited","Running":false`, `"paused","Running":true`), appContainerObservationV1{ID: owner.ContainerID, State: "running"}},
		{"dead", owner, 200, change("exited", "dead"), appContainerObservationV1{ID: owner.ContainerID, State: "dead"}},
		{"removing", owner, 200, change("exited", "removing"), appContainerObservationV1{ID: owner.ContainerID, State: "removing"}},
		{"unknown status", owner, 200, change("exited", "other"), unverified},
		{"no code", owner, 200, change(`,"ExitCode":27`, ""), unknownExit},
		{"null code", owner, 200, change(":27", ":null"), unknownExit},
		{"high code", owner, 200, change(":27", ":256"), unknownExit},
		{"negative code", owner, 200, change(":27", ":-1"), unknownExit},
		{"absent", owner, 404, `{"message":"No such container: ` + owner.ContainerID + `"}`, appContainerObservationV1{State: "absent"}},
		{"uncertain create", discovery, 404, `{"message":"No such container: planned-app"}`, appContainerObservationV1{State: "unknown", NameAbsent: true}},
		{"wrong missing target", owner, 404, `{"message":"No such container: other"}`, unverified},
		{"daemon failure", discovery, 500, `{"message":"No such container: planned-app"}`, unverified},
		{"bad json", owner, 200, body + "{}", unverified},
		{"oversize", owner, 200, body + strings.Repeat(" ", 4<<20), unverified},
	}
	owners := make([]deploy.AppInvocationV1, len(cases))
	for i, c := range cases {
		owners[i] = c.input
	}
	calls := 0
	client := appInspectTransportV1(func(r *http.Request) (*http.Response, error) {
		c := cases[calls]
		calls++
		target := c.input.ContainerID
		if target == "" {
			target = c.input.ContainerName
		}
		if r.Context() != ctx || r.Method != "GET" || r.URL.Path != "/containers/"+target+"/json" {
			t.Fatalf("wrong inspection for %s: %v", c.name, r)
		}
		return appInspectReplyV1(c.code, c.reply), nil
	})
	got, err := engine.inspectBatch(owners, client)
	if err != nil || len(got) != len(cases) || calls != len(cases) || probes != 2 {
		t.Fatalf("batch: %v, calls %d probes %d", err, calls, probes)
	}
	for i, c := range cases {
		actual := got[i]
		if c.want.Err == unverified.Err && actual.Err != nil && !errors.Is(actual.Err, errAppOwnershipMismatchV1) {
			actual.Err = unverified.Err
		}
		if actual != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, actual, c.want)
		}
	}
	for key := range appContainerLabelsV1(owner) {
		bad := change(key, "foreign")
		obs, err := engine.inspectBatch([]deploy.AppInvocationV1{owner}, appInspectTransportV1(func(*http.Request) (*http.Response, error) { return appInspectReplyV1(200, bad), nil }))
		if err != nil || obs[0] != mismatch {
			t.Errorf("accepted missing %s: %+v, %v", key, obs, err)
		}
	}
}

func TestAppEngineV1InvalidatesUnconfirmedAbsence(t *testing.T) {
	owner := appInspectionOwnerV1()
	for _, mode := range []string{"changed", "unavailable", "empty", "deadline", "canceled"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			probes := 0
			engine, err := openAppEngineV1(ctx, owner.Endpoint, func(_ CommandSpec, o RunOptions) error {
				probes++
				if probes == 1 {
					_, err := io.WriteString(o.Stdout, owner.DaemonID)
					return err
				}
				switch mode {
				case "changed":
					_, _ = io.WriteString(o.Stdout, "other")
				case "unavailable":
					return errors.New("engine unavailable")
				case "deadline":
					return context.DeadlineExceeded
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			batch, err := engine.inspectBatch([]deploy.AppInvocationV1{owner}, appInspectTransportV1(func(*http.Request) (*http.Response, error) {
				if mode == "canceled" {
					cancel()
				}
				return appInspectReplyV1(404, `{"message":"No such container: `+owner.ContainerID+`"}`), nil
			}))
			if batch != nil || err == nil {
				t.Fatalf("unverified result %+v, %v", batch, err)
			}
			if mode == "changed" && !errors.Is(err, errAppOwnershipMismatchV1) || mode == "deadline" && !errors.Is(err, context.DeadlineExceeded) || mode == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		})
	}
}

func TestAppEngineV1RejectsMismatchedOwnersBeforeInspect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	owner := appInspectionOwnerV1()
	engine, err := openAppEngineV1(ctx, owner.Endpoint, func(_ CommandSpec, o RunOptions) error {
		_, err := io.WriteString(o.Stdout, owner.DaemonID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	owners := []deploy.AppInvocationV1{owner, owner, owner, owner, owner}
	owners[0].DaemonID = "stale"
	owners[1].Endpoint = "unix:///other"
	owners[2].ContainerID = "short"
	owners[3].RunID = ""
	owners[4].ContainerID = ""
	owners[4].ContainerName = "../foreign"
	batch, err := engine.inspectBatch(owners, appInspectTransportV1(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected inspect")
		return nil, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, obs := range batch {
		if obs.State != "unknown" || obs.ID != "" || !errors.Is(obs.Err, errAppOwnershipMismatchV1) {
			t.Fatalf("bad mismatch %+v", obs)
		}
	}
}

func TestAppEngineV1DeadlineCoversInspection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	owner := appInspectionOwnerV1()
	calls := 0
	engine, err := openAppEngineV1(ctx, owner.Endpoint, func(_ CommandSpec, o RunOptions) error {
		calls++
		_, err := io.WriteString(o.Stdout, owner.DaemonID)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := engine.inspectBatch([]deploy.AppInvocationV1{owner, owner}, appInspectTransportV1(func(r *http.Request) (*http.Response, error) {
		select {
		case <-r.Context().Done():
			return nil, r.Context().Err()
		case <-time.After(2 * time.Second):
			t.Fatal("inspection lost the request deadline")
			return nil, nil
		}
	}))
	if got != nil || !errors.Is(err, context.DeadlineExceeded) || calls != 1 {
		t.Fatalf("got %+v %v, probes=%d", got, err, calls)
	}
}

// appDaemonV1 is a small Docker stand-in with a real local socket. before runs
// ahead of each command and can fail it or change the containers.
type appDaemonV1 struct {
	endpoint, id string
	mutex        sync.Mutex
	containers   map[string]*appDaemonContainerV1
	commands     []string
	before       func(command string, options RunOptions) error
}

type appDaemonContainerV1 struct {
	name, state, finished string
	exit                  int
	labels                map[string]string
}

func newAppDaemonV1(t *testing.T) *appDaemonV1 {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a Unix domain socket")
	}
	dir, err := os.MkdirTemp("", "app-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "engine.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	daemon := &appDaemonV1{endpoint: "unix://" + path, id: "daemon-one", containers: map[string]*appDaemonContainerV1{}}
	server := &http.Server{Handler: http.HandlerFunc(daemon.serve)}
	go server.Serve(listener)
	t.Cleanup(func() { _ = server.Close() })
	return daemon
}

func (daemon *appDaemonV1) serve(w http.ResponseWriter, r *http.Request) {
	daemon.mutex.Lock()
	defer daemon.mutex.Unlock()
	target := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/containers/"), "/json")
	for id, container := range daemon.containers {
		if target == id || target == container.name {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Id": id, "Name": "/" + container.name, "Config": map[string]any{"Labels": container.labels},
				"State": map[string]any{"Status": container.state, "Running": container.state == "running",
					"ExitCode": container.exit, "FinishedAt": container.finished},
			})
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": "No such container: " + target})
}

func (daemon *appDaemonV1) run(spec CommandSpec, options RunOptions) error {
	command := strings.Join(spec.Args[:2], " ")
	target := spec.Args[len(spec.Args)-1]
	if daemon.before != nil {
		if err := daemon.before(command, options); err != nil {
			return err
		}
	}
	daemon.mutex.Lock()
	defer daemon.mutex.Unlock()
	if spec.Args[0] == "info" {
		_, err := io.WriteString(options.Stdout, daemon.id+"\n")
		return err
	}
	daemon.commands = append(daemon.commands, command)
	container := daemon.containers[target]
	if container == nil {
		return fmt.Errorf("No such container: %s", target)
	}
	switch command {
	case "container stop":
		container.state, container.exit, container.finished = "exited", 137, "2026-01-02T03:04:05.678Z"
	case "container rm":
		delete(daemon.containers, target)
	}
	return nil
}

// owner returns ownership in phase and, unless state is empty, its container.
func (daemon *appDaemonV1) owner(t *testing.T, number int, phase, started, state string) deploy.AppInvocationV1 {
	t.Helper()
	boot, err := deploy.CurrentBootSessionIDV1()
	if err != nil {
		t.Fatal(err)
	}
	owner := deploy.AppInvocationV1{
		RunID: fmt.Sprintf("run-%016x", number), CommandName: "export", Environment: "demo", GenerationReference: "g1",
		BuildIdentity: "sha256:" + strings.Repeat("a", 64), BootSession: boot, Phase: phase, Started: started,
		Endpoint: daemon.endpoint, DaemonID: daemon.id, ContainerName: fmt.Sprintf("app-%d", number),
		ContainerID: fmt.Sprintf("%064x", number), CleanupState: deploy.AppRunCleanupPendingV1,
	}
	if state != "" {
		daemon.containers[owner.ContainerID] = &appDaemonContainerV1{
			name: owner.ContainerName, state: state, labels: appContainerLabelsV1(owner), exit: 7, finished: "2026-01-02T03:04:05.678Z",
		}
	}
	return owner
}

func commitAppOwnersV1(t *testing.T, owners ...deploy.AppInvocationV1) *deploy.OperationLock {
	t.Helper()
	operation, err := deploy.AcquireOperationLock(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = operation.Unlock() })
	queue := deploy.NewLiveRunQueueV1()
	queue.AppInvocations = owners
	if err := operation.CommitLiveRunQueueV1(queue); err != nil {
		t.Fatal(err)
	}
	return operation
}

// appRunFactsV1 returns each run's current facts and whether it is retired.
func appRunFactsV1(t *testing.T, operation *deploy.OperationLock) (map[string]deploy.AppInvocationV1, map[string]deploy.RunHistoryRecordV1) {
	t.Helper()
	snapshot, err := operation.ReadAppRunSnapshotV1()
	if err != nil {
		t.Fatal(err)
	}
	live, retired := map[string]deploy.AppInvocationV1{}, map[string]deploy.RunHistoryRecordV1{}
	for _, owner := range snapshot.Queue.AppInvocations {
		live[owner.RunID] = owner
	}
	for _, record := range snapshot.History.Records {
		retired[record.Run.RunID] = record
	}
	return live, retired
}

func openAppDaemonV1(t *testing.T, daemon *appDaemonV1) *appEngineV1 {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	engine, err := openAppEngineV1(ctx, daemon.endpoint, daemon.run)
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

func TestSettleAppContainerV1CommitsEachStepBeforeTheNext(t *testing.T) {
	daemon := newAppDaemonV1(t)
	owner := daemon.owner(t, 1, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running")
	operation := commitAppOwnersV1(t, owner)
	engine := openAppDaemonV1(t, daemon)
	daemon.before = func(command string, options RunOptions) error {
		if options.waitDelay != dockerProbeWaitDelayV1 {
			t.Errorf("%s can wait %s for its output", command, options.waitDelay)
		}
		live, retired := appRunFactsV1(t, operation)
		facts := live[owner.RunID]
		if len(retired) != 0 || facts.CleanupState != deploy.AppRunCleanupPendingV1 {
			t.Errorf("%s ran after premature retirement: %+v", command, facts)
		}
		switch command {
		case "container stop":
			if facts.ControlIntent != deploy.AppRunIntentStopV1 {
				t.Errorf("stop preceded its intent: %+v", facts)
			}
		case "container rm":
			if facts.Phase != deploy.AppRunPhaseStoppedV1 || facts.TerminalCause != deploy.AppRunCauseStoppedV1 ||
				facts.ExitCode != "137" || facts.FinishedAt != "2026-01-02T03:04:05Z" {
				t.Errorf("removal preceded the captured result: %+v", facts)
			}
		}
		return nil
	}
	result, deferred, err := settleAppContainerV1(operation, engine, owner)
	if err != nil || deferred != nil || result.CleanupState != deploy.AppRunCleanupVerifiedAbsentV1 {
		t.Fatalf("settle = %+v, %v, %v", result, deferred, err)
	}
	live, retired := appRunFactsV1(t, operation)
	if len(live) != 0 || retired[owner.RunID].Run.ExitCode != "137" ||
		!slices.Equal(daemon.commands, []string{"container stop", "container rm"}) {
		t.Fatalf("live %+v, retired %+v, commands %v", live, retired, daemon.commands)
	}
	// A late actor with the old facts must not bring the run back.
	daemon.before = nil
	if _, _, err := settleAppContainerV1(operation, engine, owner); err == nil {
		t.Fatal("settled a retired run again")
	}
	if live, _ := appRunFactsV1(t, operation); len(live) != 0 {
		t.Fatalf("retired run returned: %+v", live)
	}
}

func TestSettleAppContainerV1RetainsUnfinishedWork(t *testing.T) {
	for _, test := range []struct {
		name, reason, cleanup string
		fail                  func(*appDaemonV1, string) error
	}{
		{"stop fails", "container-cleanup-failed", deploy.AppRunCleanupPendingV1, func(_ *appDaemonV1, command string) error {
			if command == "container stop" {
				return errors.New("stop refused")
			}
			return nil
		}},
		{"removal fails", "container-cleanup-failed", deploy.AppRunCleanupFailedV1, func(_ *appDaemonV1, command string) error {
			if command == "container rm" {
				return errors.New("removal refused")
			}
			return nil
		}},
		{"removal leaves a dead container", "container-cleanup-failed", deploy.AppRunCleanupFailedV1, func(daemon *appDaemonV1, command string) error {
			if command != "container rm" {
				return nil
			}
			daemon.mutex.Lock()
			defer daemon.mutex.Unlock()
			for _, container := range daemon.containers {
				container.state = "dead"
			}
			return errors.New("device or resource busy")
		}},
		{"daemon changes", "ownership-mismatch", deploy.AppRunCleanupPendingV1, func(daemon *appDaemonV1, command string) error {
			if command == "container rm" {
				daemon.id = "daemon-two"
			}
			return nil
		}},
		{"daemon is lost", "engine-unreachable", deploy.AppRunCleanupPendingV1, func(daemon *appDaemonV1, command string) error {
			if command == "info --format" && slices.Contains(daemon.commands, "container rm") {
				return errors.New("daemon is lost")
			}
			return nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			daemon := newAppDaemonV1(t)
			owner := daemon.owner(t, 1, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running")
			operation := commitAppOwnersV1(t, owner)
			engine := openAppDaemonV1(t, daemon)
			daemon.before = func(command string, _ RunOptions) error { return test.fail(daemon, command) }
			_, deferred, err := settleAppContainerV1(operation, engine, owner)
			if err != nil || deferred == nil {
				t.Fatalf("settle = %v, %v", deferred, err)
			}
			live, retired := appRunFactsV1(t, operation)
			facts := live[owner.RunID]
			if len(retired) != 0 || facts.ControlIntent != deploy.AppRunIntentStopV1 || facts.CleanupState != test.cleanup ||
				!slices.Contains(facts.ReasonCodes, test.reason) {
				t.Fatalf("retained %+v, retired %+v", facts, retired)
			}
			// The retry keeps the first result.
			daemon.before, daemon.id = nil, owner.DaemonID
			if container := daemon.containers[owner.ContainerID]; container != nil && container.state == "exited" {
				container.exit = 9
			}
			if _, deferred, err := settleAppContainerV1(operation, engine, facts); deferred != nil || err != nil {
				t.Fatalf("retry = %v, %v", deferred, err)
			}
			live, retired = appRunFactsV1(t, operation)
			if record := retired[owner.RunID].Run; len(live) != 0 || record.ExitCode != "137" || record.TerminalCause != deploy.AppRunCauseStoppedV1 {
				t.Fatalf("retry left %+v, recorded %+v", live, record)
			}
		})
	}
}
