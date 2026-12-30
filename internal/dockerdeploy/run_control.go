package dockerdeploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"time"

	"github.com/omry/reploy/internal/deploy"
)

const (
	RunStopSchemaV1    = "run-stop-v1"
	RunAbandonSchemaV1 = "run-abandon-v1"

	RunActionNoneV1       = "none"
	RunActionCanceledV1   = "canceled"
	RunActionStoppedV1    = "stopped"
	RunActionReconciledV1 = "reconciled"
	RunActionAbandonedV1  = "abandoned"

	// Docker and Podman wait this long by default before they kill a container.
	runStopGraceV1 = 10 * time.Second
	// A forced lifecycle command settles all its active runs in this time.
	controlSettlementTimeoutV1 = 30 * time.Second
)

// RunStopV1 is the result of one stop request. Complete is true only when
// Reploy no longer has to manage the run and did not merely abandon it. A
// controlled session is complete once its containers are removed: its supervisor
// then releases the rest.
type RunStopV1 struct {
	Schema     string            `json:"schema"`
	RunID      string            `json:"run_id"`
	Found      bool              `json:"found"`
	Action     string            `json:"action"`
	Complete   bool              `json:"complete"`
	Result     *RunObservationV1 `json:"result"`
	ErrorCodes []string          `json:"error_codes"`
}

// RunAbandonV1 is the result of one abandon request. It never claims that a
// container is gone.
type RunAbandonV1 struct {
	Schema             string            `json:"schema"`
	RunID              string            `json:"run_id"`
	Found              bool              `json:"found"`
	Action             string            `json:"action"`
	ManagementReleased bool              `json:"management_released"`
	CleanupVerified    bool              `json:"cleanup_verified"` // always false
	Result             *RunObservationV1 `json:"result"`
	ErrorCodes         []string          `json:"error_codes"`
	RunHistoryCoverageV1
}

type runControlBackendV1 struct {
	acquire func(context.Context, string) (*deploy.OperationLock, error)
	run     commandRunner // commands on a recorded endpoint
	legacy  commandRunner // commands on the current default endpoint
	now     func() time.Time
}

var defaultRunControlBackendV1 = runControlBackendV1{
	acquire: deploy.AcquireOperationLock, run: runCommandWithoutDockerPreflight, legacy: runCommand, now: time.Now,
}

// runControlV1 is one locked request about one run. engine ends before ctx, so
// the outcome can still be recorded within the request.
type runControlV1 struct {
	operation *deploy.OperationLock
	now       func() time.Time
	runID     string
	before    runSnapshotV1
	engine    context.Context
	cancel    context.CancelFunc
}

func openRunControlV1(ctx context.Context, deploymentDir string, runID string, backend runControlBackendV1) (*runControlV1, error) {
	if err := deploy.ValidateLiveRunIDV1(runID); err != nil {
		return nil, err
	}
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return nil, errors.New("run control requires a deadline")
	}
	reserve := min(time.Second, time.Until(deadline)/10) + dockerProbeWaitDelayV1
	dir, err := filepath.Abs(deploymentDir)
	if err != nil {
		return nil, fmt.Errorf("resolve deployment directory: %w", err)
	}
	operation, err := backend.acquire(ctx, dir)
	if err != nil {
		return nil, err
	}
	control := &runControlV1{operation: operation, now: backend.now, runID: runID}
	if control.before, err = captureRunSnapshotV1(operation, backend.now()); err != nil {
		return nil, errors.Join(err, operation.Unlock())
	}
	control.engine, control.cancel = context.WithDeadline(ctx, deadline.Add(-reserve))
	return control, nil
}

func (control *runControlV1) close() error {
	control.cancel()
	return control.operation.Unlock()
}

// observe returns the recorded facts after the request. engineErr is the last
// engine failure; asked reports whether the engine was used at all.
func (control *runControlV1) observe(asked bool, engineErr error) (*RunObservationV1, error) {
	snapshot, err := captureRunSnapshotV1(control.operation, control.now())
	if err != nil {
		return nil, err
	}
	observation, _ := snapshot.observation(control.runID)
	if asked {
		observation.ObservedAt = &observation.SnapshotAt
		observation.EngineReachable = "yes"
		if appEngineUnansweredV1(engineErr) {
			observation.EngineReachable = "no"
		}
	}
	return &observation, nil
}

// StopRunV1 stops, removes and settles exactly one run. ctx bounds the whole
// request. It never starts work, and a repeated request continues an earlier one.
func StopRunV1(ctx context.Context, deploymentDir string, runID string, dockerTimeout time.Duration, notice io.Writer) (RunStopV1, error) {
	return stopRunV1(ctx, deploymentDir, runID, dockerTimeout, notice, defaultRunControlBackendV1)
}

func stopRunV1(ctx context.Context, deploymentDir string, runID string, dockerTimeout time.Duration, notice io.Writer, backend runControlBackendV1) (result RunStopV1, err error) {
	result = RunStopV1{Schema: RunStopSchemaV1, RunID: runID, Action: RunActionNoneV1, ErrorCodes: []string{}}
	control, err := openRunControlV1(ctx, deploymentDir, runID, backend)
	if err != nil {
		return result, fmt.Errorf("stop run: %w", err)
	}
	defer func() { err = errors.Join(err, control.close()) }()
	observation, found := control.before.observation(runID)
	if result.Found = found; !found {
		return result, nil
	}
	result.Result = &observation
	owner, modern := control.before.owner(runID)
	switch {
	case modern:
		return control.stopApp(result, owner, dockerTimeout, notice, backend.run)
	case !observation.Managed:
		result.Complete = observation.Availability != RunAvailabilityAbandonedV1
		return result, nil
	}
	return control.stopLegacy(result, dockerTimeout, notice, backend.legacy)
}

func (control *runControlV1) stopApp(result RunStopV1, owner deploy.AppInvocationV1, dockerTimeout time.Duration, notice io.Writer, run commandRunner) (RunStopV1, error) {
	deadline, _ := control.engine.Deadline()
	grace := min(runStopGraceV1, time.Until(deadline)/2)
	settled, asked, deferred, err := stopAppRunV1(control.engine, control.operation, owner, grace, dockerTimeout, run, control.before.lostReasons(owner)...)
	if observation, observeErr := control.observe(asked, deferred); observeErr == nil {
		result.Result = observation
	} else {
		err = errors.Join(err, observeErr)
	}
	result.Action = appStopActionV1(owner, settled)
	switch {
	case err != nil:
		result.ErrorCodes = []string{"state-unavailable"}
		return result, fmt.Errorf("record stop of run %s: %w", owner.RunID, err)
	case deferred != nil:
		result.ErrorCodes = appDeferralReasonsV1(deferred)
		return result, fmt.Errorf("stop run %s: %w", owner.RunID, deferred)
	}
	result.Complete = settled.Phase != deploy.AppRunPhaseAbandonedV1
	// The observation above still holds this run when the policy keeps none.
	pruneAppRunHistoryV1(control.operation, notice)
	return result, nil
}

// appStopActionV1 names what this request changed. A run that had already
// ended, or that ended on its own, is only reconciled.
func appStopActionV1(before deploy.AppInvocationV1, after deploy.AppInvocationV1) string {
	ended := func(owner deploy.AppInvocationV1) bool {
		return slices.Contains([]string{deploy.AppRunPhaseExitedV1, deploy.AppRunPhaseStoppedV1, deploy.AppRunPhaseCanceledV1}, owner.Phase)
	}
	switch {
	case !ended(after):
		return RunActionNoneV1
	case ended(before) || after.ControlIntent == "" && after.Phase != deploy.AppRunPhaseCanceledV1:
		return RunActionReconciledV1
	case after.Phase == deploy.AppRunPhaseCanceledV1:
		return RunActionCanceledV1
	}
	return RunActionStoppedV1
}

// stopAppRunV1 ends and settles one app run in ctx. grace is how long a running
// app may take to end by itself. asked reports whether the engine was used.
// deferred is engine work that remains, and err a failure to record state.
// The caller holds the operation lock and prunes the history.
func stopAppRunV1(
	ctx context.Context, operation *deploy.OperationLock, owner deploy.AppInvocationV1,
	grace time.Duration, dockerTimeout time.Duration, run commandRunner, reasons ...string,
) (settled deploy.AppInvocationV1, asked bool, deferred error, err error) {
	if next, ready := finishAppRunWithoutEngineV1(owner, reasons); ready {
		if err := retireFinishedAppRunV1(operation, next); err != nil {
			return owner, false, nil, err
		}
		return next, false, nil, nil
	}
	asked = ctx.Err() == nil
	engine, openErr := openAppEngineForControlV1(ctx, owner, dockerTimeout, run)
	if openErr != nil {
		settled, err = recordAppDeferralV1(operation, owner, openErr, reasons)
		return settled, asked, openErr, err
	}
	engine.grace = grace
	settled, deferred, err = settleAppContainerV1(operation, engine, owner, reasons...)
	return settled, asked, deferred, err
}

// openAppEngineForControlV1 bounds only the first engine answer by the Docker
// timeout. Later calls can wait for the app and use all of ctx.
func openAppEngineForControlV1(ctx context.Context, owner deploy.AppInvocationV1, dockerTimeout time.Duration, run commandRunner) (*appEngineV1, error) {
	probe, cancel := context.WithTimeout(ctx, effectiveDockerPreflightTimeout(dockerTimeout))
	defer cancel()
	engine, err := openRecordedAppEngineV1(probe, owner.Endpoint, owner.DaemonID, run)
	if err == nil {
		engine.ctx = ctx
	}
	return engine, err
}

// stopLegacy stops a shell, session or legacy app through its existing path.
// Nothing verifies such a removal, so its facts stay unknown.
func (control *runControlV1) stopLegacy(result RunStopV1, dockerTimeout time.Duration, notice io.Writer, run commandRunner) (RunStopV1, error) {
	row, scheduled := findLiveRunV1(control.before.Queue, control.runID)
	stopped, err := stopLegacyRunV1(control.engine, control.operation, control.runID, dockerTimeout, notice, run)
	after, observeErr := control.observe(false, nil)
	if err = errors.Join(err, observeErr); err != nil {
		result.ErrorCodes = []string{"container-cleanup-failed"}
		if control.engine.Err() != nil {
			// A killed command reports only its signal.
			result.ErrorCodes = []string{"engine-timeout"}
		}
		return result, err
	}
	session, controlled := controlledSessionOwnershipForLiveRunV1(control.before.Queue, control.runID)
	unconfirmed := row.Status == deploy.LiveRunStatusActiveV1 && (session.Workload.ID == "" || session.Controller.ID == "")
	if after.Managed && (!controlled || !stopped || unconfirmed) {
		result.Result, result.ErrorCodes = after, []string{"cleanup-pending"}
		if stopped {
			result.Action = RunActionStoppedV1
		}
		return result, fmt.Errorf("stop run %s: its container cleanup is still pending", control.runID)
	}
	result.Complete, result.Action = true, RunActionReconciledV1
	facts := &result.Result.RunFactsV1
	switch {
	case stopped && row.Status == deploy.LiveRunStatusActiveV1:
		result.Action, facts.Phase = RunActionStoppedV1, deploy.AppRunPhaseStoppedV1
	case stopped || scheduled && row.Status != deploy.LiveRunStatusActiveV1:
		result.Action, facts.Phase = RunActionCanceledV1, deploy.AppRunPhaseCanceledV1
	}
	if after.Managed {
		facts.CleanupState = after.CleanupState
		return result, nil
	}
	facts.Managed, facts.Availability = false, RunAvailabilityUnavailableV1
	if result.Action != RunActionCanceledV1 {
		facts.CleanupState = runUnknownV1
	}
	return result, nil
}

// AbandonRunV1 stops tracking one run whose container creation was never
// confirmed. It changes nothing in the engine. A delayed container can still
// appear, and the operator must then remove it.
func AbandonRunV1(ctx context.Context, deploymentDir string, runID string, dockerTimeout time.Duration, notice io.Writer) (RunAbandonV1, error) {
	return abandonRunV1(ctx, deploymentDir, runID, dockerTimeout, notice, defaultRunControlBackendV1)
}

func abandonRunV1(ctx context.Context, deploymentDir string, runID string, dockerTimeout time.Duration, notice io.Writer, backend runControlBackendV1) (result RunAbandonV1, err error) {
	result = RunAbandonV1{Schema: RunAbandonSchemaV1, RunID: runID, Action: RunActionNoneV1, ErrorCodes: []string{}}
	control, err := openRunControlV1(ctx, deploymentDir, runID, backend)
	if err != nil {
		return result, fmt.Errorf("abandon run: %w", err)
	}
	defer func() { err = errors.Join(err, control.close()) }()
	result.RunHistoryCoverageV1 = control.before.coverage
	observation, found := control.before.observation(runID)
	if result.Found = found; found {
		result.Result = &observation
	}
	refuse := func(code string, message string) (RunAbandonV1, error) {
		result.ErrorCodes = []string{code}
		return result, fmt.Errorf("abandon run %s: %s", runID, message)
	}
	owner, live := control.before.owner(runID)
	switch {
	case !found:
		return refuse("run-unavailable", "no record of this run remains, so Reploy cannot confirm that it was released")
	case !live && observation.Availability == RunAvailabilityAbandonedV1:
		result.ManagementReleased = true
		return result, nil
	case !live:
		return refuse("not-abandonable", "only an app run with an unconfirmed container can be abandoned")
	case owner.ControlIntent == deploy.AppRunIntentAbandonV1:
		// An earlier request committed this. Only its record is unfinished.
	case control.before.Leases[runID] == deploy.QueueEntryLeaseHeldV1:
		return refuse("client-active", "its Reploy client is still running")
	case owner.Phase != deploy.AppRunPhaseCreatingV1 || owner.ContainerID != "":
		return refuse("not-abandonable", "its container is known or was never requested; use `reploy runs stop`")
	default:
		engine, engineErr := openAppEngineForControlV1(control.engine, owner, dockerTimeout, backend.run)
		if engineErr == nil {
			_, engineErr = engine.observe(owner)
		}
		if engineErr == nil {
			return refuse("container-present", "its container exists; use `reploy runs stop`")
		}
		if !errors.Is(engineErr, errAppCreateUncertainV1) {
			result.ErrorCodes = appDeferralReasonsV1(engineErr)
			return result, fmt.Errorf("abandon run %s: %w", runID, engineErr)
		}
		owner.ControlIntent = deploy.AppRunIntentAbandonV1
		owner.ReasonCodes = append(control.before.lostReasons(owner), appDeferralReasonsV1(engineErr)...)
	}
	// This commits the intent before the history. No engine call follows it.
	_, _, _, err = stopAppRunV1(control.engine, control.operation, owner, 0, dockerTimeout, backend.run)
	after, observeErr := control.observe(false, nil)
	if err = errors.Join(err, observeErr); err != nil {
		result.ErrorCodes = []string{"state-unavailable"}
		return result, fmt.Errorf("release abandoned run %s: %w", runID, err)
	}
	result.Result, result.Action, result.ManagementReleased = after, RunActionAbandonedV1, true
	result.RunHistoryCoverageV1 = after.RunHistoryCoverageV1
	pruneAppRunHistoryV1(control.operation, notice)
	return result, nil
}

// requireNoAppRunsV1 protects the only record of a container that may still
// exist. Removal of a deployment must not delete it.
func requireNoAppRunsV1(operation *deploy.OperationLock) error {
	queue, _, err := operation.ReadLiveRunQueueV1()
	if err != nil {
		return err
	}
	if len(queue.AppInvocations) == 0 {
		return nil
	}
	owner := queue.AppInvocations[0]
	return fmt.Errorf(
		"app run %s (%q) is not settled; run `reploy runs stop %s` first, or see `reploy runs --help` about abandoning a run whose container was never confirmed",
		owner.RunID, owner.CommandName, owner.RunID,
	)
}
