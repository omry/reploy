package dockerdeploy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/omry/reploy/internal/deploy"
)

type runObservationFixtureV1 struct {
	dir       string
	daemon    *appDaemonV1
	operation *deploy.OperationLock
	queue     deploy.LiveRunQueueV1
	backend   runObservationBackendV1
}

func newRunObservationFixtureV1(t *testing.T) *runObservationFixtureV1 {
	t.Helper()
	fixture := &runObservationFixtureV1{dir: t.TempDir(), daemon: newAppDaemonV1(t), queue: deploy.NewLiveRunQueueV1()}
	var err error
	if fixture.operation, err = deploy.AcquireOperationLock(t.Context(), fixture.dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fixture.operation.Unlock() })
	fixture.backend = runObservationBackendV1{
		acquire: deploy.AcquireExistingOperationLock, run: fixture.daemon.run,
		now: func() time.Time { return time.Date(2026, 1, 3, 0, 0, 0, 5, time.UTC) },
	}
	return fixture
}

// settle records owners as history, in order.
func (fixture *runObservationFixtureV1) settle(t *testing.T, owners ...deploy.AppInvocationV1) {
	t.Helper()
	queue := deploy.NewLiveRunQueueV1()
	queue.AppInvocations = owners
	if err := fixture.operation.CommitLiveRunQueueV1(queue); err != nil {
		t.Fatal(err)
	}
	for _, owner := range owners {
		if _, err := fixture.operation.SettleAppInvocationV1(owner.RunID); err != nil {
			t.Fatal(err)
		}
	}
}

// release publishes the queue, then lets readers in.
func (fixture *runObservationFixtureV1) release(t *testing.T) {
	t.Helper()
	if err := errors.Join(fixture.operation.CommitLiveRunQueueV1(fixture.queue), fixture.operation.Unlock()); err != nil {
		t.Fatal(err)
	}
}

// deploymentFilesV1 captures every path, mode and content below dir.
func deploymentFilesV1(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		var content []byte
		if info.Mode().IsRegular() {
			if content, err = os.ReadFile(path); err != nil {
				return err
			}
		}
		files[path] = info.Mode().String() + info.ModTime().String() + string(content)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestListRunsV1ShowsQueueThenUnresolvedThenNewestHistory(t *testing.T) {
	fixture := newRunObservationFixtureV1(t)
	owner := func(number int, phase, started, cleanup string) deploy.AppInvocationV1 {
		owner := fixture.daemon.owner(t, number, phase, started, "")
		owner.CleanupState = cleanup
		return owner
	}
	older := owner(1, deploy.AppRunPhaseExitedV1, deploy.AppRunStartedYesV1, deploy.AppRunCleanupVerifiedAbsentV1)
	older.ExitCode = "3"
	newer := owner(2, deploy.AppRunPhaseStoppedV1, deploy.AppRunStartedYesV1, deploy.AppRunCleanupVerifiedAbsentV1)
	fixture.settle(t, older, newer)

	// A dead owner without a queue row, a live app, a dead shell and a waiter.
	lost := owner(3, deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1, deploy.AppRunCleanupPendingV1)
	active := owner(4, deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1, deploy.AppRunCleanupPendingV1)
	fixture.queue.AppInvocations = []deploy.AppInvocationV1{lost, active}
	row := func(number int, kind deploy.LiveRunKindV1, status deploy.LiveRunStatusV1) deploy.LiveRunV1 {
		run := liveRunAdmissionFixtureV1(fixture.daemon.owner(t, number, "", "", "").RunID, false)
		run.Kind, run.Status, run.BootSession = kind, status, active.BootSession
		return run
	}
	fixture.queue.Runs = []deploy.LiveRunV1{
		row(5, deploy.LiveRunKindShellV1, deploy.LiveRunStatusActiveV1), row(4, deploy.LiveRunKindAppV1, deploy.LiveRunStatusActiveV1),
		row(6, deploy.LiveRunKindAppV1, deploy.LiveRunStatusWaitingV1),
	}
	fixture.queue.Runs[2].Exclusive = true
	holdLiveRunLeaseV1(t, fixture.operation, active.RunID)
	holdLiveRunLeaseV1(t, fixture.operation, fixture.queue.Runs[2].ID)
	fixture.release(t)

	before := deploymentFilesV1(t, fixture.dir)
	fixture.backend.run = func(CommandSpec, RunOptions) error { t.Error("list contacted an engine"); return nil }
	type want struct{ id, status, scheduling, availability, assurance, container string }
	rows := []want{
		{"run-0000000000000005", "orphaned", "active", "unresolved", "legacy", "unknown"},
		{"run-0000000000000004", "active", "active", "active", "-", "unknown"},
		{"run-0000000000000006", "waiting", "waiting", "active", "legacy-unverified", "not-created"},
	}
	all := append(slices.Clone(rows), want{"run-0000000000000003", "orphaned", "-", "unresolved", "-", "unknown"},
		want{"run-0000000000000002", "stopped", "-", "settled", "-", "absent"}, want{"run-0000000000000001", "exited", "-", "settled", "-", "absent"})
	for _, test := range []struct {
		all  bool
		want []want
	}{{false, rows}, {true, all}} {
		list, err := listRunsV1(t.Context(), fixture.dir, test.all, fixture.backend)
		if err != nil {
			t.Fatal(err)
		}
		text := func(value *string) string {
			if value == nil {
				return "-"
			}
			return *value
		}
		var got []want
		for _, run := range list.Runs {
			got = append(got, want{run.RunID, run.Status, text(run.SchedulingStatus), run.Availability, text(run.Assurance), run.ContainerState})
		}
		if !reflect.DeepEqual(got, test.want) || list.Schema != "runs-list-v1" || list.SnapshotAt != "2026-01-03T00:00:00Z" || list.OldestRetainedAt == nil {
			t.Fatalf("all=%t list = %+v, want %+v", test.all, got, test.want)
		}
	}
	if after := deploymentFilesV1(t, fixture.dir); !reflect.DeepEqual(after, before) {
		t.Fatal("listing changed the deployment")
	}
}

func TestListRunsV1ShowsLeftoverAndReservedRuns(t *testing.T) {
	fixture := newRunObservationFixtureV1(t)
	// This run's history record is written, but its live owner is not retired.
	retiring := fixture.daemon.owner(t, 5, deploy.AppRunPhaseExitedV1, deploy.AppRunStartedYesV1, "")
	retiring.CleanupState = deploy.AppRunCleanupVerifiedAbsentV1
	fixture.settle(t, retiring)
	path := filepath.Join(fixture.dir, ".reploy", "run-history.json")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	history, err := deploy.DecodeRunHistoryV1(content)
	if err != nil {
		t.Fatal(err)
	}
	retiring.RetentionAt = history.Records[0].SettledAt
	evicted := strings.Replace(string(content), `"evicted_count":"0"`, `"evicted_count":"4"`, 1)
	if err := os.WriteFile(path, []byte(evicted), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.queue.AppInvocations = []deploy.AppInvocationV1{retiring}
	reserved := liveRunAdmissionFixtureV1("run-0000000000000002", false)
	reserved.Kind, reserved.Status, reserved.BootSession = deploy.LiveRunKindShellV1, deploy.LiveRunStatusReadyV1, retiring.BootSession
	fixture.queue.Runs = []deploy.LiveRunV1{reserved, {
		ID: "control-0000000000000001", Kind: deploy.LiveRunKindControlV1, Name: string(deploy.ControlOperationInstallV1),
		GenerationReference: reserved.GenerationReference, BootSession: retiring.BootSession, Status: deploy.LiveRunStatusWaitingV1, Exclusive: true,
	}}
	fixture.queue.Cleanup = []deploy.LiveRunContainerCleanupV1{
		{Container: "a", RunID: "run-0000000000000003", Kind: deploy.LiveRunKindShellV1, Name: "shell", Reason: deploy.LiveRunRecoveryCleanupFailedV1},
		{Container: "b", RunID: "run-0000000000000004", Kind: deploy.LiveRunKindAppV1, Name: "export", Reason: deploy.LiveRunRecoveryPriorSessionV1},
	}
	plan := controlledSessionControllerIntegrationPlanV1(t, "test-image", []string{"/controller"})
	session := controlledSessionOwnershipFromPlanV1(plan, controlledSessionTestDockerEndpointV1, dockerControllerTestContainerIDV1, dockerWorkloadTestContainerIDV1)
	session.BootSession = "00000000-0000-0000-0000-000000000001"
	fixture.queue.ControlledSessions = []deploy.ControlledSessionOwnershipV1{session}
	for _, runID := range []string{reserved.ID, "run-0000000000000003", session.LiveRunID} {
		holdLiveRunLeaseV1(t, fixture.operation, runID)
	}
	fixture.release(t)

	type want struct{ status, availability, assurance, cleanup, reasons string }
	wants := map[string]want{
		reserved.ID:            {"waiting", "active", "legacy", "not-needed", ""},
		retiring.RunID:         {"orphaned", "unresolved", "", "verified-absent", "client-lease-lost history-publication-pending"},
		"run-0000000000000003": {"unresolved", "active", "legacy", "failed", ""},
		"run-0000000000000004": {"orphaned", "unresolved", "legacy-unverified", "pending", "client-lease-lost prior-boot-session"},
		session.LiveRunID:      {"unresolved", "active", "controlled-session", "pending", "prior-boot-session"},
	}
	list, err := listRunsV1(t.Context(), fixture.dir, true, fixture.backend)
	if err != nil || list.EvictedCount != 4 || len(list.Runs) != len(wants) {
		t.Fatalf("list = %+v, %v", list, err)
	}
	for _, run := range list.Runs {
		assurance := ""
		if run.Assurance != nil {
			assurance = *run.Assurance
		}
		if got := (want{run.Status, run.Availability, assurance, run.CleanupState, strings.Join(run.ReasonCodes, " ")}); got != wants[run.RunID] {
			t.Errorf("%s = %+v, want %+v", run.RunID, got, wants[run.RunID])
		}
	}
	if list, err = listRunsV1(t.Context(), fixture.dir, false, fixture.backend); err != nil || len(list.Runs) != 1 || list.Runs[0].RunID != reserved.ID {
		t.Fatalf("scheduled runs = %+v, %v", list.Runs, err)
	}
	// Nothing is left to ask the engine about a verified removal.
	fixture.backend.run = func(CommandSpec, RunOptions) error { t.Error("inspection contacted an engine"); return nil }
	if got, err := inspectRunV1(t.Context(), fixture.dir, retiring.RunID, 0, fixture.backend); err != nil || got.EngineReachable != "not-probed" || !got.Managed {
		t.Fatalf("retiring run = %+v, %v", got, err)
	}
}

func TestInspectRunV1KeepsTheEngineInsideTheRequest(t *testing.T) {
	for _, test := range []struct {
		budget time.Duration
		calls  int
	}{{dockerProbeWaitDelayV1 - 10*time.Millisecond, 0}, {10 * time.Second, 2}} {
		fixture := newRunObservationFixtureV1(t)
		owner := fixture.daemon.owner(t, 1, deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1, "running")
		fixture.queue.AppInvocations = []deploy.AppInvocationV1{owner}
		fixture.release(t)
		ctx, cancel := context.WithTimeout(t.Context(), test.budget)
		defer cancel()
		end, _ := ctx.Deadline()
		calls, engine := 0, fixture.backend.run
		fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
			calls++
			if deadline, bounded := options.Context.Deadline(); !bounded || end.Sub(deadline) < dockerProbeWaitDelayV1-20*time.Millisecond {
				t.Errorf("engine deadline %v leaves no room before %v", deadline, end)
			}
			return engine(spec, options)
		}
		got, err := inspectRunV1(ctx, fixture.dir, owner.RunID, time.Minute, fixture.backend)
		if err != nil || calls != test.calls {
			t.Fatalf("budget %s: %d calls, %v", test.budget, calls, err)
		}
		if calls == 0 && (got.EngineReachable != "not-probed" || got.ObservedAt != nil || !slices.Contains(got.ReasonCodes, "engine-timeout")) {
			t.Fatalf("unasked engine = %+v", got)
		}
	}
}

func TestInspectRunV1ReportsWhatTheEngineShows(t *testing.T) {
	recordedExit := func(_ *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
		owner.Phase, owner.Started, owner.ExitCode = deploy.AppRunPhaseExitedV1, deploy.AppRunStartedYesV1, "5"
	}
	for _, test := range []struct {
		name, state string
		change      func(*runObservationFixtureV1, *deploy.AppInvocationV1)
		// process, container, started, exit, reachable, reasons
		want    []string
		reasons []string
	}{
		{"running", "running", nil, []string{"running", "present-running", "yes", "null", "yes"}, nil},
		{"created", "created", nil, []string{"not-started", "present-created", "no", "null", "yes"}, nil},
		{"exited", "exited", nil, []string{"exited", "present-exited", "yes", "7", "yes"}, nil},
		{"gone", "", nil, []string{"absent", "absent", "unknown", "null", "yes"}, []string{"exit-unobserved"}},
		{"recorded exit wins", "exited", recordedExit, []string{"exited", "present-exited", "yes", "5", "yes"}, nil},
		{"podman", "running", func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			fixture.daemon.podman, fixture.daemon.id = true, "podman-storage:/var/lib/containers/storage"
			owner.DaemonID = fixture.daemon.id
		}, []string{"running", "present-running", "yes", "null", "yes"}, nil},
		{"earlier engine problems are over", "running", func(_ *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			owner.ReasonCodes = []string{"completion-deferred", "engine-timeout", "engine-unreachable", "ownership-mismatch", "uncertain-create"}
		}, []string{"running", "present-running", "yes", "null", "yes"}, []string{"completion-deferred"}},
		{"started run is not unstarted", "created", func(_ *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			owner.Phase, owner.Started = deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1
		}, []string{"unknown", "present-created", "yes", "null", "yes"}, nil},
		{"container runs again after its recorded exit", "running", recordedExit, []string{"running", "present-running", "yes", "5", "yes"}, nil},
		{"unusable answer resolves nothing", "restarting", func(_ *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			owner.ReasonCodes = []string{"uncertain-create"}
		}, []string{"unknown", "unknown", "unknown", "null", "yes"}, []string{"uncertain-create"}},
		{"replaced daemon resolves nothing", "running", func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			fixture.daemon.id, owner.ReasonCodes = "daemon-two", []string{"uncertain-create"}
		}, []string{"unknown", "mismatch", "unknown", "null", "yes"}, []string{"ownership-mismatch", "uncertain-create"}},
		{"recorded exit outlives its container", "", recordedExit, []string{"exited", "absent", "yes", "5", "yes"}, nil},
		{"recorded exit outlives its engine", "exited", func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			recordedExit(fixture, owner)
			fixture.daemon.before = func(string, RunOptions) error { return errors.New("no daemon") }
		}, []string{"exited", "unknown", "yes", "5", "no"}, []string{"engine-unreachable"}},
		{"unusable engine answer", "restarting", nil, []string{"unknown", "unknown", "unknown", "null", "yes"}, nil},
		{"stopped engine with an older client", "running", func(fixture *runObservationFixtureV1, _ *deploy.AppInvocationV1) {
			fixture.backend.run = func(_ CommandSpec, options RunOptions) error {
				_, err := io.WriteString(options.Stdout, "\n")
				return err
			}
		}, []string{"unknown", "unknown", "unknown", "null", "no"}, []string{"engine-unreachable"}},
		{"stopped podman with an older client", "running", func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			owner.DaemonID = "podman-storage:/var/lib/containers/storage"
			fixture.backend.run = func(_ CommandSpec, options RunOptions) error {
				_, err := io.WriteString(options.Stdout, "podman-storage:\n")
				return err
			}
		}, []string{"unknown", "unknown", "unknown", "null", "no"}, []string{"engine-unreachable"}},
		{"uncertain create", "", func(_ *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			owner.Phase, owner.Started, owner.ContainerID = deploy.AppRunPhaseCreatingV1, deploy.AppRunStartedNoV1, ""
		}, []string{"unknown", "unknown", "no", "null", "yes"}, []string{"uncertain-create"}},
		{"replaced daemon", "", func(fixture *runObservationFixtureV1, _ *deploy.AppInvocationV1) { fixture.daemon.id = "daemon-two" },
			[]string{"unknown", "mismatch", "unknown", "null", "yes"}, []string{"ownership-mismatch"}},
		{"foreign container", "running", func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			fixture.daemon.containers[owner.ContainerID].labels = nil
		}, []string{"unknown", "mismatch", "unknown", "null", "yes"}, []string{"ownership-mismatch"}},
		{"unreachable engine", "running", func(fixture *runObservationFixtureV1, _ *deploy.AppInvocationV1) {
			fixture.daemon.before = func(string, RunOptions) error { return errors.New("no daemon") }
		}, []string{"unknown", "unknown", "unknown", "null", "no"}, []string{"engine-unreachable"}},
		{"stalled engine", "running", func(fixture *runObservationFixtureV1, _ *deploy.AppInvocationV1) {
			fixture.daemon.before = func(_ string, options RunOptions) error { <-options.Context.Done(); return options.Context.Err() }
		}, []string{"unknown", "unknown", "unknown", "null", "no"}, []string{"engine-timeout"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newRunObservationFixtureV1(t)
			owner := fixture.daemon.owner(t, 1, deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1, test.state)
			if test.change != nil {
				test.change(fixture, &owner)
			}
			fixture.queue.AppInvocations = []deploy.AppInvocationV1{owner}
			holdLiveRunLeaseV1(t, fixture.operation, owner.RunID)
			fixture.release(t)
			before := deploymentFilesV1(t, fixture.dir)
			engine := fixture.backend.run
			fixture.backend.run = func(spec CommandSpec, options RunOptions) error {
				// The engine is asked only after the deployment is unlocked.
				operation, err := deploy.AcquireOperationLock(options.Context, fixture.dir)
				if err != nil {
					t.Errorf("deployment stayed locked: %v", err)
				} else {
					_ = operation.Unlock()
				}
				return engine(spec, options)
			}
			timeout := 20 * time.Second
			if test.name == "stalled engine" {
				timeout = 100 * time.Millisecond
			}
			got, err := inspectRunV1(t.Context(), fixture.dir, owner.RunID, timeout, fixture.backend)
			if err != nil {
				t.Fatal(err)
			}
			exit, _ := json.Marshal(got.ExitCode)
			if facts := []string{got.ProcessState, got.ContainerState, got.Started, string(exit), got.EngineReachable}; !slices.Equal(facts, test.want) {
				t.Errorf("facts = %v, want %v", facts, test.want)
			}
			if !slices.Equal(got.ReasonCodes, test.reasons) || got.Availability != "active" || !got.Managed || !got.Found || got.ObservedAt == nil ||
				(got.ExitSource == "engine") != (got.ExitCode != nil) || got.CleanupState != deploy.AppRunCleanupPendingV1 {
				t.Errorf("observation = %+v", got)
			}
			if test.name == "exited" && (got.FinishedAt == nil || *got.FinishedAt != "2026-01-02T03:04:05Z") {
				t.Errorf("finished at = %v", got.FinishedAt)
			}
			if after := deploymentFilesV1(t, fixture.dir); !reflect.DeepEqual(after, before) || len(fixture.daemon.commands) != 0 {
				t.Errorf("inspection had effects: %v", fixture.daemon.commands)
			}
		})
	}
}

func TestInspectRunV1ReadsRecordedRunsWithoutAnEngine(t *testing.T) {
	fixture := newRunObservationFixtureV1(t)
	settled := fixture.daemon.owner(t, 1, deploy.AppRunPhaseExitedV1, deploy.AppRunStartedYesV1, "")
	settled.CleanupState, settled.ExitCode, settled.ClientExitCode, settled.TerminalCause = deploy.AppRunCleanupVerifiedAbsentV1, "0", "1", deploy.AppRunCauseExitedV1
	abandoned := fixture.daemon.owner(t, 2, deploy.AppRunPhaseAbandonedV1, deploy.AppRunStartedNoV1, "")
	abandoned.ContainerID, abandoned.ControlIntent, abandoned.CleanupState, abandoned.TerminalCause = "", deploy.AppRunIntentAbandonV1, deploy.AppRunCleanupUnknownV1, deploy.AppRunCauseAbandonedUnverifiedV1
	fixture.settle(t, settled, abandoned)
	waiting := fixture.daemon.owner(t, 3, deploy.AppRunPhaseWaitingV1, deploy.AppRunStartedNoV1, "")
	waiting.Endpoint, waiting.DaemonID, waiting.ContainerName, waiting.ContainerID, waiting.CleanupState = "", "", "", "", deploy.AppRunCleanupNotNeededV1
	waiting.BootSession = "00000000-0000-0000-0000-000000000001"
	fixture.queue.AppInvocations = []deploy.AppInvocationV1{waiting}
	fixture.release(t)
	fixture.backend.run = func(CommandSpec, RunOptions) error { t.Error("inspection contacted an engine"); return nil }

	for id, want := range map[string]string{
		settled.RunID: `{"schema":"run-inspect-v1","found":true,"run_id":"run-0000000000000001","availability":"settled","kind":"app","assurance":null,` +
			`"command_name":"export","generation_reference":"g1","phase":"exited","started":"yes","exit_code":0,"exit_source":"engine","client_exit_code":1,` +
			`"managed":false,"terminal_cause":"exited","process_state":"exited","container_state":"absent","cleanup_state":"verified-absent","finished_at":null,` +
			`"settled_at":"OWN","abandoned_at":null,"reason_codes":[],"engine_reachable":"not-probed","snapshot_at":"2026-01-03T00:00:00Z","observed_at":null,` +
			`"oldest_retained_at":"OLDEST","evicted_count":0}`,
		abandoned.RunID: `{"schema":"run-inspect-v1","found":true,"run_id":"run-0000000000000002","availability":"abandoned","kind":"app","assurance":null,` +
			`"command_name":"export","generation_reference":"g1","phase":"abandoned","started":"no","exit_code":null,"exit_source":"unobserved","client_exit_code":null,` +
			`"managed":false,"terminal_cause":"abandoned-unverified","process_state":"unknown","container_state":"unknown","cleanup_state":"unknown","finished_at":null,` +
			`"settled_at":null,"abandoned_at":"OWN","reason_codes":[],"engine_reachable":"not-probed","snapshot_at":"2026-01-03T00:00:00Z","observed_at":null,` +
			`"oldest_retained_at":"OLDEST","evicted_count":0}`,
		waiting.RunID: `{"schema":"run-inspect-v1","found":true,"run_id":"run-0000000000000003","availability":"unresolved","kind":"app","assurance":null,` +
			`"command_name":"export","generation_reference":"g1","phase":"waiting","started":"no","exit_code":null,"exit_source":"unobserved","client_exit_code":null,` +
			`"managed":true,"terminal_cause":null,"process_state":"not-started","container_state":"not-created","cleanup_state":"not-needed","finished_at":null,` +
			`"settled_at":null,"abandoned_at":null,"reason_codes":["client-lease-lost","prior-boot-session"],"engine_reachable":"not-probed","snapshot_at":"2026-01-03T00:00:00Z","observed_at":null,` +
			`"oldest_retained_at":"OLDEST","evicted_count":0}`,
		"run-00000000000000ff": `{"schema":"run-inspect-v1","found":false,"run_id":"run-00000000000000ff","availability":"unavailable","kind":null,"assurance":null,` +
			`"command_name":null,"generation_reference":null,"phase":"unknown","started":"unknown","exit_code":null,"exit_source":"unobserved","client_exit_code":null,` +
			`"managed":false,"terminal_cause":null,"process_state":"unknown","container_state":"unknown","cleanup_state":"unknown","finished_at":null,` +
			`"settled_at":null,"abandoned_at":null,"reason_codes":[],"engine_reachable":"not-probed","snapshot_at":"2026-01-03T00:00:00Z","observed_at":null,` +
			`"oldest_retained_at":"OLDEST","evicted_count":0}`,
	} {
		got, err := inspectRunV1(t.Context(), fixture.dir, id, 0, fixture.backend)
		if err != nil {
			t.Fatal(err)
		}
		content, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		own := ""
		for _, at := range []*string{got.SettledAt, got.AbandonedAt} {
			if at != nil && *at >= *got.OldestRetainedAt {
				own = *at
			}
		}
		if want := strings.NewReplacer("OWN", own, "OLDEST", *got.OldestRetainedAt).Replace(want); string(content) != want {
			t.Errorf("inspect %s =\n%s\nwant\n%s", id, content, want)
		}
	}
}

func TestReadRunsV1FailWithoutCreatingState(t *testing.T) {
	read := func(ctx context.Context, dir string) []error {
		_, listErr := ListRunsV1(ctx, dir, true)
		_, inspectErr := InspectRunV1(ctx, dir, "run-0000000000000001", 0)
		return []error{listErr, inspectErr}
	}
	missing := t.TempDir()
	for _, err := range read(t.Context(), missing) {
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("missing deployment = %v", err)
		}
	}
	if entries, err := os.ReadDir(missing); err != nil || len(entries) != 0 {
		t.Fatalf("reading created %v, %v", entries, err)
	}

	fixture := newRunObservationFixtureV1(t)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	for _, err := range read(ctx, fixture.dir) {
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("busy deployment = %v", err)
		}
	}
	fixture.release(t)
	if err := os.WriteFile(filepath.Join(fixture.dir, ".reploy", "run-history.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, err := range read(t.Context(), fixture.dir) {
		if err == nil {
			t.Error("corrupt history was accepted")
		}
	}
	if _, err := InspectRunV1(t.Context(), fixture.dir, "invalid", 0); err == nil {
		t.Error("accepted an invalid run ID")
	}
}
