package dockerdeploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os/exec"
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
	probes := 0
	owner.Endpoint = serveAppEngineV1(t, func(w http.ResponseWriter, _ *http.Request) {
		probes++
		writeAppEngineInfoV1(w, owner.DaemonID)
	})
	discovery := owner
	discovery.ContainerID = ""
	engine, err := openAppEngineV1(ctx, owner.Endpoint, noEngineCommandV1)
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

func TestAppEngineV1AcceptsMissingContainerTextOfItsEngine(t *testing.T) {
	const storage = "podman-storage:/var/lib/containers/storage"
	owner := appInspectionOwnerV1()
	podman := func(target string) string {
		return fmt.Sprintf(`{"message":"no container with name or ID \"%s\" found: no such container"}`, target)
	}
	for _, test := range []struct {
		name, id, reply string
		absent          bool
	}{
		{"Podman", storage, podman(owner.ContainerID), true},
		{"Podman, other target", storage, podman("other"), false},
		{"Podman, other failure", storage, `{"message":"no such container"}`, false},
		{"Podman with Docker text", storage, `{"message":"No such container: ` + owner.ContainerID + `"}`, false},
		{"Docker with Podman text", owner.DaemonID, podman(owner.ContainerID), false},
	} {
		owner := owner
		owner.DaemonID = test.id
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		owner.Endpoint = serveAppEngineV1(t, func(w http.ResponseWriter, _ *http.Request) { writeAppEngineInfoV1(w, test.id) })
		engine, err := openRecordedAppEngineV1(ctx, owner.Endpoint, test.id, noEngineCommandV1)
		if err != nil {
			t.Fatal(err)
		}
		discovery := owner
		discovery.ContainerID, discovery.ContainerName = "", owner.ContainerID
		got, err := engine.inspectBatch([]deploy.AppInvocationV1{owner, discovery}, appInspectTransportV1(func(*http.Request) (*http.Response, error) {
			return appInspectReplyV1(404, test.reply), nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		// A planned name can still appear later, so its absence stays unknown.
		if (got[0].State == "absent") != test.absent || (got[0].Err == nil) != test.absent ||
			got[1].State != "unknown" || got[1].NameAbsent != test.absent {
			t.Errorf("%s: got %+v", test.name, got)
		}
	}
}

func TestAppEngineV1InvalidatesUnconfirmedAbsence(t *testing.T) {
	owner := appInspectionOwnerV1()
	for _, mode := range []string{"changed", "unavailable", "empty", "deadline", "canceled", "podman changed", "podman unavailable"} {
		t.Run(mode, func(t *testing.T) {
			owner, reply := owner, `{"message":"No such container: `+owner.ContainerID+`"}`
			mode, podman := strings.CutPrefix(mode, "podman ")
			if podman {
				owner.DaemonID = "podman-storage:/srv"
				reply = `{"message":"no container with name or ID \"` + owner.ContainerID + `\" found: no such container"}`
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			probes := 0
			owner.Endpoint = serveAppEngineV1(t, func(w http.ResponseWriter, r *http.Request) {
				probes++
				switch {
				case probes == 1:
					writeAppEngineInfoV1(w, owner.DaemonID)
				case mode == "changed":
					writeAppEngineInfoV1(w, owner.DaemonID+"-other")
				case mode == "empty":
					writeAppEngineInfoV1(w, "")
				case mode == "deadline":
					<-r.Context().Done()
				default:
					http.Error(w, "engine unavailable", http.StatusServiceUnavailable)
				}
			})
			engine, err := openRecordedAppEngineV1(ctx, owner.Endpoint, owner.DaemonID, noEngineCommandV1)
			if err != nil {
				t.Fatal(err)
			}
			batch, err := engine.inspectBatch([]deploy.AppInvocationV1{owner}, appInspectTransportV1(func(*http.Request) (*http.Response, error) {
				if mode == "canceled" {
					cancel()
				}
				return appInspectReplyV1(404, reply), nil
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
	owner.Endpoint = serveAppEngineV1(t, func(w http.ResponseWriter, _ *http.Request) { writeAppEngineInfoV1(w, owner.DaemonID) })
	engine, err := openAppEngineV1(ctx, owner.Endpoint, noEngineCommandV1)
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
	owner := appInspectionOwnerV1()
	calls := 0
	owner.Endpoint = serveAppEngineV1(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		writeAppEngineInfoV1(w, owner.DaemonID)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	engine, err := openAppEngineV1(ctx, owner.Endpoint, noEngineCommandV1)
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

// serveAppEngineV1 answers Engine API requests on a real local endpoint.
func serveAppEngineV1(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	listener, endpoint := listenAppEngineV1(t)
	server := &http.Server{Handler: handler}
	go server.Serve(listener)
	t.Cleanup(func() { _ = server.Close() })
	return endpoint
}

// writeAppEngineInfoV1 answers an identity request. A recorded Podman identity
// names the storage directory.
func writeAppEngineInfoV1(w http.ResponseWriter, id string) {
	info := map[string]string{"ID": id}
	if storage, podman := strings.CutPrefix(id, "podman-storage:"); podman {
		info = map[string]string{"ID": "not-stable", "DockerRootDir": storage}
	}
	_ = json.NewEncoder(w).Encode(info)
}

func noEngineCommandV1(spec CommandSpec, _ RunOptions) error {
	return fmt.Errorf("unexpected Docker command %v", spec.Args)
}

// appDaemonV1 is a small Docker stand-in with a real local socket. before runs
// ahead of each command or "GET /info" and can fail it or change the containers.
// A podman daemon has a storage directory as its id and a new engine ID per request.
type appDaemonV1 struct {
	endpoint, id string
	podman       bool
	requests     int
	// One engine can hold runs that were recorded with each kind of identity.
	storage    string
	podmanText map[string]bool
	version    http.HandlerFunc
	mutex      sync.Mutex
	containers map[string]*appDaemonContainerV1
	commands   []string
	before     func(command string, options RunOptions) error
}

type appDaemonContainerV1 struct {
	name, state, finished string
	exit                  int
	labels                map[string]string
}

func newAppDaemonV1(t *testing.T) *appDaemonV1 {
	t.Helper()
	daemon := &appDaemonV1{id: "daemon-one", containers: map[string]*appDaemonContainerV1{}}
	daemon.endpoint = serveAppEngineV1(t, daemon.serve)
	return daemon
}

func (daemon *appDaemonV1) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/version" && daemon.version != nil {
		daemon.version(w, r)
		return
	}
	if r.URL.Path == "/info" && daemon.before != nil {
		if err := daemon.before("GET /info", RunOptions{Context: r.Context()}); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
	}
	daemon.mutex.Lock()
	defer daemon.mutex.Unlock()
	if r.URL.Path == "/info" {
		info := map[string]string{"ID": daemon.id, "DockerRootDir": daemon.storage}
		if daemon.podman {
			daemon.requests++
			info["ID"], info["DockerRootDir"] = fmt.Sprintf("request-%d", daemon.requests), strings.TrimPrefix(daemon.id, "podman-storage:")
		}
		_ = json.NewEncoder(w).Encode(info)
		return
	}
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
	message := "No such container: " + target
	if daemon.podman || daemon.podmanText[target] {
		message = fmt.Sprintf("no container with name or ID %q found: no such container", target)
	}
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]string{"message": message})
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
	if spec.Args[0] == "create" {
		return daemon.create(spec, options)
	}
	daemon.commands = append(daemon.commands, command)
	container := daemon.containers[target]
	if container == nil {
		return fmt.Errorf("No such container: %s", target)
	}
	switch command {
	case "start --attach":
		container.state, container.finished = "exited", "2026-01-02T03:04:05.678Z"
		return dockerExitErrorV1(container.exit)
	case "container stop":
		if container.state == "running" {
			container.state, container.exit, container.finished = "exited", 137, "2026-01-02T03:04:05.678Z"
		}
	case "container rm":
		delete(daemon.containers, target)
	}
	return nil
}

// refuseControl refuses to stop or remove.
func (daemon *appDaemonV1) refuseControl(CommandSpec, RunOptions) error {
	return errors.New("engine refused")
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
		if command != "GET /info" && options.waitDelay != dockerProbeWaitDelayV1 {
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
			if command == "GET /info" && slices.Contains(daemon.commands, "container rm") {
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

const createdAppIDV1 = "00000000000000000000000000000000000000000000000000000000000000c1"

// create adds the planned container. Its app later exits with code 7.
func (daemon *appDaemonV1) create(spec CommandSpec, options RunOptions) error {
	daemon.commands = append(daemon.commands, "create")
	container := &appDaemonContainerV1{state: "created", exit: 7, labels: map[string]string{}}
	for index, argument := range spec.Args {
		switch argument {
		case "--name":
			container.name = spec.Args[index+1]
		case "--label":
			name, value, _ := strings.Cut(spec.Args[index+1], "=")
			container.labels[name] = value
		}
	}
	daemon.containers[createdAppIDV1] = container
	_, err := io.WriteString(options.Stdout, createdAppIDV1+"\n")
	return err
}

// dockerExitErrorV1 is the error of a real client process that exits with code.
func dockerExitErrorV1(code int) error {
	shell, option := "sh", "-c"
	if runtime.GOOS == "windows" {
		shell, option = "cmd", "/c"
	}
	if err := exec.Command(shell, option, fmt.Sprintf("exit %d", code)).Run(); err != nil {
		return fmt.Errorf("docker failed: %w", err)
	}
	return nil
}

type admittedAppFixtureV1 struct {
	dir       string
	daemon    *appDaemonV1
	operation *deploy.OperationLock
	owner     deploy.AppInvocationV1
	execution TransientContainerExecutionV1
	backend   appRunBackendV1
	stderr    bytes.Buffer
}

func newAdmittedAppFixtureV1(t *testing.T) *admittedAppFixtureV1 {
	t.Helper()
	fixture := &admittedAppFixtureV1{dir: t.TempDir(), daemon: newAppDaemonV1(t)}
	fixture.operation = fixture.lock(t)
	run := liveRunAdmissionFixtureV1("run-0000000000000001", false)
	holdLiveRunLeaseV1(t, fixture.operation, run.ID)
	var err error
	fixture.owner, err = fixture.operation.AdmitAppInvocationV1(deploy.AppInvocationV1{
		RunID: run.ID, CommandName: run.Name, Environment: "demo", GenerationReference: run.GenerationReference,
		BuildIdentity: "sha256:" + strings.Repeat("a", 64),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.operation.AdmitLiveRunV1(run, false); err != nil {
		t.Fatal(err)
	}
	fixture.execution, err = PlanAppContainerExecutionV1(
		DockerExecutionPlan{DeploymentDir: fixture.dir, ContainerName: "demo", Image: "demo:image", Sandbox: newApplicationSandboxPlanV1(RuntimeUserPlan{UID: 1000, GID: 1000, DockerUser: "1000:1000"})},
		ResolvedEnvironmentCommand{Argv: []string{"/bin/true"}}, nil, fixture.owner, false, false,
	)
	if err != nil {
		t.Fatal(err)
	}
	fixture.backend = appRunBackendV1{
		acquire: deploy.AcquireOperationLock, run: fixture.daemon.run,
		resolve: func(context.Context, CommandSpec, time.Duration) (string, string, error) {
			return fixture.daemon.endpoint, fixture.daemon.id, nil
		},
		discoveryTimeout: 20 * time.Second, completionTimeout: 20 * time.Second,
	}
	return fixture
}

func (fixture *admittedAppFixtureV1) lock(t *testing.T) *deploy.OperationLock {
	t.Helper()
	operation, err := deploy.AcquireOperationLock(t.Context(), fixture.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = operation.Unlock() })
	return operation
}

// runPinned requires the app's recorded endpoint for each command.
func (fixture *admittedAppFixtureV1) runPinned(t *testing.T) commandRunner {
	return func(spec CommandSpec, options RunOptions) error {
		if host, _ := commandSpecEnvironmentValueV1(spec, "DOCKER_HOST"); host != fixture.daemon.endpoint {
			t.Errorf("%v used endpoint %q", spec.Args, host)
		}
		return fixture.daemon.run(spec, options)
	}
}

func (fixture *admittedAppFixtureV1) run(ctx context.Context) (bool, error) {
	return runAdmittedAppContainerV1(ctx, fixture.dir, fixture.operation, fixture.owner, fixture.execution, RunOptions{Stderr: &fixture.stderr}, fixture.backend)
}

// facts checks that the run left no lock behind, then reads it. live is nil
// once the run is retired.
func (fixture *admittedAppFixtureV1) facts(t *testing.T) (live *deploy.AppInvocationV1, retired deploy.RunHistoryRecordV1) {
	t.Helper()
	operation := fixture.lock(t)
	defer operation.Unlock()
	owners, records := appRunFactsV1(t, operation)
	queue, _, err := operation.ReadLiveRunQueueV1()
	if err != nil {
		t.Fatal(err)
	}
	if owner, found := owners[fixture.owner.RunID]; found {
		return &owner, retired
	}
	if len(queue.Runs) != 0 {
		t.Fatalf("retired run kept its scheduling row: %+v", queue.Runs)
	}
	return nil, records[fixture.owner.RunID]
}

func TestRunAdmittedAppContainerV1RecordsEachStepBeforeItsEffect(t *testing.T) {
	fixture := newAdmittedAppFixtureV1(t)
	fixture.daemon.before = func(command string, _ RunOptions) error {
		if command == "GET /info" {
			return nil
		}
		operation := fixture.operation
		if command == "start --attach" {
			// Attached execution must not hold the deployment lock.
			operation = fixture.lock(t)
			defer operation.Unlock()
		}
		queue, _, err := operation.ReadLiveRunQueueV1()
		if command == "container rm" {
			// Completion holds a lock of its own; the queue file is stable then.
			return nil
		}
		if err != nil || len(queue.AppInvocations) != 1 || len(queue.Runs) != 1 || queue.Runs[0].Container != "" {
			t.Errorf("%s: queue %+v, %v", command, queue, err)
			return nil
		}
		facts := queue.AppInvocations[0]
		if facts.Endpoint != fixture.daemon.endpoint || facts.DaemonID != "daemon-one" || facts.ContainerName != fixture.execution.Container ||
			facts.CleanupState != deploy.AppRunCleanupPendingV1 {
			t.Errorf("%s preceded its engine identity: %+v", command, facts)
		}
		wantPhase, wantID := deploy.AppRunPhaseCreatingV1, ""
		if command == "start --attach" {
			wantPhase, wantID = deploy.AppRunPhaseStartingV1, createdAppIDV1
		}
		if facts.Phase != wantPhase || facts.ContainerID != wantID {
			t.Errorf("%s preceded its intent: %+v", command, facts)
		}
		return nil
	}
	retained, err := fixture.run(t.Context())
	var exit *exec.ExitError
	if retained || !errors.As(err, &exit) || exit.ExitCode() != 7 || !strings.HasPrefix(err.Error(), "docker failed: ") {
		t.Fatalf("run = %t, %v", retained, err)
	}
	live, record := fixture.facts(t)
	if live != nil || record.Run.ExitCode != "7" || record.Run.ClientExitCode != "7" || record.Run.TerminalCause != deploy.AppRunCauseExitedV1 ||
		record.Run.Started != deploy.AppRunStartedYesV1 || record.Run.FinishedAt != "2026-01-02T03:04:05Z" {
		t.Fatalf("live %+v, recorded %+v", live, record)
	}
	if !slices.Equal(fixture.daemon.commands, []string{"create", "start --attach", "container rm"}) || fixture.stderr.Len() != 0 {
		t.Fatalf("commands %v, stderr %q", fixture.daemon.commands, fixture.stderr.String())
	}
}

func TestRunAdmittedAppContainerV1SettlesOnPodman(t *testing.T) {
	createErr := errors.New("docker failed: exit status 125")
	for name, failCreate := range map[string]bool{"app result": false, "failed create": true} {
		t.Run(name, func(t *testing.T) {
			fixture := newAdmittedAppFixtureV1(t)
			fixture.daemon.podman, fixture.daemon.id = true, "podman-storage:/var/lib/containers/storage"
			fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
				if failCreate && spec.Args[0] == "create" {
					options.Stdout = io.Discard
					return errors.Join(fixture.daemon.run(spec, options), createErr)
				}
				return fixture.daemon.run(spec, options)
			}
			retained, err := fixture.run(t.Context())
			if retained || err == nil || errors.Is(err, createErr) != failCreate {
				t.Fatalf("run = %t, %v", retained, err)
			}
			wantExit, wantCause := "7", deploy.AppRunCauseExitedV1
			if failCreate {
				wantExit, wantCause = "", deploy.AppRunCauseCanceledV1
			}
			live, record := fixture.facts(t)
			if live != nil || record.Run.DaemonID != fixture.daemon.id || record.Run.ExitCode != wantExit || record.Run.TerminalCause != wantCause ||
				len(fixture.daemon.containers) != 0 || fixture.stderr.Len() != 0 {
				t.Fatalf("live %+v, recorded %+v, containers %v, stderr %q", live, record, fixture.daemon.containers, fixture.stderr.String())
			}
		})
	}
}

func TestRunAdmittedAppContainerV1SelectsTheVerifiedResult(t *testing.T) {
	outputErr := errors.New("write app output: disk full")
	for _, test := range []struct {
		name          string
		engine        int
		state         string
		client        error
		wantCode      int
		wantCause     error
		wantWarning   string
		wantExit      string
		wantCauseName string
	}{
		{"agree on success", 0, "exited", nil, 0, nil, "", "0", deploy.AppRunCauseExitedV1},
		{"engine reports a failure", 9, "exited", nil, 9, nil, "using the engine's exit 9", "9", deploy.AppRunCauseExitedV1},
		{"engine reports success", 0, "exited", dockerExitErrorV1(1), 0, nil, "using the engine's exit 0", "0", deploy.AppRunCauseExitedV1},
		{"engine exit is unusable", 4096, "exited", dockerExitErrorV1(5), -1, nil, "did not report a verified exit code", "", deploy.AppRunCauseExitedV1},
		{"output failure after the app ended", 0, "exited", outputErr, -1, outputErr, "", "0", ""},
		{"attach failure stops the app", 0, "running", outputErr, -1, outputErr, "", "137", deploy.AppRunCauseStoppedV1},
		{"client loses the running app", 0, "running", dockerExitErrorV1(1), -1, errAppDetachedV1, "", "137", deploy.AppRunCauseStoppedV1},
		{"client detaches from the running app", 0, "running", nil, -1, errAppDetachedV1, "", "137", deploy.AppRunCauseStoppedV1},
		{"start is refused", 127, "created", dockerExitErrorV1(127), -1, nil, "", "", deploy.AppRunCauseCanceledV1},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAdmittedAppFixtureV1(t)
			fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
				if spec.Args[0] != "start" {
					return fixture.daemon.run(spec, options)
				}
				if spec.Args[len(spec.Args)-1] != createdAppIDV1 {
					t.Errorf("start did not use the full ID: %v", spec.Args)
				}
				container := fixture.daemon.containers[createdAppIDV1]
				container.state, container.exit, container.finished = test.state, test.engine, "2026-01-02T03:04:05Z"
				return test.client
			}
			retained, err := fixture.run(t.Context())
			var exit AppExitErrorV1
			if errors.As(err, &exit) != (test.wantCode > 0) || exit.Code != max(test.wantCode, 0) || retained {
				t.Fatalf("run = %t, %v", retained, err)
			}
			if test.wantCode == 0 && err != nil || test.wantCode < 0 && test.client != nil && !errors.Is(err, test.client) || test.wantCause != nil && !errors.Is(err, test.wantCause) {
				t.Fatalf("error = %v", err)
			}
			if warned := fixture.stderr.String(); (warned != "") != (test.wantWarning != "") || !strings.Contains(warned, test.wantWarning) {
				t.Fatalf("stderr = %q", warned)
			}
			live, record := fixture.facts(t)
			if live != nil || record.Run.ExitCode != test.wantExit || record.Run.TerminalCause != test.wantCauseName || len(fixture.daemon.containers) != 0 {
				t.Fatalf("live %+v, recorded %+v", live, record)
			}
		})
	}
}

func TestRunAdmittedAppContainerV1KeepsLostClientErrorAfterFailedCheck(t *testing.T) {
	fixture := newAdmittedAppFixtureV1(t)
	client, failed := dockerExitErrorV1(1), false
	fixture.daemon.before = func(command string, _ RunOptions) error {
		if command == "GET /info" && slices.Contains(fixture.daemon.commands, "start --attach") && !failed {
			failed = true
			return errors.New("daemon is restarting")
		}
		return nil
	}
	fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
		if spec.Args[0] == "start" {
			_ = fixture.daemon.run(spec, options)
			fixture.daemon.mutex.Lock()
			defer fixture.daemon.mutex.Unlock()
			fixture.daemon.containers[createdAppIDV1].state = "running"
			return client
		}
		return fixture.daemon.run(spec, options)
	}
	retained, err := fixture.run(t.Context())
	var exit AppExitErrorV1
	if retained || !failed || !errors.Is(err, errAppDetachedV1) || !errors.Is(err, client) || errors.As(err, &exit) {
		t.Fatalf("run = %t, %v", retained, err)
	}
	if live, record := fixture.facts(t); live != nil || record.Run.TerminalCause != deploy.AppRunCauseStoppedV1 || record.Run.ExitCode != "137" {
		t.Fatalf("live %+v, recorded %+v", live, record)
	}
}

func TestRunAdmittedAppContainerV1KeepsRecordedStopWhenInterrupted(t *testing.T) {
	fixture := newAdmittedAppFixtureV1(t)
	ctx, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
		if spec.Args[0] != "start" {
			return fixture.daemon.run(spec, options)
		}
		fixture.daemon.mutex.Lock()
		fixture.daemon.containers[createdAppIDV1].state = "running"
		fixture.daemon.mutex.Unlock()
		if _, err := stopRunForTestV1(t, fixture.dir, fixture.owner.RunID, 0, fixture.daemon.refuseControl); err == nil {
			t.Error("runs stop hid its failure")
		}
		interrupt()
		<-options.Context.Done()
		return options.Context.Err()
	}
	retained, err := fixture.run(ctx)
	if live, record := fixture.facts(t); retained || !errors.Is(err, ErrLiveRunStoppedV1) || live != nil || record.Run.TerminalCause != deploy.AppRunCauseStoppedV1 {
		t.Fatalf("run = %t, %v, live %+v, recorded %+v", retained, err, live, record)
	}
}

func TestRunAdmittedAppContainerV1KeepsNativeClientFailure(t *testing.T) {
	outputErr := errors.New("write app output: disk full")
	for _, test := range []struct {
		name, state string
		client      error
		want        error
		cause       string
	}{
		{"client loses the running app", "running", dockerExitErrorV1(1), errAppDetachedV1, deploy.AppRunCauseStoppedV1},
		{"output fails after the app ended", "exited", outputErr, outputErr, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAdmittedAppFixtureV1(t)
			fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
				fixture.daemon.mutex.Lock()
				container := fixture.daemon.containers[createdAppIDV1]
				switch {
				case spec.Args[0] == "start":
					container.state, container.exit, container.finished = test.state, 0, "2026-01-02T03:04:05Z"
					fixture.daemon.mutex.Unlock()
					return test.client
				case strings.Join(spec.Args[:2], " ") == "container stop":
					// The app ends cleanly, but the stop command itself fails.
					container.state, container.finished = "exited", "2026-01-02T03:04:05Z"
					fixture.daemon.mutex.Unlock()
					return dockerExitErrorV1(1)
				}
				fixture.daemon.mutex.Unlock()
				return fixture.daemon.run(spec, options)
			}
			retained, err := runAdmittedAppContainerV1(t.Context(), fixture.dir, fixture.operation, fixture.owner, fixture.execution,
				RunOptions{Stderr: &fixture.stderr, gracefulCancellation: true}, fixture.backend)
			if retained || !errors.Is(err, test.want) || !errors.Is(err, test.client) {
				t.Fatalf("run = %t, %v", retained, err)
			}
			if live, record := fixture.facts(t); live != nil || record.Run.TerminalCause != test.cause || record.Run.ExitCode != "0" {
				t.Fatalf("live %+v, recorded %+v", live, record)
			}
		})
	}
}

func TestRunAdmittedAppContainerV1DeferralKeepsStopAndIdentityFailure(t *testing.T) {
	for _, test := range []struct {
		name    string
		mutate  func(*testing.T, *admittedAppFixtureV1)
		removal bool // the removal, not the lock, uses up the deadline
		want    error
	}{
		{"recorded stop", func(t *testing.T, fixture *admittedAppFixtureV1) {
			// The app is still running when the stop fails, and ends later.
			container := fixture.daemon.containers[createdAppIDV1]
			container.state = "running"
			if _, err := stopRunForTestV1(t, fixture.dir, fixture.owner.RunID, 0, fixture.daemon.refuseControl); err == nil {
				t.Error("runs stop hid its failure")
			}
			container.state = "exited"
		}, true, ErrLiveRunStoppedV1},
		{"another engine answers", func(_ *testing.T, fixture *admittedAppFixtureV1) { fixture.daemon.id = "daemon-two" }, false, errAppOwnershipMismatchV1},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAdmittedAppFixtureV1(t)
			fixture.backend.completionTimeout = 500 * time.Millisecond
			var busy *deploy.OperationLock
			fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
				if test.removal && strings.Join(spec.Args[:2], " ") == "container rm" {
					<-options.Context.Done()
					return options.Context.Err()
				}
				if spec.Args[0] == "start" {
					fixture.daemon.mutex.Lock()
					container := fixture.daemon.containers[createdAppIDV1]
					container.state, container.exit, container.finished = "exited", 0, "2026-01-02T03:04:05Z"
					fixture.daemon.mutex.Unlock()
					test.mutate(t, fixture)
					if !test.removal {
						busy = fixture.lock(t)
					}
					return nil
				}
				return fixture.daemon.run(spec, options)
			}
			retained, err := fixture.run(t.Context())
			if busy != nil {
				_ = busy.Unlock()
			}
			if live, _ := fixture.facts(t); !retained || !errors.Is(err, test.want) || live == nil {
				t.Fatalf("run = %t, %v, live %+v", retained, err, live)
			}
		})
	}
}

func TestAppCleanupDeferrableV1NeedsOnlyTheDeadline(t *testing.T) {
	expired, cancel := context.WithCancel(t.Context())
	cancel()
	late, mismatch := fmt.Errorf("inspect: %w", context.Canceled), fmt.Errorf("inspect: %w", errAppOwnershipMismatchV1)
	refused := fmt.Errorf("%w: device busy", errAppControlRefusedV1)
	for _, test := range []struct {
		name         string
		ctx          context.Context
		first, cause error
		want         bool
	}{
		{"deadline only", expired, nil, late, true},
		{"unreachable first, then the deadline", expired, errAppEngineUnreachableV1, late, true},
		{"time remains", t.Context(), nil, late, false},
		{"another failure before the deadline", expired, nil, errors.New("container still exists"), false},
		{"first check mismatched", expired, mismatch, late, false},
		{"settlement mismatched", expired, nil, mismatch, false},
		{"removal refused", expired, nil, errors.Join(late, refused), false},
	} {
		if got := appCleanupDeferrableV1(test.ctx, test.first, test.cause); got != test.want {
			t.Errorf("%s = %t", test.name, got)
		}
	}
}

func TestRunAdmittedAppContainerV1KeepsRefusedRemovalAtDeadline(t *testing.T) {
	fixture := newAdmittedAppFixtureV1(t)
	fixture.backend.completionTimeout = 500 * time.Millisecond
	refusal, refused := errors.New("removal refused: device busy"), false
	fixture.daemon.before = func(command string, options RunOptions) error {
		switch {
		case command == "container rm":
			refused = true
			return refusal
		case refused && command == "GET /info":
			<-options.Context.Done()
			return options.Context.Err()
		}
		return nil
	}
	retained, err := fixture.run(t.Context())
	live, _ := fixture.facts(t)
	if !retained || !errors.Is(err, refusal) || live == nil || !slices.Contains(live.ReasonCodes, "container-cleanup-failed") {
		t.Fatalf("run = %t, %v, live %+v", retained, err, live)
	}
}

// The result must not depend on whether the first engine check works.
func TestRunAdmittedAppContainerV1ChecksAgainUnderTheLock(t *testing.T) {
	for _, test := range []struct {
		name, state      string
		interrupt        bool
		client, want     error
		cause            string
		started, exitOut string
	}{
		{"natural exit", "exited", false, nil, nil, deploy.AppRunCauseExitedV1, deploy.AppRunStartedYesV1, "0"},
		{"start is refused", "created", false, dockerExitErrorV1(127), nil, deploy.AppRunCauseCanceledV1, deploy.AppRunStartedNoV1, ""},
		{"client ends before the start", "created", false, nil, errAppNotStartedV1, deploy.AppRunCauseCanceledV1, deploy.AppRunStartedNoV1, ""},
		{"client loses the running app", "running", false, dockerExitErrorV1(1), errAppDetachedV1, deploy.AppRunCauseStoppedV1, deploy.AppRunStartedYesV1, "137"},
		{"interrupted client reports success", "running", true, nil, context.Canceled, deploy.AppRunCauseCanceledV1, deploy.AppRunStartedYesV1, "137"},
	} {
		for _, failFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/first check fails=%t", test.name, failFirst), func(t *testing.T) {
				fixture := newAdmittedAppFixtureV1(t)
				ctx, interrupt := context.WithCancel(t.Context())
				defer interrupt()
				started, failed := false, !failFirst
				fixture.daemon.before = func(command string, _ RunOptions) error {
					if command == "GET /info" && started && !failed {
						failed = true
						return errors.New("daemon is restarting")
					}
					return nil
				}
				fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
					if spec.Args[0] == "start" {
						started = true
						container := fixture.daemon.containers[createdAppIDV1]
						container.state, container.exit, container.finished = test.state, 0, "2026-01-02T03:04:05Z"
						if test.interrupt {
							interrupt()
						}
						return test.client
					}
					return fixture.daemon.run(spec, options)
				}
				retained, err := fixture.run(ctx)
				if retained || !failed || (err == nil) != (test.client == nil && test.want == nil) ||
					test.client != nil && !errors.Is(err, test.client) || test.want != nil && !errors.Is(err, test.want) {
					t.Fatalf("run = %t, %v", retained, err)
				}
				live, record := fixture.facts(t)
				if live != nil || record.Run.TerminalCause != test.cause || record.Run.Started != test.started ||
					record.Run.ExitCode != test.exitOut || len(fixture.daemon.containers) != 0 {
					t.Fatalf("live %+v, recorded %+v", live, record)
				}
			})
		}
	}
}

func TestCreateNotDispatchedV1IgnoresFailedFollowUp(t *testing.T) {
	never := commandNotDispatchedErrorV1{errors.New("not started")}
	if !createNotDispatchedV1(fmt.Errorf("create app container: %w", never)) {
		t.Error("lost the proof of an unsent create")
	}
	if createNotDispatchedV1(fmt.Errorf("create app container: %w", errors.Join(errors.New("prepare failed"), never))) {
		t.Error("a failed removal proved an unsent create")
	}
}

func TestRunAdmittedAppContainerV1SettlesFailedCreateWithoutStarting(t *testing.T) {
	missingCommand := error(fs.ErrNotExist)
	if runtime.GOOS == "windows" {
		missingCommand = exec.ErrNotFound
	}
	createErr := errors.New("docker failed: exit status 125")
	for _, test := range []struct {
		name     string
		create   func(*admittedAppFixtureV1, CommandSpec, RunOptions) error
		want     error
		reason   string
		retained bool
	}{
		{"client never ran", func(_ *admittedAppFixtureV1, spec CommandSpec, options RunOptions) error {
			spec.Name = filepath.Join(t.TempDir(), "missing-docker")
			return runCommandRaw(spec, options)
		}, missingCommand, "canceled-before-create", false},
		{"engine probe failed first", func(_ *admittedAppFixtureV1, spec CommandSpec, options RunOptions) error {
			// The endpoint has no listener, so the request before create fails.
			missing := "unix://" + filepath.Join(t.TempDir(), "none.sock")
			return runCommandWithoutDockerPreflight(pinDockerEndpointV1(spec, missing), options)
		}, nil, "canceled-before-create", false},
		{"container appeared", func(fixture *admittedAppFixtureV1, spec CommandSpec, options RunOptions) error {
			options.Stdout = io.Discard
			return errors.Join(fixture.daemon.run(spec, options), createErr)
		}, createErr, "", false},
		{"ID was unusable", func(fixture *admittedAppFixtureV1, spec CommandSpec, options RunOptions) error {
			_, _ = io.WriteString(options.Stdout, "WARNING: ")
			return fixture.daemon.run(spec, options)
		}, nil, "", false},
		{"nothing is visible", func(*admittedAppFixtureV1, CommandSpec, RunOptions) error { return createErr }, createErr, "uncertain-create", true},
		{"daemon is lost", func(fixture *admittedAppFixtureV1, _ CommandSpec, _ RunOptions) error {
			fixture.daemon.before = func(string, RunOptions) error { return errors.New("daemon is lost") }
			return createErr
		}, createErr, "uncertain-create", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture, checks := newAdmittedAppFixtureV1(t), 0
			fixture.daemon.before = func(command string, _ RunOptions) error {
				if command == "GET /info" {
					checks++
				}
				return nil
			}
			fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
				if spec.Args[0] == "create" {
					checks = 0
					return test.create(fixture, spec, options)
				}
				return fixture.daemon.run(spec, options)
			}
			retained, err := fixture.run(t.Context())
			if retained != test.retained || err == nil || test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("run = %t, %v", retained, err)
			}
			// Discovery has two seconds for opening, finding and verifying removal.
			if checks > 3 {
				t.Fatalf("discovery used %d engine checks", checks)
			}
			if slices.Contains(fixture.daemon.commands, "start --attach") || len(fixture.daemon.containers) != 0 {
				t.Fatalf("commands %v, containers %v", fixture.daemon.commands, fixture.daemon.containers)
			}
			live, record := fixture.facts(t)
			facts := record.Run
			if test.retained {
				if live == nil || !strings.Contains(fixture.stderr.String(), "container cleanup is unresolved") {
					t.Fatalf("live %+v, stderr %q", live, fixture.stderr.String())
				}
				facts = deploy.AppInvocationV1{Phase: live.Phase, Started: live.Started, TerminalCause: deploy.AppRunCauseCanceledV1, ReasonCodes: live.ReasonCodes}
				if live.Phase != deploy.AppRunPhaseCreatingV1 || live.ControlIntent != deploy.AppRunIntentCancelV1 {
					t.Fatalf("uncertain create = %+v", live)
				}
			} else if live != nil {
				t.Fatalf("live %+v", live)
			}
			if facts.TerminalCause != deploy.AppRunCauseCanceledV1 || facts.Started != deploy.AppRunStartedNoV1 ||
				test.reason != "" && !slices.Contains(facts.ReasonCodes, test.reason) {
				t.Fatalf("facts = %+v", facts)
			}
		})
	}
}

func TestRunAdmittedAppContainerV1StopsInterruptedAppBeforeWaitingForTheLock(t *testing.T) {
	for _, native := range []bool{false, true} {
		t.Run(fmt.Sprintf("native=%t", native), func(t *testing.T) {
			fixture := newAdmittedAppFixtureV1(t)
			ctx, interrupt := context.WithCancel(t.Context())
			var busy *deploy.OperationLock
			stopped := make(chan struct{})
			fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
				if spec.Args[0] != "start" {
					err := fixture.daemon.run(spec, options)
					if strings.Join(spec.Args[:2], " ") == "container stop" {
						if spec.Args[len(spec.Args)-1] != createdAppIDV1 || options.Context.Err() != nil || options.waitDelay != dockerProbeWaitDelayV1 {
							t.Errorf("stop = %v, %v, output wait %s", spec.Args, options.Context.Err(), options.waitDelay)
						}
						// The other command ends only after the app stopped.
						close(stopped)
						_ = busy.Unlock()
					}
					return err
				}
				busy = fixture.lock(t)
				fixture.daemon.mutex.Lock()
				fixture.daemon.containers[createdAppIDV1].state = "running"
				fixture.daemon.mutex.Unlock()
				interrupt()
				if native {
					<-stopped
				}
				<-options.Context.Done()
				return options.Context.Err()
			}
			retained, err := runAdmittedAppContainerV1(ctx, fixture.dir, fixture.operation, fixture.owner, fixture.execution,
				RunOptions{Stderr: &fixture.stderr, gracefulCancellation: native}, fixture.backend)
			if retained || !errors.Is(err, context.Canceled) {
				t.Fatalf("run = %t, %v", retained, err)
			}
			live, record := fixture.facts(t)
			if live != nil || record.Run.TerminalCause != deploy.AppRunCauseCanceledV1 || record.Run.ExitCode != "137" || record.Run.ClientExitCode != "" ||
				!slices.Equal(fixture.daemon.commands, []string{"create", "container stop", "container rm"}) {
				t.Fatalf("live %+v, recorded %+v, commands %v", live, record, fixture.daemon.commands)
			}
		})
	}
}

func TestRunAdmittedAppContainerV1BlockedCreateFollowsItsCaller(t *testing.T) {
	fixture := newAdmittedAppFixtureV1(t)
	ctx, cancel := context.WithCancel(t.Context())
	fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
		if spec.Args[0] != "create" {
			return fixture.daemon.run(spec, options)
		}
		if _, bounded := options.Context.Deadline(); bounded {
			t.Error("create received a new deadline")
		}
		cancel()
		<-options.Context.Done()
		// The daemon finishes the request after the client gave up.
		options.Stdout = io.Discard
		return errors.Join(options.Context.Err(), fixture.daemon.run(spec, options))
	}
	retained, err := fixture.run(ctx)
	if retained || !errors.Is(err, context.Canceled) {
		t.Fatalf("run = %t, %v", retained, err)
	}
	if live, record := fixture.facts(t); live != nil || record.Run.Started != deploy.AppRunStartedNoV1 || len(fixture.daemon.containers) != 0 {
		t.Fatalf("live %+v, recorded %+v", live, record)
	}
}

func TestRunAdmittedAppContainerV1RefusesBeforeCreate(t *testing.T) {
	for _, test := range []struct {
		name    string
		prepare func(*admittedAppFixtureV1, context.CancelFunc)
		want    string
	}{
		{"canceled", func(_ *admittedAppFixtureV1, cancel context.CancelFunc) { cancel() }, "context canceled"},
		{"canceled after the engine check", func(fixture *admittedAppFixtureV1, cancel context.CancelFunc) {
			fixture.backend.resolve = func(context.Context, CommandSpec, time.Duration) (string, string, error) {
				cancel()
				return fixture.daemon.endpoint, fixture.daemon.id, nil
			}
		}, "context canceled"},
		{"no engine identity", func(fixture *admittedAppFixtureV1, _ context.CancelFunc) {
			fixture.backend.resolve = func(context.Context, CommandSpec, time.Duration) (string, string, error) {
				return "", "", errors.New("no daemon ID")
			}
		}, "no daemon ID"},
		{"invalid plan", func(fixture *admittedAppFixtureV1, _ context.CancelFunc) { fixture.execution.Container = "other" }, "container"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAdmittedAppFixtureV1(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			test.prepare(fixture, cancel)
			retained, err := fixture.run(ctx)
			if retained || err == nil || !strings.Contains(err.Error(), test.want) || len(fixture.daemon.commands) != 0 {
				t.Fatalf("run = %t, %v, commands %v", retained, err, fixture.daemon.commands)
			}
			if live, record := fixture.facts(t); live != nil || record.Run.Phase != deploy.AppRunPhaseCanceledV1 ||
				!slices.Equal(record.Run.ReasonCodes, []string{"canceled-before-create"}) {
				t.Fatalf("live %+v, recorded %+v", live, record)
			}
		})
	}
}

func TestRunAdmittedAppContainerV1FinishesUnderOneDeadline(t *testing.T) {
	for _, test := range []struct {
		name string
		// command runs ahead of each engine command after the app ends.
		command  func(*admittedAppFixtureV1, string) error
		busy     bool
		wantErr  string
		wantWarn string
		reason   string
		cleanup  string
	}{
		{name: "lock stays busy", busy: true, wantWarn: "cleanup was deferred", cleanup: deploy.AppRunCleanupPendingV1},
		{name: "removal exceeds the deadline", command: func(fixture *admittedAppFixtureV1, command string) error {
			if command == "container rm" {
				time.Sleep(fixture.backend.completionTimeout)
			}
			return nil
		}, wantWarn: "cleanup was deferred", reason: "completion-deferred", cleanup: deploy.AppRunCleanupPendingV1},
		{name: "removal is refused", command: func(_ *admittedAppFixtureV1, command string) error {
			if command == "container rm" {
				return errors.New("removal refused")
			}
			return nil
		}, wantErr: "removal refused", reason: "container-cleanup-failed", cleanup: deploy.AppRunCleanupFailedV1},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAdmittedAppFixtureV1(t)
			if test.wantErr == "" {
				fixture.backend.completionTimeout = 500 * time.Millisecond
			}
			var busy *deploy.OperationLock
			fixture.daemon.before = func(command string, _ RunOptions) error {
				if test.busy && command == "start --attach" {
					busy = fixture.lock(t)
				}
				if test.command != nil {
					return test.command(fixture, command)
				}
				return nil
			}
			retained, err := fixture.run(t.Context())
			if busy != nil {
				_ = busy.Unlock()
			}
			var exit *exec.ExitError
			if !retained || !errors.As(err, &exit) || exit.ExitCode() != 7 || strings.Contains(err.Error(), "deadline") ||
				test.wantErr != "" && !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("run = %t, %v", retained, err)
			}
			if warned := fixture.stderr.String(); (warned != "") != (test.wantWarn != "") || !strings.Contains(warned, test.wantWarn) {
				t.Fatalf("stderr = %q", warned)
			}
			live, _ := fixture.facts(t)
			if live == nil || live.ContainerID != createdAppIDV1 || live.CleanupState != test.cleanup || test.reason != "" && (live.ExitCode != "7" || !slices.Contains(live.ReasonCodes, test.reason)) {
				t.Fatalf("live = %+v", live)
			}
		})
	}
}

func TestRunAdmittedAppContainerV1AcceptsAnotherActorsSettlement(t *testing.T) {
	for _, test := range []struct {
		name     string
		act      func(*testing.T, *admittedAppFixtureV1, *deploy.OperationLock)
		commands []string
	}{
		{"settled", func(t *testing.T, fixture *admittedAppFixtureV1, operation *deploy.OperationLock) {
			live, _ := appRunFactsV1(t, operation)
			engine := openAppDaemonV1(t, fixture.daemon)
			if _, deferred, err := settleAppContainerV1(operation, engine, live[fixture.owner.RunID]); deferred != nil || err != nil {
				t.Error(deferred, err)
			}
		}, []string{"create", "container stop", "container rm", "start --attach"}},
		{"removed from the queue", func(t *testing.T, fixture *admittedAppFixtureV1, operation *deploy.OperationLock) {
			if _, _, err := operation.RemoveLiveRunV1(fixture.owner.RunID); err != nil {
				t.Error(err)
			}
		}, []string{"create", "start --attach", "container rm"}},
		{"stopped by its run ID", func(t *testing.T, fixture *admittedAppFixtureV1, operation *deploy.OperationLock) {
			_ = operation.Unlock()
			result, err := stopRunForTestV1(t, fixture.dir, fixture.owner.RunID, 0, fixture.runPinned(t))
			if err != nil || !result.Complete || result.Action != RunActionStoppedV1 || len(fixture.daemon.containers) != 0 {
				t.Errorf("stop = %+v, %v, containers %v", result, err, fixture.daemon.containers)
			}
		}, []string{"create", "container stop", "container rm", "start --attach"}},
		{"stopped by forced control", func(t *testing.T, fixture *admittedAppFixtureV1, operation *deploy.OperationLock) {
			runs, err := stopLiveRunsForControlV1(t.Context(), operation, 0, nil, fixture.runPinned(t))
			if err != nil || len(runs) != 1 || len(fixture.daemon.containers) != 0 {
				t.Errorf("forced stop = %+v, %v, containers %v", runs, err, fixture.daemon.containers)
			}
		}, []string{"create", "container stop", "container rm", "start --attach"}},
		{"stopped by forced control that cannot remove it", func(t *testing.T, fixture *admittedAppFixtureV1, operation *deploy.OperationLock) {
			fixture.daemon.before = func(command string, _ RunOptions) error {
				if command == "container rm" {
					return errors.New("removal refused")
				}
				return nil
			}
			if _, err := stopLiveRunsForControlV1(t.Context(), operation, 0, nil, fixture.runPinned(t)); err == nil {
				t.Error("forced control hid its removal failure")
			}
			fixture.daemon.before = nil
		}, []string{"create", "container stop", "start --attach", "container rm"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newAdmittedAppFixtureV1(t)
			fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
				if spec.Args[0] == "start" {
					fixture.daemon.mutex.Lock()
					fixture.daemon.containers[createdAppIDV1].state = "running"
					fixture.daemon.mutex.Unlock()
					operation := fixture.lock(t)
					test.act(t, fixture, operation)
					_ = operation.Unlock()
				}
				return fixture.daemon.run(spec, options)
			}
			retained, err := fixture.run(t.Context())
			if retained || !errors.Is(err, ErrLiveRunStoppedV1) {
				t.Fatalf("run = %t, %v", retained, err)
			}
			live, record := fixture.facts(t)
			if live != nil || record.Run.TerminalCause != deploy.AppRunCauseStoppedV1 || !slices.Equal(fixture.daemon.commands, test.commands) {
				t.Fatalf("live %+v, recorded %+v, commands %v", live, record, fixture.daemon.commands)
			}
		})
	}
}
