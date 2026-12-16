package dockerdeploy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/providerstore"
)

type providerInstallRunInputV1 struct {
	SourceDeploymentDir      string
	DestinationDeploymentDir string
	Runtime                  StagedProviderBuildRuntimeV1
	ControlMode              ControlAdmissionModeV1
	Install                  providerInstallOptionsV1
	RunOptions               RunOptions
	result                   *ProviderInstallResultV1
}

// ProviderInstallResultV1 describes what a completed install actually did.
// It is derived from the locked install plan and prior destination state.
type ProviderInstallResultV1 struct {
	State         deploy.StateV1
	Environment   string
	TargetDir     string
	ControlScript string
	Service       string
	Updated       bool
	ImageReused   bool
	Started       bool
	PathUpdates   []PathUpdateAction
	Warnings      []string
}

type providerInstallOptionsV1 struct {
	Scope                   InstallScope
	Service                 string
	PortOverrides           []PortOverride
	Replace                 []string
	Clean                   bool
	Start                   bool
	SystemUser              string
	SystemGroup             string
	SystemUID               uint32
	SystemGID               uint32
	SystemSupplementaryGIDs []uint32
}

type providerInstallPlanningV1 struct {
	SourceBuild CurrentBuild
	References  EnvironmentImageReferences
	Input       providerInstallRunInputV1
}

type providerInstallationPlanV1 struct {
	Installation          deploy.InstallationStateV1
	ServiceEngineEndpoint string
	ControlScript         string
	Document              blueprint.Document
	Docker                DockerExecutionPlan
	Rendered              DockerRenderedInputs
	PathUpdates           []PathUpdateAction
	PreservePaths         []string
	AfterInstall          LifecyclePlan
	Start                 LifecyclePlan
	Backend               installBackend
}

type lockedProviderInstallV1 struct {
	SourceOperation      *deploy.OperationLock
	DestinationOperation *deploy.OperationLock
	SourceStore          providerstore.Store
	DestinationStore     providerstore.Store
	SourceBuild          CurrentBuild
	InstallBuild         deploy.BuildLockV1
	Plan                 providerInstallationPlanV1
	References           EnvironmentImageReferences
	HostTools            providerInstallHostToolsV1
	Input                providerInstallRunInputV1
}

type providerInstallRunBackend struct {
	acquire              func(context.Context, string) (*deploy.OperationLock, error)
	release              func(*deploy.OperationLock) error
	readState            func(*deploy.OperationLock) (deploy.StateV1, bool, error)
	admit                func(context.Context, string, *deploy.OperationLock, ControlAdmissionInputV1) (AdmittedControlV1, error)
	complete             func(*deploy.OperationLock, string, *deploy.ControlLeaseV1) error
	newStore             func(string) (providerstore.Store, error)
	recoverDestination   func(context.Context, *deploy.OperationLock, providerstore.Store, string, string) (bool, error)
	buildSource          func(context.Context, LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error)
	prepareAccount       func(context.Context, blueprint.SystemAccount, providerstore.Store, CurrentBuild, providerInstallRunInputV1) (providerInstallRunInputV1, error)
	buildInstallRuntime  func(context.Context, providerstore.Store, CurrentBuild, DockerExecutionPlan, RunOptions) (installedRuntimeIdentityBuildV1, error)
	newReferences        func(string, string) (EnvironmentImageReferences, error)
	planInstallation     func(context.Context, providerInstallPlanningV1) (providerInstallationPlanV1, error)
	inspectHostTools     func(context.Context, installBackend) (providerInstallHostToolsV1, error)
	preflightDestination func(providerstore.Store, CurrentBuild, string) error
	ensureDestination    func(string) (bool, error)
	cleanupDestination   func(string) error
	prepareDestination   func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error)
	stopDestination      func(context.Context, lockedProviderInstallV1, deploy.StateV1) error
	publish              func(context.Context, *deploy.OperationLock, *deploy.OperationLock, providerstore.Store, providerstore.Store, InstalledBuildPublicationInputV1) (deploy.StateV1, error)
	publishFiles         func(preparedProviderInstallFilesV1) error
	activateDestination  func(context.Context, lockedProviderInstallV1, deploy.StateV1) error
	markReady            func(*deploy.OperationLock, deploy.InstallationStateV1) (deploy.StateV1, bool, error)
	startDestination     func(context.Context, lockedProviderInstallV1, deploy.StateV1) error
}

// runProviderInstallV1 owns the two-lock install sequence.
func runProviderInstallV1(
	ctx context.Context,
	input providerInstallRunInputV1,
	backend providerInstallRunBackend,
) (result deploy.StateV1, err error) {
	var historyWarning string
	defer func() {
		if err != nil {
			if historyWarning != "" {
				err = fmt.Errorf("%w; %s", err, historyWarning)
			}
			return
		}
		if historyWarning != "" && input.result == nil {
			output := input.RunOptions.Progress
			if output == nil {
				output = input.RunOptions.Stderr
			}
			writeProviderBuildProgress(output, "warning: %s", historyWarning)
		}
	}()
	if ctx == nil {
		return deploy.StateV1{}, fmt.Errorf("run provider install requires a context")
	}
	if err := ctx.Err(); err != nil {
		return deploy.StateV1{}, err
	}
	ctx = withGeneratedBuilderSession(ctx)
	input.RunOptions.Context = ctx
	if input.SourceDeploymentDir == "" {
		return deploy.StateV1{}, fmt.Errorf("run provider install requires a source deployment directory")
	}
	if input.ControlMode == "" {
		input.ControlMode = ControlAdmissionImmediateV1
	}
	if !validControlAdmissionModeV1(input.ControlMode) {
		return deploy.StateV1{}, fmt.Errorf("install control admission mode must be immediate, wait, drain, or force")
	}
	sourceDir, err := filepath.Abs(input.SourceDeploymentDir)
	if err != nil {
		return deploy.StateV1{}, fmt.Errorf("resolve provider install source: %w", err)
	}
	destinationDir := ""
	if input.DestinationDeploymentDir != "" {
		destinationDir, err = filepath.Abs(input.DestinationDeploymentDir)
		if err != nil {
			return deploy.StateV1{}, fmt.Errorf("resolve provider install destination: %w", err)
		}
		if installPathsOverlap(sourceDir, destinationDir) {
			return deploy.StateV1{}, fmt.Errorf("provider install source and destination must not overlap")
		}
	}
	if backend.acquire == nil || backend.release == nil || backend.readState == nil || backend.admit == nil || backend.complete == nil || backend.newStore == nil || backend.recoverDestination == nil || backend.buildSource == nil || backend.prepareAccount == nil || backend.buildInstallRuntime == nil || backend.newReferences == nil || backend.planInstallation == nil || backend.inspectHostTools == nil || backend.preflightDestination == nil || backend.ensureDestination == nil || backend.cleanupDestination == nil || backend.prepareDestination == nil || backend.stopDestination == nil || backend.publish == nil || backend.publishFiles == nil || backend.activateDestination == nil || backend.markReady == nil || backend.startDestination == nil {
		return deploy.StateV1{}, fmt.Errorf("run provider install requires a complete backend")
	}
	input.SourceDeploymentDir = sourceDir
	if destinationDir != "" {
		if err := preflightProviderInstallDestinationV1(destinationDir, ""); err != nil {
			return deploy.StateV1{}, err
		}
	}

	sourceOperation, err := backend.acquire(ctx, sourceDir)
	if err != nil {
		return deploy.StateV1{}, err
	}
	defer func() {
		if releaseErr := backend.release(sourceOperation); err == nil && releaseErr != nil {
			err = releaseErr
		}
	}()
	sourceState, found, err := sourceOperation.ReadStateV1()
	if err != nil {
		return deploy.StateV1{}, fmt.Errorf("read install source state %s: %w", filepath.Join(sourceDir, StateFileName), err)
	}
	if !found || sourceState.Deployment != nil || sourceState.TerminalRemoval {
		return deploy.StateV1{}, fmt.Errorf("install source %s must contain active staging state", filepath.Join(sourceDir, StateFileName))
	}
	sourceDocument, err := unmappedRuntimeDocumentV1(sourceState)
	if err != nil {
		return deploy.StateV1{}, fmt.Errorf("install source blueprint: %w", err)
	}
	if destinationDir == "" {
		destinationDir, err = resolveProviderInstallDestinationV1(sourceDocument, input)
		if err != nil {
			return deploy.StateV1{}, fmt.Errorf("resolve provider install destination: %w", err)
		}
		if installPathsOverlap(sourceDir, destinationDir) {
			return deploy.StateV1{}, fmt.Errorf("provider install source and destination must not overlap")
		}
	}
	input.DestinationDeploymentDir = destinationDir
	service, err := providerInstallServiceV1(sourceDocument.Environment.ID, input.Install.Service)
	if err != nil {
		return deploy.StateV1{}, err
	}
	if err := preflightProviderInstallDestinationV1(destinationDir, service); err != nil {
		return deploy.StateV1{}, err
	}
	sourceStore, err := backend.newStore(sourceDir)
	if err != nil {
		return deploy.StateV1{}, err
	}
	sourceStore = sourceStore.WithWorkspaceOwnerRestoration()
	defer func() {
		if ownerErr := sourceStore.RestoreWorkspaceOwners(); ownerErr != nil {
			err = errors.Join(err, fmt.Errorf("restore staged source workspace ownership: %w", ownerErr))
		}
	}()
	input.Runtime, err = privilegedSourceRuntimeV1(sourceOperation, sourceDir, input.Runtime)
	if err != nil {
		return deploy.StateV1{}, err
	}
	writeProviderBuildProgress(input.RunOptions.Progress, "preparing current staged environment")
	built, err := backend.buildSource(ctx, LockedProviderBuildRunInputV1{
		Operation: sourceOperation, Store: sourceStore, DeploymentDir: sourceDir,
		Runtime: input.Runtime, Automatic: true, RunOptions: input.RunOptions,
	})
	if err != nil {
		return deploy.StateV1{}, err
	}
	if built.State.Current == nil {
		return deploy.StateV1{}, fmt.Errorf("provider install source build did not publish a current generation")
	}
	if built.Lock.PortableRuntimeLayer == nil {
		if err := requireValidatedConsumerBoundaryV1(sourceOperation, "completed installed ownership transfer"); err != nil {
			return deploy.StateV1{}, err
		}
	} else if err := requireNoPendingValidatedBuildV1(sourceOperation); err != nil {
		return deploy.StateV1{}, err
	}
	sourceBuild := CurrentBuild{State: built.State, Generation: *built.State.Current, Lock: built.Lock}
	if !reflect.DeepEqual(sourceBuild.State.Blueprint, sourceState.Blueprint) {
		return deploy.StateV1{}, fmt.Errorf("install source blueprint changed after destination preflight")
	}
	document, err := unmappedRuntimeDocumentV1(sourceBuild.State)
	if err != nil {
		return deploy.StateV1{}, fmt.Errorf("provider install source blueprint: %w", err)
	}
	if built.Lock.PortableRuntimeLayer != nil {
		groups, _, err := applicationPortableRequirementGroupsV1(document)
		if err != nil {
			return deploy.StateV1{}, err
		}
		if len(groups) == 0 {
			return deploy.StateV1{}, fmt.Errorf("portable installed publication is not yet supported for an unconsumed application request")
		}
	}

	var destinationOperation *deploy.OperationLock
	var destinationStore providerstore.Store
	markerID := ""
	var controlLease *deploy.ControlLeaseV1
	destinationCleanupSafe := true
	releaseDestination := func() {
		if destinationOperation == nil {
			return
		}
		var releaseErr error
		if markerID == "" {
			releaseErr = backend.release(destinationOperation)
		} else {
			releaseErr = backend.complete(destinationOperation, markerID, controlLease)
		}
		if releaseErr != nil {
			err = errors.Join(err, releaseErr)
		} else {
			destinationCleanupSafe = true
		}
	}
	destinationExists, err := providerInstallDestinationExistsV1(destinationDir)
	if err != nil {
		return deploy.StateV1{}, err
	}
	if destinationExists {
		destinationOperation, err = backend.acquire(ctx, destinationDir)
		if err != nil {
			return deploy.StateV1{}, err
		}
		defer releaseDestination()
		destinationCleanupSafe = false
		destinationStore, err = backend.newStore(destinationDir)
		if err != nil {
			return deploy.StateV1{}, err
		}
		if err := validateProviderInstallDestinationServiceV1(destinationOperation, service); err != nil {
			return deploy.StateV1{}, err
		}
		if _, err := backend.recoverDestination(ctx, destinationOperation, destinationStore, document.Environment.ID, destinationDir); err != nil {
			return deploy.StateV1{}, fmt.Errorf("recover provider install destination: %w", err)
		}
		if err := validateProviderInstallDestinationServiceV1(destinationOperation, service); err != nil {
			return deploy.StateV1{}, err
		}
	}
	input, err = backend.prepareAccount(ctx, document.Environment.Install.System.Account, sourceStore, sourceBuild, input)
	if err != nil {
		return deploy.StateV1{}, fmt.Errorf("prepare provider installation account: %w", err)
	}
	references, err := backend.newReferences(document.Environment.ID, destinationDir)
	if err != nil {
		return deploy.StateV1{}, fmt.Errorf("plan provider installation image reference: %w", err)
	}
	if err := ValidateEnvironmentImageReferences(references, document.Environment.ID, destinationDir); err != nil {
		return deploy.StateV1{}, fmt.Errorf("plan provider installation image reference: %w", err)
	}
	plan, err := backend.planInstallation(ctx, providerInstallPlanningV1{SourceBuild: sourceBuild, References: references, Input: input})
	if err != nil {
		return deploy.StateV1{}, fmt.Errorf("plan provider installation: %w", err)
	}
	if err := validateProviderInstallationPlanV1(plan, references); err != nil {
		return deploy.StateV1{}, fmt.Errorf("plan provider installation: %w", err)
	}
	if plan.Installation.TargetDir != destinationDir {
		return deploy.StateV1{}, fmt.Errorf("provider install record does not name the destination deployment")
	}
	if plan.Installation.Status != deploy.InstallationStatusReady {
		return deploy.StateV1{}, fmt.Errorf("provider installation plan must describe a ready installation")
	}
	if err := ValidateRootRuntimeHostAuthorityV1(sourceBuild.Lock.RuntimePolicy, plan.Docker); err != nil {
		return deploy.StateV1{}, fmt.Errorf("validate installed root host authority: %w", err)
	}
	installBuild, err := backend.buildInstallRuntime(ctx, sourceStore, sourceBuild, plan.Docker, input.RunOptions)
	if err != nil {
		return deploy.StateV1{}, err
	}
	destinationPublished := false
	defer func() {
		if !installBuild.Adapted {
			return
		}
		if cleanupErr := RemoveBuiltImageCandidate(context.WithoutCancel(ctx), installBuild.Candidate); cleanupErr != nil {
			if destinationPublished {
				writeProviderBuildProgress(input.RunOptions.Progress, "warning: installation succeeded, but cleanup of a temporary runtime image is pending: %v", cleanupErr)
				return
			}
			err = errors.Join(err, fmt.Errorf("remove temporary installed runtime image: %w", cleanupErr))
		}
	}()
	if err := validateInstalledRuntimeIdentityBuildV1(installBuild, sourceBuild, plan.Docker); err != nil {
		return deploy.StateV1{}, err
	}
	hostTools, err := backend.inspectHostTools(ctx, plan.Backend)
	if err != nil {
		return deploy.StateV1{}, fmt.Errorf("inspect provider installation host tools: %w", err)
	}
	if err := backend.preflightDestination(sourceStore, sourceBuild, destinationDir); err != nil {
		return deploy.StateV1{}, fmt.Errorf("check install disk space before creating destination: %w", err)
	}
	destinationCreated, err := backend.ensureDestination(destinationDir)
	if err != nil {
		return deploy.StateV1{}, err
	}
	defer func() {
		if err != nil && destinationCreated && !destinationPublished && destinationCleanupSafe {
			err = errors.Join(err, backend.cleanupDestination(destinationDir))
		}
	}()
	configuring := plan.Installation
	configuring.Status = deploy.InstallationStatusConfiguring
	publicationInput := InstalledBuildPublicationInputV1{
		Environment: document.Environment.ID, SourceDeploymentDir: sourceDir,
		DestinationDeploymentDir: destinationDir, Source: sourceBuild, Build: installBuild.Lock,
		Installation: configuring, References: references,
	}
	if err := validateInstalledBuildSource(publicationInput); err != nil {
		return deploy.StateV1{}, err
	}

	if destinationOperation == nil {
		destinationOperation, err = backend.acquire(ctx, destinationDir)
		if err != nil {
			return deploy.StateV1{}, err
		}
		defer releaseDestination()
		destinationCleanupSafe = false
		destinationStore, err = backend.newStore(destinationDir)
		if err != nil {
			return deploy.StateV1{}, err
		}
		if err := validateProviderInstallDestinationServiceV1(destinationOperation, service); err != nil {
			return deploy.StateV1{}, err
		}
		if _, err := backend.recoverDestination(ctx, destinationOperation, destinationStore, document.Environment.ID, destinationDir); err != nil {
			return deploy.StateV1{}, fmt.Errorf("recover provider install destination: %w", err)
		}
	}
	if err := validateProviderInstallDestinationV1(destinationOperation, plan.Installation); err != nil {
		return deploy.StateV1{}, err
	}
	destinationState, destinationFound, err := backend.readState(destinationOperation)
	if err != nil {
		return deploy.StateV1{}, err
	}
	updated := destinationFound && destinationState.Deployment != nil
	if updated {
		writeProviderBuildProgress(input.RunOptions.Progress, "updating existing installation")
	} else {
		writeProviderBuildProgress(input.RunOptions.Progress, "planning new installation")
	}
	if input.result != nil {
		*input.result = ProviderInstallResultV1{
			Environment: document.Environment.ID, TargetDir: destinationDir,
			ControlScript: plan.ControlScript, Service: plan.Installation.Service,
			Updated: updated, Started: input.Install.Start,
			PathUpdates: append([]PathUpdateAction(nil), plan.PathUpdates...),
			Warnings:    append([]string(nil), plan.Docker.Sandbox.RuntimeUser.Warnings...),
		}
		if updated && destinationState.Current != nil {
			input.result.ImageReused = destinationState.Current.ImageDigest == installBuild.Lock.FinalImage.Digest
		}
	}
	destinationGeneration := providerInstallDestinationGenerationV1(destinationState, destinationFound, references.Generation)
	locked := lockedProviderInstallV1{
		SourceOperation: sourceOperation, DestinationOperation: destinationOperation,
		SourceStore: sourceStore, DestinationStore: destinationStore,
		SourceBuild: sourceBuild, InstallBuild: installBuild.Lock,
		Plan: plan, References: references, HostTools: hostTools, Input: input,
	}
	prepared, err := backend.prepareDestination(ctx, locked)
	if err != nil {
		return deploy.StateV1{}, err
	}
	defer func() { err = errors.Join(err, prepared.Cleanup()) }()
	admitted, err := backend.admit(ctx, destinationDir, destinationOperation, ControlAdmissionInputV1{
		Operation:              deploy.ControlOperationInstallV1,
		GenerationReference:    destinationGeneration,
		Mode:                   input.ControlMode,
		DockerPreflightTimeout: input.RunOptions.DockerPreflightTimeout,
		Notice:                 controlWaitNoticeWriterV1(input.RunOptions),
	})
	if err != nil {
		if errors.Is(err, deploy.ErrLiveRunConflict) {
			return deploy.StateV1{}, fmt.Errorf("%w; rerun with --wait to queue this install", err)
		}
		return deploy.StateV1{}, err
	}
	previousDestinationOperation := destinationOperation
	destinationOperation = admitted.Operation
	locked.DestinationOperation = destinationOperation
	markerID = admitted.Marker.ID
	controlLease = admitted.Lease
	if destinationOperation != previousDestinationOperation {
		waitingState, waitingFound, readErr := backend.readState(destinationOperation)
		if readErr != nil {
			return deploy.StateV1{}, readErr
		}
		if providerInstallDestinationGenerationV1(waitingState, waitingFound, references.Generation) != destinationGeneration {
			return deploy.StateV1{}, fmt.Errorf("destination generation changed while install was waiting; retry the command")
		}
		if waitingFound != destinationFound || !reflect.DeepEqual(waitingState, destinationState) {
			return deploy.StateV1{}, fmt.Errorf("destination state changed while install was waiting; retry the command")
		}
		if err := validateProviderInstallDestinationV1(destinationOperation, plan.Installation); err != nil {
			return deploy.StateV1{}, err
		}
	}
	if destinationFound && destinationState.Deployment != nil {
		writeProviderBuildProgress(input.RunOptions.Progress, "stopping existing service")
		if err := backend.stopDestination(ctx, locked, destinationState); err != nil {
			return deploy.StateV1{}, fmt.Errorf("stop existing installed workload before cutover: %w", err)
		}
	}
	writeProviderBuildProgress(input.RunOptions.Progress, "installing environment generation")
	published, err := backend.publish(ctx, sourceOperation, destinationOperation, sourceStore, destinationStore, publicationInput)
	if err != nil {
		return deploy.StateV1{}, err
	}
	destinationPublished = true
	writeProviderBuildProgress(input.RunOptions.Progress, "configuring installed environment")
	if err := backend.publishFiles(prepared); err != nil {
		return published, fmt.Errorf("installation was committed as configuring but installation configuration failed: %w; resolve the cause and rerun reploy install", err)
	}
	if err := backend.activateDestination(ctx, locked, published); err != nil {
		return published, fmt.Errorf("installation was committed as configuring but installation configuration failed: %w; resolve the cause and rerun reploy install", err)
	}
	ready, _, err := backend.markReady(destinationOperation, plan.Installation)
	if err != nil {
		return published, fmt.Errorf("host configuration succeeded but installation could not be marked ready: %w; rerun reploy install", err)
	}
	if pruneErr := pruneProviderInstallHistoryV1(destinationOperation); pruneErr != nil {
		historyWarning = runHistoryMaintenanceWarningV1(pruneErr)
		if input.result != nil {
			input.result.Warnings = append(input.result.Warnings, historyWarning)
		}
	}
	if input.Install.Start {
		writeProviderBuildProgress(input.RunOptions.Progress, "starting installed service")
		if plan.Backend == installBackendLinuxSystemd {
			if err := destinationOperation.Unlock(); err != nil {
				return ready, fmt.Errorf("release installation lock before system service startup: %w", err)
			}
			destinationOperation = nil
			locked.DestinationOperation = nil
			startErr := backend.startDestination(ctx, locked, ready)
			reacquireContext := context.WithoutCancel(ctx)
			destinationOperation, err = backend.acquire(reacquireContext, destinationDir)
			if err != nil {
				leaseErr := controlLease.Release()
				controlLease = nil
				markerID = ""
				return ready, errors.Join(startErr, fmt.Errorf("reacquire installation lock after system service startup: %w", err), leaseErr)
			}
			locked.DestinationOperation = destinationOperation
			if startErr != nil {
				return ready, fmt.Errorf("installation is ready but startup failed: %w; the installation remains in place for inspection", startErr)
			}
		} else if err := backend.startDestination(ctx, locked, ready); err != nil {
			return ready, fmt.Errorf("installation is ready but startup failed: %w; the installation remains in place for inspection", err)
		}
	}
	if input.result != nil {
		input.result.State = ready
	}
	return ready, nil
}

func providerInstallDestinationExistsV1(destinationDir string) (bool, error) {
	info, err := os.Lstat(destinationDir)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect provider install destination: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("install destination must be a real directory: %s", destinationDir)
	}
	return true, nil
}

func resolveProviderInstallDestinationV1(document blueprint.Document, input providerInstallRunInputV1) (string, error) {
	scope, err := ParseInstallScope(string(input.Install.Scope))
	if err != nil {
		return "", err
	}
	platform, err := installHostPlatformV1(input.Runtime.Host)
	if err != nil {
		return "", err
	}
	roots, err := installTargetRoots(platform.GOOS)
	if err != nil {
		return "", err
	}
	target, err := blueprint.ResolveInstallTarget(document.Environment.Install.Target, document.Environment.ID, blueprint.InstallTargetContext{
		Host: input.Runtime.Host, Scope: blueprint.InstallScope(scope),
		Paths: blueprint.HostPaths{
			Home: roots.UserHome, UserData: roots.UserData, LocalData: roots.UserLocalData,
			SystemData: roots.SystemData,
		},
		Variables: document.Environment.Vars,
	})
	if err != nil {
		return "", err
	}
	return filepath.Abs(target)
}

func providerInstallDestinationGenerationV1(state deploy.StateV1, found bool, incoming string) string {
	if found && state.Current != nil {
		return state.Current.Reference
	}
	return incoming
}

func validateProviderInstallDestinationV1(operation *deploy.OperationLock, installation deploy.InstallationStateV1) error {
	return validateProviderInstallDestinationServiceV1(operation, installation.Service)
}

func validateProviderInstallDestinationServiceV1(operation *deploy.OperationLock, service string) error {
	if operation == nil {
		return fmt.Errorf("validate provider install destination requires an operation lock")
	}
	state, found, err := operation.ReadStateV1()
	if err != nil {
		return err
	}
	if !found {
		return nil
	}
	if _, err := unmappedRuntimeDocumentV1(state); err != nil {
		return err
	}
	if state.Deployment == nil {
		return fmt.Errorf("destination contains a staging deployment; choose a different install target")
	}
	existing := state.Deployment.Installation.Service
	if existing != service {
		return fmt.Errorf("destination is already installed as service %q; uninstall it before installing as service %q", existing, service)
	}
	return nil
}
