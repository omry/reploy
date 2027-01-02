package dockerdeploy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/buildprofile"
	"github.com/omry/reploy/internal/canonical"
	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/providers"
	"github.com/omry/reploy/internal/providerstore"
)

type LockedProviderBuildPreparationInputV1 struct {
	Operation          *deploy.OperationLock
	Store              providerstore.Store
	Environment        string
	DeploymentDir      string
	PackageOverrides   deploy.PackageOverrideIntentV1
	BaseImage          string
	Sources            []providers.ResolvedSourceInput
	LocalOverrides     []PythonLocalOverrideV1
	ReployVersion      string
	DockerPlan         DockerExecutionPlan
	NoCache            bool
	Progress           io.Writer
	ValidatedCandidate *ValidatedBuildCandidateV1
	ValidatedInputs    ValidatedBuildInputsV1
}

type LockedProviderBuildPreparationV1 struct {
	Operation        *deploy.OperationLock
	Store            providerstore.Store
	Environment      string
	DeploymentDir    string
	DockerPlan       DockerExecutionPlan
	BlueprintDigest  canonical.Digest
	ReployVersion    string
	Loaded           LoadedBuildRequestV1
	SelectedBase     SelectedProviderBase
	PreparedBase     *PreparedProviderBase
	FinalImageConfig providers.ImageConfigPolicy
	ApplicationTools *ApplicationPortableToolPlanV1
	StartupVerifier  deploy.ApplicationStartupVerifierV1
	// Current is the verified previously published generation, including when
	// it is stale. ReusableLock is the only cache input for later provider work
	// and is nil under NoCache. PublicationLock is the lock bound to the desired
	// staged blueprint when an otherwise exact current or validated build is
	// reused.
	Current            *CurrentBuild
	ReusableLock       *deploy.BuildLockV1
	PublicationLock    *deploy.BuildLockV1
	ValidatedCandidate *ValidatedBuildCandidateV1
	ValidatedInputs    ValidatedBuildInputsV1
	NoCache            bool
	ReusedCandidate    bool
	Recovered          bool
	Reused             bool
}

type providerBuildPreparationBackend struct {
	recover func(
		context.Context,
		*deploy.OperationLock,
		providerstore.Store,
		*deploy.EnvironmentGenerationState,
		string,
		string,
		providers.RequirementProfileOwnerValidator,
		providers.ResolvedBundleOwnerValidator,
	) (bool, error)
	retryValidatedCleanup func(
		context.Context,
		*deploy.OperationLock,
		providerstore.Store,
		string,
		string,
	) error
	load             func(*deploy.OperationLock, deploy.PackageOverrideIntentV1, string, []providers.ResolvedSourceInput) (LoadedBuildRequestV1, error)
	loadVerifier     func(blueprint.Platform) (deploy.ApplicationStartupVerifierV1, error)
	selectCachedBase func(context.Context, providers.ResolvedRequestV1, deploy.ImageDescriptor) (SelectedProviderBase, bool, error)
	selectBase       func(context.Context, providers.ResolvedRequestV1) (SelectedProviderBase, error)
	validateCurrent  currentBuildLoader
	lockedSources    func(deploy.BuildLockV1) ([]providers.ResolvedSourceInput, error)
	matches          func(CurrentBuild, CurrentBuildReuseInput) (bool, error)
	cacheAvailable   func(deploy.BuildLockV1, providerstore.Store) (bool, error)
	realizeBase      func(context.Context, providerstore.Store, SelectedProviderBase) (PreparedProviderBase, error)
}

// PrepareLockedProviderBuildV1 performs the read/recovery and reuse boundary
// under a caller-held deployment lock. Exact reuse first checks the current
// local base selection and avoids registry resolution when it still matches. A
// stale or absent build realizes base outputs but does not start a provider
// resolver or construct a provider layer.
func PrepareLockedProviderBuildV1(
	ctx context.Context,
	input LockedProviderBuildPreparationInputV1,
) (LockedProviderBuildPreparationV1, error) {
	if err := input.Operation.RequireWritable(); err != nil {
		return LockedProviderBuildPreparationV1{}, err
	}
	if _, err := RecoverPendingValidatedPublicationV1(ctx, input.Operation, input.Store, input.Environment, input.DeploymentDir); err != nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("recover pending validated build before preparation: %w", err)
	}
	return prepareLockedProviderBuildV1(ctx, input, providerBuildPreparationBackend{
		recover:               RecoverPendingPublication,
		retryValidatedCleanup: retryOrdinaryPendingValidatedCleanupV1,
		load:                  LoadBuildRequestWithPackageOverridesV1,
		loadVerifier:          LoadApplicationStartupVerifierV1,
		selectCachedBase:      SelectCachedProviderBase,
		selectBase:            SelectProviderBase,
		validateCurrent:       ValidateCurrentBuild,
		lockedSources:         buildLockSelectedSourcesV1,
		matches:               CurrentBuildMatches,
		cacheAvailable:        providerBuildCacheAvailable,
		realizeBase:           RealizeSelectedProviderBase,
	})
}

// retryOrdinaryPendingValidatedCleanupV1 retries retained superseded references
// and discarded owners before ordinary provider preparation. The existing
// retirement boundary validates exact retained ownership independently of
// whether the live candidate can be reused.
func retryOrdinaryPendingValidatedCleanupV1(
	ctx context.Context,
	operation *deploy.OperationLock,
	store providerstore.Store,
	environment string,
	deploymentDir string,
) error {
	return retryOrdinaryPendingValidatedCleanupWithBackendV1(
		ctx, operation, store, environment, deploymentDir,
		validatedRetirementBackend(RemoveEnvironmentGenerationReference),
	)
}

func retryOrdinaryPendingValidatedCleanupWithBackendV1(
	ctx context.Context,
	operation *deploy.OperationLock,
	store providerstore.Store,
	environment string,
	deploymentDir string,
	backend validatedRetirementBackendV1,
) error {
	if ctx == nil {
		return fmt.Errorf("retry validated cleanup before provider preparation requires a context")
	}
	if operation == nil {
		return fmt.Errorf("retry validated cleanup before provider preparation requires an operation lock")
	}
	if err := operation.RequireWritable(); err != nil {
		return err
	}
	record, found, err := operation.ReadValidatedBuildV1()
	if err != nil || !found || len(record.PendingCleanup) == 0 {
		return err
	}
	if err := operation.ValidateProviderStore(store); err != nil {
		return err
	}
	_, cleanupErrors := cleanupPendingValidatedReferencesV1(ctx, operation, record, environment, deploymentDir, backend)
	if len(cleanupErrors) != 0 {
		return errors.Join(cleanupErrors...)
	}
	return nil
}

func prepareLockedProviderBuildV1(
	ctx context.Context,
	input LockedProviderBuildPreparationInputV1,
	backend providerBuildPreparationBackend,
) (LockedProviderBuildPreparationV1, error) {
	if ctx == nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("prepare locked provider build requires a context")
	}
	if err := ctx.Err(); err != nil {
		return LockedProviderBuildPreparationV1{}, err
	}
	if input.Operation == nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("prepare locked provider build requires an operation lock")
	}
	if err := input.Operation.RequireWritable(); err != nil {
		return LockedProviderBuildPreparationV1{}, err
	}
	if input.Sources == nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("prepare locked provider build sources must use an array")
	}
	if backend.recover == nil || backend.load == nil || backend.loadVerifier == nil || backend.selectCachedBase == nil || backend.selectBase == nil || backend.validateCurrent == nil || backend.lockedSources == nil || backend.matches == nil || backend.cacheAvailable == nil || backend.realizeBase == nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("prepare locked provider build requires a complete backend")
	}
	if backend.retryValidatedCleanup == nil {
		backend.retryValidatedCleanup = retryOrdinaryPendingValidatedCleanupV1
	}
	if input.LocalOverrides == nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("prepare locked provider build local overrides must use an array")
	}

	state, found, err := input.Operation.ReadStateV1()
	if err != nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("prepare locked provider build state: %w", err)
	}
	if found && state.Deployment != nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("provider build requires a staged deployment; an installed deployment cannot be used as a build source")
	}
	var generation *deploy.EnvironmentGenerationState
	if found {
		generation = state.Current
	}
	cleanupCtx, endCleanup := buildprofile.Start(ctx, "Retry superseded validated references")
	err = backend.retryValidatedCleanup(
		cleanupCtx, input.Operation, input.Store, input.Environment, input.DeploymentDir,
	)
	endCleanup(err)
	if err != nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("prepare locked provider build validated cleanup retry: %w", err)
	}
	recoveryProfileValidator, recoveryBundleValidator := providerBuildRecoveryValidatorsV1(input.NoCache)
	recoveryCtx, endRecovery := buildprofile.Start(ctx, "Recover interrupted provider work")
	recovered, err := backend.recover(
		recoveryCtx, input.Operation, input.Store, generation, input.Environment, input.DeploymentDir,
		recoveryProfileValidator, recoveryBundleValidator,
	)
	endRecovery(err)
	if err != nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("prepare locked provider build recovery: %w", err)
	}
	_, endLoad := buildprofile.Start(ctx, "Load provider build request")
	loaded, err := backend.load(
		input.Operation, input.PackageOverrides, input.BaseImage,
		append([]providers.ResolvedSourceInput{}, input.Sources...),
	)
	endLoad(err)
	if err != nil {
		return LockedProviderBuildPreparationV1{}, err
	}
	applicationGroups, _, err := applicationPortableRequirementGroupsV1(loaded.Document)
	if err != nil {
		return LockedProviderBuildPreparationV1{}, err
	}
	hasApplicationTools := len(applicationGroups) != 0
	if _, err := RuntimePlansV1(loaded.Document, input.DockerPlan); err != nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("prepare locked provider build runtime plan: %w", err)
	}
	startupVerifier, err := backend.loadVerifier(loaded.Request.Platform)
	if err != nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("load application startup verifier: %w", err)
	}
	if err := deploy.ValidateApplicationStartupVerifierV1(startupVerifier, true); err != nil {
		return LockedProviderBuildPreparationV1{}, err
	}
	blueprintDigest, err := blueprint.DocumentDigestV1(loaded.Document)
	if err != nil {
		return LockedProviderBuildPreparationV1{}, fmt.Errorf("prepare locked provider build blueprint digest: %w", err)
	}
	result := LockedProviderBuildPreparationV1{
		Operation: input.Operation, Store: input.Store, Environment: input.Environment,
		DeploymentDir: input.DeploymentDir, DockerPlan: input.DockerPlan,
		BlueprintDigest: blueprintDigest, ReployVersion: input.ReployVersion,
		Loaded: loaded, Recovered: recovered,
		ValidatedCandidate: input.ValidatedCandidate, ValidatedInputs: input.ValidatedInputs,
		NoCache: input.NoCache, StartupVerifier: startupVerifier,
	}

	type reuseCandidate struct {
		current          CurrentBuild
		request          providers.ResolvedRequestV1
		packageOverrides deploy.PackageOverrideIntentV1
		validated        bool
	}
	var currentReuse *reuseCandidate
	if input.NoCache {
		writeProviderBuildProgress(input.Progress, "cannot reuse current build: cache disabled")
	}
	if !input.NoCache {
		currentCtx, endCurrent := buildprofile.Start(ctx, "Load current provider build")
		current, currentFound, err := backend.validateCurrent(
			currentCtx, input.Operation, input.Store, input.Environment, input.DeploymentDir,
		)
		endCurrent(err)
		if errors.Is(err, errIdentityPolicyBlueprintMismatchV1) {
			// Restaging preserves Current but replaces the desired blueprint.
			// Keep its owner in deployment state for publication/cleanup, without
			// using unbound selected bytes as old policy or cache authority.
			writeProviderBuildProgress(input.Progress, "cannot reuse current build: desired blueprint changed; fresh identity evidence required")
			currentFound = false
		} else if errors.Is(err, deploy.ErrImageDestinationEvidenceStaleV1) {
			writeProviderBuildProgress(input.Progress, "cannot reuse current build: image destination evidence is missing or stale; fresh evidence required")
			currentFound = false
		} else if err != nil {
			return LockedProviderBuildPreparationV1{}, fmt.Errorf("prepare locked provider build current generation: %w", err)
		}
		if currentFound {
			if hasApplicationTools {
				writeProviderBuildProgress(input.Progress, "cannot reuse current build: application tools require selection and validation")
			}
			result.Current = &current
			available, err := backend.cacheAvailable(current.Lock, input.Store)
			if err != nil {
				return LockedProviderBuildPreparationV1{}, fmt.Errorf("validate current provider cache: %w", err)
			}
			if available {
				lock := current.Lock
				result.ReusableLock = &lock
			}
			if !available {
				writeProviderBuildProgress(input.Progress, "cannot reuse current build: provider cache is missing")
			}
			if available && !hasApplicationTools {
				lockedSources, err := backend.lockedSources(current.Lock)
				if err != nil {
					return LockedProviderBuildPreparationV1{}, err
				}
				lockedRequest, relevantOverrides, exactSources, err := resolvedRequestForLockedBuildV1(
					loaded.Document, loaded.State.Overlay, loaded.PackageOverrides, loaded.BaseImage, loaded.Request,
					lockedSources, current.Lock, input.Store,
				)
				if err != nil {
					return LockedProviderBuildPreparationV1{}, err
				}
				if !exactSources {
					writeProviderBuildProgress(input.Progress, "cannot reuse current build: selected sources or package overrides changed")
				}
				if exactSources {
					currentReuse = &reuseCandidate{
						current: current, request: lockedRequest,
						packageOverrides: relevantOverrides,
					}
				}
			}
		}
	}
	tryReuse := func(candidate reuseCandidate, selected SelectedProviderBase) (bool, error) {
		// Source-builder requirements can be re-resolved only after dependency
		// selection snapshots the relevant local sources. A prior source-builder
		// lock therefore forces graph execution instead of turning its old plan
		// into self-fulfilling desired state. Unused mappings remain untouched.
		if portableToolPlanHasSourceBuilderScopesV1(candidate.current.Lock.PortableTools) {
			writeProviderBuildProgress(input.Progress, "cannot reuse current build: local source tools require revalidation")
			return false, nil
		}
		// Application-scoped Python bindings need the graph to reopen and
		// reverify their exact locked wheels. Reusing the prior provider bundle
		// would allow a substituted selected wheel to bypass that boundary.
		if portableToolPlanHasPythonBindingScopesV1(candidate.current.Lock.PortableTools) {
			writeProviderBuildProgress(input.Progress, "cannot reuse current build: Python tool bindings require revalidation")
			return false, nil
		}
		var portableToolPlan *providers.PortableToolPlanV1
		if candidate.current.Lock.PortableTools != nil {
			portableToolPlan = &candidate.current.Lock.PortableTools.Plan.PortableToolPlan
		}
		matches, err := backend.matches(candidate.current, CurrentBuildReuseInput{
			ResolvedRequest: candidate.request, Overlay: loaded.State.Overlay,
			PackageOverrides: candidate.packageOverrides, Base: selected.Descriptor,
			Document: loaded.Document, DockerPlan: input.DockerPlan, StartupVerifier: startupVerifier,
			PortableToolPlan: portableToolPlan, Progress: input.Progress,
		})
		if err != nil || !matches {
			return false, err
		}
		publicationLock, err := rebindCurrentBuildLockV1(candidate.current, loaded.Document)
		if err != nil {
			return false, err
		}
		result.SelectedBase = selected
		result.PublicationLock = &publicationLock
		result.Reused = true
		result.ReusedCandidate = candidate.validated
		return true, nil
	}

	var cachedSelection *SelectedProviderBase
	if currentReuse != nil {
		cached, found, err := backend.selectCachedBase(ctx, loaded.Request, currentReuse.current.Lock.Base)
		if err != nil {
			return LockedProviderBuildPreparationV1{}, err
		}
		if found {
			cachedSelection = &cached
			if reused, err := tryReuse(*currentReuse, cached); err != nil {
				return LockedProviderBuildPreparationV1{}, err
			} else if reused {
				return result, nil
			}
		} else {
			writeProviderBuildProgress(input.Progress, "cannot reuse current build: local base image is missing or unusable")
		}
	}
	writeProviderBuildProgress(input.Progress, "selecting base image")
	selectCtx, endSelect := buildprofile.Start(ctx, "Select base image")
	selected, err := backend.selectBase(selectCtx, loaded.Request)
	endSelect(err)
	if err != nil {
		return LockedProviderBuildPreparationV1{}, err
	}
	result.SelectedBase = selected
	if currentReuse != nil &&
		(cachedSelection == nil || !reflect.DeepEqual(cachedSelection.Descriptor, selected.Descriptor)) {
		if reused, err := tryReuse(*currentReuse, selected); err != nil {
			return LockedProviderBuildPreparationV1{}, err
		} else if reused {
			return result, nil
		}
	}
	if input.ValidatedCandidate != nil && !input.NoCache {
		candidate := input.ValidatedCandidate.Current
		available, err := backend.cacheAvailable(candidate.Lock, input.Store)
		if err != nil {
			return LockedProviderBuildPreparationV1{}, fmt.Errorf("validate cached build provider data: %w", err)
		}
		if available {
			result.ReusableLock = &candidate.Lock
		}
		if available && !hasApplicationTools {
			lockedSources, err := backend.lockedSources(candidate.Lock)
			if err != nil {
				return LockedProviderBuildPreparationV1{}, err
			}
			lockedRequest, relevantOverrides, exactSources, err := resolvedRequestForLockedBuildV1(
				loaded.Document, loaded.State.Overlay, loaded.PackageOverrides, loaded.BaseImage, loaded.Request,
				lockedSources, candidate.Lock, input.Store,
			)
			if err != nil {
				return LockedProviderBuildPreparationV1{}, err
			}
			if exactSources {
				if reused, err := tryReuse(reuseCandidate{
					current: candidate, request: lockedRequest,
					packageOverrides: relevantOverrides, validated: true,
				}, selected); err != nil {
					return LockedProviderBuildPreparationV1{}, err
				} else if reused {
					return result, nil
				}
			}
		}
	}

	// Source candidates supplied by an automatic runtime check exist only to
	// prove exact reuse of an already-built image. Once any other input forces
	// provider execution, local sources must re-enter through fresh wheel
	// construction rather than through the prior lock.
	result.Loaded.Request.Sources = []providers.ResolvedSourceInput{}
	if hasApplicationTools {
		config, err := ProviderFinalImageConfigV1(selected.Config)
		if err != nil {
			return LockedProviderBuildPreparationV1{}, err
		}
		applicationTools, err := PlanApplicationPortableToolsV1(ctx, PlanApplicationPortableToolsInputV1{
			Document: loaded.Document, Components: loaded.Request.Components,
			Platform: loaded.Request.Platform, Store: input.Store, Base: selected.Descriptor,
			FinalImageConfig: config, ReployVersion: input.ReployVersion,
		})
		if err != nil {
			return LockedProviderBuildPreparationV1{}, err
		}
		if applicationTools == nil || applicationTools.sealed == nil {
			return LockedProviderBuildPreparationV1{}, fmt.Errorf("application requests were not completely selected")
		}
		selected.Plan = applicationTools.sealed.providerPlan
		result.SelectedBase = selected
		result.ApplicationTools = applicationTools
		result.Loaded.Request.Components = applicationTools.ProjectedComponents
	}
	realizeCtx, endRealize := buildprofile.Start(ctx, "Inspect and realize base image")
	prepared, err := backend.realizeBase(realizeCtx, input.Store, selected)
	endRealize(err)
	if err != nil {
		return LockedProviderBuildPreparationV1{}, err
	}
	config, err := ProviderFinalImageConfigV1(prepared.Config)
	if err != nil {
		return LockedProviderBuildPreparationV1{}, err
	}
	result.PreparedBase = &prepared
	result.FinalImageConfig = config
	return result, nil
}

func portableToolPlanHasSourceBuilderScopesV1(lock *providers.PortableToolLockV1) bool {
	if lock == nil {
		return false
	}
	for _, tool := range lock.Plan.PortableToolPlan.Tools {
		if strings.HasPrefix(tool.Scope, sourceBuilderRecipeScopePrefixV1) {
			return true
		}
	}
	return false
}

// Exact image reuse needs only a real cache root. It deliberately does not
// walk or hash the locked closure; later provider or install reads validate the
// exact objects they consume. bundle clean removes the complete root, making
// that explicit operation a cheap cache miss here.
func providerBuildCacheAvailable(_ deploy.BuildLockV1, store providerstore.Store) (bool, error) {
	return store.Exists()
}
