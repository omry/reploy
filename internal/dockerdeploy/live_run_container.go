package dockerdeploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"github.com/omry/reploy/internal/deploy"
)

type appContainerObservationV1 struct {
	ID         string
	State      string // created, running, exited, absent or unknown
	NameAbsent bool   // a miss during discovery cannot establish cleanup
	ExitCode   string // empty if Docker did not report a valid exit
	FinishedAt string // empty if Docker did not report a valid time
	Err        error
}

func appContainerLabelsV1(owner deploy.AppInvocationV1) map[string]string {
	return map[string]string{
		"io.reploy.app.run":         owner.RunID,
		"io.reploy.app.environment": owner.Environment,
		"io.reploy.app.generation":  owner.GenerationReference,
		"io.reploy.app.build":       owner.BuildIdentity,
	}
}

// Inspect the Engine API on the same local socket as docker info. The CLI
// flattens missing containers and other failures into the same exit status.
func (engine *appEngineV1) inspect(owners []deploy.AppInvocationV1) ([]appContainerObservationV1, error) {
	transport := &http.Transport{
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			return dialLocalDockerEndpointV1(engine.ctx, engine.endpoint)
		},
		DisableCompression: true,
	}
	defer transport.CloseIdleConnections()
	return engine.inspectBatch(owners, transport)
}

func (engine *appEngineV1) inspectBatch(owners []deploy.AppInvocationV1, client http.RoundTripper) ([]appContainerObservationV1, error) {
	result := make([]appContainerObservationV1, len(owners))
	for i, owner := range owners {
		if err := engine.ctx.Err(); err != nil {
			return nil, err
		}
		obs, err := engine.inspectOne(owner, client)
		if err != nil {
			obs = appContainerObservationV1{State: "unknown", Err: err}
		}
		result[i] = obs
	}
	// No result, including a 404, can escape a failed identity check.
	if err := engine.confirm(); err != nil {
		return nil, err
	}
	return result, nil
}

func (engine *appEngineV1) inspectOne(owner deploy.AppInvocationV1, client http.RoundTripper) (appContainerObservationV1, error) {
	var empty appContainerObservationV1
	if owner.Endpoint != engine.endpoint || owner.DaemonID != engine.daemonID || owner.ContainerName == "" {
		return empty, errAppOwnershipMismatchV1
	}
	labels := appContainerLabelsV1(owner)
	for _, value := range labels {
		if value == "" {
			return empty, errAppOwnershipMismatchV1
		}
	}
	target := owner.ContainerID
	if target == "" {
		target = owner.ContainerName
	} else if id, err := parseDockerContainerIDV1(target); err != nil || id != target || id != strings.ToLower(id) {
		return empty, errAppOwnershipMismatchV1
	}
	if target == "." || target == ".." || strings.ContainsAny(target, `/\`) {
		return empty, errAppOwnershipMismatchV1
	}
	req := &http.Request{
		Method: http.MethodGet,
		URL:    &url.URL{Scheme: "http", Host: "docker", Path: "/containers/" + target + "/json"},
		Header: make(http.Header),
	}
	res, err := client.RoundTrip(req.WithContext(engine.ctx))
	if err != nil {
		return empty, fmt.Errorf("%w: inspect app container: %w", errAppEngineUnreachableV1, err)
	}
	defer res.Body.Close()
	const maxInspect = 4 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, maxInspect+1))
	if err != nil || len(body) > maxInspect {
		return empty, errors.New("incomplete or oversized Docker inspection")
	}
	if res.StatusCode == http.StatusNotFound {
		var missing struct{ Message string }
		if json.Unmarshal(body, &missing) == nil && missing.Message == "No such container: "+target {
			// A planned name can still appear later after a delayed create.
			if owner.ContainerID == "" {
				return appContainerObservationV1{State: "unknown", NameAbsent: true}, nil
			}
			return appContainerObservationV1{State: "absent"}, nil
		}
	}
	var info struct {
		ID, Name string
		Config   struct{ Labels map[string]string }
		State    struct {
			Status     string
			Running    *bool
			ExitCode   json.RawMessage
			FinishedAt string
		}
	}
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &info) != nil {
		return empty, errors.New("Docker could not verify app container state")
	}
	id, err := parseDockerContainerIDV1(info.ID)
	if err != nil || id != info.ID || id != strings.ToLower(id) ||
		(owner.ContainerID != "" && id != owner.ContainerID) ||
		(owner.ContainerID == "" && info.Name != "/"+owner.ContainerName) {
		return empty, errAppOwnershipMismatchV1
	}
	for key, value := range labels {
		if info.Config.Labels[key] != value {
			return empty, errAppOwnershipMismatchV1
		}
	}
	state := info.State
	if state.Status == "paused" {
		// Docker reports a paused container as running, and stop still ends it.
		state.Status = "running"
	}
	if state.Running == nil || (state.Status == "running") != *state.Running {
		return empty, errors.New("inconsistent Docker process state")
	}
	obs := appContainerObservationV1{ID: id, State: state.Status}
	switch state.Status {
	// A failed removal leaves a dead or removing container. It can only be
	// removed again, and its result is not reliable.
	case "created", "running", "dead", "removing":
	case "exited":
		var code *int
		if json.Unmarshal(state.ExitCode, &code) == nil && code != nil {
			obs.ExitCode, _ = deploy.FormatAppExitCodeV1(*code)
		}
		// Docker reports year 1 when it has no finish time.
		if at, err := time.Parse(time.RFC3339Nano, state.FinishedAt); err == nil && at.Year() > 1 {
			obs.FinishedAt = at.UTC().Truncate(time.Second).Format(time.RFC3339)
		}
	default:
		return empty, errors.New("unrecognized Docker process state")
	}
	return obs, nil
}

// Docker did not return an ID and the planned name is missing. The daemon can
// still finish that create, so the run stays unresolved.
var errAppCreateUncertainV1 = errors.New("container creation has an unknown outcome")

func (engine *appEngineV1) observe(owner deploy.AppInvocationV1) (appContainerObservationV1, error) {
	batch, err := engine.inspect([]deploy.AppInvocationV1{owner})
	if err != nil {
		return appContainerObservationV1{}, err
	}
	if batch[0].NameAbsent {
		return batch[0], errAppCreateUncertainV1
	}
	return batch[0], batch[0].Err
}

// settleAppContainerV1 stops, removes and retires one run's container. It
// commits intent before control, results before removal and verified absence
// before history, so a retry continues from any interrupted step. The caller
// holds the operation lock and has established that it may end this run.
//
// It returns the last recorded facts. deferred reports engine work that remains
// for a later attempt. err reports that local state could not be read or written.
func settleAppContainerV1(operation *deploy.OperationLock, engine *appEngineV1, owner deploy.AppInvocationV1, reasons ...string) (result deploy.AppInvocationV1, deferred error, err error) {
	record := func(change func(*deploy.AppInvocationV1)) error {
		next := owner
		next.ReasonCodes = append([]string(nil), reasons...)
		change(&next)
		recorded, err := operation.RecordAppInvocationV1(next)
		if err == nil {
			owner = recorded
		}
		return err
	}
	retain := func(cause error) (deploy.AppInvocationV1, error, error) {
		err := record(func(next *deploy.AppInvocationV1) {
			next.ReasonCodes = append(next.ReasonCodes, appDeferralReasonsV1(cause)...)
		})
		return owner, cause, err
	}
	obs, observeErr := engine.observe(owner)
	if observeErr != nil {
		return retain(observeErr)
	}
	if obs.State == "created" || obs.State == "running" {
		if err := record(func(next *deploy.AppInvocationV1) {
			next.ContainerID, next.CleanupState = obs.ID, deploy.AppRunCleanupPendingV1
			next.ControlIntent = deploy.AppRunIntentStopV1
			if obs.State == "running" {
				next.Started = deploy.AppRunStartedYesV1
				if next.Phase != deploy.AppRunPhaseRunningV1 {
					// Terminal removal forbids moving a run toward start.
					next.Phase = deploy.AppRunPhaseUnknownV1
				}
			}
		}); err != nil {
			return owner, nil, err
		}
		if obs.State == "running" {
			// No grace period: recovery shares two seconds among all runs.
			stopErr := engine.run(CommandSpec{Name: "docker", Args: []string{"container", "stop", "-t", "0", owner.ContainerID}},
				RunOptions{Context: engine.ctx, waitDelay: dockerProbeWaitDelayV1})
			if obs, observeErr = engine.observe(owner); observeErr != nil {
				return retain(observeErr)
			}
			if obs.State == "running" {
				return retain(errors.Join(errors.New("container is still running after stop"), stopErr))
			}
		}
	}
	if obs.State != "absent" {
		if err := record(func(next *deploy.AppInvocationV1) {
			finishAppRunV1(next, obs)
			next.ContainerID, next.CleanupState = obs.ID, deploy.AppRunCleanupPendingV1
		}); err != nil {
			return owner, nil, err
		}
		removeErr := engine.run(TemporaryContainerCleanupCommand(owner.ContainerID),
			RunOptions{Context: engine.ctx, waitDelay: dockerProbeWaitDelayV1})
		if obs, observeErr = engine.observe(owner); observeErr != nil {
			return retain(observeErr)
		}
		if obs.State != "absent" {
			err := record(func(next *deploy.AppInvocationV1) {
				next.CleanupState = deploy.AppRunCleanupFailedV1
				next.ReasonCodes = append(next.ReasonCodes, "container-cleanup-failed")
			})
			return owner, errors.Join(errors.New("container still exists after removal"), removeErr), err
		}
	}
	if err := record(func(next *deploy.AppInvocationV1) {
		finishAppRunV1(next, obs)
		next.CleanupState = deploy.AppRunCleanupVerifiedAbsentV1
	}); err != nil {
		return owner, nil, err
	}
	_, err = operation.SettleAppInvocationV1(owner.RunID)
	return owner, nil, err
}

// finishAppRunV1 adds the terminal facts that obs supports. Without a control
// intent the cause stays unknown: an exit alone does not show who ended it.
func finishAppRunV1(next *deploy.AppInvocationV1, obs appContainerObservationV1) {
	if obs.State == "exited" {
		next.ContainerID, next.Started = obs.ID, deploy.AppRunStartedYesV1
		if obs.ExitCode != "" {
			next.ExitCode = obs.ExitCode
		}
		if obs.FinishedAt != "" {
			next.FinishedAt = obs.FinishedAt
		}
	}
	switch next.Phase {
	case deploy.AppRunPhaseExitedV1, deploy.AppRunPhaseStoppedV1, deploy.AppRunPhaseCanceledV1:
	default:
		next.Phase = deploy.AppRunPhaseExitedV1
		switch next.ControlIntent {
		case deploy.AppRunIntentStopV1:
			next.Phase, next.TerminalCause = deploy.AppRunPhaseStoppedV1, deploy.AppRunCauseStoppedV1
		case deploy.AppRunIntentCancelV1:
			next.Phase, next.TerminalCause = deploy.AppRunPhaseStoppedV1, deploy.AppRunCauseCanceledV1
		}
	}
	if next.ExitCode == "" && next.Started != deploy.AppRunStartedNoV1 {
		next.ReasonCodes = append(next.ReasonCodes, "exit-unobserved")
	}
}

func appDeferralReasonsV1(err error) []string {
	switch {
	case errors.Is(err, errAppOwnershipMismatchV1):
		return []string{"ownership-mismatch"}
	case errors.Is(err, errAppCreateUncertainV1):
		return []string{"uncertain-create"}
	case errors.Is(err, context.DeadlineExceeded):
		return []string{"engine-timeout"}
	case errors.Is(err, errAppEngineUnreachableV1):
		return []string{"engine-unreachable"}
	}
	return []string{"container-cleanup-failed"}
}

type admittedTransientContainerBackendV1 struct {
	acquire      func(context.Context, string) (*deploy.OperationLock, error)
	bind         func(context.Context, CommandSpec, time.Duration) (commandRunner, error)
	create       commandRunner
	followup     temporaryCommandRunner
	runTemporary func(temporaryCommandRunner, CommandSpec, CommandSpec, RunOptions) error
}

var ErrLiveRunStoppedV1 = errors.New("live run was stopped")

// RunAdmittedTransientContainerV1 takes ownership of operation. It creates and
// records the container while the lock is held, releases the lock for attached
// execution, and reacquires it to remove the live entry on every exit path.
func RunAdmittedTransientContainerV1(
	ctx context.Context,
	deploymentDir string,
	operation *deploy.OperationLock,
	runID string,
	execution TransientContainerExecutionV1,
	options RunOptions,
) error {
	return runAdmittedTransientContainerV1(ctx, deploymentDir, operation, runID, execution, options, admittedTransientContainerBackendV1{
		acquire:      deploy.AcquireOperationLock,
		bind:         bindDockerCommandRunnerV1,
		create:       runCommand,
		followup:     runDockerCommand,
		runTemporary: runTemporaryContainerCommand,
	})
}

func runAdmittedTransientContainerV1(
	ctx context.Context,
	deploymentDir string,
	operation *deploy.OperationLock,
	runID string,
	execution TransientContainerExecutionV1,
	options RunOptions,
	backend admittedTransientContainerBackendV1,
) error {
	if operation == nil {
		return fmt.Errorf("run admitted transient container requires an operation lock")
	}
	if err := operation.RequireWritable(); err != nil {
		return releaseAdmittedTransientOperationV1(operation, err)
	}
	if deploymentDir == "" {
		return releaseAdmittedTransientOperationV1(operation, fmt.Errorf("run admitted transient container requires a deployment directory"))
	}
	absoluteDir, err := filepath.Abs(deploymentDir)
	if err != nil {
		return releaseAdmittedTransientOperationV1(operation, fmt.Errorf("resolve admitted transient deployment directory: %w", err))
	}
	if filepath.Dir(filepath.Dir(operation.Path())) != absoluteDir {
		return releaseAdmittedTransientOperationV1(operation, fmt.Errorf("admitted transient operation lock does not belong to deployment %q", absoluteDir))
	}
	if ctx == nil {
		return removeAdmittedTransientBeforeCreateV1(operation, runID, fmt.Errorf("run admitted transient container requires a context"))
	}
	if err := ctx.Err(); err != nil {
		return removeAdmittedTransientBeforeCreateV1(operation, runID, err)
	}
	if err := ValidateTransientContainerExecutionV1(execution, runID); err != nil {
		return removeAdmittedTransientBeforeCreateV1(operation, runID, err)
	}
	if backend.acquire == nil || backend.create == nil || backend.followup == nil || backend.runTemporary == nil {
		return removeAdmittedTransientBeforeCreateV1(operation, runID, fmt.Errorf("run admitted transient container requires a complete backend"))
	}

	createOptions := options
	createOptions.Context = ctx
	createOptions.Stdin = nil
	createOptions.Stdout = nil
	createOptions.Stderr = nil
	if backend.bind != nil {
		run, err := backend.bind(ctx, execution.Create, options.DockerPreflightTimeout)
		if err != nil {
			return removeAdmittedTransientBeforeCreateV1(operation, runID, fmt.Errorf("bind admitted transient Docker endpoint: %w", err))
		}
		backend.create = run
		backend.followup = temporaryCommandRunner(run)
	}
	if err := backend.create(execution.Create, createOptions); err != nil {
		return abortAdmittedTransientBeforeStartV1(context.WithoutCancel(ctx), operation, runID, execution, options, backend,
			fmt.Errorf("create admitted transient container: %w", err))
	}
	if err := operation.RecordLiveRunContainerV1(runID, execution.Container); err != nil {
		return abortAdmittedTransientBeforeStartV1(context.WithoutCancel(ctx), operation, runID, execution, options, backend,
			fmt.Errorf("record admitted transient container: %w", err))
	}
	if err := operation.Unlock(); err != nil {
		return abortAdmittedTransientAfterReleaseV1(context.WithoutCancel(ctx), absoluteDir, runID, execution, options, backend,
			fmt.Errorf("release operation lock before transient execution: %w", err))
	}

	startOptions := options
	startOptions.Context = ctx
	runErr := backend.runTemporary(backend.followup, execution.Start, execution.Cleanup, startOptions)
	var cleanupFailure *temporaryContainerCleanupFailureV1
	cleanupContainer := ""
	if errors.As(runErr, &cleanupFailure) {
		cleanupContainer = execution.Container
	}
	removed, completionErr := completeAdmittedTransientRunV1(
		context.WithoutCancel(ctx), absoluteDir, runID, cleanupContainer, backend,
	)
	if completionErr == nil && !removed {
		runErr = ErrLiveRunStoppedV1
	} else if runErr != nil {
		runErr = fmt.Errorf("run admitted transient container: %w", runErr)
	}
	return errors.Join(runErr, completionErr)
}

func ValidateTransientContainerExecutionV1(execution TransientContainerExecutionV1, runID string) error {
	if err := deploy.ValidateLiveRunIDV1(runID); err != nil {
		return err
	}
	if execution.Container == "" {
		return fmt.Errorf("transient container execution requires a container name")
	}
	wantSuffix := "-" + runID
	if len(execution.Container) <= len(wantSuffix) || execution.Container[len(execution.Container)-len(wantSuffix):] != wantSuffix {
		return fmt.Errorf("transient container name must end with admitted run ID")
	}
	if !reflectDockerCreateCommandV1(execution.Create, execution.Container) {
		return fmt.Errorf("transient container create command does not name the admitted container")
	}
	if !reflectDockerFinalContainerCommandV1(execution.Start, "start", execution.Container) {
		return fmt.Errorf("transient container start command does not name the admitted container")
	}
	if !reflectDockerCleanupCommandV1(execution.Cleanup, execution.Container) {
		return fmt.Errorf("transient container cleanup command does not name the admitted container")
	}
	return nil
}

func reflectDockerCreateCommandV1(spec CommandSpec, container string) bool {
	if spec.Name != "docker" || len(spec.Args) < 3 || spec.Args[0] != "create" {
		return false
	}
	for index := 1; index+1 < len(spec.Args); index++ {
		if spec.Args[index] == "--name" && spec.Args[index+1] == container {
			return true
		}
	}
	return false
}

func reflectDockerFinalContainerCommandV1(spec CommandSpec, operation string, container string) bool {
	return spec.Name == "docker" && len(spec.Args) >= 2 && spec.Args[0] == operation && spec.Args[len(spec.Args)-1] == container
}

func reflectDockerCleanupCommandV1(spec CommandSpec, container string) bool {
	return spec.Name == "docker" && len(spec.Args) >= 3 && spec.Args[0] == "container" && spec.Args[1] == "rm" && spec.Args[len(spec.Args)-1] == container
}

func releaseAdmittedTransientOperationV1(operation *deploy.OperationLock, cause error) error {
	if operation == nil {
		return cause
	}
	if err := operation.Unlock(); err != nil {
		return errors.Join(cause, fmt.Errorf("release operation lock: %w", err))
	}
	return cause
}

func removeAdmittedTransientBeforeCreateV1(operation *deploy.OperationLock, runID string, cause error) error {
	if operation == nil {
		return cause
	}
	var removeErr error
	if deploy.ValidateLiveRunIDV1(runID) == nil {
		_, _, removeErr = operation.RemoveLiveRunV1(runID)
		if removeErr != nil {
			removeErr = fmt.Errorf("remove admitted live run: %w", removeErr)
		}
	}
	unlockErr := operation.Unlock()
	if unlockErr != nil {
		unlockErr = fmt.Errorf("release operation lock: %w", unlockErr)
	}
	return errors.Join(cause, removeErr, unlockErr)
}

func abortAdmittedTransientBeforeStartV1(
	cleanupContext context.Context,
	operation *deploy.OperationLock,
	runID string,
	execution TransientContainerExecutionV1,
	options RunOptions,
	backend admittedTransientContainerBackendV1,
	cause error,
) error {
	var cleanupErr error
	if execution.Cleanup.Name != "" && backend.followup != nil {
		cleanupOptions := options
		cleanupOptions.Context = cleanupContext
		cleanupOptions.Stdin = nil
		cleanupOptions.Stdout = nil
		cleanupOptions.Stderr = nil
		cleanupErr = backend.followup(execution.Cleanup, cleanupOptions)
		if cleanupErr != nil && isMissingContainerCleanupError(cleanupErr) {
			cleanupErr = nil
		}
		if cleanupErr != nil {
			cleanupErr = fmt.Errorf("clean admitted transient container: %w", cleanupErr)
		}
	}
	var queueErr error
	var unlockErr error
	if operation != nil {
		if runID != "" {
			if cleanupErr != nil {
				_, queueErr = operation.CompleteLiveRunWithContainerCleanupV1(runID, execution.Container)
			} else {
				_, _, queueErr = operation.RemoveLiveRunV1(runID)
			}
			if queueErr != nil {
				queueErr = fmt.Errorf("remove admitted live run: %w", queueErr)
			}
		}
		if err := operation.Unlock(); err != nil {
			unlockErr = fmt.Errorf("release operation lock: %w", err)
		}
	}
	return errors.Join(cause, cleanupErr, queueErr, unlockErr)
}

func abortAdmittedTransientAfterReleaseV1(
	cleanupContext context.Context,
	deploymentDir string,
	runID string,
	execution TransientContainerExecutionV1,
	options RunOptions,
	backend admittedTransientContainerBackendV1,
	cause error,
) error {
	cleanupOptions := options
	cleanupOptions.Context = cleanupContext
	cleanupOptions.Stdin = nil
	cleanupOptions.Stdout = nil
	cleanupOptions.Stderr = nil
	var containerErr error
	if backend.followup != nil {
		containerErr = backend.followup(execution.Cleanup, cleanupOptions)
		if containerErr != nil && isMissingContainerCleanupError(containerErr) {
			containerErr = nil
		}
		if containerErr != nil {
			containerErr = fmt.Errorf("clean admitted transient container: %w", containerErr)
		}
	}
	cleanupContainer := ""
	if containerErr != nil {
		cleanupContainer = execution.Container
	}
	_, completionErr := completeAdmittedTransientRunV1(
		cleanupContext, deploymentDir, runID, cleanupContainer, backend,
	)
	return errors.Join(cause, containerErr, completionErr)
}

func completeAdmittedTransientRunV1(
	cleanupContext context.Context,
	deploymentDir string,
	runID string,
	cleanupContainer string,
	backend admittedTransientContainerBackendV1,
) (bool, error) {
	operation, err := backend.acquire(cleanupContext, deploymentDir)
	if err != nil {
		return false, fmt.Errorf("reacquire operation lock after transient execution: %w", err)
	}
	var removed bool
	var removeErr error
	if cleanupContainer != "" {
		removed, removeErr = operation.CompleteLiveRunWithContainerCleanupV1(runID, cleanupContainer)
	} else {
		_, removed, removeErr = operation.RemoveLiveRunV1(runID)
	}
	unlockErr := operation.Unlock()
	if removeErr != nil {
		removeErr = fmt.Errorf("remove completed live run: %w", removeErr)
	}
	if unlockErr != nil {
		unlockErr = fmt.Errorf("release operation lock after transient execution: %w", unlockErr)
	}
	return removed, errors.Join(removeErr, unlockErr)
}
