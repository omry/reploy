package dockerdeploy

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/providers"
)

func controlledRunsV1(t *testing.T, fixture *runObservationFixtureV1) (deploy.LiveRunQueueV1, deploy.RunHistoryV1) {
	t.Helper()
	operation, err := deploy.AcquireOperationLock(t.Context(), fixture.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	snapshot, err := operation.ReadAppRunSnapshotV1()
	if err != nil {
		t.Fatal(err)
	}
	return snapshot.Queue, snapshot.History
}

func TestStopRunV1SettlesOneApp(t *testing.T) {
	starting, creating, exited := deploy.AppRunPhaseStartingV1, deploy.AppRunPhaseCreatingV1, deploy.AppRunPhaseExitedV1
	waiting := func(_ *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
		owner.Phase, owner.Started, owner.CleanupState = deploy.AppRunPhaseWaitingV1, deploy.AppRunStartedNoV1, deploy.AppRunCleanupNotNeededV1
		owner.Endpoint, owner.DaemonID, owner.ContainerName, owner.ContainerID = "", "", "", ""
	}
	for _, test := range []struct {
		name, phase, state string
		lost               bool
		change             func(*runObservationFixtureV1, *deploy.AppInvocationV1)
		action             string
		codes              []string // empty for a complete stop
		// phase, terminal cause, exit code and cleanup state that stay recorded
		want     [4]string
		commands []string
	}{
		{"running", starting, "running", false, nil, "stopped", nil, [4]string{"stopped", "stopped", "137", "verified-absent"}, []string{"container stop", "container rm"}},
		{"never started", starting, "created", false, nil, "stopped", nil, [4]string{"stopped", "stopped", "", "verified-absent"}, []string{"container rm"}},
		{"ended without its client", starting, "exited", true, nil, "reconciled", nil, [4]string{"exited", "", "7", "verified-absent"}, []string{"container rm"}},
		{"container already gone", starting, "", true, nil, "reconciled", nil, [4]string{"exited", "", "", "verified-absent"}, nil},
		{"waiting", starting, "", false, waiting, "canceled", nil, [4]string{"canceled", "canceled", "", "not-needed"}, nil},
		{"result recorded, removal pending", exited, "exited", true, func(_ *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			owner.Started, owner.ExitCode, owner.TerminalCause = deploy.AppRunStartedYesV1, "5", deploy.AppRunCauseExitedV1
		}, "reconciled", nil, [4]string{"exited", "exited", "5", "verified-absent"}, []string{"container rm"}},
		{"removed, history pending", exited, "", true, func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			owner.Started, owner.CleanupState = deploy.AppRunStartedYesV1, deploy.AppRunCleanupVerifiedAbsentV1
			fixture.daemon.before = func(string, RunOptions) error { t.Error("engine was used"); return nil }
		}, "reconciled", nil, [4]string{"exited", "", "", "verified-absent"}, nil},
		{"earlier stop did not finish", starting, "running", true, func(_ *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			owner.ControlIntent = deploy.AppRunIntentStopV1
		}, "stopped", nil, [4]string{"stopped", "stopped", "137", "verified-absent"}, []string{"container stop", "container rm"}},
		{"delayed create", creating, "created", true, func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			owner.Started, owner.ContainerID = deploy.AppRunStartedNoV1, ""
		}, "stopped", nil, [4]string{"stopped", "stopped", "", "verified-absent"}, []string{"container rm"}},
		{"unconfirmed create", creating, "", true, func(_ *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			owner.Started, owner.ContainerID = deploy.AppRunStartedNoV1, ""
		}, "none", []string{"uncertain-create"}, [4]string{"creating", "", "", "pending"}, nil},
		{"another engine", starting, "running", false, func(fixture *runObservationFixtureV1, _ *deploy.AppInvocationV1) {
			fixture.daemon.id = "daemon-two"
		}, "none", []string{"ownership-mismatch"}, [4]string{"starting", "", "", "pending"}, nil},
		{"foreign container", starting, "running", false, func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			fixture.daemon.containers[owner.ContainerID].labels = nil
		}, "none", []string{"ownership-mismatch"}, [4]string{"starting", "", "", "pending"}, nil},
		{"engine is down", starting, "running", false, func(fixture *runObservationFixtureV1, _ *deploy.AppInvocationV1) {
			fixture.daemon.before = func(string, RunOptions) error { return errors.New("no daemon") }
		}, "none", []string{"engine-unreachable"}, [4]string{"starting", "", "", "pending"}, nil},
		{"removal refused", starting, "running", false, func(fixture *runObservationFixtureV1, _ *deploy.AppInvocationV1) {
			fixture.daemon.before = func(command string, _ RunOptions) error {
				if command == "container rm" {
					return errors.New("removal refused")
				}
				return nil
			}
		}, "stopped", []string{"container-cleanup-failed"}, [4]string{"stopped", "stopped", "137", "failed"}, []string{"container stop"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newRunObservationFixtureV1(t)
			owner := fixture.daemon.owner(t, 1, test.phase, deploy.AppRunStartedUnknownV1, test.state)
			if test.change != nil {
				test.change(fixture, &owner)
			}
			other := fixture.daemon.owner(t, 2, starting, deploy.AppRunStartedUnknownV1, "running")
			fixture.queue.AppInvocations = []deploy.AppInvocationV1{owner, other}
			if !test.lost {
				holdLiveRunLeaseV1(t, fixture.operation, owner.RunID)
			}
			fixture.release(t)
			result, err := stopRunForTestV1(t, fixture.dir, owner.RunID, 0, fixture.daemon.run)
			if result.Action != test.action || result.Complete != (test.codes == nil) || (err == nil) != result.Complete || !result.Found ||
				!slices.Equal(result.ErrorCodes, test.codes) || result.ErrorCodes == nil || !slices.Equal(fixture.daemon.commands, test.commands) {
				t.Fatalf("stop = %+v, %v, commands %v", result, err, fixture.daemon.commands)
			}
			queue, history := controlledRunsV1(t, fixture)
			if len(history.Records) != 0 != result.Complete || len(queue.AppInvocations) != 2-len(history.Records) || fixture.daemon.containers[other.ContainerID].state != "running" {
				t.Fatalf("queue %+v, history %+v", queue.AppInvocations, history.Records)
			}
			recorded := queue.AppInvocations[0]
			if result.Complete {
				recorded = history.Records[0].Run
			}
			if got := [4]string{recorded.Phase, recorded.TerminalCause, recorded.ExitCode, recorded.CleanupState}; got != test.want {
				t.Fatalf("recorded = %v, want %v", got, test.want)
			}
			if slices.Contains(recorded.ReasonCodes, "client-lease-lost") != test.lost {
				t.Fatalf("reasons = %v, client lost %t", recorded.ReasonCodes, test.lost)
			}
			if result.Result.Phase != recorded.Phase || result.Result.CleanupState != recorded.CleanupState || result.Result.Managed == result.Complete {
				t.Fatalf("result = %+v", result.Result)
			}
			if !result.Complete {
				return
			}
			commands := len(fixture.daemon.commands)
			again, err := stopRunForTestV1(t, fixture.dir, owner.RunID, 0, fixture.daemon.run)
			if err != nil || !again.Complete || again.Action != "none" || len(fixture.daemon.commands) != commands {
				t.Fatalf("repeated stop = %+v, %v", again, err)
			}
		})
	}
}

func TestStopRunV1KeepsTheEngineInsideTheRequest(t *testing.T) {
	fixture := newRunObservationFixtureV1(t)
	owner := fixture.daemon.owner(t, 1, deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1, "running")
	fixture.queue.AppInvocations = []deploy.AppInvocationV1{owner}
	fixture.release(t)
	for _, test := range []struct {
		budget, reserve time.Duration
		grace           string
	}{{30 * time.Second, time.Second, "10"}, {10 * time.Second, time.Second, "4"}, {3 * time.Second, 300 * time.Millisecond, "1"}} {
		ctx, cancel := context.WithTimeout(t.Context(), test.budget)
		defer cancel()
		end, _ := ctx.Deadline()
		grace := ""
		refused := errors.New("stop refused")
		_, err := stopRunV1(ctx, fixture.dir, owner.RunID, time.Minute, nil, runControlBackendV1{
			acquire: deploy.AcquireOperationLock, now: time.Now,
			run: func(spec CommandSpec, options RunOptions) error {
				if deadline, bounded := options.Context.Deadline(); !bounded || end.Sub(deadline) < test.reserve {
					t.Errorf("budget %s: engine deadline leaves %s", test.budget, end.Sub(deadline))
				}
				if spec.Args[0] == "container" && spec.Args[1] == "stop" {
					grace = spec.Args[3]
					return refused
				}
				return fixture.daemon.run(spec, options)
			},
		})
		if !errors.Is(err, refused) || grace != test.grace {
			t.Fatalf("budget %s: grace %q, %v", test.budget, grace, err)
		}
	}
	// The Docker timeout bounds the first engine answer, not the whole request.
	fixture.daemon.before = func(_ string, options RunOptions) error { <-options.Context.Done(); return options.Context.Err() }
	started := time.Now()
	result, err := stopRunForTestV1(t, fixture.dir, owner.RunID, 50*time.Millisecond, noEngineCommandV1)
	if err == nil || time.Since(started) > 10*time.Second || !slices.Equal(result.ErrorCodes, []string{"engine-timeout"}) || result.Result.EngineReachable != "no" {
		t.Fatalf("stalled engine = %+v, %v after %s", result, err, time.Since(started))
	}
	fixture.daemon.before = func(string, RunOptions) error { t.Error("engine was used"); return nil }
	short, stop := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer stop()
	result, err = stopRunV1(short, fixture.dir, owner.RunID, 0, nil, runControlBackendV1{
		acquire: deploy.AcquireOperationLock, now: time.Now, run: noEngineCommandV1,
	})
	if err == nil || result.Result.EngineReachable != "not-probed" || result.Result.ObservedAt != nil {
		t.Fatalf("no time left = %+v, %v", result.Result, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	busy, err := deploy.AcquireOperationLock(t.Context(), fixture.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Unlock()
	if result, err := StopRunV1(ctx, fixture.dir, owner.RunID, 0, nil); !errors.Is(err, context.DeadlineExceeded) || result.Found {
		t.Fatalf("busy deployment = %+v, %v", result, err)
	}
	if _, err := StopRunV1(t.Context(), fixture.dir, owner.RunID, 0, nil); err == nil {
		t.Fatal("accepted a request without a deadline")
	}
}

func abandonRunForTestV1(t *testing.T, dir string, id string, run commandRunner) (RunAbandonV1, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	return abandonRunV1(ctx, dir, id, 0, nil, runControlBackendV1{acquire: deploy.AcquireOperationLock, run: run, now: time.Now})
}

func TestAbandonRunV1ReleasesOnlyAnUnconfirmedCreate(t *testing.T) {
	uncertain := func(_ *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
		owner.Phase, owner.Started, owner.ContainerID = deploy.AppRunPhaseCreatingV1, deploy.AppRunStartedNoV1, ""
	}
	for _, test := range []struct {
		name, state string
		held        bool
		change      func(*runObservationFixtureV1, *deploy.AppInvocationV1)
		code        string
	}{
		{"unconfirmed", "", false, uncertain, ""},
		{"unconfirmed after a canceled launch", "", false, func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			uncertain(fixture, owner)
			owner.ControlIntent = deploy.AppRunIntentCancelV1
		}, ""},
		{"committed earlier, container appeared later", "running", true, func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			uncertain(fixture, owner)
			owner.ControlIntent = deploy.AppRunIntentAbandonV1
			fixture.daemon.before = func(string, RunOptions) error { t.Error("engine was used"); return nil }
		}, ""},
		{"client still runs", "", true, uncertain, "client-active"},
		{"container appeared", "created", false, uncertain, "container-present"},
		{"known container", "running", false, nil, "not-abandonable"},
		{"foreign container has the name", "created", false, func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			fixture.daemon.containers[owner.ContainerID].labels = nil
			uncertain(fixture, owner)
		}, "ownership-mismatch"},
		{"another engine", "", false, func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			uncertain(fixture, owner)
			fixture.daemon.id = "daemon-two"
		}, "ownership-mismatch"},
		{"engine is down", "", false, func(fixture *runObservationFixtureV1, owner *deploy.AppInvocationV1) {
			uncertain(fixture, owner)
			fixture.daemon.before = func(string, RunOptions) error { return errors.New("no daemon") }
		}, "engine-unreachable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newRunObservationFixtureV1(t)
			owner := fixture.daemon.owner(t, 1, deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1, test.state)
			if test.change != nil {
				test.change(fixture, &owner)
			}
			fixture.queue.AppInvocations = []deploy.AppInvocationV1{owner}
			if test.held {
				holdLiveRunLeaseV1(t, fixture.operation, owner.RunID)
			}
			fixture.release(t)
			result, err := abandonRunForTestV1(t, fixture.dir, owner.RunID, fixture.daemon.run)
			released := test.code == ""
			if (err == nil) != released || result.ManagementReleased != released || result.CleanupVerified || !result.Found || (result.Action == "abandoned") != released ||
				!released && !slices.Equal(result.ErrorCodes, []string{test.code}) || len(fixture.daemon.commands) != 0 {
				t.Fatalf("abandon = %+v, %v, commands %v", result, err, fixture.daemon.commands)
			}
			queue, history := controlledRunsV1(t, fixture)
			if !released {
				if len(queue.AppInvocations) != 1 || queue.AppInvocations[0].ControlIntent != owner.ControlIntent || len(history.Records) != 0 {
					t.Fatalf("refusal changed %+v, %+v", queue.AppInvocations, history.Records)
				}
				return
			}
			if len(queue.AppInvocations) != 0 || len(history.Records) != 1 || !slices.Contains(history.Records[0].Run.ReasonCodes, "uncertain-create") && !test.held || history.Records[0].AbandonedAt == "" || history.Records[0].SettledAt != "" {
				t.Fatalf("queue %+v, history %+v", queue.AppInvocations, history.Records)
			}
			if facts := result.Result; facts.Availability != "abandoned" || facts.Managed || facts.CleanupState != "unknown" || facts.ProcessState != "unknown" || *facts.TerminalCause != "abandoned-unverified" {
				t.Fatalf("result = %+v", facts)
			}
			fixture.daemon.before = func(string, RunOptions) error { t.Error("engine was used"); return nil }
			if again, err := abandonRunForTestV1(t, fixture.dir, owner.RunID, fixture.daemon.run); err != nil || !again.ManagementReleased || again.Action != "none" {
				t.Fatalf("repeated abandon = %+v, %v", again, err)
			}
			if stop, err := stopRunForTestV1(t, fixture.dir, owner.RunID, 0, fixture.daemon.run); err != nil || stop.Complete || stop.Action != "none" || !stop.Found {
				t.Fatalf("stop of an abandoned run = %+v, %v", stop, err)
			}
		})
	}
	fixture := newRunObservationFixtureV1(t)
	settled := fixture.daemon.owner(t, 1, deploy.AppRunPhaseExitedV1, deploy.AppRunStartedYesV1, "")
	settled.CleanupState = deploy.AppRunCleanupVerifiedAbsentV1
	fixture.settle(t, settled)
	fixture.release(t)
	for id, code := range map[string]string{settled.RunID: "not-abandonable", "run-00000000000000ff": "run-unavailable"} {
		result, err := abandonRunForTestV1(t, fixture.dir, id, fixture.daemon.run)
		if err == nil || result.ManagementReleased || !slices.Equal(result.ErrorCodes, []string{code}) || result.OldestRetainedAt == nil {
			t.Fatalf("abandon %s = %+v, %v", id, result, err)
		}
	}
}

func TestStopLiveRunsForControlV1KeepsSettledAppsWhenALaterOneFails(t *testing.T) {
	fixture := newRunObservationFixtureV1(t)
	for number := 1; number <= 3; number++ {
		state := "running"
		if number == 3 {
			state = ""
		}
		owner := fixture.daemon.owner(t, number, deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1, state)
		row := liveRunAdmissionFixtureV1(owner.RunID, false)
		row.Status, row.BootSession, row.GenerationReference = deploy.LiveRunStatusActiveV1, owner.BootSession, owner.GenerationReference
		if number == 3 {
			owner.Phase, owner.Started, owner.CleanupState = deploy.AppRunPhaseWaitingV1, deploy.AppRunStartedNoV1, deploy.AppRunCleanupNotNeededV1
			owner.Endpoint, owner.DaemonID, owner.ContainerName, owner.ContainerID = "", "", "", ""
			row.Status, row.Exclusive = deploy.LiveRunStatusWaitingV1, true
		}
		fixture.queue.AppInvocations = append(fixture.queue.AppInvocations, owner)
		fixture.queue.Runs = append(fixture.queue.Runs, row)
		holdLiveRunLeaseV1(t, fixture.operation, owner.RunID)
	}
	if err := fixture.operation.CommitLiveRunQueueV1(fixture.queue); err != nil {
		t.Fatal(err)
	}
	canceled, err := cancelWaitingLiveRunsForControlV1(fixture.operation)
	if err != nil || len(canceled) != 1 {
		t.Fatalf("canceled = %+v, %v", canceled, err)
	}
	var graces []string
	failing := true
	run := func(spec CommandSpec, options RunOptions) error {
		if deadline, bounded := options.Context.Deadline(); !bounded || time.Until(deadline) > controlSettlementTimeoutV1 {
			t.Errorf("forced stop is not bounded: %v", deadline)
		}
		if len(spec.Args) == 5 && spec.Args[1] == "stop" {
			graces = append(graces, spec.Args[3])
			if failing && len(graces) == 2 {
				return errors.New("stop refused")
			}
		}
		return fixture.daemon.run(spec, options)
	}
	stopped, err := stopLiveRunsForControlV1(t.Context(), fixture.operation, 0, nil, run)
	if err == nil || len(stopped) != 1 || !slices.Equal(graces, []string{"7", "10"}) {
		t.Fatalf("stopped = %+v, graces %v, %v", stopped, graces, err)
	}
	if err := requireNoAppRunsV1(fixture.operation); err == nil || !strings.Contains(err.Error(), "run-0000000000000002") {
		t.Fatalf("unsettled app does not block removal: %v", err)
	}
	failing = false
	if stopped, err = stopLiveRunsForControlV1(t.Context(), fixture.operation, 0, nil, run); err != nil || len(stopped) != 1 || len(fixture.daemon.containers) != 0 {
		t.Fatalf("retry = %+v, %v", stopped, err)
	}
	if err := requireNoAppRunsV1(fixture.operation); err != nil {
		t.Fatal(err)
	}
	if live, retired := appRunFactsV1(t, fixture.operation); len(live) != 0 || len(retired) != 3 {
		t.Fatalf("live %+v, retired %+v", live, retired)
	}
}

func TestRunControlV1ReportsAResultThatHistoryDoesNotKeep(t *testing.T) {
	dir, _, _, _ := stagedRetirementFixtureV1(t)
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	state, _, err := operation.ReadStateV1()
	if err != nil {
		t.Fatal(err)
	}
	document, err := blueprint.DecodeResolvedDocumentV1(state.Blueprint)
	if err != nil {
		t.Fatal(err)
	}
	document.Environment.Settings = &blueprint.EnvironmentSettings{RunHistory: &blueprint.RunHistorySettings{Limit: 0}}
	if state.Blueprint, err = blueprint.EncodeResolvedDocumentV1(document); err != nil {
		t.Fatal(err)
	}
	if err := operation.CommitStateV1(state.Current, state); err != nil {
		t.Fatal(err)
	}
	daemon := newAppDaemonV1(t)
	running := daemon.owner(t, 1, deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1, "running")
	uncertain := daemon.owner(t, 2, deploy.AppRunPhaseCreatingV1, deploy.AppRunStartedNoV1, "")
	uncertain.ContainerID = ""
	queue := deploy.NewLiveRunQueueV1()
	queue.AppInvocations = []deploy.AppInvocationV1{running, uncertain}
	if err := errors.Join(operation.CommitLiveRunQueueV1(queue), operation.Unlock()); err != nil {
		t.Fatal(err)
	}
	stop, err := stopRunForTestV1(t, dir, running.RunID, 0, daemon.run)
	if err != nil || !stop.Complete || stop.Result.ExitCode == nil || *stop.Result.ExitCode != 137 {
		t.Fatalf("stop = %+v, %v", stop, err)
	}
	if stop, err = stopRunForTestV1(t, dir, running.RunID, 0, daemon.run); err != nil || stop.Found || stop.Complete {
		t.Fatalf("repeated stop = %+v, %v", stop, err)
	}
	abandon, err := abandonRunForTestV1(t, dir, uncertain.RunID, daemon.run)
	if err != nil || !abandon.ManagementReleased || abandon.Result.Availability != "abandoned" {
		t.Fatalf("abandon = %+v, %v", abandon, err)
	}
	// Without a record, a repeated abandon cannot confirm the release.
	if abandon, err = abandonRunForTestV1(t, dir, uncertain.RunID, daemon.run); err == nil || abandon.ManagementReleased || abandon.EvictedCount != 2 {
		t.Fatalf("repeated abandon = %+v, %v", abandon, err)
	}
}

func TestDeploymentRemovalV1KeepsUnsettledApps(t *testing.T) {
	daemon := newAppDaemonV1(t)
	owner := daemon.owner(t, 1, deploy.AppRunPhaseCreatingV1, deploy.AppRunStartedNoV1, "")
	owner.ContainerID = ""
	keep := func(t *testing.T, dir string) {
		t.Helper()
		operation, err := deploy.AcquireExistingOperationLock(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		queue := deploy.NewLiveRunQueueV1()
		queue.AppInvocations = []deploy.AppInvocationV1{owner}
		if err := errors.Join(operation.CommitLiveRunQueueV1(queue), operation.Unlock()); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(t *testing.T, dir string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), owner.RunID) || !strings.Contains(err.Error(), "not settled") {
			t.Fatalf("removal = %v", err)
		}
		operation, err := deploy.AcquireExistingOperationLock(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		defer operation.Unlock()
		if live, _ := appRunFactsV1(t, operation); len(live) != 1 {
			t.Fatalf("live = %+v", live)
		}
	}
	t.Run("staged", func(t *testing.T) {
		dir, _, _, backend := stagedRetirementFixtureV1(t)
		keep(t, dir)
		backend.stopOwned = func(context.Context, *deploy.OperationLock, deploy.StateV1, string, RunOptions) error {
			t.Error("removal started")
			return nil
		}
		_, err := removeStagedDeploymentV1(t.Context(), StagedDeploymentRemoveInputV1{DeploymentDir: dir}, backend)
		refused(t, dir, err)
		if runs := queuedRunsV1(t, dir); len(runs) != 0 {
			t.Fatalf("refusal kept its admission: %+v", runs)
		}
	})
	for name, remove := range map[string]bool{"uninstall": false, "uninstall and remove": true} {
		t.Run(name, func(t *testing.T) {
			dir, _, _, runner, _ := installedRetirementFixtureV1(t)
			keep(t, dir)
			runner.execute = func(context.Context, *deploy.OperationLock, providerUninstallPlanV1, RunOptions) error {
				t.Error("uninstall started")
				return nil
			}
			err := runProviderUninstallV1(t.Context(), ProviderUninstallInputV1{
				DeploymentDir: dir, RemoveDir: remove, Runtime: StagedProviderBuildRuntimeV1{Host: blueprint.HostLinux},
			}, runner)
			refused(t, dir, err)
		})
	}
	t.Run("pending removal", func(t *testing.T) {
		dir, tombstone, _ := pendingProviderUninstallRemovalFixture(t)
		keep(t, tombstone)
		_, _, err := retryPendingProviderUninstallRemovalWithV1(t.Context(), dir, "demo", providerUninstallPendingRemovalBackendV1{
			acquire: deploy.AcquireOperationLock,
			removeReference: func(context.Context, providers.RealizedImageV1, string, string, string) error {
				t.Error("removal started")
				return nil
			},
			finalize: finalizePendingProviderUninstallRemovalV1,
		})
		refused(t, tombstone, err)
	})
}

func TestStopLiveRunsForControlV1TriesTheRunsAfterOneThatCannotStop(t *testing.T) {
	fixture := newRunObservationFixtureV1(t)
	foreign := fixture.daemon.owner(t, 1, deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1, "running")
	fixture.daemon.containers[foreign.ContainerID].labels = nil
	second := fixture.daemon.owner(t, 2, deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1, "running")
	fixture.queue.AppInvocations = []deploy.AppInvocationV1{foreign, second}
	if err := fixture.operation.CommitLiveRunQueueV1(fixture.queue); err != nil {
		t.Fatal(err)
	}
	stopped, err := stopLiveRunsForControlV1(t.Context(), fixture.operation, 0, nil, fixture.daemon.run)
	if !errors.Is(err, errAppOwnershipMismatchV1) || len(stopped) != 1 || stopped[0].ID != second.RunID ||
		len(fixture.daemon.containers) != 1 || fixture.daemon.containers[foreign.ContainerID].state != "running" {
		t.Fatalf("stopped %+v, %v, containers %v", stopped, err, fixture.daemon.containers)
	}
}

func TestStopAppRunV1ReportsOnlyRecordedFacts(t *testing.T) {
	fixture := newRunObservationFixtureV1(t)
	owner := fixture.daemon.owner(t, 1, deploy.AppRunPhaseWaitingV1, deploy.AppRunStartedNoV1, "")
	owner.Endpoint, owner.DaemonID, owner.ContainerName, owner.ContainerID, owner.CleanupState = "", "", "", "", deploy.AppRunCleanupNotNeededV1
	fixture.queue.AppInvocations = []deploy.AppInvocationV1{owner}
	fixture.release(t) // without the lock, nothing can be recorded
	settled, _, _, err := stopAppRunV1(t.Context(), fixture.operation, owner, 0, 0, nil)
	if err == nil || settled.Phase != owner.Phase || appStopActionV1(owner, settled) != "none" {
		t.Fatalf("unrecorded stop = %+v, %v", settled, err)
	}
}

func TestStopLiveRunsForControlV1SettlesAppsThatLostTheirClient(t *testing.T) {
	for _, test := range []struct {
		name, state, daemon string
		uncertain           bool
		settled             bool
		refused             bool
	}{
		{"running", "running", "daemon-one", false, true, false},
		{"another engine", "running", "daemon-two", false, false, true},
		{"unconfirmed create", "", "daemon-one", true, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newRunObservationFixtureV1(t)
			owner := fixture.daemon.owner(t, 1, deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1, test.state)
			if test.uncertain {
				owner.Phase, owner.Started, owner.ContainerID = deploy.AppRunPhaseCreatingV1, deploy.AppRunStartedNoV1, ""
			}
			fixture.daemon.id = test.daemon
			fixture.queue.AppInvocations = []deploy.AppInvocationV1{owner}
			if err := fixture.operation.CommitLiveRunQueueV1(fixture.queue); err != nil {
				t.Fatal(err)
			}
			var notice strings.Builder
			stopped, err := stopLiveRunsForControlV1(t.Context(), fixture.operation, 0, &notice, fixture.daemon.run)
			if (err != nil) != test.refused || (len(stopped) == 1) != test.settled || strings.Contains(notice.String(), owner.RunID) != test.uncertain {
				t.Fatalf("stopped %+v, %v, notice %q", stopped, err, notice.String())
			}
			if err := requireNoAppRunsV1(fixture.operation); (err == nil) != test.settled {
				t.Fatalf("removal guard = %v", err)
			}
		})
	}
}

func TestStopRunV1FinishesACommittedAbandonmentWithoutCompletion(t *testing.T) {
	fixture := newRunObservationFixtureV1(t)
	owner := fixture.daemon.owner(t, 1, deploy.AppRunPhaseCreatingV1, deploy.AppRunStartedNoV1, "")
	owner.ContainerID, owner.ControlIntent = "", deploy.AppRunIntentAbandonV1
	fixture.queue.AppInvocations = []deploy.AppInvocationV1{owner}
	fixture.release(t)
	fixture.daemon.before = func(string, RunOptions) error { t.Error("engine was used"); return nil }
	result, err := stopRunForTestV1(t, fixture.dir, owner.RunID, 0, noEngineCommandV1)
	if err != nil || result.Complete || result.Action != "none" || result.Result.Availability != "abandoned" || result.Result.Managed {
		t.Fatalf("stop = %+v, %v", result, err)
	}
}

func TestStopRunV1ReportsPendingLegacyCleanup(t *testing.T) {
	const id = "run-0000000000000001"
	refused := func(CommandSpec, RunOptions) error { return errors.New("removal refused") }
	t.Run("container", func(t *testing.T) {
		fixture := newRunObservationFixtureV1(t)
		fixture.queue.Cleanup = []deploy.LiveRunContainerCleanupV1{{Container: "old", RunID: id, Kind: deploy.LiveRunKindShellV1, Name: "shell", Reason: deploy.LiveRunRecoveryCleanupFailedV1}}
		fixture.release(t)
		result, err := stopRunForTestV1(t, fixture.dir, id, 0, refused)
		if err == nil || result.Complete || result.Action != "none" || !slices.Equal(result.ErrorCodes, []string{"cleanup-pending"}) || !result.Result.Managed {
			t.Fatalf("refused = %+v, %v", result, err)
		}
		if result, err = stopRunForTestV1(t, fixture.dir, id, 0, fixture.daemon.run); err != nil || !result.Complete || result.Action != "reconciled" || result.Result.Managed {
			t.Fatalf("retry = %+v, %v", result, err)
		}
	})
	for name, workload := range map[string]string{"session supervisor still works": dockerWorkloadTestContainerIDV1, "session container not recorded": ""} {
		t.Run(name, func(t *testing.T) {
			plan := controlledSessionControllerIntegrationPlanV1(t, "test-image", []string{"/controller"})
			fixture := newRunObservationFixtureV1(t)
			fixture.dir = plan.Workload.DeploymentDirectory
			var err error
			if fixture.operation, err = deploy.AcquireOperationLock(t.Context(), fixture.dir); err != nil {
				t.Fatal(err)
			}
			session := controlledSessionOwnershipFromPlanV1(plan, controlledSessionTestDockerEndpointV1, dockerControllerTestContainerIDV1, workload)
			if session.BootSession, err = deploy.CurrentBootSessionIDV1(); err != nil {
				t.Fatal(err)
			}
			fixture.queue.ControlledSessions = []deploy.ControlledSessionOwnershipV1{session}
			action := "none"
			if workload == "" {
				action = "stopped"
				row := liveRunAdmissionFixtureV1(session.LiveRunID, false)
				row.Kind, row.Status, row.BootSession = deploy.LiveRunKindShellV1, deploy.LiveRunStatusActiveV1, session.BootSession
				fixture.queue.Runs = []deploy.LiveRunV1{row}
			}
			holdLiveRunLeaseV1(t, fixture.operation, session.LiveRunID)
			fixture.release(t)
			result, err := stopRunForTestV1(t, fixture.dir, session.LiveRunID, 0, func(CommandSpec, RunOptions) error { return nil })
			if err == nil || result.Complete || result.Action != action || !slices.Equal(result.ErrorCodes, []string{"cleanup-pending"}) {
				t.Fatalf("stop = %+v, %v", result, err)
			}
		})
	}
	t.Run("time limit", func(t *testing.T) {
		fixture := newRunObservationFixtureV1(t)
		row := liveRunAdmissionFixtureV1(id, false)
		row.Status, row.Container, row.BootSession = deploy.LiveRunStatusActiveV1, "old", fixture.daemon.owner(t, 1, "", "", "").BootSession
		fixture.queue.Runs = []deploy.LiveRunV1{row}
		holdLiveRunLeaseV1(t, fixture.operation, id)
		fixture.release(t)
		ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
		defer cancel()
		killed := errors.New("signal: killed")
		result, err := stopRunV1(ctx, fixture.dir, id, 0, nil, runControlBackendV1{acquire: deploy.AcquireOperationLock, now: time.Now,
			legacy: func(_ CommandSpec, options RunOptions) error { <-options.Context.Done(); return killed }})
		if !errors.Is(err, killed) || ctx.Err() != nil || result.Complete || !slices.Equal(result.ErrorCodes, []string{"engine-timeout"}) {
			t.Fatalf("stop = %+v, %v, %v", result, err, ctx.Err())
		}
	})
}

func TestRecoverLiveRunQueueV1StaysInsideTheCallersDeadline(t *testing.T) {
	fixture := newRunObservationFixtureV1(t)
	fixture.queue.Cleanup = []deploy.LiveRunContainerCleanupV1{{Container: "old", RunID: "run-0000000000000001", Kind: deploy.LiveRunKindShellV1, Name: "shell", Reason: deploy.LiveRunRecoveryCleanupFailedV1}}
	if err := fixture.operation.CommitLiveRunQueueV1(fixture.queue); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	end, _ := ctx.Deadline()
	called := false
	_, err := recoverLiveRunQueueV1(ctx, fixture.operation, nil, func(_ CommandSpec, options RunOptions) error {
		called = true
		if deadline, bounded := options.Context.Deadline(); !bounded || deadline.After(end.Add(50*time.Millisecond)) {
			t.Errorf("recovery deadline %v is after %v", deadline, end)
		}
		return nil
	})
	if err != nil || !called {
		t.Fatalf("recovery called %t, %v", called, err)
	}
}
