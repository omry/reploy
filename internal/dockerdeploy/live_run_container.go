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
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/omry/reploy/internal/deploy"
)

var appContainerIDPatternV1 = regexp.MustCompile(`^[0-9a-f]{64}$`)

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

// Inspect the Engine API on the same local socket as the identity check. The CLI
// flattens missing containers and other failures into the same exit status.
func (engine *appEngineV1) inspect(owners []deploy.AppInvocationV1) ([]appContainerObservationV1, error) {
	transport := engine.transport()
	defer transport.CloseIdleConnections()
	return engine.inspectBatch(owners, transport)
}

func (engine *appEngineV1) transport() *http.Transport {
	return &http.Transport{
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			return dialLocalDockerEndpointV1(engine.ctx, engine.endpoint)
		},
		DisableCompression: true,
	}
}

// get returns the status and bounded body of one Engine API answer.
func (engine *appEngineV1) get(client http.RoundTripper, path string) (int, []byte, error) {
	req := &http.Request{
		Method: http.MethodGet,
		URL:    &url.URL{Scheme: "http", Host: "docker", Path: path},
		Header: make(http.Header),
	}
	res, err := client.RoundTrip(req.WithContext(engine.ctx))
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", errAppEngineUnreachableV1, err)
	}
	defer res.Body.Close()
	const maxAnswer = 4 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	if err != nil {
		return 0, nil, fmt.Errorf("%w: incomplete answer: %w", errAppEngineUnreachableV1, err)
	}
	if len(body) > maxAnswer {
		return 0, nil, errors.New("oversized Docker answer")
	}
	return res.StatusCode, body, nil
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
	status, body, err := engine.get(client, "/containers/"+target+"/json")
	if err != nil {
		return empty, fmt.Errorf("inspect app container: %w", err)
	}
	if status == http.StatusNotFound {
		var missing struct{ Message string }
		want := "No such container: " + target
		if engine.storage {
			want = fmt.Sprintf("no container with name or ID %q found: no such container", target)
		}
		if json.Unmarshal(body, &missing) == nil && missing.Message == want {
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
	if status != http.StatusOK || json.Unmarshal(body, &info) != nil {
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
	control := func(spec CommandSpec) error {
		err := engine.run(spec, RunOptions{Context: engine.ctx, waitDelay: dockerProbeWaitDelayV1})
		if err == nil || engine.ctx.Err() != nil || isMissingContainerCleanupError(err) {
			return nil
		}
		return fmt.Errorf("%w: %w", errAppControlRefusedV1, err)
	}
	obs, observeErr := engine.observe(owner)
	if observeErr != nil {
		return retain(observeErr)
	}
	if obs.State == "created" || obs.State == "running" {
		if err := record(func(next *deploy.AppInvocationV1) {
			next.ContainerID, next.CleanupState = obs.ID, deploy.AppRunCleanupPendingV1
			if next.ControlIntent == "" {
				next.ControlIntent = deploy.AppRunIntentStopV1
			}
			if obs.State == "created" && next.Started != deploy.AppRunStartedYesV1 {
				next.Started = deploy.AppRunStartedNoV1
			}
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
			// Recovery gives no grace: it shares two seconds among all runs.
			stopErr := control(containerStopWithinCommandV1(owner.ContainerID, engine.grace))
			if obs, observeErr = engine.observe(owner); observeErr != nil {
				return retain(errors.Join(observeErr, stopErr))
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
		removeErr := control(TemporaryContainerCleanupCommand(owner.ContainerID))
		if obs, observeErr = engine.observe(owner); observeErr != nil {
			return retain(errors.Join(observeErr, removeErr))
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

func containerStopWithinCommandV1(container string, grace time.Duration) CommandSpec {
	seconds := strconv.Itoa(max(0, int(grace/time.Second)))
	return CommandSpec{Name: "docker", Args: []string{"container", "stop", "-t", seconds, container}}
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
	case errors.Is(err, errAppControlRefusedV1):
		return []string{"container-cleanup-failed"}
	case errors.Is(err, context.DeadlineExceeded):
		return []string{"engine-timeout"}
	case errors.Is(err, errAppEngineUnreachableV1):
		return []string{"engine-unreachable"}
	}
	return []string{"container-cleanup-failed"}
}

type appRunBackendV1 struct {
	acquire           func(context.Context, string) (*deploy.OperationLock, error)
	resolve           func(context.Context, CommandSpec, time.Duration) (endpoint string, daemonID string, err error)
	run               commandRunner
	discoveryTimeout  time.Duration
	completionTimeout time.Duration
}

// AppExitErrorV1 is an app's verified engine exit when the attached Docker
// command reported something else.
type AppExitErrorV1 struct{ Code int }

func (failure AppExitErrorV1) Error() string { return fmt.Sprintf("exit status %d", failure.Code) }

// RunAdmittedAppContainerV1 takes ownership of operation and runs one admitted
// app. It records each step before the engine effect that follows it, releases
// the lock for attached execution, then captures the result before removal.
// retained reports that live ownership remains for a later mutating command.
func RunAdmittedAppContainerV1(
	ctx context.Context,
	deploymentDir string,
	operation *deploy.OperationLock,
	owner deploy.AppInvocationV1,
	execution TransientContainerExecutionV1,
	options RunOptions,
) (retained bool, err error) {
	return runAdmittedAppContainerV1(ctx, deploymentDir, operation, owner, execution, options, appRunBackendV1{
		acquire: deploy.AcquireOperationLock, resolve: resolveAppEngineV1, run: runCommandWithoutDockerPreflight,
		// Each phase keeps room for the output wait of its last Docker command.
		discoveryTimeout:  2*time.Second - dockerProbeWaitDelayV1,
		completionTimeout: 30*time.Second - dockerProbeWaitDelayV1,
	})
}

func runAdmittedAppContainerV1(
	ctx context.Context,
	deploymentDir string,
	operation *deploy.OperationLock,
	owner deploy.AppInvocationV1,
	execution TransientContainerExecutionV1,
	options RunOptions,
	backend appRunBackendV1,
) (retained bool, err error) {
	runID := owner.RunID
	refuse := func(cause error) (bool, error) {
		return cancelAppRunBeforeCreateV1(operation, runID, "canceled-before-create", options.Stderr, cause)
	}
	if err := ctx.Err(); err != nil {
		return refuse(err)
	}
	if err := ValidateTransientContainerExecutionV1(execution, runID); err != nil {
		return refuse(err)
	}
	endpoint, daemonID, err := backend.resolve(ctx, execution.Create, options.DockerPreflightTimeout)
	if err != nil {
		return refuse(fmt.Errorf("identify Docker engine for app container: %w", err))
	}
	run, err := commandRunnerForPinnedDockerEndpointV1(endpoint, backend.run)
	if err != nil {
		return refuse(err)
	}
	owner.Endpoint, owner.DaemonID, owner.ContainerName = endpoint, daemonID, execution.Container
	owner.Phase, owner.CleanupState = deploy.AppRunPhaseCreatingV1, deploy.AppRunCleanupPendingV1
	if owner, err = operation.RecordAppInvocationV1(owner); err != nil {
		return refuse(fmt.Errorf("record app container creation: %w", err))
	}
	if err := ctx.Err(); err != nil {
		return refuse(err) // nothing was dispatched yet
	}

	// The container exists or may exist from here on, but it never started.
	discard := func(cause error) (bool, error) {
		discovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), backend.discoveryTimeout)
		defer cancel()
		owner.ControlIntent = deploy.AppRunIntentCancelV1
		engine, openErr := openRecordedAppEngineV1(discovery, endpoint, daemonID, run)
		_, deferred, err := settleOwnedAppRunV1(operation, engine, openErr, owner, options.Stderr)
		if deferred != nil {
			writeAppRunWarningV1(options.Stderr, "app run %s: container cleanup is unresolved: %v", runID, deferred)
		}
		return deferred != nil || err != nil, releaseAdmittedTransientOperationV1(operation, errors.Join(cause, err))
	}
	id, err := createAppContainerV1(ctx, run, execution.Create, options)
	if err != nil {
		if createNotDispatchedV1(err) {
			return refuse(err)
		}
		return discard(err)
	}
	owner.ContainerID = id
	// The scheduling row stays without a container: only the owner names it.
	starting := owner
	starting.Phase, starting.Started = deploy.AppRunPhaseStartingV1, deploy.AppRunStartedUnknownV1
	if starting, err = operation.RecordAppInvocationV1(starting); err != nil {
		return discard(fmt.Errorf("record app container start: %w", err))
	}
	owner = starting

	runErr := operation.Unlock()
	if runErr != nil {
		runErr = fmt.Errorf("release operation lock before app execution: %w", runErr)
	} else {
		start := execution.Start
		start.Args = append(append([]string(nil), start.Args[:len(start.Args)-1]...), id)
		startOptions := options
		startOptions.Context = ctx
		// An interruption stops the container here, without the deployment lock.
		// Removal waits until the result is recorded.
		var stopErr error
		cleanup := TemporaryContainerCleanupCommand(id)
		runErr = runTemporaryContainerCommandWithCleanupHookV1(
			temporaryCommandRunner(run), start, cleanup, startOptions,
			func(runErr error, _ func(context.Context) error) {
				if appRunInterruptedV1(ctx, runErr) && !errors.Is(runErr, errNativeCommandInterruptedV1) {
					stopErr = stopNativeCommandContainerV1(temporaryCommandRunner(run), cleanup, options, ctx)
				}
			},
		)
		if stopErr != nil {
			writeAppRunWarningV1(options.Stderr, "app run %s: %v", runID, stopErr)
		}
	}
	return completeAppRunV1(ctx, deploymentDir, run, owner, runErr, options.Stderr, backend)
}

func appRunInterruptedV1(ctx context.Context, runErr error) bool {
	return errors.Is(runErr, errCommandInterruptedV1) || runErr != nil && ctx.Err() != nil
}

func createAppContainerV1(ctx context.Context, run commandRunner, create CommandSpec, options RunOptions) (string, error) {
	stdout, stderr := newBoundedPortableToolProbeOutput(1024, nil), newBoundedPortableToolProbeOutput(commandOutputErrorLimit, nil)
	err := run(create, RunOptions{Context: ctx, Stdout: stdout, Stderr: stderr, waitDelay: dockerProbeWaitDelayV1,
		DockerPreflightTimeout: options.DockerPreflightTimeout})
	id := strings.TrimRight(stdout.content.String(), "\r\n")
	if err == nil && !appContainerIDPatternV1.MatchString(id) {
		err = errors.New("Docker did not return a full container ID")
	}
	if err == nil {
		return id, nil
	}
	if detail := trimmedCommandOutput(stderr.content.String()); detail != "" {
		return "", fmt.Errorf("create app container: %w\ncommand output:\n%s", err, detail)
	}
	return "", fmt.Errorf("create app container: %w", err)
}

// createNotDispatchedV1 follows only single causes. A joined error can also hold
// a failed follow-up removal, which proves nothing about the create request.
func createNotDispatchedV1(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if _, found := err.(commandNotDispatchedErrorV1); found {
			return true
		}
	}
	return false
}

// settleOwnedAppRunV1 settles an app run from its own client. With engineErr,
// engine is unusable and only the deferral is recorded.
func settleOwnedAppRunV1(
	operation *deploy.OperationLock,
	engine *appEngineV1,
	engineErr error,
	owner deploy.AppInvocationV1,
	notice io.Writer,
) (result deploy.AppInvocationV1, deferred error, err error) {
	if engineErr != nil {
		owner.ReasonCodes = appDeferralReasonsV1(engineErr)
		if owner.ContainerID == "" {
			owner.ReasonCodes = append(owner.ReasonCodes, "uncertain-create")
		}
		result, err = operation.RecordAppInvocationV1(owner)
		return result, engineErr, err
	}
	result, deferred, err = settleAppContainerV1(operation, engine, owner)
	if deferred == nil && err == nil {
		pruneAppRunHistoryV1(operation, notice)
	}
	return result, deferred, err
}

func pruneAppRunHistoryV1(operation *deploy.OperationLock, notice io.Writer) {
	if err := operation.PruneRunHistoryV1(); err != nil {
		writeAppRunWarningV1(notice, "deferred run history cleanup: %v", err)
	}
}

func writeAppRunWarningV1(notice io.Writer, format string, arguments ...any) {
	if notice != nil {
		fmt.Fprintf(notice, "warning: "+format+"\n", arguments...)
	}
}

// completeAppRunV1 reads the engine result without the deployment lock, then
// records it, removes the container and retires the run in one deadline. When
// only the deadline prevents that, the app's own outcome stands and the next
// mutating command finishes the work.
func completeAppRunV1(
	host context.Context,
	deploymentDir string,
	run commandRunner,
	owner deploy.AppInvocationV1,
	runErr error,
	notice io.Writer,
	backend appRunBackendV1,
) (retained bool, err error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(host), backend.completionTimeout)
	defer cancel()
	runID, interrupted := owner.RunID, appRunInterruptedV1(host, runErr)
	var engine *appEngineV1
	var obs appContainerObservationV1
	// An app that has not ended shows that the client's result is not the app's.
	observe := func() (err error) {
		if engine, err = openRecordedAppEngineV1(ctx, owner.Endpoint, owner.DaemonID, run); err == nil {
			obs, err = engine.observe(owner)
		}
		if err != nil || obs.State != "running" && obs.State != "created" {
			return err
		}
		switch {
		case interrupted || errors.Is(runErr, errAppDetachedV1):
		case runErr == nil && host.Err() != nil:
			interrupted, runErr = true, host.Err()
		case obs.State == "running":
			runErr = errors.Join(errAppDetachedV1, runErr)
		case runErr == nil:
			runErr = errAppNotStartedV1
		}
		return nil
	}
	observeErr := observe()
	if observeErr == nil && obs.State == "running" {
		_ = engine.run(TemporaryContainerStopCommand(owner.ContainerID), RunOptions{Context: ctx, waitDelay: dockerProbeWaitDelayV1})
		obs, observeErr = engine.observe(owner)
	}
	exitCode := obs.ExitCode
	stopped := false
	outcome := func() error {
		if stopped {
			return ErrLiveRunStoppedV1
		}
		return appRunOutcomeV1(runID, runErr, interrupted, obs, exitCode, notice)
	}
	deferCleanup := func(cause error) (bool, error) {
		writeAppRunWarningV1(notice, "app run %s: container cleanup was deferred to the next command that changes this deployment: %v", runID, cause)
		return true, outcome()
	}
	operation, err := backend.acquire(ctx, deploymentDir)
	if err != nil {
		if appCleanupDeferrableV1(ctx, observeErr, err) {
			return deferCleanup(err)
		}
		err = errors.Join(observeErr, err)
		return true, errors.Join(outcome(), fmt.Errorf("reacquire operation lock after app execution: %w", err))
	}
	release := func(cause error) error { return releaseAdmittedTransientOperationV1(operation, cause) }
	queue, _, err := operation.ReadLiveRunQueueV1()
	if err != nil {
		return true, release(errors.Join(outcome(), err))
	}
	index := slices.IndexFunc(queue.AppInvocations, func(live deploy.AppInvocationV1) bool { return live.RunID == runID })
	if index < 0 {
		return false, release(ErrLiveRunStoppedV1)
	}
	owner = queue.AppInvocations[index]
	firstErr := observeErr
	if firstErr != nil {
		observeErr = observe()
		exitCode = obs.ExitCode
	}
	_, scheduled := findLiveRunV1(queue, runID)
	stopped = !scheduled || owner.ControlIntent != ""
	code, attached := attachedExitCodeV1(runErr)
	if attached && !interrupted {
		owner.ClientExitCode, _ = deploy.FormatAppExitCodeV1(code)
	}
	switch {
	case owner.ControlIntent != "": // a recorded intent fixes the cause
	case stopped:
		owner.ControlIntent = deploy.AppRunIntentStopV1
	case interrupted || obs.State == "created":
		owner.ControlIntent = deploy.AppRunIntentCancelV1
	case errors.Is(runErr, errAppDetachedV1):
		owner.ControlIntent = deploy.AppRunIntentStopV1
	}
	if obs.State == "exited" {
		finishAppRunV1(&owner, obs)
		if owner.TerminalCause == "" && attached {
			owner.TerminalCause = deploy.AppRunCauseExitedV1
		}
	}
	if owner, err = operation.RecordAppInvocationV1(owner); err != nil {
		return true, release(errors.Join(outcome(), fmt.Errorf("record app result: %w", err)))
	}
	result, deferred, err := settleOwnedAppRunV1(operation, engine, observeErr, owner, notice)
	if exitCode == "" {
		exitCode = result.ExitCode
	}
	if err != nil {
		return true, release(errors.Join(outcome(), fmt.Errorf("settle app run: %w", err)))
	}
	if deferred != nil && !appCleanupDeferrableV1(ctx, firstErr, deferred) {
		return true, release(errors.Join(outcome(), fmt.Errorf("clean app container: %w", errors.Join(firstErr, deferred))))
	}
	if deferred != nil {
		result.ReasonCodes = append(result.ReasonCodes, "completion-deferred")
		_, recordErr := operation.RecordAppInvocationV1(result)
		retained, err := deferCleanup(deferred)
		return retained, release(errors.Join(err, recordErr))
	}
	return false, release(outcome())
}

// appCleanupDeferrableV1 reports whether the deadline alone prevented cleanup.
// It never excuses a failed identity check or a refused stop or removal.
func appCleanupDeferrableV1(ctx context.Context, firstCheck, cause error) bool {
	return ctx.Err() != nil && errors.Is(cause, ctx.Err()) && !errors.Is(cause, errAppControlRefusedV1) &&
		!errors.Is(errors.Join(firstCheck, cause), errAppOwnershipMismatchV1)
}

var (
	errAppControlRefusedV1 = errors.New("Docker refused to stop or remove the app container")
	errAppNotStartedV1     = errors.New("the attached Docker command ended before the app started")
)

var errAppDetachedV1 = errors.New("the attached Docker command ended while the app was still running, so Reploy stopped the app")

func attachedExitCodeV1(runErr error) (int, bool) {
	var exit *exec.ExitError
	if runErr == nil {
		return 0, true
	}
	if errors.Is(runErr, errAppDetachedV1) || !errors.As(runErr, &exit) || exit.ExitCode() < 0 {
		return 0, false
	}
	return exit.ExitCode(), true
}

// appRunOutcomeV1 is the command's result. A verified engine exit wins over the
// attached client's exit. Interruptions and failures that are not process
// exits, such as attach and output errors, keep their own error.
func appRunOutcomeV1(runID string, runErr error, interrupted bool, obs appContainerObservationV1, exitCode string, notice io.Writer) error {
	attached, known := attachedExitCodeV1(runErr)
	if interrupted || !known || obs.State == "created" {
		return runErr
	}
	verified, err := deploy.ParseAppExitCodeV1(exitCode)
	if err != nil || verified == nil {
		writeAppRunWarningV1(notice, "app run %s: Docker did not report a verified exit code; using the attached command's result", runID)
		return runErr
	}
	if attached == *verified {
		return runErr
	}
	writeAppRunWarningV1(notice, "app run %s: the attached command reported exit %d; using the engine's exit %d", runID, attached, *verified)
	if *verified == 0 {
		return nil
	}
	return AppExitErrorV1{*verified}
}

// cancelAppRunBeforeCreateV1 retires a run whose create was never dispatched,
// then releases the lock. The caller proves that nothing reached the engine.
func cancelAppRunBeforeCreateV1(operation *deploy.OperationLock, runID string, reason string, notice io.Writer, cause error) (retained bool, err error) {
	err = retireUnstartedAppRunV1(operation, runID, reason, notice)
	return err != nil, releaseAdmittedTransientOperationV1(operation, errors.Join(cause, err))
}

func retireUnstartedAppRunV1(operation *deploy.OperationLock, runID string, reason string, notice io.Writer) error {
	queue, _, err := operation.ReadLiveRunQueueV1()
	if err != nil {
		return fmt.Errorf("read unstarted app run: %w", err)
	}
	index := slices.IndexFunc(queue.AppInvocations, func(owner deploy.AppInvocationV1) bool { return owner.RunID == runID })
	if index < 0 {
		return nil
	}
	owner := queue.AppInvocations[index]
	if owner.Phase != deploy.AppRunPhaseCanceledV1 {
		owner.Phase, owner.TerminalCause = deploy.AppRunPhaseCanceledV1, deploy.AppRunCauseCanceledV1
		owner.CleanupState, owner.ReasonCodes = deploy.AppRunCleanupNotNeededV1, []string{reason}
		if _, err := operation.RecordAppInvocationV1(owner); err != nil {
			return fmt.Errorf("cancel unstarted app run: %w", err)
		}
	}
	if _, err := operation.SettleAppInvocationV1(runID); err != nil {
		return fmt.Errorf("retire unstarted app run: %w", err)
	}
	pruneAppRunHistoryV1(operation, notice)
	return nil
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
