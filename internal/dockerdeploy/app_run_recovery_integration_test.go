package dockerdeploy

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/omry/reploy/internal/deploy"
)

// A client can die after any step that it or an earlier cleanup recorded.
// Whatever remains must stay visible, and one stop or the next changing command
// must settle it, without touching another deployment on the same engine.
func TestAppRunRecoveryFromEveryRecordedStep(t *testing.T) {
	const yes, no, unknown = deploy.AppRunStartedYesV1, deploy.AppRunStartedNoV1, deploy.AppRunStartedUnknownV1
	const starting, exited = deploy.AppRunPhaseStartingV1, deploy.AppRunPhaseExitedV1
	unplanned := func(owner *deploy.AppInvocationV1) {
		owner.Endpoint, owner.DaemonID, owner.ContainerName, owner.ContainerID = "", "", "", ""
		owner.CleanupState = deploy.AppRunCleanupNotNeededV1
	}
	noID := func(owner *deploy.AppInvocationV1) { owner.ContainerID = "" }
	ended := func(owner *deploy.AppInvocationV1) {
		owner.ExitCode, owner.TerminalCause = "7", deploy.AppRunCauseExitedV1
	}
	for _, step := range []struct {
		name, phase, started, container string
		change                          func(*deploy.AppInvocationV1)
		row                             deploy.LiveRunStatusV1 // the queue row that the client left
		action                          string
		wantStarted, wantCause, exit    string
	}{
		{"admitted", deploy.AppRunPhaseAdmittingV1, no, "", unplanned, "", "canceled", no, "canceled", ""},
		{"active before create", deploy.AppRunPhaseAdmittingV1, no, "", unplanned, "active", "canceled", no, "canceled", ""},
		{"reserved after waiting", deploy.AppRunPhaseWaitingV1, no, "", unplanned, "ready", "canceled", no, "canceled", ""},
		{"canceled, not retired", deploy.AppRunPhaseCanceledV1, no, "", func(owner *deploy.AppInvocationV1) {
			unplanned(owner)
			owner.TerminalCause = deploy.AppRunCauseCanceledV1
		}, "active", "reconciled", no, "canceled", ""},
		{"create intended, no container yet", deploy.AppRunPhaseCreatingV1, no, "", noID, "active", "none", no, "abandoned-unverified", ""},
		{"create done, ID not recorded", deploy.AppRunPhaseCreatingV1, no, "created", noID, "active", "stopped", no, "stopped", ""},
		{"start intended, not started", starting, unknown, "created", nil, "active", "stopped", no, "stopped", ""},
		{"app running", starting, unknown, "running", nil, "active", "stopped", yes, "stopped", "137"},
		{"app running since an earlier boot", starting, unknown, "running", func(owner *deploy.AppInvocationV1) {
			owner.BootSession = "00000000-0000-0000-0000-000000000001"
		}, "active", "stopped", yes, "stopped", "137"},
		{"stop intended, still running", starting, yes, "running", func(owner *deploy.AppInvocationV1) {
			owner.Phase, owner.ControlIntent = deploy.AppRunPhaseUnknownV1, deploy.AppRunIntentStopV1
		}, "active", "stopped", yes, "stopped", "137"},
		{"stop intended, ended, not recorded", starting, yes, "exited", func(owner *deploy.AppInvocationV1) {
			owner.Phase, owner.ControlIntent = deploy.AppRunPhaseUnknownV1, deploy.AppRunIntentStopV1
		}, "", "stopped", yes, "stopped", "7"},
		{"stopped, not removed", deploy.AppRunPhaseStoppedV1, yes, "exited", func(owner *deploy.AppInvocationV1) {
			owner.ControlIntent, owner.TerminalCause, owner.ExitCode = deploy.AppRunIntentStopV1, deploy.AppRunCauseStoppedV1, "7"
		}, "", "reconciled", yes, "stopped", "7"},
		{"app ended, result not recorded", starting, unknown, "exited", nil, "active", "reconciled", yes, "", "7"},
		{"result recorded, not removed", exited, yes, "exited", ended, "active", "reconciled", yes, "exited", "7"},
		{"removal failed", exited, yes, "exited", func(owner *deploy.AppInvocationV1) {
			ended(owner)
			owner.CleanupState = deploy.AppRunCleanupFailedV1
		}, "", "reconciled", yes, "exited", "7"},
		{"removed, removal not recorded", exited, yes, "", ended, "active", "reconciled", yes, "exited", "7"},
		{"removal recorded, no history", exited, yes, "", func(owner *deploy.AppInvocationV1) {
			ended(owner)
			owner.CleanupState = deploy.AppRunCleanupVerifiedAbsentV1
		}, "active", "reconciled", yes, "exited", "7"},
		{"abandonment intended", deploy.AppRunPhaseCreatingV1, no, "", func(owner *deploy.AppInvocationV1) {
			owner.ContainerID, owner.ControlIntent = "", deploy.AppRunIntentAbandonV1
		}, "", "none", no, "abandoned-unverified", ""},
	} {
		for _, actor := range []string{"stop", "next command"} {
			for _, published := range []bool{false, true} {
				name := step.name + "/" + actor
				if published {
					// The history is written, but the live owner is not retired.
					if step.name != "removal recorded, no history" {
						continue
					}
					name += " after the history"
				}
				t.Run(name, func(t *testing.T) {
					fixture, other := newRunObservationFixtureV1(t), newRunObservationFixtureV1(t)
					daemon := fixture.daemon
					owner := daemon.owner(t, 1, step.phase, step.started, step.container)
					if step.change != nil {
						step.change(&owner)
					}
					if published {
						fixture.settle(t, owner)
						content, err := os.ReadFile(filepath.Join(fixture.dir, ".reploy", "run-history.json"))
						if err != nil {
							t.Fatal(err)
						}
						history, err := deploy.DecodeRunHistoryV1(content)
						if err != nil {
							t.Fatal(err)
						}
						owner.RetentionAt = history.Records[0].SettledAt
					}
					fixture.queue.AppInvocations = []deploy.AppInvocationV1{owner}
					if step.row != "" {
						row := liveRunAdmissionFixtureV1(owner.RunID, false)
						row.Status, row.BootSession, row.GenerationReference = step.row, owner.BootSession, owner.GenerationReference
						fixture.queue.Runs = []deploy.LiveRunV1{row}
					}
					neighbor := daemon.owner(t, 2, starting, unknown, "running")
					other.queue.AppInvocations = []deploy.AppInvocationV1{neighbor}
					fixture.release(t)
					other.release(t)

					seen, err := inspectRunV1(t.Context(), fixture.dir, owner.RunID, 0, fixture.backend)
					if err != nil || !seen.Found || seen.Availability != RunAvailabilityUnresolvedV1 {
						t.Fatalf("lost run = %+v, %v", seen, err)
					}
					uncertain := step.phase == deploy.AppRunPhaseCreatingV1 && step.container == "" && owner.ControlIntent == ""
					if actor == "stop" {
						result, err := stopRunForTestV1(t, fixture.dir, owner.RunID, 0, daemon.run)
						if result.Action != step.action || result.Complete != (step.wantCause != "abandoned-unverified") || (err != nil) != uncertain {
							t.Fatalf("stop = %+v, %v", result, err)
						}
					} else {
						operation, err := deploy.AcquireOperationLock(t.Context(), fixture.dir)
						if err != nil {
							t.Fatal(err)
						}
						_, err = recoverLiveRunQueueWithinV1(t.Context(), operation, io.Discard, daemon.run, 20*time.Second, nil)
						if unlockErr := operation.Unlock(); err != nil || unlockErr != nil {
							t.Fatal(err, unlockErr)
						}
					}
					if uncertain {
						if queue, _ := controlledRunsV1(t, fixture); len(queue.AppInvocations) != 1 {
							t.Fatalf("uncertain create was given up: %+v", queue.AppInvocations)
						}
						if result, err := abandonRunForTestV1(t, fixture.dir, owner.RunID, daemon.run); err != nil || !result.ManagementReleased {
							t.Fatalf("abandon = %+v, %v", result, err)
						}
					}
					queue, history := controlledRunsV1(t, fixture)
					if len(queue.Runs) != 0 || len(queue.AppInvocations) != 0 || len(history.Records) != 1 {
						t.Fatalf("queue %+v, history %+v", queue, history.Records)
					}
					if run := history.Records[0].Run; run.Started != step.wantStarted || run.TerminalCause != step.wantCause || run.ExitCode != step.exit {
						t.Fatalf("settled run = %+v", run)
					}
					if len(daemon.containers) != 1 || daemon.containers[neighbor.ContainerID] == nil || daemon.containers[neighbor.ContainerID].state != "running" {
						t.Fatalf("containers = %+v", daemon.containers)
					}
					if queue, _ := controlledRunsV1(t, other); len(queue.AppInvocations) != 1 {
						t.Fatalf("another deployment changed: %+v", queue.AppInvocations)
					}
				})
			}
		}
	}
}
