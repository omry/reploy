package dockerdeploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/providers"
	"github.com/omry/reploy/internal/providerstore"
)

type CurrentAppCommandRunInputV1 struct {
	DeploymentDir string
	Arguments     []string
	DeployedOnly  bool
	OutputDir     string
	OutputFile    string
	RunIDFile     string
	Wait          bool
	Runtime       StagedProviderBuildRuntimeV1
	TTY           bool
	RunOptions    RunOptions
}

type currentAppCommandRunBackendV1 struct {
	acquire       func(context.Context, string) (*deploy.OperationLock, error)
	newStore      func(string) (providerstore.Store, error)
	readState     func(*deploy.OperationLock) (deploy.StateV1, bool, error)
	loadCurrent   currentBuildLoader
	planRuntime   func(CurrentRuntimePlanInputV1) (CurrentRuntimePlanV1, error)
	matches       func(CurrentBuild, DockerExecutionPlan) (bool, error)
	planCommand   func(CurrentRuntimePlanV1, []providers.RealizedOutput, []string, bool) (ResolvedEnvironmentCommand, error)
	prepareOutput func(string, string, RuntimeUserPlan) (*oneShotOutputSession, error)
	abortOutput   func(*oneShotOutputSession) error
	publishOutput func(*oneShotOutputSession) error
	invocation    func(DockerExecutionPlan, string, *transientOutputMount) (RuntimeInvocationV1, error)
	concurrency   func(blueprint.Document, DockerExecutionPlan, *transientOutputMount) (LiveRunConcurrencyDecisionV1, error)
	newRunID      func(*deploy.OperationLock) (string, error)
	acquireLease  func(*deploy.OperationLock, string) (*deploy.QueueEntryLeaseV1, error)
	await         func(context.Context, string, *deploy.OperationLock, deploy.LiveRunV1, bool, io.Writer) (*deploy.OperationLock, error)
	runPublished  func(context.Context, PublishedRuntimeContainerInput, PublishedRuntimeContainerRunnerV1) error
	execution     func(DockerExecutionPlan, ResolvedEnvironmentCommand, *transientOutputMount, deploy.AppInvocationV1, bool, bool) (TransientContainerExecutionV1, error)
	runAdmitted   func(context.Context, string, *deploy.OperationLock, deploy.AppInvocationV1, TransientContainerExecutionV1, RunOptions) (bool, error)
}

// RunCurrentAppCommandV1 runs one state-v1 app command against the exact
// published generation and locked output catalog.
func RunCurrentAppCommandV1(ctx context.Context, input CurrentAppCommandRunInputV1) error {
	return runCurrentAppCommandV1(ctx, input, currentAppCommandRunBackendV1{
		acquire:  deploy.AcquireOperationLock,
		newStore: providerstore.NewStore,
		readState: func(operation *deploy.OperationLock) (deploy.StateV1, bool, error) {
			return operation.ReadStateV1()
		},
		loadCurrent:   ValidateCurrentBuild,
		planRuntime:   PlanCurrentRuntimeV1,
		matches:       CurrentBuildMatchesRuntimeV1,
		planCommand:   PlanCurrentAppCommandV1,
		prepareOutput: prepareOneShotOutput,
		abortOutput:   func(output *oneShotOutputSession) error { return output.abort() },
		publishOutput: func(output *oneShotOutputSession) error { return output.publish() },
		invocation:    CommandRuntimeInvocationV1,
		concurrency:   PlanLiveRunConcurrencyV1,
		newRunID: func(operation *deploy.OperationLock) (string, error) {
			return operation.AllocateAppRunIDV1()
		},
		acquireLease: func(operation *deploy.OperationLock, id string) (*deploy.QueueEntryLeaseV1, error) {
			return operation.AcquireLiveRunLeaseV1(id)
		},
		await:        AwaitLiveRunAdmissionWithNoticeV1,
		runPublished: RunPublishedRuntimeContainerV1,
		execution:    PlanAppContainerExecutionV1,
		runAdmitted:  RunAdmittedAppContainerV1,
	})
}

func runCurrentAppCommandV1(ctx context.Context, input CurrentAppCommandRunInputV1, backend currentAppCommandRunBackendV1) (err error) {
	if ctx == nil {
		return fmt.Errorf("run current app command requires a context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if input.DeploymentDir == "" {
		return fmt.Errorf("run current app command requires a deployment directory")
	}
	if len(input.Arguments) == 0 {
		return fmt.Errorf("run current app command requires command arguments")
	}
	if backend.acquire == nil || backend.newStore == nil || backend.readState == nil || backend.loadCurrent == nil || backend.planRuntime == nil || backend.matches == nil || backend.planCommand == nil || backend.prepareOutput == nil || backend.abortOutput == nil || backend.publishOutput == nil || backend.invocation == nil || backend.concurrency == nil || backend.newRunID == nil || backend.acquireLease == nil || backend.await == nil || backend.runPublished == nil || backend.execution == nil || backend.runAdmitted == nil {
		return fmt.Errorf("run current app command requires a complete backend")
	}
	dir, err := filepath.Abs(input.DeploymentDir)
	if err != nil {
		return fmt.Errorf("resolve current app command deployment directory: %w", err)
	}
	operation, err := backend.acquire(ctx, dir)
	if err != nil {
		return err
	}
	defer func() {
		if unlockErr := operation.Unlock(); err == nil && unlockErr != nil {
			err = unlockErr
		}
	}()
	store, err := backend.newStore(dir)
	if err != nil {
		return err
	}
	state, found, err := backend.readState(operation)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("runtime state is missing; run `reploy stage` or `reploy install`")
	}
	if input.DeployedOnly && state.Deployment == nil {
		return fmt.Errorf("deployed-only app commands require an installed deployment")
	}
	kind := mappedApplicationCommandV1
	if input.DeployedOnly {
		kind = mappedDeployedCommandV1
	}
	document, err := unmappedRuntimeDocumentForEntryV1(state, kind)
	if err != nil {
		return fmt.Errorf("runtime blueprint: %w", err)
	}
	if input.RunIDFile != "" {
		if err := deploy.CheckRunIDFileTargetV1(input.RunIDFile); err != nil {
			return err
		}
	}
	current, found, err := backend.loadCurrent(ctx, operation, store, document.Environment.ID, dir)
	if err != nil {
		return fmt.Errorf("runtime current build: %w", err)
	}
	if !found {
		return fmt.Errorf("%s", currentBuildRecoveryMessageV1(state, "runtime build is missing"))
	}
	planned, err := backend.planRuntime(CurrentRuntimePlanInputV1{DeploymentDir: dir, Current: current, Runtime: input.Runtime})
	if err != nil {
		return err
	}
	matched, err := backend.matches(current, planned.Docker)
	if err != nil {
		return fmt.Errorf("runtime current-build check: %w", err)
	}
	if !matched {
		return fmt.Errorf("%s", currentBuildRecoveryMessageV1(state, "runtime build is missing or stale"))
	}
	if _, err := preparePrivateWorkloadEnvironmentV1(dir); err != nil {
		return fmt.Errorf("prepare private workload environment: %w", err)
	}
	command, err := backend.planCommand(planned, current.Lock.Catalog, input.Arguments, input.DeployedOnly)
	if err != nil {
		return err
	}
	commandDockerPlan, err := effectiveCommandDockerPlanV1(planned.Document, planned.Docker, command.Name)
	if err != nil {
		return err
	}
	output, err := backend.prepareOutput(input.OutputDir, input.OutputFile, planned.Docker.Sandbox.RuntimeUser)
	if err != nil {
		return err
	}
	if output == nil {
		return fmt.Errorf("prepare current app command output returned no session")
	}
	abort := func(cause error) error {
		if cleanupErr := backend.abortOutput(output); cleanupErr != nil {
			return fmt.Errorf("%w; output cleanup failed: %v", cause, cleanupErr)
		}
		return cause
	}
	invocation, err := backend.invocation(commandDockerPlan, command.Name, output.mount)
	if err != nil {
		return abort(err)
	}
	concurrency, err := backend.concurrency(planned.Document, commandDockerPlan, output.mount)
	if err != nil {
		return abort(err)
	}
	runID, err := backend.newRunID(operation)
	if err != nil {
		return abort(err)
	}
	lease, err := backend.acquireLease(operation, runID)
	if err != nil {
		return abort(fmt.Errorf("acquire app-command queue ownership: %w", err))
	}
	// Live ownership that outlives this command keeps its lease file.
	retained := false
	defer func() {
		release := lease.Release
		if retained {
			release = lease.Close
		}
		if leaseErr := release(); leaseErr != nil {
			err = errors.Join(err, fmt.Errorf("release app-command queue ownership: %w", leaseErr))
		}
	}()
	owner, err := operation.AdmitAppInvocationV1(deploy.AppInvocationV1{
		RunID: runID, CommandName: command.Name, Environment: document.Environment.ID,
		GenerationReference: current.Generation.Reference, BuildIdentity: string(current.Generation.BuildLockDigest),
	})
	if err != nil {
		return abort(err)
	}
	cancel := func(reason string, cause error) error {
		kept, err := cancelAppRunBeforeCreateV1(operation, runID, reason, input.RunOptions.Stderr, cause)
		retained = retained || kept
		return err
	}
	if input.RunIDFile != "" {
		if err := operation.PublishAppRunIDFileV1(input.RunIDFile, runID); err != nil {
			return abort(cancel(deploy.AppRunReasonIDFilePublicationFailedV1, err))
		}
	}
	candidate := deploy.LiveRunV1{
		ID: runID, Kind: deploy.LiveRunKindAppV1, Name: command.Name,
		GenerationReference: current.Generation.Reference,
		Exclusive:           !concurrency.AllowsOverlap,
		WritableMount:       concurrency.WritableMount,
		WritablePaths:       concurrency.WritablePaths,
	}
	operation, err = backend.await(ctx, dir, operation, candidate, input.Wait, input.RunOptions.Stderr)
	if err != nil {
		reason := "canceled-before-create"
		if errors.Is(err, deploy.ErrLiveRunConflict) {
			reason = "admission-conflict"
			err = liveRunConflictErrorV1(document.Environment.AllowConcurrent, concurrency.WritableMount)
		}
		// Admission released the lock. If the deployment is busy again, keep the
		// owner: the next command that changes it retires this unstarted run.
		relock, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		var lockErr error
		if operation, lockErr = backend.acquire(relock, dir); lockErr != nil {
			retained = true
			return abort(err)
		}
		return abort(cancel(reason, err))
	}
	runOptions := input.RunOptions
	interactive := runOptions.Stdin != nil
	tty := interactive && input.TTY
	// Preserve terminal file descriptors and control sequences for interactive apps.
	if !tty {
		phase, color := stagingOutputPhase, stagingOutputColor
		if state.Deployment != nil {
			phase, color = deployedOutputPhase, deployedOutputColor
		}
		label := deploymentOutputLabel(phase, document.Environment.ID)
		runOptions.Stdout = newDeploymentOutputWriter(runOptions.Stdout, label, color)
		runOptions.Stderr = newDeploymentOutputWriter(runOptions.Stderr, label, color)
	}
	runOptions.Context = ctx
	runOptions.gracefulCancellation = command.Native
	published := PublishedRuntimeContainerInput{
		Operation: operation, Store: store, Environment: document.Environment.ID,
		DeploymentDir: dir, DockerPlan: planned.Docker, Invocation: invocation,
	}
	var commandRunErr error
	callbackEntered := false
	runErr := backend.runPublished(ctx, published, func(runCtx context.Context, gated CurrentBuild) error {
		callbackEntered = true
		if gated.Generation.Reference != candidate.GenerationReference {
			return cancel("generation-changed", fmt.Errorf(
				"deployment generation changed while live run %q was waiting; retry the command", runID,
			))
		}
		execution, err := backend.execution(commandDockerPlan, command, output.mount, owner, interactive, tty)
		if err != nil {
			return cancel("canceled-before-create", err)
		}
		options := runOptions
		options.Context = runCtx
		retained, commandRunErr = backend.runAdmitted(runCtx, dir, operation, owner, execution, options)
		return commandRunErr
	})
	if runErr != nil {
		if !callbackEntered {
			runErr = cancel("canceled-before-create", runErr)
		}
		if commandRunErr != nil {
			return abort(appCommandError(commandRunErr))
		}
		return abort(runErr)
	}
	if err := backend.publishOutput(output); err != nil {
		return fmt.Errorf("app command output: %w", err)
	}
	return nil
}
