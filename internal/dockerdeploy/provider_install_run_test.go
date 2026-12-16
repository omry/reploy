package dockerdeploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/providers"
	"github.com/omry/reploy/internal/providerstore"
)

func TestRunProviderInstallV1HoldsSourceBeforeDestinationAndReleasesInReverse(t *testing.T) {
	sourceDir := t.TempDir()
	destinationDir := t.TempDir()
	want, build := providerInstallRunBuildFixture(t, sourceDir)
	oldProbe := probeGeneratedImageBuilder
	selectionCalls := 0
	probeGeneratedImageBuilder = func(context.Context, RunOptions) (*generatedImageBuilder, error) {
		selectionCalls++
		return &generatedImageBuilder{endpoint: "unix:///provider-install.sock", engine: "Podman", mode: generatedPodmanAPI, serverVersion: "6.1.4", clientVersion: "29.8.1"}, nil
	}
	t.Cleanup(func() { probeGeneratedImageBuilder = oldProbe })
	order := []string{}
	locks := map[string]*deploy.OperationLock{}
	backend := providerInstallRunBackend{
		acquire: func(ctx context.Context, dir string) (*deploy.OperationLock, error) {
			if dir == sourceDir {
				order = append(order, "acquire-source")
			} else if dir == destinationDir {
				order = append(order, "acquire-destination")
			} else {
				t.Fatalf("unexpected lock directory %q", dir)
			}
			lock, err := deploy.AcquireOperationLock(ctx, dir)
			locks[dir] = lock
			return lock, err
		},
		release: func(lock *deploy.OperationLock) error {
			if lock == locks[destinationDir] {
				order = append(order, "release-destination")
			} else if lock == locks[sourceDir] {
				order = append(order, "release-source")
			} else {
				t.Fatal("released unknown lock")
			}
			return lock.Unlock()
		},
		newStore: providerstore.NewStore,
		recoverDestination: func(_ context.Context, operation *deploy.OperationLock, store providerstore.Store, environment string, dir string) (bool, error) {
			order = append(order, "recover-destination")
			if operation != locks[destinationDir] || store.Root() != filepath.Join(destinationDir, ".reploy", providerstore.StoreDirName) || environment != "demo" || dir != destinationDir {
				t.Fatalf("destination recovery input = %p / %q / %q / %q", operation, store.Root(), environment, dir)
			}
			return true, nil
		},
		newReferences: func(environment string, dir string) (EnvironmentImageReferences, error) {
			if environment != "demo" || dir != destinationDir {
				t.Fatalf("reference input = %q / %q", environment, dir)
			}
			return fixedPublicationReferences(t, destinationDir, 0x81), nil
		},
		buildSource: func(_ context.Context, input LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
			order = append(order, "build-source")
			if _, err := selectGeneratedImageBuilder(input.RunOptions.Context, input.RunOptions); err != nil {
				t.Fatalf("select source builder: %v", err)
			}
			if err := input.Operation.RequireHeld(); err != nil {
				t.Fatal(err)
			}
			if !input.Automatic {
				t.Fatal("staged install did not request exact-current build reuse")
			}
			if _, found := locks[destinationDir]; found {
				t.Fatal("destination lock was acquired before the source build")
			}
			return build, nil
		},
		prepareAccount: func(_ context.Context, account blueprint.SystemAccount, store providerstore.Store, gotBuild CurrentBuild, input providerInstallRunInputV1) (providerInstallRunInputV1, error) {
			order = append(order, "prepare-install-account")
			if err := locks[sourceDir].RequireHeld(); err != nil {
				t.Fatal(err)
			}
			if err := locks[destinationDir].RequireHeld(); err != nil {
				t.Fatal("destination was not validated before account preparation")
			}
			if account != (blueprint.SystemAccount{}) || store.Root() != filepath.Join(sourceDir, ".reploy", providerstore.StoreDirName) || !reflect.DeepEqual(gotBuild.State, build.State) {
				t.Fatalf("account preparation input = %#v / %s / %#v", account, store.Root(), gotBuild)
			}
			input.Install.SystemUser = "service"
			input.Install.SystemGroup = "service"
			input.Install.SystemUID = 991
			input.Install.SystemGID = 992
			return input, nil
		},
		buildInstallRuntime: func(_ context.Context, _ providerstore.Store, source CurrentBuild, plan DockerExecutionPlan, options RunOptions) (installedRuntimeIdentityBuildV1, error) {
			order = append(order, "build-install-runtime")
			if _, err := selectGeneratedImageBuilder(options.Context, options); err != nil {
				t.Fatalf("select installed-runtime builder: %v", err)
			}
			account, err := applicationLocalAccountV1(plan.Sandbox)
			if err != nil {
				return installedRuntimeIdentityBuildV1{}, err
			}
			if account != source.Lock.RuntimeLayer.Account {
				t.Fatalf("install account = %#v, source account = %#v", account, source.Lock.RuntimeLayer.Account)
			}
			return installedRuntimeIdentityBuildV1{Lock: source.Lock}, nil
		},
		planInstallation: func(_ context.Context, input providerInstallPlanningV1) (providerInstallationPlanV1, error) {
			order = append(order, "plan-installation")
			if err := locks[sourceDir].RequireHeld(); err != nil {
				t.Fatal(err)
			}
			if err := locks[destinationDir].RequireHeld(); err != nil {
				t.Fatal("destination lock was not held during installation planning")
			}
			if !reflect.DeepEqual(input.SourceBuild.State, build.State) {
				t.Fatalf("planned source build = %#v", input.SourceBuild)
			}
			if input.References != fixedPublicationReferences(t, destinationDir, 0x81) {
				t.Fatalf("planned references = %#v", input.References)
			}
			plan := providerInstallRunPlanFixture(destinationDir, input.References)
			plan.PathUpdates = []PathUpdateAction{{
				Name: "data", Kind: PathPreserveManagedBind,
				Target: filepath.Join(destinationDir, "data"),
			}}
			plan.Docker.Sandbox.RuntimeUser.Warnings = []string{"runtime identity warning"}
			return plan, nil
		},
		inspectHostTools: func(_ context.Context, backend installBackend) (providerInstallHostToolsV1, error) {
			order = append(order, "inspect-host-tools")
			if backend != installBackendLinuxSystemd {
				t.Fatalf("host tool backend = %q", backend)
			}
			return providerInstallHostToolsV1{DockerPath: "/usr/bin/docker", SystemctlPath: "/usr/bin/systemctl", IncludeDockerUnit: true}, nil
		},
		preflightDestination: func(store providerstore.Store, gotBuild CurrentBuild, dir string) error {
			order = append(order, "preflight-destination")
			if store.Root() != filepath.Join(sourceDir, ".reploy", providerstore.StoreDirName) || !reflect.DeepEqual(gotBuild.State, build.State) || dir != destinationDir {
				t.Fatalf("destination preflight input = %s / %#v / %s", store.Root(), gotBuild, dir)
			}
			return nil
		},
		prepareDestination: func(_ context.Context, input lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
			order = append(order, "prepare-destination")
			if err := input.SourceOperation.RequireHeld(); err != nil {
				t.Fatal(err)
			}
			if err := input.DestinationOperation.RequireHeld(); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(input.Plan.Installation, installedBuildPublicationInstallation(destinationDir)) {
				t.Fatalf("prepared installation = %#v", input.Plan.Installation)
			}
			if input.References != fixedPublicationReferences(t, destinationDir, 0x81) {
				t.Fatalf("prepared references = %#v", input.References)
			}
			if input.HostTools.DockerPath != "/usr/bin/docker" || !input.HostTools.IncludeDockerUnit {
				t.Fatalf("prepared host tools = %#v", input.HostTools)
			}
			temporary := filepath.Join(destinationDir, ".prepared-candidate")
			if err := os.WriteFile(temporary, []byte("candidate"), 0o600); err != nil {
				t.Fatal(err)
			}
			return preparedProviderInstallFilesV1{Files: []preparedProviderInstallFileV1{{TemporaryPath: temporary}}}, nil
		},
		publish: func(_ context.Context, source *deploy.OperationLock, destination *deploy.OperationLock, _ providerstore.Store, _ providerstore.Store, input InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
			order = append(order, "publish")
			if err := source.RequireHeld(); err != nil {
				t.Fatal(err)
			}
			if err := destination.RequireHeld(); err != nil {
				t.Fatal(err)
			}
			configuring := installedBuildPublicationInstallation(destinationDir)
			configuring.Status = deploy.InstallationStatusConfiguring
			if input.Environment != "demo" || !reflect.DeepEqual(input.Source.State, build.State) || input.References != fixedPublicationReferences(t, destinationDir, 0x81) || !reflect.DeepEqual(input.Installation, configuring) {
				t.Fatalf("publication input = %#v", input)
			}
			published := want
			deployment := *want.Deployment
			published.Deployment = &deployment
			published.Deployment.Installation.Status = deploy.InstallationStatusConfiguring
			return published, nil
		},
		publishFiles: func(prepared preparedProviderInstallFilesV1) error {
			order = append(order, "publish-files")
			if len(prepared.Files) != 1 {
				t.Fatalf("prepared files = %#v", prepared.Files)
			}
			return nil
		},
		activateDestination: func(_ context.Context, _ lockedProviderInstallV1, published deploy.StateV1) error {
			order = append(order, "activate-destination")
			if published.Deployment == nil || published.Deployment.Installation.Status != deploy.InstallationStatusConfiguring {
				t.Fatalf("activated state = %#v", published)
			}
			return nil
		},
		markReady: func(_ *deploy.OperationLock, installation deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
			order = append(order, "mark-ready")
			if installation.Status != deploy.InstallationStatusReady {
				t.Fatalf("ready installation = %#v", installation)
			}
			return want, true, nil
		},
		startDestination: func(_ context.Context, locked lockedProviderInstallV1, ready deploy.StateV1) error {
			order = append(order, "start-destination")
			if locked.DestinationOperation != nil {
				t.Fatal("service startup must not retain the destination lock")
			}
			if ready.Deployment == nil || ready.Deployment.Installation.Status != deploy.InstallationStatusReady {
				t.Fatalf("started state = %#v", ready)
			}
			return nil
		},
	}

	backend = providerInstallAdmissionTestBackend(backend, &order)
	backend.readState = func(*deploy.OperationLock) (deploy.StateV1, bool, error) {
		return want, true, nil
	}
	lease := new(deploy.ControlLeaseV1)
	backend.admit = func(ctx context.Context, _ string, operation *deploy.OperationLock, input ControlAdmissionInputV1) (AdmittedControlV1, error) {
		order = append(order, "admit-install")
		if input.Operation != deploy.ControlOperationInstallV1 || input.Mode != ControlAdmissionImmediateV1 {
			t.Fatalf("install admission input = %+v", input)
		}
		if err := operation.Unlock(); err != nil {
			return AdmittedControlV1{}, err
		}
		reacquired, err := deploy.AcquireOperationLock(ctx, destinationDir)
		if err != nil {
			return AdmittedControlV1{}, err
		}
		locks[destinationDir] = reacquired
		return AdmittedControlV1{
			Operation: reacquired,
			Lease:     lease,
			Marker: deploy.ControlMarkerV1{
				ID: "control-0000000000000001", Operation: input.Operation,
				GenerationReference: input.GenerationReference,
			},
		}, nil
	}
	backend.complete = func(operation *deploy.OperationLock, _ string, gotLease *deploy.ControlLeaseV1) error {
		order = append(order, "complete-install")
		if gotLease != lease {
			t.Fatalf("completed install with lease %p, want %p", gotLease, lease)
		}
		return operation.Unlock()
	}
	var progress bytes.Buffer
	var details ProviderInstallResultV1
	result, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: sourceDir, DestinationDeploymentDir: destinationDir,
		Install:    providerInstallOptionsV1{Start: true},
		RunOptions: RunOptions{Progress: &progress},
		result:     &details,
	}, backend)
	if err != nil || !reflect.DeepEqual(result, want) {
		t.Fatalf("result=%#v error=%v", result, err)
	}
	wantOrder := []string{"acquire-source", "build-source", "acquire-destination", "recover-destination", "prepare-install-account", "plan-installation", "build-install-runtime", "inspect-host-tools", "preflight-destination", "prepare-destination", "admit-install", "stop-destination", "publish", "publish-files", "activate-destination", "mark-ready", "start-destination", "acquire-destination", "complete-install", "release-source"}
	if !reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("order=%v want=%v", order, wantOrder)
	}
	if selectionCalls != 1 || strings.Count(progress.String(), "Using Podman") != 1 {
		t.Fatalf("builder selection calls=%d progress=%q", selectionCalls, progress.String())
	}
	if details.Environment != "demo" || details.TargetDir != destinationDir ||
		details.ControlScript != "democtl" || details.Service != "demo" ||
		!details.Updated || !details.ImageReused || !details.Started ||
		!reflect.DeepEqual(details.State, want) {
		t.Fatalf("install result details = %#v", details)
	}
	if !reflect.DeepEqual(details.PathUpdates, []PathUpdateAction{{
		Name: "data", Kind: PathPreserveManagedBind,
		Target: filepath.Join(destinationDir, "data"),
	}}) {
		t.Fatalf("install result path updates = %#v", details.PathUpdates)
	}
	if !reflect.DeepEqual(details.Warnings, []string{"runtime identity warning"}) {
		t.Fatalf("install result warnings = %#v", details.Warnings)
	}
	for _, step := range []string{
		"preparing current staged environment",
		"updating existing installation",
		"stopping existing service",
		"installing environment generation",
		"configuring installed environment",
		"starting installed service",
	} {
		if !strings.Contains(progress.String(), step) {
			t.Fatalf("install progress missing %q:\n%s", step, progress.String())
		}
	}
	if _, err := os.Stat(filepath.Join(destinationDir, ".prepared-candidate")); !os.IsNotExist(err) {
		t.Fatalf("prepared candidate was not cleaned: %v", err)
	}
}

func TestProviderInstallAdaptationAllowsLegacyNilMarker(t *testing.T) {
	current, _ := currentBuildReuseFixture(t)
	current.Lock.Base.AuthorReference = "debian:bookworm-slim"
	current.Lock.Base.ImmutableReference = "debian@" + string(rendererDigest("a"))
	current.Lock.Base.ManifestDigest = rendererDigest("a")
	baseImage, err := realizedImageFromDescriptor(current.Lock.Base)
	if err != nil {
		t.Fatal(err)
	}
	current.Lock.RuntimeLayer.Upstream = baseImage
	current.Lock.RuntimeLayer.TransactionDigest, err = deploy.ApplicationRuntimeLayerTransactionDigestV1(
		current.Lock.RuntimeLayer.Verifier,
		current.Lock.RuntimeLayer.Account,
		baseImage,
		current.Lock.Platform,
	)
	if err != nil {
		t.Fatal(err)
	}
	store, err := providerstore.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wantAccount, err := applicationLocalAccountV1(testApplicationSandboxPlanV1(2000, 3000))
	if err != nil {
		t.Fatal(err)
	}
	wantCandidate := BuiltImageCandidate{ImageID: rendererDigest("e")}
	selected := &generatedImageBuilder{endpoint: "unix:///install-adaptation.sock", engine: "Docker", serverVersion: "29.8.1", clientVersion: "29.8.1"}
	oldProbe := probeGeneratedImageBuilder
	selectionCalls := 0
	probeGeneratedImageBuilder = func(context.Context, RunOptions) (*generatedImageBuilder, error) {
		selectionCalls++
		return selected, nil
	}
	t.Cleanup(func() { probeGeneratedImageBuilder = oldProbe })
	var progress bytes.Buffer
	ctx := withGeneratedBuilderSession(t.Context())
	if _, err := selectGeneratedImageBuilder(ctx, RunOptions{Progress: &progress}); err != nil {
		t.Fatal(err)
	}
	result, err := buildInstalledRuntimeIdentityWithV1(
		ctx, store, current,
		DockerExecutionPlan{Sandbox: testApplicationSandboxPlanV1(2000, 3000)},
		RunOptions{Progress: &progress},
		installedRuntimeIdentityBackendV1{
			inspect: func(inspectCtx context.Context, candidate BuiltImageCandidate, platform blueprint.Platform) (InspectedImageCandidate, error) {
				if candidate.builder != nil || currentGeneratedImageBuilder(inspectCtx) != selected {
					t.Fatalf("legacy adaptation inspection binding = %#v / %#v", candidate, currentGeneratedImageBuilder(inspectCtx))
				}
				return inspectBuiltImageCandidate(inspectCtx, candidate, platform, func(runCtx context.Context, args ...string) (string, error) {
					if currentGeneratedImageBuilder(runCtx) != selected || (!reflect.DeepEqual(args, []string{"image", "inspect", string(candidate.ImageID)}) && !reflect.DeepEqual(args, []string{"image", "inspect", "--platform", platform.Canonical, string(candidate.ImageID)})) {
						t.Fatalf("legacy Docker inspection binding = %#v / %v", currentGeneratedImageBuilder(runCtx), args)
					}
					diffID := current.Lock.Base.RootFSDiffIDs[0]
					return fmt.Sprintf(`[ {"Id":%q,"RepoDigests":[],"Os":"linux","Architecture":"amd64","RootFS":{"Layers":[%q]},"Config":{}} ]`, string(candidate.ImageID), string(diffID)), nil
				})
			},
			finalize: func(finalizeCtx context.Context, gotStore providerstore.Store, layers []FullImageValidationInput, final FullImageValidationInput, validate providers.RequirementProfileOwnerValidator, run FullImageValidationRunner, verifier deploy.ApplicationStartupVerifierV1, account deploy.ApplicationLocalAccountV1, options RunOptions) (FinalizedBuildValidationResult, error) {
				if currentGeneratedImageBuilder(finalizeCtx) != selected || currentGeneratedImageBuilder(options.Context) != selected || gotStore.Root() != store.Root() || len(layers) != 0 || validate == nil || run == nil || verifier != current.Lock.RuntimeLayer.Verifier || account != wantAccount {
					t.Fatalf("legacy adaptation finalization binding = %p / %p / %#v", currentGeneratedImageBuilder(finalizeCtx), currentGeneratedImageBuilder(options.Context), account)
				}
				if !reflect.DeepEqual(final.Image.Descriptor, current.Lock.Base) || final.Image.Image != current.Lock.RuntimeLayer.Upstream || !reflect.DeepEqual(final.Outputs, current.Lock.Catalog) || !reflect.DeepEqual(final.RuntimePolicy, current.Lock.RuntimePolicy) {
					t.Fatalf("final validation input = %#v", final)
				}
				layer := current.Lock.RuntimeLayer
				layer.Account = account
				layer.TransactionDigest, err = deploy.ApplicationRuntimeLayerTransactionDigestV1(verifier, account, layer.Upstream, current.Lock.Platform)
				if err != nil {
					t.Fatal(err)
				}
				return FinalizedBuildValidationResult{
					RuntimeLayer: layer,
					Validation:   BuildValidationResult{Final: PublishedImageValidation{Reference: current.Lock.ValidationRecord}},
					Image:        InspectedImageCandidate{Image: current.Lock.FinalImage},
					Candidate:    wantCandidate,
				}, nil
			},
			remove: func(context.Context, BuiltImageCandidate) error {
				t.Fatal("successful adapted candidate was removed early")
				return nil
			},
		},
	)
	if err != nil || !result.Adapted || result.Candidate != wantCandidate || result.Lock.RuntimeLayer.Account != wantAccount || selectionCalls != 1 || strings.Count(progress.String(), "Using Docker") != 1 {
		t.Fatalf("legacy adaptation result = %#v, error=%v selections=%d progress=%q", result, err, selectionCalls, progress.String())
	}
}

func TestRunProviderInstallV1RejectsInvalidControlModeBeforeBackendWork(t *testing.T) {
	_, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: t.TempDir(), DestinationDeploymentDir: t.TempDir(), ControlMode: "later",
	}, providerInstallRunBackend{})
	if err == nil || !strings.Contains(err.Error(), "control admission mode") {
		t.Fatalf("invalid control mode error = %v", err)
	}
}

func TestRunProviderInstallV1RejectsOverlappingSourceAndDestinationBeforeBackendWork(t *testing.T) {
	sourceDir := t.TempDir()
	_, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: sourceDir, DestinationDeploymentDir: filepath.Join(sourceDir, "installed"),
	}, providerInstallRunBackend{})
	if err == nil || !strings.Contains(err.Error(), "must not overlap") {
		t.Fatalf("overlap error = %v", err)
	}
}

func TestRunProviderInstallV1CanceledBeforeBackendWork(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := runProviderInstallV1(ctx, providerInstallRunInputV1{
		SourceDeploymentDir: t.TempDir(), DestinationDeploymentDir: t.TempDir(),
	}, providerInstallRunBackend{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error = %v", err)
	}
}

func TestRunProviderInstallV1RequiresCompleteBackend(t *testing.T) {
	_, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: t.TempDir(), DestinationDeploymentDir: t.TempDir(),
	}, providerInstallRunBackend{})
	if err == nil || !strings.Contains(err.Error(), "complete backend") {
		t.Fatalf("incomplete backend error = %v", err)
	}
}

func TestProviderInstallDestinationGenerationV1UsesExistingCurrentOrIncoming(t *testing.T) {
	state := deploy.StateV1{Current: &deploy.EnvironmentGenerationState{Reference: "g-current"}}
	if got := providerInstallDestinationGenerationV1(state, true, "g-incoming"); got != "g-current" {
		t.Fatalf("existing generation = %q", got)
	}
	if got := providerInstallDestinationGenerationV1(deploy.StateV1{}, false, "g-incoming"); got != "g-incoming" {
		t.Fatalf("new generation = %q", got)
	}
}

func TestResolveProviderInstallDestinationV1UsesBlueprintTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Linux install target resolution requires a Linux host")
	}
	document := blueprint.Document{Environment: blueprint.Environment{
		ID: "demo", Install: blueprint.Install{Target: blueprint.InstallTarget{DefaultPath: "/tmp/reploy-target/{{ environment.id }}"}},
	}}
	got, err := resolveProviderInstallDestinationV1(document, providerInstallRunInputV1{
		Runtime: StagedProviderBuildRuntimeV1{Host: blueprint.HostLinux},
		Install: providerInstallOptionsV1{Scope: InstallScopeUser},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got != "/tmp/reploy-target/demo" {
		t.Fatalf("resolved destination = %q", got)
	}
}

func TestRunProviderInstallV1BuildCancellationReleasesSourceAndNeverAcquiresDestination(t *testing.T) {
	sourceDir := t.TempDir()
	providerInstallRunBuildFixture(t, sourceDir)
	destinationDir := t.TempDir()
	want := context.Canceled
	acquiredDestination := false
	releasedSource := false
	backend := providerInstallRunBackend{
		acquire: func(ctx context.Context, dir string) (*deploy.OperationLock, error) {
			if dir == destinationDir {
				acquiredDestination = true
			}
			return deploy.AcquireOperationLock(ctx, dir)
		},
		release: func(lock *deploy.OperationLock) error {
			releasedSource = true
			return lock.Unlock()
		},
		newStore: providerstore.NewStore,
		newReferences: func(string, string) (EnvironmentImageReferences, error) {
			t.Fatal("created references after source build failure")
			return EnvironmentImageReferences{}, nil
		},
		buildSource: func(context.Context, LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
			return LockedProviderBuildExecutionResultV1{}, want
		},
		prepareAccount: providerInstallRunPrepareAccountFixture,
		planInstallation: func(context.Context, providerInstallPlanningV1) (providerInstallationPlanV1, error) {
			t.Fatal("planned installation after source build failure")
			return providerInstallationPlanV1{}, nil
		},
		inspectHostTools: func(context.Context, installBackend) (providerInstallHostToolsV1, error) {
			t.Fatal("inspected host tools after source build failure")
			return providerInstallHostToolsV1{}, nil
		},
		prepareDestination: func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
			t.Fatal("prepared destination after source build failure")
			return preparedProviderInstallFilesV1{}, nil
		},
		publish: func(context.Context, *deploy.OperationLock, *deploy.OperationLock, providerstore.Store, providerstore.Store, InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
			t.Fatal("published after source build failure")
			return deploy.StateV1{}, nil
		},
		publishFiles: func(preparedProviderInstallFilesV1) error {
			t.Fatal("published files after source build failure")
			return nil
		},
		activateDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("activated destination after source build failure")
			return nil
		},
		markReady: func(*deploy.OperationLock, deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
			t.Fatal("marked destination ready after source build failure")
			return deploy.StateV1{}, false, nil
		},
		startDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("started destination after source build failure")
			return nil
		},
	}

	_, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: sourceDir, DestinationDeploymentDir: destinationDir,
	}, providerInstallAdmissionTestBackend(backend, nil))
	if !errors.Is(err, want) || acquiredDestination || !releasedSource {
		t.Fatalf("error=%v acquired-destination=%v released-source=%v", err, acquiredDestination, releasedSource)
	}
}

func TestRunProviderInstallV1PlanningFailureReleasesValidatedDestination(t *testing.T) {
	sourceDir := t.TempDir()
	destinationDir := t.TempDir()
	_, build := providerInstallRunBuildFixture(t, sourceDir)
	want := errors.New("installation plan failed")
	acquiredDestination := false
	releasedSource := false
	backend := providerInstallRunBackend{
		acquire: func(ctx context.Context, dir string) (*deploy.OperationLock, error) {
			if dir == destinationDir {
				acquiredDestination = true
			}
			return deploy.AcquireOperationLock(ctx, dir)
		},
		release: func(lock *deploy.OperationLock) error {
			releasedSource = true
			return lock.Unlock()
		},
		newStore: providerstore.NewStore,
		newReferences: func(string, string) (EnvironmentImageReferences, error) {
			return fixedPublicationReferences(t, destinationDir, 0x82), nil
		},
		buildSource: func(context.Context, LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
			return build, nil
		},
		prepareAccount: providerInstallRunPrepareAccountFixture,
		planInstallation: func(context.Context, providerInstallPlanningV1) (providerInstallationPlanV1, error) {
			return providerInstallationPlanV1{}, want
		},
		inspectHostTools: func(context.Context, installBackend) (providerInstallHostToolsV1, error) {
			t.Fatal("inspected host tools after installation planning failure")
			return providerInstallHostToolsV1{}, nil
		},
		prepareDestination: func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
			t.Fatal("prepared destination after installation planning failure")
			return preparedProviderInstallFilesV1{}, nil
		},
		publish: func(context.Context, *deploy.OperationLock, *deploy.OperationLock, providerstore.Store, providerstore.Store, InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
			t.Fatal("published after installation planning failure")
			return deploy.StateV1{}, nil
		},
		publishFiles: func(preparedProviderInstallFilesV1) error {
			t.Fatal("published files after installation planning failure")
			return nil
		},
		activateDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("activated destination after installation planning failure")
			return nil
		},
		markReady: func(*deploy.OperationLock, deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
			t.Fatal("marked destination ready after installation planning failure")
			return deploy.StateV1{}, false, nil
		},
		startDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("started destination after installation planning failure")
			return nil
		},
	}

	_, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: sourceDir, DestinationDeploymentDir: destinationDir,
	}, providerInstallAdmissionTestBackend(backend, nil))
	if !errors.Is(err, want) || !acquiredDestination || !releasedSource {
		t.Fatalf("error=%v acquired-destination=%v released-source=%v", err, acquiredDestination, releasedSource)
	}
}

func TestRunProviderInstallV1CleansNewDestinationAfterPreparationFailure(t *testing.T) {
	sourceDir := t.TempDir()
	destinationDir := filepath.Join(t.TempDir(), "new-install")
	_, build := providerInstallRunBuildFixture(t, sourceDir)
	want := errors.New("candidate preparation failed")
	backend := providerInstallRunBackend{
		acquire: deploy.AcquireOperationLock,
		release: func(lock *deploy.OperationLock) error {
			return lock.Unlock()
		},
		newStore: providerstore.NewStore,
		buildSource: func(context.Context, LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
			return build, nil
		},
		prepareAccount: providerInstallRunPrepareAccountFixture,
		newReferences: func(string, string) (EnvironmentImageReferences, error) {
			return fixedPublicationReferences(t, destinationDir, 0x89), nil
		},
		planInstallation: func(_ context.Context, input providerInstallPlanningV1) (providerInstallationPlanV1, error) {
			return providerInstallRunPlanFixture(destinationDir, input.References), nil
		},
		inspectHostTools: func(context.Context, installBackend) (providerInstallHostToolsV1, error) {
			return providerInstallHostToolsV1{DockerPath: "/usr/bin/docker", SystemctlPath: "/usr/bin/systemctl"}, nil
		},
		preflightDestination: func(providerstore.Store, CurrentBuild, string) error {
			if _, err := os.Lstat(destinationDir); !os.IsNotExist(err) {
				t.Fatalf("destination exists before preflight: %v", err)
			}
			return nil
		},
		ensureDestination:  ensureProviderInstallDestinationV1,
		cleanupDestination: cleanupFailedProviderInstallDestinationV1,
		prepareDestination: func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
			return preparedProviderInstallFilesV1{}, want
		},
		publish: func(context.Context, *deploy.OperationLock, *deploy.OperationLock, providerstore.Store, providerstore.Store, InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
			t.Fatal("published after candidate preparation failure")
			return deploy.StateV1{}, nil
		},
		publishFiles: func(preparedProviderInstallFilesV1) error {
			t.Fatal("published files after candidate preparation failure")
			return nil
		},
		activateDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("activated destination after candidate preparation failure")
			return nil
		},
		markReady: func(*deploy.OperationLock, deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
			t.Fatal("marked destination ready after candidate preparation failure")
			return deploy.StateV1{}, false, nil
		},
		startDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("started destination after candidate preparation failure")
			return nil
		},
	}

	_, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: sourceDir, DestinationDeploymentDir: destinationDir,
	}, providerInstallAdmissionTestBackend(backend, nil))
	if !errors.Is(err, want) {
		t.Fatalf("preparation error = %v", err)
	}
	if _, err := os.Lstat(destinationDir); !os.IsNotExist(err) {
		t.Fatalf("failed first-install destination remains: %v", err)
	}
}

func TestRunProviderInstallV1LeavesCommittedConfiguringStateWhenActivationFails(t *testing.T) {
	sourceDir := t.TempDir()
	destinationDir := t.TempDir()
	want, build := providerInstallRunBuildFixture(t, sourceDir)
	wantActivation := errors.New("write systemd unit: permission denied")
	markedReady := false
	backend := providerInstallRunBackend{
		acquire:  deploy.AcquireOperationLock,
		release:  func(lock *deploy.OperationLock) error { return lock.Unlock() },
		newStore: providerstore.NewStore,
		buildSource: func(context.Context, LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
			return build, nil
		},
		prepareAccount: providerInstallRunPrepareAccountFixture,
		newReferences: func(string, string) (EnvironmentImageReferences, error) {
			return fixedPublicationReferences(t, destinationDir, 0x84), nil
		},
		planInstallation: func(_ context.Context, input providerInstallPlanningV1) (providerInstallationPlanV1, error) {
			return providerInstallRunPlanFixture(destinationDir, input.References), nil
		},
		inspectHostTools: func(context.Context, installBackend) (providerInstallHostToolsV1, error) {
			return providerInstallHostToolsV1{DockerPath: "/usr/bin/docker", SystemctlPath: "/usr/bin/systemctl"}, nil
		},
		prepareDestination: func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
			return preparedProviderInstallFilesV1{Files: []preparedProviderInstallFileV1{}}, nil
		},
		publish: func(_ context.Context, _ *deploy.OperationLock, _ *deploy.OperationLock, _ providerstore.Store, _ providerstore.Store, input InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
			if input.Installation.Status != deploy.InstallationStatusConfiguring {
				t.Fatalf("published installation status = %q", input.Installation.Status)
			}
			published := want
			deployment := *want.Deployment
			published.Deployment = &deployment
			published.Deployment.Installation = input.Installation
			return published, nil
		},
		publishFiles: func(preparedProviderInstallFilesV1) error { return nil },
		activateDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			return wantActivation
		},
		markReady: func(*deploy.OperationLock, deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
			markedReady = true
			return deploy.StateV1{}, false, nil
		},
		startDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("started destination after activation failure")
			return nil
		},
	}

	result, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: sourceDir, DestinationDeploymentDir: destinationDir,
	}, providerInstallAdmissionTestBackend(backend, nil))
	if !errors.Is(err, wantActivation) || !strings.Contains(err.Error(), "committed as configuring") || !strings.Contains(err.Error(), "rerun reploy install") {
		t.Fatalf("activation error = %v", err)
	}
	if markedReady || result.Deployment == nil || result.Deployment.Installation.Status != deploy.InstallationStatusConfiguring {
		t.Fatalf("activation failure result=%#v marked-ready=%v", result.Deployment, markedReady)
	}
}

func TestRunProviderInstallV1NoStartStillMarksInstallationReady(t *testing.T) {
	sourceDir := t.TempDir()
	destinationDir := t.TempDir()
	want, build := providerInstallRunBuildFixture(t, sourceDir)
	started := false
	backend := providerInstallRunBackend{
		acquire:  deploy.AcquireOperationLock,
		release:  func(lock *deploy.OperationLock) error { return lock.Unlock() },
		newStore: providerstore.NewStore,
		buildSource: func(context.Context, LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
			return build, nil
		},
		prepareAccount: providerInstallRunPrepareAccountFixture,
		newReferences: func(string, string) (EnvironmentImageReferences, error) {
			return fixedPublicationReferences(t, destinationDir, 0x86), nil
		},
		planInstallation: func(_ context.Context, input providerInstallPlanningV1) (providerInstallationPlanV1, error) {
			return providerInstallRunPlanFixture(destinationDir, input.References), nil
		},
		inspectHostTools: func(context.Context, installBackend) (providerInstallHostToolsV1, error) {
			return providerInstallHostToolsV1{DockerPath: "/usr/bin/docker", SystemctlPath: "/usr/bin/systemctl"}, nil
		},
		prepareDestination: func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
			return preparedProviderInstallFilesV1{Files: []preparedProviderInstallFileV1{}}, nil
		},
		publish: func(_ context.Context, _ *deploy.OperationLock, _ *deploy.OperationLock, _ providerstore.Store, _ providerstore.Store, input InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
			published := want
			deployment := *want.Deployment
			published.Deployment = &deployment
			published.Deployment.Installation = input.Installation
			return published, nil
		},
		publishFiles:        func(preparedProviderInstallFilesV1) error { return nil },
		activateDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error { return nil },
		markReady: func(*deploy.OperationLock, deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
			return want, true, nil
		},
		startDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			started = true
			return nil
		},
	}

	result, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: sourceDir, DestinationDeploymentDir: destinationDir,
		Install: providerInstallOptionsV1{Start: false},
	}, providerInstallAdmissionTestBackend(backend, nil))
	if err != nil {
		t.Fatal(err)
	}
	if started || result.Deployment == nil || result.Deployment.Installation.Status != deploy.InstallationStatusReady {
		t.Fatalf("no-start result=%#v started=%v", result.Deployment, started)
	}
}

func TestRunProviderInstallV1LeavesReadyStateWhenStartupFails(t *testing.T) {
	sourceDir := t.TempDir()
	destinationDir := t.TempDir()
	want, build := providerInstallRunBuildFixture(t, sourceDir)
	wantStartup := errors.New("service exited")
	backend := providerInstallRunBackend{
		acquire:  deploy.AcquireOperationLock,
		release:  func(lock *deploy.OperationLock) error { return lock.Unlock() },
		newStore: providerstore.NewStore,
		buildSource: func(context.Context, LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
			return build, nil
		},
		prepareAccount: providerInstallRunPrepareAccountFixture,
		newReferences: func(string, string) (EnvironmentImageReferences, error) {
			return fixedPublicationReferences(t, destinationDir, 0x85), nil
		},
		planInstallation: func(_ context.Context, input providerInstallPlanningV1) (providerInstallationPlanV1, error) {
			return providerInstallRunPlanFixture(destinationDir, input.References), nil
		},
		inspectHostTools: func(context.Context, installBackend) (providerInstallHostToolsV1, error) {
			return providerInstallHostToolsV1{DockerPath: "/usr/bin/docker", SystemctlPath: "/usr/bin/systemctl"}, nil
		},
		prepareDestination: func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
			return preparedProviderInstallFilesV1{Files: []preparedProviderInstallFileV1{}}, nil
		},
		publish: func(_ context.Context, _ *deploy.OperationLock, _ *deploy.OperationLock, _ providerstore.Store, _ providerstore.Store, input InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
			published := want
			deployment := *want.Deployment
			published.Deployment = &deployment
			published.Deployment.Installation = input.Installation
			return published, nil
		},
		publishFiles:        func(preparedProviderInstallFilesV1) error { return nil },
		activateDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error { return nil },
		markReady: func(*deploy.OperationLock, deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
			return want, true, nil
		},
		startDestination: func(_ context.Context, _ lockedProviderInstallV1, ready deploy.StateV1) error {
			if ready.Deployment == nil || ready.Deployment.Installation.Status != deploy.InstallationStatusReady {
				t.Fatalf("startup state = %#v", ready)
			}
			return wantStartup
		},
	}

	result, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: sourceDir, DestinationDeploymentDir: destinationDir,
		Install: providerInstallOptionsV1{Start: true},
	}, providerInstallAdmissionTestBackend(backend, nil))
	if !errors.Is(err, wantStartup) || !strings.Contains(err.Error(), "installation is ready") || !strings.Contains(err.Error(), "remains in place") {
		t.Fatalf("startup error = %v", err)
	}
	if result.Deployment == nil || result.Deployment.Installation.Status != deploy.InstallationStatusReady {
		t.Fatalf("startup failure result = %#v", result.Deployment)
	}
}

func TestValidateProviderInstallDestinationAllowsRetryOfConfiguringService(t *testing.T) {
	destinationDir := t.TempDir()
	operation, _, _ := installedBuildPublicationSourceFixtureAtDir(t, destinationDir)
	existing := installedBuildPublicationInstallation(destinationDir)
	existing.Status = deploy.InstallationStatusConfiguring
	if _, _, err := operation.SetInstallationStateV1(existing); err != nil {
		t.Fatal(err)
	}

	retry := installedBuildPublicationInstallation(destinationDir)
	if err := validateProviderInstallDestinationV1(operation, retry); err != nil {
		t.Fatalf("matching configuring retry rejected: %v", err)
	}
}

func TestValidateProviderInstallDestinationRejectsStagingState(t *testing.T) {
	destinationDir := t.TempDir()
	document, platform := testSelectedPlatformDocumentV1(t)
	if _, err := deploy.SetDesiredStateV1(t.Context(), destinationDir, document, platform, nil); err != nil {
		t.Fatal(err)
	}
	operation, err := deploy.AcquireOperationLock(t.Context(), destinationDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := operation.Unlock(); err != nil {
			t.Error(err)
		}
	}()

	err = validateProviderInstallDestinationV1(operation, installedBuildPublicationInstallation(destinationDir))
	if err == nil || !strings.Contains(err.Error(), "destination contains a staging deployment") {
		t.Fatalf("staging destination error = %v", err)
	}
}

func TestPreflightProviderInstallDestinationRoleRejectsCrossedStagingTargets(t *testing.T) {
	first := t.TempDir()
	second := t.TempDir()
	document, platform := testSelectedPlatformDocumentV1(t)
	for _, dir := range []string{first, second} {
		if _, err := deploy.SetDesiredStateV1(t.Context(), dir, document, platform, nil); err != nil {
			t.Fatal(err)
		}
	}

	errors := make(chan error, 2)
	go func() {
		errors <- preflightProviderInstallDestinationV1(second, "")
	}()
	go func() {
		errors <- preflightProviderInstallDestinationV1(first, "")
	}()
	for range 2 {
		err := <-errors
		if err == nil || !strings.Contains(err.Error(), "destination contains a staging deployment") {
			t.Fatalf("crossed staging destination error = %v", err)
		}
	}
}

func TestPreflightProviderInstallDestinationRoleLeavesEmptyDestinationUntouched(t *testing.T) {
	destinationDir := t.TempDir()
	if err := preflightProviderInstallDestinationV1(destinationDir, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(destinationDir, ".reploy")); !os.IsNotExist(err) {
		t.Fatalf("preflight left state behind: %v", err)
	}
}

func TestRunProviderInstallV1RejectsStagingDestinationBeforePreparation(t *testing.T) {
	sourceDir := t.TempDir()
	destinationDir := t.TempDir()
	_, build := providerInstallRunBuildFixture(t, sourceDir)
	document, platform := testSelectedPlatformDocumentV1(t)
	if _, err := deploy.SetDesiredStateV1(t.Context(), destinationDir, document, platform, nil); err != nil {
		t.Fatal(err)
	}
	acquiredSource := false
	backend := providerInstallRunBackend{
		acquire: func(ctx context.Context, dir string) (*deploy.OperationLock, error) {
			if dir == sourceDir {
				acquiredSource = true
			}
			return deploy.AcquireOperationLock(ctx, dir)
		},
		release:            func(lock *deploy.OperationLock) error { return lock.Unlock() },
		newStore:           providerstore.NewStore,
		recoverDestination: providerInstallRunRecoverDestinationFixture,
		buildSource: func(context.Context, LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
			return build, nil
		},
		prepareAccount: func(context.Context, blueprint.SystemAccount, providerstore.Store, CurrentBuild, providerInstallRunInputV1) (providerInstallRunInputV1, error) {
			t.Fatal("prepared an account for a staging destination")
			return providerInstallRunInputV1{}, nil
		},
		newReferences: func(string, string) (EnvironmentImageReferences, error) {
			return fixedPublicationReferences(t, destinationDir, 0x8a), nil
		},
		planInstallation: func(_ context.Context, input providerInstallPlanningV1) (providerInstallationPlanV1, error) {
			return providerInstallRunPlanFixture(destinationDir, input.References), nil
		},
		inspectHostTools: func(context.Context, installBackend) (providerInstallHostToolsV1, error) {
			return providerInstallHostToolsV1{DockerPath: "/usr/bin/docker", SystemctlPath: "/usr/bin/systemctl"}, nil
		},
		preflightDestination: func(providerstore.Store, CurrentBuild, string) error { return nil },
		ensureDestination:    func(string) (bool, error) { return false, nil },
		cleanupDestination:   func(string) error { return nil },
		prepareDestination: func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
			t.Fatal("prepared a staging destination")
			return preparedProviderInstallFilesV1{}, nil
		},
		stopDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("stopped a staging destination")
			return nil
		},
		publish: func(context.Context, *deploy.OperationLock, *deploy.OperationLock, providerstore.Store, providerstore.Store, InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
			t.Fatal("published over a staging destination")
			return deploy.StateV1{}, nil
		},
		publishFiles: func(preparedProviderInstallFilesV1) error {
			t.Fatal("published files over a staging destination")
			return nil
		},
		activateDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("activated a staging destination")
			return nil
		},
		markReady: func(*deploy.OperationLock, deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
			t.Fatal("marked a staging destination ready")
			return deploy.StateV1{}, false, nil
		},
		startDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("started a staging destination")
			return nil
		},
	}

	_, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: sourceDir, DestinationDeploymentDir: destinationDir,
	}, providerInstallAdmissionTestBackend(backend, nil))
	if err == nil || !strings.Contains(err.Error(), "destination contains a staging deployment") {
		t.Fatalf("staging destination error = %v", err)
	}
	if acquiredSource {
		t.Fatal("source lock was acquired before rejecting the staging destination")
	}
}

func TestRunProviderInstallV1RejectsServiceRenameBeforeDestinationPreparation(t *testing.T) {
	sourceDir := t.TempDir()
	destinationDir := t.TempDir()
	_, build := providerInstallRunBuildFixture(t, sourceDir)
	destinationOperation, _, _ := installedBuildPublicationSourceFixtureAtDir(t, destinationDir)
	existing := installedBuildPublicationInstallation(destinationDir)
	existing.Service = "old-service"
	existing.UnitPath = filepath.Join(destinationDir, "old-service.service")
	if _, _, err := destinationOperation.SetInstallationStateV1(existing); err != nil {
		t.Fatal(err)
	}
	if err := destinationOperation.Unlock(); err != nil {
		t.Fatal(err)
	}
	prepared := false
	published := false
	backend := providerInstallRunBackend{
		acquire:  deploy.AcquireOperationLock,
		release:  func(lock *deploy.OperationLock) error { return lock.Unlock() },
		newStore: providerstore.NewStore,
		buildSource: func(context.Context, LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
			return build, nil
		},
		prepareAccount: func(context.Context, blueprint.SystemAccount, providerstore.Store, CurrentBuild, providerInstallRunInputV1) (providerInstallRunInputV1, error) {
			t.Fatal("prepared an account before rejecting a service rename")
			return providerInstallRunInputV1{}, nil
		},
		newReferences: func(string, string) (EnvironmentImageReferences, error) {
			return fixedPublicationReferences(t, destinationDir, 0x83), nil
		},
		planInstallation: func(_ context.Context, input providerInstallPlanningV1) (providerInstallationPlanV1, error) {
			plan := providerInstallRunPlanFixture(destinationDir, input.References)
			plan.Installation.Service = "new-service"
			plan.Installation.UnitPath = filepath.Join(destinationDir, "new-service.service")
			return plan, nil
		},
		inspectHostTools: func(context.Context, installBackend) (providerInstallHostToolsV1, error) {
			return providerInstallHostToolsV1{DockerPath: "/usr/bin/docker", SystemctlPath: "/usr/bin/systemctl"}, nil
		},
		prepareDestination: func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
			prepared = true
			return preparedProviderInstallFilesV1{}, nil
		},
		publish: func(context.Context, *deploy.OperationLock, *deploy.OperationLock, providerstore.Store, providerstore.Store, InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
			published = true
			return deploy.StateV1{}, nil
		},
		publishFiles: func(preparedProviderInstallFilesV1) error {
			t.Fatal("published files after rejected service rename")
			return nil
		},
		activateDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("activated destination after rejected service rename")
			return nil
		},
		markReady: func(*deploy.OperationLock, deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
			t.Fatal("marked destination ready after rejected service rename")
			return deploy.StateV1{}, false, nil
		},
		startDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("started destination after rejected service rename")
			return nil
		},
	}

	_, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: sourceDir, DestinationDeploymentDir: destinationDir,
		Install: providerInstallOptionsV1{Service: "new-service"},
	}, providerInstallAdmissionTestBackend(backend, nil))
	if err == nil || !strings.Contains(err.Error(), "already installed as service \"old-service\"") || !strings.Contains(err.Error(), "uninstall") {
		t.Fatalf("service rename error = %v", err)
	}
	if prepared || published {
		t.Fatalf("service rename prepared=%v published=%v", prepared, published)
	}
}

func TestRunProviderInstallV1RejectsRootHostBindBeforeRuntimeBuildOrDestinationPreparation(t *testing.T) {
	sourceDir := t.TempDir()
	destinationDir := filepath.Join(t.TempDir(), "installed")
	hostSource := t.TempDir()
	_, build := providerInstallRunBuildFixture(t, sourceDir)
	build.Lock.RuntimePolicy = runtimeHostPolicy([]deploy.RuntimeMountV1{{
		Destination: "/mnt/config", SourceKind: deploy.RuntimeMountSourceDirectory, ReadOnly: true,
	}})
	build.Lock.RuntimePolicy.Plans[0].ID = runtimeShellPlanID

	backend := providerInstallRunBackend{
		acquire:  deploy.AcquireOperationLock,
		release:  func(lock *deploy.OperationLock) error { return lock.Unlock() },
		newStore: providerstore.NewStore,
		buildSource: func(context.Context, LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
			return build, nil
		},
		prepareAccount: providerInstallRunPrepareAccountFixture,
		newReferences: func(string, string) (EnvironmentImageReferences, error) {
			return fixedPublicationReferences(t, destinationDir, 0x84), nil
		},
		planInstallation: func(_ context.Context, input providerInstallPlanningV1) (providerInstallationPlanV1, error) {
			plan := providerInstallRunPlanFixture(destinationDir, input.References)
			plan.Docker.Sandbox = testApplicationSandboxPlanV1(0, 0)
			plan.Docker.Mounts = []MountExecutionPlan{{
				Name: "config", Mode: blueprint.MountBind, Source: hostSource,
				SourceKind: deploy.RuntimeMountSourceDirectory, Target: "/mnt/config", ReadOnly: true,
			}}
			return plan, nil
		},
		buildInstallRuntime: func(context.Context, providerstore.Store, CurrentBuild, DockerExecutionPlan, RunOptions) (installedRuntimeIdentityBuildV1, error) {
			t.Fatal("built an installed runtime after rejecting root host authority")
			return installedRuntimeIdentityBuildV1{}, nil
		},
		inspectHostTools: func(context.Context, installBackend) (providerInstallHostToolsV1, error) {
			t.Fatal("inspected host tools after rejecting root host authority")
			return providerInstallHostToolsV1{}, nil
		},
		preflightDestination: func(providerstore.Store, CurrentBuild, string) error {
			t.Fatal("preflighted destination after rejecting root host authority")
			return nil
		},
		ensureDestination: func(string) (bool, error) {
			t.Fatal("created destination after rejecting root host authority")
			return false, nil
		},
		cleanupDestination: func(string) error { return nil },
		prepareDestination: func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
			t.Fatal("prepared destination after rejecting root host authority")
			return preparedProviderInstallFilesV1{}, nil
		},
		publish: func(context.Context, *deploy.OperationLock, *deploy.OperationLock, providerstore.Store, providerstore.Store, InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
			t.Fatal("published destination after rejecting root host authority")
			return deploy.StateV1{}, nil
		},
		publishFiles: func(preparedProviderInstallFilesV1) error {
			t.Fatal("published files after rejecting root host authority")
			return nil
		},
		activateDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("activated destination after rejecting root host authority")
			return nil
		},
		markReady: func(*deploy.OperationLock, deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
			t.Fatal("marked destination ready after rejecting root host authority")
			return deploy.StateV1{}, false, nil
		},
		startDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
			t.Fatal("started destination after rejecting root host authority")
			return nil
		},
	}

	_, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
		SourceDeploymentDir: sourceDir, DestinationDeploymentDir: destinationDir,
	}, providerInstallAdmissionTestBackend(backend, nil))
	if err == nil || !strings.Contains(err.Error(), "root application runtime") {
		t.Fatalf("root host-bind install error = %v", err)
	}
	if _, err := os.Lstat(destinationDir); !os.IsNotExist(err) {
		t.Fatalf("root host-bind rejection mutated destination: %v", err)
	}
}

func providerInstallRunBuildFixture(t *testing.T, sourceDir string) (deploy.StateV1, LockedProviderBuildExecutionResultV1) {
	t.Helper()
	operation, _, current := installedBuildPublicationSourceFixtureAtDir(t, sourceDir)
	if err := operation.Unlock(); err != nil {
		t.Fatal(err)
	}
	result := LockedProviderBuildExecutionResultV1{State: current.State, Lock: current.Lock, Reused: true}
	want := current.State
	want.Deployment = &deploy.DeploymentStateV1{
		Schema:       deploy.DeploymentStateSchemaV1,
		Installation: installedBuildPublicationInstallation(filepath.Join(sourceDir, "destination")),
	}
	return want, result
}

func providerInstallRunPlanFixture(destinationDir string, references EnvironmentImageReferences) providerInstallationPlanV1 {
	scope := blueprint.InstallScopeSystem
	return providerInstallationPlanV1{
		Installation:          installedBuildPublicationInstallation(destinationDir),
		ServiceEngineEndpoint: "unix:///var/run/docker.sock",
		ControlScript:         "democtl",
		Docker: DockerExecutionPlan{
			Phase: blueprint.PhaseInstalled, Scope: &scope, Image: references.Generation,
			ContainerName: "demo", NetworkName: "demo", Sandbox: testApplicationSandboxPlanV1(1000, 1000),
		},
		Rendered: DockerRenderedInputs{Compose: []byte("services: {}\n"), Environment: map[string]string{"REPLOY_IMAGE": references.Generation}},
		Backend:  installBackendLinuxSystemd,
	}
}

func providerInstallRunPrepareAccountFixture(
	_ context.Context,
	_ blueprint.SystemAccount,
	_ providerstore.Store,
	_ CurrentBuild,
	input providerInstallRunInputV1,
) (providerInstallRunInputV1, error) {
	return input, nil
}

func providerInstallRunRecoverDestinationFixture(
	context.Context,
	*deploy.OperationLock,
	providerstore.Store,
	string,
	string,
) (bool, error) {
	return false, nil
}

func providerInstallAdmissionTestBackend(backend providerInstallRunBackend, order *[]string) providerInstallRunBackend {
	lease := new(deploy.ControlLeaseV1)
	if backend.buildInstallRuntime == nil {
		backend.buildInstallRuntime = func(_ context.Context, _ providerstore.Store, source CurrentBuild, _ DockerExecutionPlan, _ RunOptions) (installedRuntimeIdentityBuildV1, error) {
			return installedRuntimeIdentityBuildV1{Lock: source.Lock}, nil
		}
	}
	if backend.recoverDestination == nil {
		backend.recoverDestination = func(context.Context, *deploy.OperationLock, providerstore.Store, string, string) (bool, error) {
			return false, nil
		}
	}
	if backend.preflightDestination == nil {
		backend.preflightDestination = func(providerstore.Store, CurrentBuild, string) error { return nil }
	}
	if backend.ensureDestination == nil {
		backend.ensureDestination = ensureProviderInstallDestinationV1
	}
	if backend.cleanupDestination == nil {
		backend.cleanupDestination = cleanupFailedProviderInstallDestinationV1
	}
	backend.readState = func(operation *deploy.OperationLock) (deploy.StateV1, bool, error) {
		return operation.ReadStateV1()
	}
	backend.admit = func(_ context.Context, _ string, operation *deploy.OperationLock, input ControlAdmissionInputV1) (AdmittedControlV1, error) {
		if order != nil {
			*order = append(*order, "admit-install")
		}
		if input.Operation != deploy.ControlOperationInstallV1 {
			return AdmittedControlV1{}, fmt.Errorf("unexpected control operation %q", input.Operation)
		}
		if input.Mode != ControlAdmissionImmediateV1 {
			return AdmittedControlV1{}, fmt.Errorf("unexpected control mode %q", input.Mode)
		}
		return AdmittedControlV1{
			Operation: operation,
			Lease:     lease,
			Marker: deploy.ControlMarkerV1{
				ID: "control-0000000000000001", Operation: input.Operation,
				GenerationReference: input.GenerationReference,
			},
		}, nil
	}
	backend.complete = func(operation *deploy.OperationLock, _ string, gotLease *deploy.ControlLeaseV1) error {
		if gotLease != lease {
			return fmt.Errorf("completed install with the wrong control lease")
		}
		if order != nil {
			*order = append(*order, "complete-install")
		}
		return operation.Unlock()
	}
	backend.stopDestination = func(_ context.Context, _ lockedProviderInstallV1, _ deploy.StateV1) error {
		if order != nil {
			*order = append(*order, "stop-destination")
		}
		return nil
	}
	return backend
}

func TestRunProviderInstallV1PrunesDestinationHistoryAfterReadyAndWarnsOnFailure(t *testing.T) {
	for _, mode := range []string{"success", "result warning", "progress fallback", "stderr fallback", "startup failure"} {
		t.Run(mode, func(t *testing.T) {
			var details *ProviderInstallResultV1
			if mode != "progress fallback" && mode != "stderr fallback" {
				details = new(ProviderInstallResultV1)
			}
			startupErr := errors.New("injected startup failure")
			var destinationHistory []byte
			sourceDir := t.TempDir()
			destinationDir := t.TempDir()
			want, build := providerInstallRunBuildFixture(t, sourceDir)
			sourceHistory := writeStageRunHistoryV1(t, sourceDir, 2)
			order := []string{}
			original := pruneProviderInstallHistoryV1
			t.Cleanup(func() { pruneProviderInstallHistoryV1 = original })
			pruneProviderInstallHistoryV1 = func(operation *deploy.OperationLock) error {
				order = append(order, "prune")
				if filepath.Dir(filepath.Dir(operation.Path())) != destinationDir {
					t.Fatalf("pruned history under %s", operation.Path())
				}
				if err := operation.RequireHeld(); err != nil {
					t.Fatal(err)
				}
				if mode != "success" {
					return errors.New("injected prune failure")
				}
				return original(operation)
			}
			backend := providerInstallRunBackend{
				acquire:  deploy.AcquireOperationLock,
				release:  func(lock *deploy.OperationLock) error { return lock.Unlock() },
				newStore: providerstore.NewStore,
				buildSource: func(context.Context, LockedProviderBuildRunInputV1) (LockedProviderBuildExecutionResultV1, error) {
					return build, nil
				},
				prepareAccount: providerInstallRunPrepareAccountFixture,
				newReferences: func(string, string) (EnvironmentImageReferences, error) {
					return fixedPublicationReferences(t, destinationDir, 0x86), nil
				},
				planInstallation: func(_ context.Context, input providerInstallPlanningV1) (providerInstallationPlanV1, error) {
					return providerInstallRunPlanFixture(destinationDir, input.References), nil
				},
				inspectHostTools: func(context.Context, installBackend) (providerInstallHostToolsV1, error) {
					return providerInstallHostToolsV1{DockerPath: "/usr/bin/docker", SystemctlPath: "/usr/bin/systemctl"}, nil
				},
				prepareDestination: func(context.Context, lockedProviderInstallV1) (preparedProviderInstallFilesV1, error) {
					return preparedProviderInstallFilesV1{Files: []preparedProviderInstallFileV1{}}, nil
				},
				publish: func(_ context.Context, _ *deploy.OperationLock, _ *deploy.OperationLock, _ providerstore.Store, _ providerstore.Store, input InstalledBuildPublicationInputV1) (deploy.StateV1, error) {
					order = append(order, "publish")
					published := want
					deployment := *want.Deployment
					published.Deployment = &deployment
					published.Deployment.Installation = input.Installation
					return published, nil
				},
				publishFiles:        func(preparedProviderInstallFilesV1) error { return nil },
				activateDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error { return nil },
				markReady: func(*deploy.OperationLock, deploy.InstallationStateV1) (deploy.StateV1, bool, error) {
					order = append(order, "mark-ready")
					destinationHistory = writeStageRunHistoryV1(t, destinationDir, blueprint.DefaultRunHistoryLimit+1)
					return want, true, nil
				},
				startDestination: func(context.Context, lockedProviderInstallV1, deploy.StateV1) error {
					if mode == "startup failure" {
						return startupErr
					}
					return nil
				},
			}
			var progress, stderr bytes.Buffer
			options := RunOptions{Progress: &progress, Stderr: &stderr}
			if mode == "stderr fallback" {
				options.Progress = nil
			}
			result, err := runProviderInstallV1(t.Context(), providerInstallRunInputV1{
				SourceDeploymentDir: sourceDir, DestinationDeploymentDir: destinationDir,
				Install:    providerInstallOptionsV1{Start: mode == "startup failure"},
				RunOptions: options, result: details,
			}, providerInstallAdmissionTestBackend(backend, nil))
			if mode == "startup failure" {
				if !errors.Is(err, startupErr) || result.Deployment == nil || result.Deployment.Installation.Status != deploy.InstallationStatusReady {
					t.Fatalf("failed install = %#v, %v", result.Deployment, err)
				}
				if got := strings.Count(err.Error(), "run history maintenance deferred"); got != 1 {
					t.Fatalf("failure diagnostic has %d history warnings: %v", got, err)
				}
			} else if err != nil || result.Deployment == nil || result.Deployment.Installation.Status != deploy.InstallationStatusReady {
				t.Fatalf("install = %#v, %v", result.Deployment, err)
			}
			if !reflect.DeepEqual(order, []string{"publish", "mark-ready", "prune"}) {
				t.Fatalf("order = %v", order)
			}
			if warned := strings.Contains(progress.String(), "warning: run history maintenance deferred"); warned != (mode == "progress fallback") {
				t.Fatalf("progress = %q", progress.String())
			}
			wantStderr := 0
			if mode == "stderr fallback" {
				wantStderr = 1
			}
			if strings.Count(stderr.String(), "warning: run history maintenance deferred") != wantStderr {
				t.Fatalf("stderr = %q", stderr.String())
			}
			if details != nil {
				warnings := strings.Join(details.Warnings, "\n")
				want := 0
				if mode == "result warning" || mode == "startup failure" {
					want = 1
				}
				if strings.Contains(warnings, "warning: run history") || strings.Count(warnings, "run history maintenance deferred") != want {
					t.Fatalf("install warnings = %q", warnings)
				}
			}
			after, err := os.ReadFile(filepath.Join(destinationDir, ".reploy", "run-history.json"))
			if err != nil {
				t.Fatal(err)
			}
			if mode == "success" {
				history, err := deploy.DecodeRunHistoryV1(after)
				if err != nil || len(history.Records) != blueprint.DefaultRunHistoryLimit || history.EvictedCount != "1" {
					t.Fatalf("destination prune: %d records, evicted %s, %v", len(history.Records), history.EvictedCount, err)
				}
			} else if !bytes.Equal(after, destinationHistory) {
				t.Fatal("failed prune changed destination history")
			}
			if after, _ := os.ReadFile(filepath.Join(sourceDir, ".reploy", "run-history.json")); !bytes.Equal(after, sourceHistory) {
				t.Fatal("install pruned the source history")
			}
		})
	}
}
