package dockerdeploy

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/canonical"
	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/providers"
	"github.com/omry/reploy/internal/providers/registry"
	"github.com/omry/reploy/internal/providerstore"
)

func TestCurrentBuildMatchesExactCanonicalInputs(t *testing.T) {
	current, input := currentBuildReuseFixture(t)
	matched, err := CurrentBuildMatches(current, input)
	if err != nil || !matched {
		t.Fatalf("matched=%v error=%v", matched, err)
	}
}

func TestPortableToolSelectionMatchesCurrentBuildV1InvalidatesChangedClosure(t *testing.T) {
	fixture := newPreparedPythonGraphReuseFixture(t)
	current := buildLockAssemblyPortableToolsV1(
		t, fixture.store, fixture.request.Plan, fixture.request.NodeID,
	)
	requested := clonePortableToolPlanForReuseTestV1(current.Plan.PortableToolPlan)
	requested.Tools[0].SelectedClosureDigest = rendererDigest("f")

	matched, err := portableToolSelectionMatchesCurrentBuildV1(&current, &requested)
	if err != nil || matched {
		t.Fatalf("matched=%v error=%v", matched, err)
	}
	exact := current.Plan.PortableToolPlan
	matched, err = portableToolSelectionMatchesCurrentBuildV1(&current, &exact)
	if err != nil || !matched {
		t.Fatalf("exact selection matched=%v error=%v", matched, err)
	}
	matched, err = portableToolSelectionMatchesCurrentBuildV1(nil, &requested)
	if err != nil || matched {
		t.Fatalf("missing selection matched=%v error=%v", matched, err)
	}
	matched, err = portableToolSelectionMatchesCurrentBuildV1(&current, nil)
	if err != nil || matched {
		t.Fatalf("dropped selection matched=%v error=%v", matched, err)
	}
}

func TestPortableToolSelectionsMatchCurrentBuildV1IgnoresNonMaterializationMetadata(t *testing.T) {
	fixture := newPreparedPythonGraphReuseFixture(t)
	portableTools := buildLockAssemblyPortableToolsV1(
		t, fixture.store, fixture.request.Plan, fixture.request.NodeID,
	)
	current := portableTools.Plan.PortableToolPlan
	requested := buildLockAssemblyPortableToolsV1(
		t, fixture.store, fixture.request.Plan, fixture.request.NodeID,
	).Plan.PortableToolPlan
	payload := &requested.Tools[0].Responsibilities.Payloads[0]
	payload.Record.Value["entries"] = "2"
	digest, err := canonical.Sum("portable-tool-record", "portable-tool-record-v1", payload.Record.Value)
	if err != nil {
		t.Fatal(err)
	}
	payload.Reference.Digest = digest

	matched, err := portableToolSelectionsMatchCurrentBuildV1(current, requested)
	if err != nil || !matched {
		t.Fatalf("unchanged selected closure matched=%v error=%v", matched, err)
	}
}

func TestPortableToolSelectionsMatchCurrentBuildV1InvalidatesChangedReleaseProvenance(t *testing.T) {
	fixture := newPreparedPythonGraphReuseFixture(t)
	current := buildLockAssemblyPortableToolsV1(
		t, fixture.store, fixture.request.Plan, fixture.request.NodeID,
	).Plan.PortableToolPlan
	requested := clonePortableToolPlanForReuseTestV1(current)
	requested.Tools[0].Provenance.Revision += "0"

	matched, err := portableToolSelectionsMatchCurrentBuildV1(current, requested)
	if err != nil || matched {
		t.Fatalf("changed release provenance matched=%v error=%v", matched, err)
	}
	if current.Tools[0].SelectedClosureDigest != requested.Tools[0].SelectedClosureDigest {
		t.Fatal("test changed selected closure identity")
	}
}

func clonePortableToolPlanForReuseTestV1(plan providers.PortableToolPlanV1) providers.PortableToolPlanV1 {
	clone := plan
	clone.Tools = append([]providers.PortableToolPlanEntryV1{}, plan.Tools...)
	return clone
}

func TestRebindCurrentBuildLockV1UpdatesOnlyDesiredBlueprintIdentity(t *testing.T) {
	current, input := currentBuildReuseFixture(t)
	input.Document.Environment.ControlScript = "updated-control"
	current.State.Blueprint = testResolvedBlueprintV1(t, input.Document)

	matched, err := CurrentBuildMatches(current, input)
	if err != nil || !matched {
		t.Fatalf("matched=%v error=%v", matched, err)
	}
	rebound, err := rebindCurrentBuildLockV1(current, input.Document)
	if err != nil {
		t.Fatal(err)
	}
	want := current.Lock
	want.BlueprintDigest = testResolvedBlueprintDigestV1(t, input.Document)
	if !reflect.DeepEqual(rebound, want) {
		t.Fatalf("rebound lock changed validated build inputs:\n got: %#v\nwant: %#v", rebound, want)
	}
	if rebound.BlueprintDigest == current.Lock.BlueprintDigest {
		t.Fatal("runtime-only document update retained the obsolete blueprint digest")
	}
}

func TestSettingsOnlyUpdateReusesCurrentBuildAndRebindsBlueprintIdentity(t *testing.T) {
	current, input := currentBuildReuseFixture(t)
	basePlans, err := RuntimePlansV1(input.Document, input.DockerPlan)
	if err != nil {
		t.Fatal(err)
	}
	basePolicy, err := CompileRuntimePolicyFromLockV1(input.Document, current.Lock, basePlans)
	if err != nil {
		t.Fatal(err)
	}
	// Stage publishes the new resolved blueprint; build then compares against it.
	input.Document.Environment.Settings = &blueprint.EnvironmentSettings{
		RunHistory: &blueprint.RunHistorySettings{Limit: 7, MaxAgeSeconds: 30 * 24 * 60 * 60},
	}
	current.State.Blueprint = testResolvedBlueprintV1(t, input.Document)

	matched, err := CurrentBuildMatches(current, input)
	if err != nil || !matched {
		t.Fatalf("settings-only update matched=%v error=%v", matched, err)
	}
	plans, err := RuntimePlansV1(input.Document, input.DockerPlan)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plans, basePlans) {
		t.Fatal("settings entered runtime plans")
	}
	policy, err := CompileRuntimePolicyFromLockV1(input.Document, current.Lock, plans)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(policy, basePolicy) {
		t.Fatal("settings entered the runtime policy")
	}
	rebound, err := rebindCurrentBuildLockV1(current, input.Document)
	if err != nil {
		t.Fatal(err)
	}
	want := current.Lock
	want.BlueprintDigest = testResolvedBlueprintDigestV1(t, input.Document)
	if !reflect.DeepEqual(rebound, want) {
		t.Fatalf("settings rebind changed build inputs:\n got: %#v\nwant: %#v", rebound, want)
	}
	if rebound.BlueprintDigest == current.Lock.BlueprintDigest {
		t.Fatal("settings-only update retained the obsolete blueprint digest")
	}
	if rebound.FinalImage != current.Lock.FinalImage {
		t.Fatal("settings-only update changed the reused image identity")
	}
	decoded, err := blueprint.DecodeResolvedDocumentV1(current.State.Blueprint)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Environment.EffectiveRunHistory() != *input.Document.Environment.Settings.RunHistory {
		t.Fatalf("staged blueprint settings = %#v", decoded.Environment.Settings)
	}
}

// TestSettingsOnlyUpdateFlowsThroughStageBuildReuseAndInstall drives a
// settings-only blueprint change through the production stage, build
// preparation, reuse/rebind, publication and installed-publication entry
// points, using only fake image-reference backends.
func TestSettingsOnlyUpdateFlowsThroughStageBuildReuseAndInstall(t *testing.T) {
	dir := t.TempDir()
	current, input := currentBuildReuseFixtureAtDir(t, dir)
	// The fixture request is synthetic; derive a request that really matches
	// the document so build preparation accepts it.
	input.Document.Environment.Base.Image = "debian:bookworm-slim"
	if err := input.Document.Environment.RebuildProviderContributions(); err != nil {
		t.Fatal(err)
	}
	request, err := BuildResolvedRequestWithOverridesV1(input.Document, input.Overlay, input.PackageOverrides, "", current.State.Platform, []providers.ResolvedSourceInput{})
	if err != nil {
		t.Fatal(err)
	}
	input.ResolvedRequest = request
	current.Lock.ResolvedRequestDigest, err = providers.ResolvedRequestDigest(request, registry.ValidateResolvedRequestOwnersV1)
	if err != nil {
		t.Fatal(err)
	}
	current.Lock.BlueprintDigest = testResolvedBlueprintDigestV1(t, input.Document)
	current.State.Blueprint = testResolvedBlueprintV1(t, input.Document)
	store, err := providerstore.NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The compiled runtime policy differs from the fixture's placeholder, so
	// publish the matching validation record before sealing the lock.
	policyDigest, err := deploy.RuntimePolicyDigestV1(current.Lock.RuntimePolicy)
	if err != nil {
		t.Fatal(err)
	}
	current.Lock.ValidationRecord, err = deploy.PublishPrefixValidation(t.Context(), store, deploy.PrefixValidationV1{
		Schema: deploy.PrefixValidationSchemaV1, SubjectRootFS: current.Lock.FinalImage.RootFSSubject,
		Profiles: []providers.ValidationEvidence{}, RuntimePolicy: policyDigest,
		ExposedOutputs: []providers.ExecutableEvidence{},
	})
	if err != nil {
		t.Fatal(err)
	}
	refreshCurrentBuildReuseGeneration(t, &current)
	current.Generation.Reference = fixedPublicationReferences(t, dir, 0x70).Generation
	current.State.Current = &current.Generation
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = operation.Unlock() })
	lockDigest, err := operation.PublishBuildLock(current.Lock, registry.ValidateRequirementProfileV1)
	if err != nil {
		t.Fatal(err)
	}
	if lockDigest != current.Generation.BuildLockDigest {
		t.Fatal("fixture generation does not name the published lock")
	}
	if err := operation.CommitStateV1(nil, current.State); err != nil {
		t.Fatal(err)
	}
	oldBlueprint := current.State.Blueprint
	if err := operation.Unlock(); err != nil {
		t.Fatal(err)
	}

	// Queue an app-command waiter before the settings change. It runs the
	// production runtime match against the real, still-matching state and parks
	// behind an active exclusive run; the settings-only restage, rebind and
	// publication all happen while it waits.
	blocker := liveRunAdmissionFixtureV1("run-0000000000000001", true)
	blocker.GenerationReference = current.Generation.Reference
	blockerOperation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	holdLiveRunLeaseV1(t, blockerOperation, blocker.ID)
	if _, err := blockerOperation.AdmitLiveRunV1(blocker, false); err != nil {
		t.Fatal(err)
	}
	if err := blockerOperation.Unlock(); err != nil {
		t.Fatal(err)
	}
	waiterOrder := []string{}
	plannedDocument, err := blueprint.DecodeResolvedDocumentV1(current.State.Blueprint)
	if err != nil {
		t.Fatal(err)
	}
	waiter := currentAppCommandRunTestBackend(t, dir, current, CurrentRuntimePlanV1{Document: plannedDocument, Docker: input.DockerPlan}, &waiterOrder)
	waiter.newRunID = func(*deploy.OperationLock) (string, error) { return "run-0000000000000002", nil }
	waitStarted := make(chan struct{}, 1)
	continueWait := make(chan struct{})
	waiter.await = func(ctx context.Context, gotDir string, operation *deploy.OperationLock, candidate deploy.LiveRunV1, wait bool, notice io.Writer) (*deploy.OperationLock, error) {
		if !wait || candidate.GenerationReference != current.Generation.Reference {
			t.Errorf("waiter admission wait=%t generation=%q", wait, candidate.GenerationReference)
		}
		return awaitLiveRunAdmissionV1(ctx, gotDir, operation, candidate, wait, notice, liveRunAdmissionBackendV1{
			acquire: deploy.AcquireOperationLock,
			wait: func(ctx context.Context) error {
				select {
				case waitStarted <- struct{}{}:
				default:
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-continueWait:
					return nil
				}
			},
		})
	}
	// The fixture blueprint declares no app command, so the real gate would
	// reject any command plan as absent from the lock. Use the production
	// invocation builder for the shell plan, which every policy contains, so the
	// gate's real checks run.
	waiter.invocation = func(plan DockerExecutionPlan, _ string, _ *transientOutputMount) (RuntimeInvocationV1, error) {
		return ShellRuntimeInvocationV1(plan)
	}
	waiter.newStore = func(string) (providerstore.Store, error) { return store, nil }
	waiter.readState = func(operation *deploy.OperationLock) (deploy.StateV1, bool, error) {
		return operation.ReadStateV1()
	}
	waiter.loadCurrent = func(ctx context.Context, operation *deploy.OperationLock, _ providerstore.Store, environment string, deploymentDir string) (CurrentBuild, bool, error) {
		return LoadRecordedCurrentBuildV1(ctx, operation, store, environment, deploymentDir)
	}
	waiter.matches = CurrentBuildMatchesRuntimeV1
	// The production final gate, with the recorded-current loader as its only
	// seam (the default loader inspects the Docker engine).
	waiter.runPublished = func(ctx context.Context, gate PublishedRuntimeContainerInput, run PublishedRuntimeContainerRunnerV1) error {
		waiterOrder = append(waiterOrder, "final gate")
		return runPublishedRuntimeContainerV1(ctx, gate, LoadRecordedCurrentBuildV1, run)
	}
	// Execution must never start. The stubs record the call and fail instead of
	// calling t.Fatalf from the waiter goroutine.
	var unexpectedExecution atomic.Int32
	waiter.execution = func(DockerExecutionPlan, ResolvedEnvironmentCommand, *transientOutputMount, deploy.AppInvocationV1, bool, bool) (TransientContainerExecutionV1, error) {
		unexpectedExecution.Add(1)
		return TransientContainerExecutionV1{}, errors.New("unexpected execution of an old-generation waiter")
	}
	waiter.runAdmitted = func(context.Context, string, *deploy.OperationLock, deploy.AppInvocationV1, TransientContainerExecutionV1, RunOptions) (bool, error) {
		unexpectedExecution.Add(1)
		return false, errors.New("unexpected admitted run of an old-generation waiter")
	}
	waiterDone := make(chan error, 1)
	go func() {
		// Always signal completion, even if a fixture exits the goroutine.
		result := errors.New("waiter goroutine exited without returning")
		defer func() { waiterDone <- result }()
		result = runCurrentAppCommandV1(t.Context(), CurrentAppCommandRunInputV1{
			DeploymentDir: dir, Arguments: []string{"export"}, Wait: true,
		}, waiter)
	}()
	const waiterTimeout = 30 * time.Second
	select {
	case <-waitStarted:
	case err := <-waiterDone:
		t.Fatalf("waiter returned before waiting: %v", err)
	case <-time.After(waiterTimeout):
		t.Fatal("waiter never started waiting")
	}

	// Stage: the real entry point publishes the new settings into state.
	settings := &blueprint.EnvironmentSettings{
		RunHistory: &blueprint.RunHistorySettings{Limit: 7, MaxAgeSeconds: 30 * 24 * 60 * 60},
	}
	desired := input.Document
	desired.Environment.Settings = settings
	if _, err := StageDesiredStateV1(t.Context(), DesiredStateStageInputV1{DeploymentDir: dir, Document: desired}); err != nil {
		t.Fatal(err)
	}
	operation, err = deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = operation.Unlock() })
	staged, found, err := operation.ReadStateV1()
	if err != nil || !found {
		t.Fatalf("staged state found=%v error=%v", found, err)
	}
	if staged.Blueprint == oldBlueprint || staged.Current == nil || !reflect.DeepEqual(*staged.Current, current.Generation) {
		t.Fatal("stage did not change only the staged blueprint")
	}
	stagedDocument, err := blueprint.DecodeResolvedDocumentV1(staged.Blueprint)
	if err != nil {
		t.Fatal(err)
	}
	if stagedDocument.Environment.EffectiveRunHistory() != *settings.RunHistory {
		t.Fatalf("staged settings = %#v", stagedDocument.Environment.Settings)
	}

	if err := operation.Unlock(); err != nil {
		t.Fatal(err)
	}

	// Build and install: runProviderInstallV1 owns the locks and sequencing.
	// The source build uses the production request loader, recorded-current
	// validation, reuse check and rebind; only Docker/registry/host operations
	// are fakes.
	destinationDir := t.TempDir()
	selected := SelectedProviderBase{Descriptor: current.Lock.Base}
	prepareBackend := providerBuildPreparationBackend{
		recover:         RecoverPendingPublication,
		load:            LoadBuildRequestWithPackageOverridesV1,
		validateCurrent: LoadRecordedCurrentBuildV1,
		lockedSources:   buildLockSelectedSourcesV1,
		matches:         CurrentBuildMatches,
		cacheAvailable:  providerBuildCacheAvailable,
		selectCachedBase: func(context.Context, providers.ResolvedRequestV1, deploy.ImageDescriptor) (SelectedProviderBase, bool, error) {
			return selected, true, nil
		},
		selectBase: func(context.Context, providers.ResolvedRequestV1) (SelectedProviderBase, error) {
			t.Fatal("settings-only update re-selected the base image")
			return SelectedProviderBase{}, nil
		},
		loadVerifier: func(blueprint.Platform) (deploy.ApplicationStartupVerifierV1, error) {
			return input.StartupVerifier, nil
		},
		realizeBase: func(context.Context, providerstore.Store, SelectedProviderBase) (PreparedProviderBase, error) {
			t.Fatal("settings-only update rebuilt or realized the base image")
			return PreparedProviderBase{}, nil
		},
	}
	var created []publicationReferenceCall
	var republished bool
	var publishedBuild CurrentBuild
	noop := func(context.Context, providers.RealizedImageV1, EnvironmentImageReferences, EnvironmentReferenceKind, string, string) error {
		return nil
	}
	sourceReferences := fixedPublicationReferences(t, dir, 0x71)
	backend := providerInstallRunBackend{
		acquire:  deploy.AcquireOperationLock,
		release:  func(lock *deploy.OperationLock) error { return lock.Unlock() },
		newStore: providerstore.NewStore,
		buildSource: func(ctx context.Context, in LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
			// The production runner derives package overrides, base image, source
			// inputs, validation inputs and the Docker plan from the staged state;
			// only the preparation and execution engines are seams.
			var preparation LockedProviderBuildPreparationV1
			result, err := runLockedProviderBuildV1(ctx, in, providerBuildRunBackend{
				prepare: func(ctx context.Context, preparationInput LockedProviderBuildPreparationInputV1) (LockedProviderBuildPreparationV1, error) {
					var err error
					preparation, err = prepareLockedProviderBuildV1(ctx, preparationInput, prepareBackend)
					return preparation, err
				},
				execute: func(ctx context.Context, executionInput LockedProviderBuildExecutionInputV1) (LockedProviderBuildExecutionResultV1, error) {
					return executeLockedProviderBuildV1(ctx, executionInput, providerBuildExecutionBackend{
						publishBuild: func(ctx context.Context, operation *deploy.OperationLock, store providerstore.Store, in BuildPublicationInput) (deploy.StateV1, error) {
							republished = true
							return publishBuild(ctx, operation, store, in, buildPublicationBackend{
								newReferences: func(string, string) (EnvironmentImageReferences, error) { return sourceReferences, nil },
								createReference: func(_ context.Context, image providers.RealizedImageV1, _ EnvironmentImageReferences, kind EnvironmentReferenceKind, _, _ string) error {
									created = append(created, publicationReferenceCall{image: image, kind: kind})
									return nil
								},
								removeReference: noop,
							})
						},
					})
				},
			})
			if err != nil {
				return LockedProviderBuildExecutionResultV1{}, err
			}
			if !preparation.Reused || preparation.PublicationLock == nil || preparation.PreparedBase != nil {
				t.Fatalf("settings-only update was not reused: %#v", preparation)
			}
			if !result.Reused || !result.Republished {
				t.Fatalf("execution result = %#v", result)
			}
			if result.Lock.BlueprintDigest == current.Lock.BlueprintDigest {
				t.Fatal("published lock retained the obsolete blueprint digest")
			}
			wantLock := current.Lock
			wantLock.BlueprintDigest = result.Lock.BlueprintDigest
			if !reflect.DeepEqual(result.Lock, wantLock) {
				t.Fatal("settings-only publication changed build inputs or image identity")
			}
			if result.State.Current == nil || result.State.Current.BuildLockDigest == current.Generation.BuildLockDigest ||
				result.State.Current.ImageDigest != current.Generation.ImageDigest ||
				result.State.Blueprint != staged.Blueprint {
				t.Fatalf("published state = %#v", result.State)
			}
			publishedBuild = CurrentBuild{State: result.State, Generation: *result.State.Current, Lock: result.Lock}
			return result, nil
		},
		prepareAccount: providerInstallRunPrepareAccountFixture,
		newReferences: func(string, string) (EnvironmentImageReferences, error) {
			return fixedPublicationReferences(t, destinationDir, 0x72), nil
		},
		planInstallation: func(_ context.Context, in providerInstallPlanningV1) (providerInstallationPlanV1, error) {
			return providerInstallRunPlanFixture(destinationDir, in.References), nil
		},
		inspectHostTools: func(context.Context, installBackend) (providerInstallHostToolsV1, error) {
			return providerInstallHostToolsV1{DockerPath: "/usr/bin/docker", SystemctlPath: "/usr/bin/systemctl"}, nil
		},
		prepareDestination: func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
			return preparedProviderInstallFilesV1{Files: []preparedProviderInstallFileV1{}}, nil
		},
		stopDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error { return nil },
		publish: func(ctx context.Context, source, destination *deploy.OperationLock, sourceStore, destinationStore providerstore.Store, in InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
			return publishInstalledBuildV1(ctx, source, destination, sourceStore, destinationStore, in, installedBuildPublicationBackend{
				transferClosure: transferInstalledBuildClosure, createReference: noop, removeReference: noop,
			})
		},
		publishFiles:        func(preparedProviderInstallFilesV1) error { return nil },
		activateDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error { return nil },
		markReady: func(lock *deploy.OperationLock, installation deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
			return lock.MarkInstallationReadyV1(installation)
		},
		startDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error { return nil },
	}
	if _, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: dir, DestinationDeploymentDir: destinationDir,
		Runtime: StagedProviderBuildRuntimeV1{Host: blueprint.HostLinux, UID: 1000, GID: 1000},
		Install: providerInstallOptionsV1{Start: false},
	}, providerInstallAdmissionTestBackend(backend, nil)); err != nil {
		t.Fatal(err)
	}
	if !republished || len(created) == 0 {
		t.Fatal("settings-only update did not republish the reused image")
	}
	for _, call := range created {
		if call.image != current.Lock.FinalImage {
			t.Fatal("settings-only update published a different image")
		}
	}

	// Finish the queued waiter: the settings-only generation is published, so
	// promoting it must produce a retry before the workload starts.
	if publishedBuild.Generation.Reference == "" || publishedBuild.Generation.Reference == current.Generation.Reference {
		t.Fatal("settings-only update did not publish a new generation reference")
	}
	promoter, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, removed, err := promoter.RemoveLiveRunV1(blocker.ID); err != nil || !removed {
		t.Fatalf("remove blocker = %t, %v", removed, err)
	}
	if err := promoter.Unlock(); err != nil {
		t.Fatal(err)
	}
	close(continueWait)
	var retryErr error
	select {
	case retryErr = <-waiterDone:
	case <-time.After(waiterTimeout):
		t.Fatal("waiter did not finish after promotion")
	}
	if unexpectedExecution.Load() != 0 {
		t.Fatalf("old-generation waiter started execution %d time(s)", unexpectedExecution.Load())
	}
	if retryErr == nil || !strings.Contains(retryErr.Error(), "generation changed") || !strings.Contains(retryErr.Error(), "retry") {
		t.Fatalf("old-generation waiter error = %v", retryErr)
	}
	if containsRuntimeObservationStep(waiterOrder, "execution", "run admitted", "publish output") {
		t.Fatalf("old-generation waiter reached the workload: %v", waiterOrder)
	}

	// Read the installed destination back and check settings and lineage.
	destinationOperation, err := deploy.AcquireOperationLock(t.Context(), destinationDir)
	if err != nil {
		t.Fatal(err)
	}
	defer destinationOperation.Unlock()
	installed, found, err := destinationOperation.ReadStateV1()
	if err != nil || !found || installed.Deployment == nil || installed.Current == nil {
		t.Fatalf("installed state found=%v error=%v state=%#v", found, err, installed)
	}
	if installed.Blueprint != staged.Blueprint {
		t.Fatal("installed blueprint differs from the staged blueprint")
	}
	installedDocument, err := blueprint.DecodeResolvedDocumentV1(installed.Blueprint)
	if err != nil {
		t.Fatal(err)
	}
	if installedDocument.Environment.EffectiveRunHistory() != *settings.RunHistory {
		t.Fatalf("installed settings = %#v", installedDocument.Environment.Settings)
	}
	installedLock, lockFound, err := destinationOperation.ReadBuildLock(installed.Current.BuildLockDigest, registry.ValidateRequirementProfileV1)
	if err != nil || !lockFound {
		t.Fatalf("installed lock found=%v error=%v", lockFound, err)
	}
	stagedDigest, err := blueprint.ResolvedDocumentDigestV1(staged.Blueprint)
	if err != nil {
		t.Fatal(err)
	}
	if installedLock.BlueprintDigest != stagedDigest ||
		installedLock.BlueprintDigest == current.Lock.BlueprintDigest ||
		!reflect.DeepEqual(installedLock.Base, current.Lock.Base) ||
		installedLock.ResolvedRequestDigest != current.Lock.ResolvedRequestDigest ||
		installedLock.RuntimeLayer.Upstream != current.Lock.RuntimeLayer.Upstream {
		t.Fatal("installed build does not descend from the rebound source generation")
	}
}

func TestSettingsDoNotOverrideNonReuseBoundaries(t *testing.T) {
	for _, test := range currentBuildSemanticBoundaryCases(t) {
		t.Run(test.name, func(t *testing.T) {
			current, input := currentBuildReuseFixture(t)
			input.Document.Environment.Settings = &blueprint.EnvironmentSettings{
				RunHistory: &blueprint.RunHistorySettings{Limit: 7},
			}
			current.State.Blueprint = testResolvedBlueprintV1(t, input.Document)
			test.mutate(&current, &input)
			matched, err := CurrentBuildMatches(current, input)
			if err != nil || matched {
				t.Fatalf("settings update with a changed %s boundary matched=%v error=%v", test.name, matched, err)
			}
		})
	}
}

func TestRebindCurrentBuildLockV1PreservesPortableToolProvenance(t *testing.T) {
	current, desired := portableToolReuseBuildLocksV1(t)
	desired.Acquisitions[0].Outcome.Kind = providerstore.AcquisitionOutcomeNetwork
	desired.Acquisitions[0].Outcome.SuccessfulDeclaredLocator = "https://mirror.example/demo.tar"
	document, _ := testSelectedPlatformDocumentV1(t)
	rebound, err := rebindCurrentBuildLockV1(CurrentBuild{Lock: current}, document)
	if err != nil {
		t.Fatal(err)
	}
	if rebound.PortableTools == nil || !reflect.DeepEqual(rebound.PortableTools, current.PortableTools) ||
		reflect.DeepEqual(rebound.PortableTools, &desired) {
		t.Fatalf("rebound portable tools = %#v, want reused build provenance %#v", rebound.PortableTools, current.PortableTools)
	}
	desired.Releases[0].Manifest.Record.Value["aliases"] = []any{"mutated-desired"}
	if !reflect.DeepEqual(rebound.PortableTools.Releases[0].Manifest.Record.Value["aliases"], []any{}) {
		t.Fatal("desired portable-tool metadata leaked into reused build provenance")
	}
}

func portableToolReuseBuildLocksV1(t *testing.T) (deploy.BuildLockV1, providers.PortableToolLockV1) {
	t.Helper()
	fixture := newPreparedPythonGraphReuseFixture(t)
	current := fixture.lock
	portableTools := buildLockAssemblyPortableToolsV1(
		t, fixture.store, fixture.request.Plan, fixture.request.NodeID,
	)
	for _, node := range fixture.request.Plan.Nodes {
		if node.ID != "base" {
			continue
		}
		current.Base.AuthorReference, _ = node.Request.Value["image"].(string)
		var err error
		current.BasePlanDigest, err = providers.ProviderNodePlanDigest(node)
		if err != nil {
			t.Fatal(err)
		}
	}
	current.PortableTools = &portableTools
	if err := deploy.ValidateBuildLockV1(current, registry.ValidateRequirementProfileV1); err != nil {
		t.Fatal(err)
	}

	desired := providers.ClonePortableToolLockV1(portableTools)
	desired.Releases[0].Manifest.Record.Value["aliases"] = []any{"stable"}
	manifestDigest, err := canonical.Sum(
		"portable-tool-record",
		"portable-tool-record-v1",
		desired.Releases[0].Manifest.Record.Value,
	)
	if err != nil {
		t.Fatal(err)
	}
	desired.Releases[0].Manifest.Reference.Digest = manifestDigest
	desired.Plan.PortableToolPlan.Tools[0].Provenance.ManifestDigest = manifestDigest
	if err := providers.ValidatePortableToolLockV1(desired); err != nil {
		t.Fatal(err)
	}
	return current, desired
}

func TestCurrentBuildMatchesIgnoresDeploymentLocalState(t *testing.T) {
	current, input := currentBuildReuseFixture(t)
	current.State.Deployment = &deploy.DeploymentStateV1{
		Schema:       deploy.DeploymentStateSchemaV1,
		Installation: installedBuildPublicationInstallation(t.TempDir()),
	}
	matched, err := CurrentBuildMatches(current, input)
	if err != nil {
		t.Fatal(err)
	}
	if !matched {
		t.Fatal("deployment-local installation state invalidated the environment build")
	}
}

type currentBuildBoundaryCase struct {
	name   string
	mutate func(*CurrentBuild, *CurrentBuildReuseInput)
}

func currentBuildSemanticBoundaryCases(t *testing.T) []currentBuildBoundaryCase {
	t.Helper()
	return []currentBuildBoundaryCase{
		{name: "request", mutate: func(current *CurrentBuild, _ *CurrentBuildReuseInput) {
			current.Lock.ResolvedRequestDigest = rendererDigest("f")
			refreshCurrentBuildReuseGeneration(t, current)
		}},
		{name: "overlay", mutate: func(current *CurrentBuild, _ *CurrentBuildReuseInput) {
			current.Lock.Overlay = deploy.AddOverlayPackages(current.Lock.Overlay, []deploy.DirectPackageRequest{{
				Contribution: "application", Package: providers.CanonicalPackageRequest{Schema: "test-package-v1", Value: canonical.Object{}},
			}})
			refreshCurrentBuildReuseGeneration(t, current)
		}},
		{name: "package overrides", mutate: func(_ *CurrentBuild, input *CurrentBuildReuseInput) {
			input.PackageOverrides.Choices = []deploy.PackageOverrideIntentChoiceV1{{
				Provider: "python", Package: "demo", Kind: "version", Version: "2",
			}}
		}},
		{name: "base", mutate: func(_ *CurrentBuild, input *CurrentBuildReuseInput) {
			input.Base.ConfigDigest = rendererDigest("f")
			input.Base.ImmutableReference = string(input.Base.ConfigDigest)
		}},
		{name: "runtime policy", mutate: func(_ *CurrentBuild, input *CurrentBuildReuseInput) {
			input.DockerPlan.Mounts = []MountExecutionPlan{{
				Name: "alternate", Mode: blueprint.MountVolume, Target: "/mnt/alternate",
			}}
		}},
		{name: "startup verifier artifact", mutate: func(_ *CurrentBuild, input *CurrentBuildReuseInput) {
			input.StartupVerifier.Artifact = rendererDigest("a")
		}},
		{name: "container local account", mutate: func(_ *CurrentBuild, input *CurrentBuildReuseInput) {
			input.DockerPlan.Sandbox = testApplicationSandboxPlanV1(2000, 2000)
		}},
	}
}

func TestCurrentBuildMatchesInvalidatesEverySemanticBoundary(t *testing.T) {
	for _, test := range currentBuildSemanticBoundaryCases(t) {
		t.Run(test.name, func(t *testing.T) {
			current, input := currentBuildReuseFixture(t)
			test.mutate(&current, &input)
			matched, err := CurrentBuildMatches(current, input)
			if err != nil || matched {
				t.Fatalf("matched=%v error=%v", matched, err)
			}
		})
	}
}

func TestCurrentBuildMatchesRejectsOverlayRequestMismatch(t *testing.T) {
	current, input := currentBuildReuseFixture(t)
	input.ResolvedRequest.OverlayDigest = rendererDigest("f")
	matched, err := CurrentBuildMatches(current, input)
	if err == nil || !strings.Contains(err.Error(), "overlay") || matched {
		t.Fatalf("matched=%v error=%v", matched, err)
	}
}

func TestCurrentBuildMatchesTreatsChangedStateOverlayAsStale(t *testing.T) {
	current, input := currentBuildReuseFixture(t)
	current.State.Overlay = deploy.AddOverlayPackages(current.State.Overlay, []deploy.DirectPackageRequest{{
		Contribution: "application", Package: providers.CanonicalPackageRequest{Schema: "test-package-v1", Value: canonical.Object{}},
	}})
	matched, err := CurrentBuildMatches(current, input)
	if err != nil || matched {
		t.Fatalf("matched=%v error=%v", matched, err)
	}
}

func TestCurrentBuildMatchesTreatsChangedStateBlueprintAsStale(t *testing.T) {
	current, input := currentBuildReuseFixture(t)
	document, _ := testSelectedPlatformDocumentV1(t)
	document.Environment.ID = "changed"
	current.State.Blueprint = testResolvedBlueprintV1(t, document)
	matched, err := CurrentBuildMatches(current, input)
	if err != nil || matched {
		t.Fatalf("matched=%v error=%v", matched, err)
	}
}

func TestCurrentBuildMatchesTreatsChangedSelectedPlatformAsStale(t *testing.T) {
	current, input := currentBuildReuseFixture(t)
	arm64, err := blueprint.ParsePlatform("linux/arm64")
	if err != nil {
		t.Fatal(err)
	}
	document := input.Document
	document.Blueprint.Compatibility.Platforms = append(document.Blueprint.Compatibility.Platforms, arm64)
	current.State.Blueprint = testResolvedBlueprintV1(t, document)
	input.Document = document
	current.State.Platform = arm64
	matched, err := CurrentBuildMatches(current, input)
	if err != nil || matched {
		t.Fatalf("matched=%v error=%v", matched, err)
	}
}

func currentBuildReuseFixture(t *testing.T) (CurrentBuild, CurrentBuildReuseInput) {
	t.Helper()
	return currentBuildReuseFixtureAtDir(t, t.TempDir())
}

func currentBuildReuseFixtureAtDir(t *testing.T, dir string) (CurrentBuild, CurrentBuildReuseInput) {
	t.Helper()
	_, lock := publicationLockFixture(t, dir, "4", "5", "6")
	request := providerBaseResolvedRequest(t)
	overlay := deploy.EmptyRequestOverlayV1()
	overlayDigest, err := deploy.RequestOverlayDigestV1(overlay)
	if err != nil {
		t.Fatal(err)
	}
	request.OverlayDigest = overlayDigest
	lock.Overlay = overlay
	lock.Base.AuthorReference = "debian:bookworm-slim"
	document, _ := testSelectedPlatformDocumentV1(t)
	lock.BlueprintDigest = testResolvedBlueprintDigestV1(t, document)
	requestDigest, err := providers.ResolvedRequestDigest(request, registry.ValidateResolvedRequestOwnersV1)
	if err != nil {
		t.Fatal(err)
	}
	lock.ResolvedRequestDigest = requestDigest
	dockerPlan := DockerExecutionPlan{Sandbox: testApplicationSandboxPlanV1(1000, 1000)}
	plans, err := RuntimePlansV1(document, dockerPlan)
	if err != nil {
		t.Fatal(err)
	}
	lock.RuntimePolicy, err = CompileRuntimePolicyFromLockV1(document, lock, plans)
	if err != nil {
		t.Fatal(err)
	}
	input := CurrentBuildReuseInput{
		ResolvedRequest: request, Overlay: overlay, PackageOverrides: lock.PackageOverrides,
		Base: lock.Base, Document: document, DockerPlan: dockerPlan,
		StartupVerifier: lock.RuntimeLayer.Verifier,
	}
	lockDigest, err := deploy.BuildLockDigestV1(lock, registry.ValidateRequirementProfileV1)
	if err != nil {
		t.Fatal(err)
	}
	policyDigest, err := deploy.RuntimePolicyDigestV1(lock.RuntimePolicy)
	if err != nil {
		t.Fatal(err)
	}
	generation := deploy.EnvironmentGenerationState{
		Reference: "reploy/env/demo-deadbeef:g-current", ImageDigest: lock.FinalImage.Digest,
		RootFSSubject: lock.FinalImage.RootFSSubject, BuildLockDigest: lockDigest,
		Platform: lock.Platform, RuntimePolicyDigest: policyDigest,
	}
	state := deploy.StateV1{
		Schema: deploy.StateSchemaV1, Blueprint: testResolvedBlueprintV1(t, document),
		Platform: request.Platform, Overlay: overlay, Current: &generation,
	}
	current := CurrentBuild{State: state, Generation: generation, Lock: lock}
	return current, input
}

func refreshCurrentBuildReuseGeneration(t *testing.T, current *CurrentBuild) {
	t.Helper()
	lockDigest, err := deploy.BuildLockDigestV1(current.Lock, registry.ValidateRequirementProfileV1)
	if err != nil {
		t.Fatal(err)
	}
	policyDigest, err := deploy.RuntimePolicyDigestV1(current.Lock.RuntimePolicy)
	if err != nil {
		t.Fatal(err)
	}
	current.Generation.BuildLockDigest = lockDigest
	current.Generation.RuntimePolicyDigest = policyDigest
	current.State.Current = &current.Generation
	current.State.Overlay = current.Lock.Overlay
	if !reflect.DeepEqual(*current.State.Current, current.Generation) {
		t.Fatal("failed to refresh generation")
	}
}
