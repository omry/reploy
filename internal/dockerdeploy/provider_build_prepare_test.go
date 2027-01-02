package dockerdeploy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/providers"
	"github.com/omry/reploy/internal/providers/registry"
	"github.com/omry/reploy/internal/providerstore"
)

func providerBuildPreparationFixture(t *testing.T) (
	LockedProviderBuildPreparationInputV1,
	LoadedBuildRequestV1,
	CurrentBuild,
	SelectedProviderBase,
	PreparedProviderBase,
) {
	t.Helper()
	dir, operation, store, lock, state := currentBuildFixture(t, true)
	t.Cleanup(func() { operation.Unlock() })
	document := blueprint.Document{
		Blueprint: blueprint.Metadata{Compatibility: blueprint.Compatibility{Platforms: []blueprint.Platform{state.Platform}}},
		Environment: blueprint.Environment{ID: "current-test", Components: map[string]blueprint.Component{
			"base": {
				Type: blueprint.ComponentTypeBase,
				Base: &blueprint.BaseComponent{Image: lock.Base.AuthorReference, Exports: map[string]blueprint.BaseExecutableExport{}},
			},
		}},
	}
	request, err := BuildResolvedRequestV1(document, state.Overlay, state.Platform, []providers.ResolvedSourceInput{})
	if err != nil {
		t.Fatal(err)
	}
	packageOverrides := deploy.EmptyPackageOverrideIntentV1(document.Environment.ID)
	loaded := LoadedBuildRequestV1{
		State: state, Document: document, PackageOverrides: packageOverrides,
		Request: request,
	}
	current := CurrentBuild{State: state, Generation: *state.Current, Lock: lock}
	plan, err := registry.Plan(providers.PlanInput{
		Components: request.Components, Platform: request.Platform,
	})
	if err != nil {
		t.Fatal(err)
	}
	selected := SelectedProviderBase{
		Plan: plan, Descriptor: lock.Base,
		Config: deploy.BaseConfig{
			Schema: deploy.BaseConfigSchemaV1, Environment: []deploy.ConfigEnvironmentVariable{},
			Entrypoint: []string{}, Command: []string{}, OnBuild: []string{}, Volumes: []string{},
		},
	}
	prepared := PreparedProviderBase{
		Plan: selected.Plan, Descriptor: selected.Descriptor, Config: selected.Config,
		Image:   providers.RealizedImageV1{Digest: lock.Base.ManifestDigest, ConfigDigest: lock.Base.ConfigDigest, RootFSSubject: lock.FinalImage.RootFSSubject},
		Catalog: []providers.RealizedOutput{},
	}
	input := LockedProviderBuildPreparationInputV1{
		Operation: operation, Store: store, Environment: "current-test", DeploymentDir: dir,
		PackageOverrides: packageOverrides,
		Sources:          []providers.ResolvedSourceInput{}, LocalOverrides: []PythonLocalOverrideV1{}, ReployVersion: "1.0.0",
		DockerPlan: DockerExecutionPlan{Sandbox: testApplicationSandboxPlanV1(1000, 1000)},
	}
	return input, loaded, current, selected, prepared
}

func TestPrepareLockedProviderBuildV1StopsBeforeBaseRealizationOnExactReuse(t *testing.T) {
	input, loaded, current, selected, _ := providerBuildPreparationFixture(t)
	order := []string{}
	backend := providerBuildPreparationTestBackend(t, loaded, current, selected, PreparedProviderBase{}, &order)
	backend.matches = func(got CurrentBuild, reuse CurrentBuildReuseInput) (bool, error) {
		order = append(order, "match")
		if !reflect.DeepEqual(got, current) || !reflect.DeepEqual(reuse.Base, selected.Descriptor) || !reflect.DeepEqual(reuse.ResolvedRequest, loaded.Request) {
			t.Fatal("reuse input changed")
		}
		return true, nil
	}
	backend.realizeBase = func(context.Context, providerstore.Store, SelectedProviderBase) (PreparedProviderBase, error) {
		t.Fatal("exact reuse realized base outputs")
		return PreparedProviderBase{}, nil
	}

	result, err := prepareLockedProviderBuildV1(context.Background(), input, backend)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Reused || result.PreparedBase != nil || result.Current == nil ||
		result.ReusableLock == nil || result.PublicationLock == nil {
		t.Fatalf("result = %#v", result)
	}
	if result.Operation != input.Operation || result.Store.Root() != input.Store.Root() || result.Environment != input.Environment || result.DeploymentDir != input.DeploymentDir || !reflect.DeepEqual(result.DockerPlan, input.DockerPlan) {
		t.Fatal("preparation did not bind its operation inputs")
	}
	if !reflect.DeepEqual(order, []string{"recover", "load", "current", "cache", "locked-sources", "cached-select", "match"}) {
		t.Fatalf("order = %#v", order)
	}
}

func TestPrepareLockedProviderBuildV1ReusesExactValidatedCandidate(t *testing.T) {
	input, loaded, current, selected, _ := providerBuildPreparationFixture(t)
	candidate := ValidatedBuildCandidateV1{Current: current}
	input.ValidatedCandidate = &candidate
	order := []string{}
	backend := providerBuildPreparationTestBackend(t, loaded, current, selected, PreparedProviderBase{}, &order)
	backend.validateCurrent = func(context.Context, *deploy.OperationLock, providerstore.Store, string, string) (CurrentBuild, bool, error) {
		order = append(order, "current")
		return CurrentBuild{}, false, nil
	}
	backend.matches = func(got CurrentBuild, reuse CurrentBuildReuseInput) (bool, error) {
		order = append(order, "match")
		if !reflect.DeepEqual(got, candidate.Current) ||
			!reflect.DeepEqual(reuse.Base, selected.Descriptor) ||
			!reflect.DeepEqual(reuse.ResolvedRequest, loaded.Request) {
			t.Fatal("validated candidate reuse input changed")
		}
		return true, nil
	}
	backend.realizeBase = func(context.Context, providerstore.Store, SelectedProviderBase) (PreparedProviderBase, error) {
		t.Fatal("exact validated candidate reuse realized base outputs")
		return PreparedProviderBase{}, nil
	}

	result, err := prepareLockedProviderBuildV1(t.Context(), input, backend)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Reused || !result.ReusedCandidate || result.PreparedBase != nil ||
		result.ValidatedCandidate != &candidate || result.ReusableLock == nil ||
		result.PublicationLock == nil {
		t.Fatalf("result = %#v", result)
	}
	if !reflect.DeepEqual(order, []string{
		"recover", "load", "current", "select", "cache", "locked-sources", "match",
	}) {
		t.Fatalf("order = %#v", order)
	}
}

func TestPrepareLockedProviderBuildV1RealizesBaseAfterStaleReuse(t *testing.T) {
	input, loaded, current, selected, prepared := providerBuildPreparationFixture(t)
	order := []string{}
	backend := providerBuildPreparationTestBackend(t, loaded, current, selected, prepared, &order)
	backend.matches = func(CurrentBuild, CurrentBuildReuseInput) (bool, error) {
		order = append(order, "match")
		return false, nil
	}

	result, err := prepareLockedProviderBuildV1(context.Background(), input, backend)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reused || result.PreparedBase == nil || !reflect.DeepEqual(*result.PreparedBase, prepared) || result.ReusableLock == nil {
		t.Fatalf("result = %#v", result)
	}
	if result.FinalImageConfig.User != "0:0" || !reflect.DeepEqual(order, []string{"recover", "load", "current", "cache", "locked-sources", "cached-select", "match", "select", "realize"}) {
		t.Fatalf("config/order = %#v/%#v", result.FinalImageConfig, order)
	}
}

func TestPrepareLockedProviderBuildV1DefersSourceBuilderReuseUntilSelectedSnapshots(t *testing.T) {
	input, loaded, current, selected, prepared := providerBuildPreparationFixture(t)
	fixture := newPreparedPythonGraphReuseFixture(t)
	lock := buildLockAssemblyPortableToolsV1(t, fixture.store, fixture.request.Plan, fixture.request.NodeID)
	lock.Plan.PortableToolPlan.Tools[0].Scope = "source-builder:demo"
	current.Lock.PortableTools = &lock
	input.LocalOverrides = []PythonLocalOverrideV1{{Distribution: "demo", HostDir: filepath.Join(t.TempDir(), "uninspected")}}
	order := []string{}
	backend := providerBuildPreparationTestBackend(t, loaded, current, selected, prepared, &order)
	backend.matches = func(_ CurrentBuild, _ CurrentBuildReuseInput) (bool, error) {
		t.Fatal("source-builder lock was treated as desired state before dependency selection")
		return false, nil
	}

	result, err := prepareLockedProviderBuildV1(t.Context(), input, backend)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reused || result.PreparedBase == nil || result.BlueprintDigest.Validate() != nil || result.ReployVersion != input.ReployVersion {
		t.Fatalf("preparation metadata = %#v", result)
	}
}

func TestPrepareLockedProviderBuildV1ReplaysLockedPythonBindingsBeforeBundleReuse(t *testing.T) {
	input, loaded, current, selected, prepared := providerBuildPreparationFixture(t)
	locked := newPortableToolPythonLockedTestFixture(t)
	current.Lock.PortableTools = &locked.lock
	order := []string{}
	backend := providerBuildPreparationTestBackend(t, loaded, current, selected, prepared, &order)
	backend.matches = func(_ CurrentBuild, _ CurrentBuildReuseInput) (bool, error) {
		t.Fatal("locked Python binding reused its cached provider bundle")
		return false, nil
	}

	result, err := prepareLockedProviderBuildV1(t.Context(), input, backend)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reused || result.PreparedBase == nil || result.ReusableLock == nil {
		t.Fatalf("result = %#v", result)
	}
	if !reflect.DeepEqual(order, []string{
		"recover", "load", "current", "cache", "locked-sources", "cached-select", "select", "realize",
	}) {
		t.Fatalf("order = %#v", order)
	}
}

func TestPrepareLockedProviderBuildV1RequiresLocalOverridesArrayAndCompleteBackend(t *testing.T) {
	input, loaded, current, selected, prepared := providerBuildPreparationFixture(t)
	order := []string{}
	backend := providerBuildPreparationTestBackend(t, loaded, current, selected, prepared, &order)
	input.LocalOverrides = nil
	if _, err := prepareLockedProviderBuildV1(t.Context(), input, backend); err == nil || !strings.Contains(err.Error(), "local overrides must use an array") {
		t.Fatalf("error = %v", err)
	}
	input.LocalOverrides = []PythonLocalOverrideV1{}
	backend.realizeBase = nil
	if _, err := prepareLockedProviderBuildV1(t.Context(), input, backend); err == nil || !strings.Contains(err.Error(), "complete backend") {
		t.Fatalf("error = %v", err)
	}
}

func TestPrepareLockedProviderBuildV1DropsAutomaticSourcesBeforeExecution(t *testing.T) {
	input, loaded, _, selected, prepared := providerBuildPreparationFixture(t)
	source := testPythonResolvedSource(
		"application",
		"demo",
		"1",
		reuseTestDigest("1"),
		reuseTestDigest("2"),
	)
	input.Sources = []providers.ResolvedSourceInput{source}
	loaded.Request.Sources = []providers.ResolvedSourceInput{source}
	order := []string{}
	backend := providerBuildPreparationTestBackend(
		t,
		loaded,
		CurrentBuild{},
		selected,
		prepared,
		&order,
	)
	backend.validateCurrent = func(
		context.Context,
		*deploy.OperationLock,
		providerstore.Store,
		string,
		string,
	) (CurrentBuild, bool, error) {
		order = append(order, "current")
		return CurrentBuild{}, false, nil
	}

	result, err := prepareLockedProviderBuildV1(context.Background(), input, backend)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reused || result.PreparedBase == nil || len(result.Loaded.Request.Sources) != 0 {
		t.Fatalf("result retained automatic source candidates = %#v", result)
	}
	if !reflect.DeepEqual(order, []string{"recover", "load", "current", "select", "realize"}) {
		t.Fatalf("order = %#v", order)
	}
}

func TestPrepareLockedProviderBuildV1RebuildsExactCurrentAfterProviderStoreClean(t *testing.T) {
	input, loaded, current, selected, prepared := providerBuildPreparationFixture(t)
	order := []string{}
	backend := providerBuildPreparationTestBackend(t, loaded, current, selected, prepared, &order)
	backend.matches = func(CurrentBuild, CurrentBuildReuseInput) (bool, error) {
		t.Fatal("absent provider store evaluated exact reuse")
		return false, nil
	}
	backend.cacheAvailable = func(lock deploy.BuildLockV1, store providerstore.Store) (bool, error) {
		order = append(order, "cache-miss")
		if !reflect.DeepEqual(lock, current.Lock) || store.Root() != input.Store.Root() {
			t.Fatal("cache check inputs changed")
		}
		return false, nil
	}

	result, err := prepareLockedProviderBuildV1(context.Background(), input, backend)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reused || result.PreparedBase == nil || result.ReusableLock != nil || result.Current == nil {
		t.Fatalf("result = %#v", result)
	}
	if !reflect.DeepEqual(order, []string{"recover", "load", "current", "cache-miss", "select", "realize"}) {
		t.Fatalf("order = %#v", order)
	}
}

func TestPrepareLockedProviderBuildV1RebuildsWhenImageDestinationEvidenceIsStale(t *testing.T) {
	for _, stale := range []bool{true, false} {
		t.Run(fmt.Sprintf("stale=%v", stale), func(t *testing.T) {
			input, loaded, current, selected, prepared := providerBuildPreparationFixture(t)
			order := []string{}
			backend := providerBuildPreparationTestBackend(t, loaded, current, selected, prepared, &order)
			backend.matches = func(CurrentBuild, CurrentBuildReuseInput) (bool, error) {
				t.Fatal("unusable current lock evaluated exact reuse")
				return false, nil
			}
			cause := errors.New("damaged current lock")
			if stale {
				cause = deploy.ErrImageDestinationEvidenceStaleV1
			}
			backend.validateCurrent = func(context.Context, *deploy.OperationLock, providerstore.Store, string, string) (CurrentBuild, bool, error) {
				return CurrentBuild{}, false, fmt.Errorf("current build: %w", cause)
			}
			result, err := prepareLockedProviderBuildV1(context.Background(), input, backend)
			if !stale {
				if !errors.Is(err, cause) {
					t.Fatalf("damaged lock did not stop preparation: %v", err)
				}
				return
			}
			if err != nil || result.Reused || result.Current != nil || result.ReusableLock != nil || result.PreparedBase == nil {
				t.Fatalf("stale evidence did not start a fresh build: %#v, %v", result, err)
			}
		})
	}
}

func TestProviderBuildCacheAvailableTreatsOnlyAbsentStoreAsCacheMiss(t *testing.T) {
	input, _, current, _, _ := providerBuildPreparationFixture(t)
	if _, err := input.Operation.RemoveProviderStore(input.Store); err != nil {
		t.Fatal(err)
	}
	available, err := providerBuildCacheAvailable(current.Lock, input.Store)
	if err != nil || available {
		t.Fatalf("cleaned store availability = %v, %v", available, err)
	}

	if err := os.WriteFile(input.Store.Root(), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if available, err := providerBuildCacheAvailable(current.Lock, input.Store); err == nil || available {
		t.Fatalf("corrupt store availability = %v, %v", available, err)
	}
}

func TestPrepareLockedProviderBuildV1NoCacheSkipsAllCurrentLockReuse(t *testing.T) {
	input, loaded, current, selected, prepared := providerBuildPreparationFixture(t)
	input.NoCache = true
	order := []string{}
	backend := providerBuildPreparationTestBackend(t, loaded, current, selected, prepared, &order)
	backend.matches = func(CurrentBuild, CurrentBuildReuseInput) (bool, error) {
		t.Fatal("no-cache evaluated exact reuse")
		return false, nil
	}
	backend.validateCurrent = func(context.Context, *deploy.OperationLock, providerstore.Store, string, string) (CurrentBuild, bool, error) {
		t.Fatal("no-cache interpreted the current lock")
		return CurrentBuild{}, false, nil
	}
	backend.recover = func(_ context.Context, _ *deploy.OperationLock, _ providerstore.Store, _ *deploy.EnvironmentGenerationState, _ string, _ string, validateProfile providers.RequirementProfileOwnerValidator, validateBundle providers.ResolvedBundleOwnerValidator) (bool, error) {
		order = append(order, "recover")
		if err := validateProfile(providers.RequirementProfile{}); err != nil {
			t.Fatalf("no-cache recovery used the current profile schema validator: %v", err)
		}
		if err := validateBundle(providers.ResolvedBundleIdentityV1{}); err != nil {
			t.Fatalf("no-cache recovery used the current bundle schema validator: %v", err)
		}
		return true, nil
	}

	result, err := prepareLockedProviderBuildV1(context.Background(), input, backend)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reused || result.PreparedBase == nil || result.Current != nil || result.ReusableLock != nil || !result.NoCache {
		t.Fatalf("result = %#v", result)
	}
	if !reflect.DeepEqual(order, []string{"recover", "load", "select", "realize"}) {
		t.Fatalf("order = %#v", order)
	}
}

func TestPrepareLockedProviderBuildV1RealizesBaseForUnbuiltState(t *testing.T) {
	input, loaded, current, selected, prepared := providerBuildPreparationFixture(t)
	order := []string{}
	backend := providerBuildPreparationTestBackend(t, loaded, current, selected, prepared, &order)
	backend.validateCurrent = func(context.Context, *deploy.OperationLock, providerstore.Store, string, string) (CurrentBuild, bool, error) {
		order = append(order, "current")
		return CurrentBuild{}, false, nil
	}
	backend.matches = func(CurrentBuild, CurrentBuildReuseInput) (bool, error) {
		t.Fatal("unbuilt state evaluated exact reuse")
		return false, nil
	}

	result, err := prepareLockedProviderBuildV1(context.Background(), input, backend)
	if err != nil {
		t.Fatal(err)
	}
	if result.Reused || result.PreparedBase == nil || result.Current != nil || result.ReusableLock != nil {
		t.Fatalf("result = %#v", result)
	}
	if !reflect.DeepEqual(order, []string{"recover", "load", "current", "select", "realize"}) {
		t.Fatalf("order = %#v", order)
	}
}

func TestPrepareLockedProviderBuildV1StopsWhenRecoveryFails(t *testing.T) {
	input, loaded, current, selected, prepared := providerBuildPreparationFixture(t)
	want := errors.New("recovery failed")
	backend := providerBuildPreparationTestBackend(t, loaded, current, selected, prepared, &[]string{})
	backend.recover = func(context.Context, *deploy.OperationLock, providerstore.Store, *deploy.EnvironmentGenerationState, string, string, providers.RequirementProfileOwnerValidator, providers.ResolvedBundleOwnerValidator) (bool, error) {
		return false, want
	}
	backend.load = func(*deploy.OperationLock, deploy.PackageOverrideIntentV1, string, []providers.ResolvedSourceInput) (LoadedBuildRequestV1, error) {
		t.Fatal("failed recovery loaded build inputs")
		return LoadedBuildRequestV1{}, nil
	}
	_, err := prepareLockedProviderBuildV1(context.Background(), input, backend)
	if !errors.Is(err, want) {
		t.Fatalf("error = %v", err)
	}
}

func TestPrepareLockedProviderBuildV1RejectsInstalledDeploymentBeforeBackendWork(t *testing.T) {
	input, loaded, current, selected, prepared := providerBuildPreparationFixture(t)
	_, _, err := input.Operation.SetInstallationStateV1(deploy.InstallationStateV1{
		Schema: deploy.InstallationSchemaV1, Status: deploy.InstallationStatusReady,
		TargetDir: input.DeploymentDir, Scope: "system", Service: "demo",
		UnitPath: filepath.Join(input.DeploymentDir, ".reploy", "demo.service"), InstanceID: "demo-1", ComposeProject: "demo-1",
		ContainerName: "demo", NetworkName: "demo", Ports: []deploy.InstallationPortBindingV1{},
	})
	if err != nil {
		t.Fatal(err)
	}
	order := []string{}
	backend := providerBuildPreparationTestBackend(t, loaded, current, selected, prepared, &order)

	_, err = prepareLockedProviderBuildV1(t.Context(), input, backend)
	if err == nil || !strings.Contains(err.Error(), "installed deployment") || !strings.Contains(err.Error(), "staged deployment") {
		t.Fatalf("installed source error = %v", err)
	}
	if len(order) != 0 {
		t.Fatalf("backend work ran for installed source: %v", order)
	}
}

func providerBuildPreparationTestBackend(
	t *testing.T,
	loaded LoadedBuildRequestV1,
	current CurrentBuild,
	selected SelectedProviderBase,
	prepared PreparedProviderBase,
	order *[]string,
) providerBuildPreparationBackend {
	t.Helper()
	return providerBuildPreparationBackend{
		loadVerifier: func(platform blueprint.Platform) (deploy.ApplicationStartupVerifierV1, error) {
			if platform != loaded.Request.Platform {
				t.Fatal("startup verifier loaded for different platform")
			}
			verifier := deploy.ApplicationStartupVerifierContractV1()
			verifier.Artifact = rendererDigest("f")
			verifier.Size = "123"
			return verifier, nil
		},
		recover: func(_ context.Context, _ *deploy.OperationLock, _ providerstore.Store, generation *deploy.EnvironmentGenerationState, _ string, _ string, validateProfile providers.RequirementProfileOwnerValidator, validateBundle providers.ResolvedBundleOwnerValidator) (bool, error) {
			*order = append(*order, "recover")
			if generation == nil || validateProfile == nil || validateBundle == nil {
				t.Fatal("recovery did not receive current generation and validators")
			}
			return true, nil
		},
		load: func(_ *deploy.OperationLock, packageOverrides deploy.PackageOverrideIntentV1, baseImage string, sources []providers.ResolvedSourceInput) (LoadedBuildRequestV1, error) {
			*order = append(*order, "load")
			if sources == nil || !reflect.DeepEqual(packageOverrides, loaded.PackageOverrides) || baseImage != loaded.BaseImage {
				t.Fatal("build request inputs changed")
			}
			return loaded, nil
		},
		selectBase: func(_ context.Context, request providers.ResolvedRequestV1) (SelectedProviderBase, error) {
			*order = append(*order, "select")
			if !reflect.DeepEqual(request, loaded.Request) {
				t.Fatal("selected base for different request")
			}
			return selected, nil
		},
		selectCachedBase: func(_ context.Context, request providers.ResolvedRequestV1, _ deploy.ImageDescriptor) (SelectedProviderBase, bool, error) {
			*order = append(*order, "cached-select")
			if !reflect.DeepEqual(request, loaded.Request) {
				t.Fatal("selected cached base for different request")
			}
			return selected, true, nil
		},
		validateCurrent: func(context.Context, *deploy.OperationLock, providerstore.Store, string, string) (CurrentBuild, bool, error) {
			*order = append(*order, "current")
			return current, true, nil
		},
		lockedSources: func(lock deploy.BuildLockV1) ([]providers.ResolvedSourceInput, error) {
			*order = append(*order, "locked-sources")
			if !reflect.DeepEqual(lock, current.Lock) {
				t.Fatal("selected sources loaded from a different lock")
			}
			return []providers.ResolvedSourceInput{}, nil
		},
		matches: func(CurrentBuild, CurrentBuildReuseInput) (bool, error) {
			return false, nil
		},
		cacheAvailable: func(lock deploy.BuildLockV1, store providerstore.Store) (bool, error) {
			*order = append(*order, "cache")
			if !reflect.DeepEqual(lock, current.Lock) || store.Root() == "" {
				t.Fatal("cache availability checked for different inputs")
			}
			return true, nil
		},
		realizeBase: func(_ context.Context, _ providerstore.Store, got SelectedProviderBase) (PreparedProviderBase, error) {
			*order = append(*order, "realize")
			if !reflect.DeepEqual(got, selected) {
				t.Fatal("realized different selected base")
			}
			return prepared, nil
		},
	}
}
