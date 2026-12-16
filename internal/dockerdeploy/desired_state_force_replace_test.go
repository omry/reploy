package dockerdeploy

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/providers"
	"github.com/omry/reploy/internal/providerstore"
)

func TestForceReplaceStagedDesiredStateStopsBuiltWorkloadAndRemovesGeneration(t *testing.T) {
	t.Run("history pruned", func(t *testing.T) { testForceReplacementHistoryV1(t, false, nil) })
	t.Run("maintenance deferred", func(t *testing.T) {
		testForceReplacementHistoryV1(t, false, errors.New("failed prune "+strings.Repeat("x", 1024)))
	})
	t.Run("same environment delegates", func(t *testing.T) { testForceReplacementHistoryV1(t, true, nil) })
}

func testForceReplacementHistoryV1(t *testing.T, same bool, pruneErr error) {
	dir, operation, store, lock, state := currentBuildFixture(t, true)
	oldDocument, _ := testSelectedPlatformDocumentV1(t)
	oldDocument.Environment.ID = "demo"
	state.Blueprint = testResolvedBlueprintV1(t, oldDocument)
	state.BlueprintSource = "blueprint: old\n"
	state.Staging = &deploy.StagingStateV1{Schema: deploy.StagingStateSchemaV1}
	if err := operation.CommitStateV1(state.Current, state); err != nil {
		t.Fatal(err)
	}
	if err := operation.Unlock(); err != nil {
		t.Fatal(err)
	}

	replacement, _ := testSelectedPlatformDocumentV1(t)
	replacement.Environment.ID = "replacement"
	if same {
		replacement.Environment.ID = "demo"
	}
	replacement.Environment.Settings = &blueprint.EnvironmentSettings{RunHistory: &blueprint.RunHistorySettings{Limit: 1}}
	before := writeStageRunHistoryV1(t, dir, 3)
	var warnings bytes.Buffer
	var committed *deploy.OperationLock
	effects := []string{}
	result, err := forceReplaceStagedDesiredStateV1(t.Context(), ForceReplaceStagedDesiredStateInputV1{
		DesiredState: DesiredStateStageInputV1{
			DeploymentDir: dir, Document: replacement, BlueprintSource: "blueprint: replacement\n",
		},
	}, forceReplaceStagedDesiredStateBackendV1{
		acquire: deploy.AcquireOperationLock,
		newStore: func(got string) (providerstore.Store, error) {
			if got != dir {
				t.Fatalf("store dir = %q, want %q", got, dir)
			}
			return store, nil
		},
		recoverPending: func(context.Context, *deploy.OperationLock, providerstore.Store, *deploy.EnvironmentGenerationState, string, string) (bool, error) {
			return false, nil
		},
		admit: func(_ context.Context, gotDir string, operation *deploy.OperationLock, input ControlAdmissionInputV1) (AdmittedControlV1, error) {
			if gotDir != dir || input.Operation != deploy.ControlOperationStageV1 || input.Mode != ControlAdmissionForceV1 || input.GenerationReference != state.Current.Reference {
				t.Fatalf("force admission = %q/%#v", gotDir, input)
			}
			return AdmittedControlV1{Operation: operation, Marker: deploy.ControlMarkerV1{ID: "control-0000000000000001"}}, nil
		},
		complete: func(operation *deploy.OperationLock, marker string, _ *deploy.ControlLeaseV1) error {
			if marker != "control-0000000000000001" {
				t.Fatalf("marker = %q", marker)
			}
			return operation.Unlock()
		},
		stopOwned: func(_ context.Context, operation *deploy.OperationLock, got deploy.StateV1, gotDir string, _ RunOptions) error {
			if err := operation.RequireHeld(); err != nil {
				t.Fatal(err)
			}
			if gotDir != dir || !reflect.DeepEqual(got.Current, state.Current) {
				t.Fatalf("stop input = %q/%#v", gotDir, got)
			}
			effects = append(effects, "stop")
			return nil
		},
		removeReference: func(_ context.Context, image providers.RealizedImageV1, reference string, environment string, gotDir string) error {
			if image != lock.FinalImage || reference != state.Current.Reference || environment != "demo" || gotDir != dir {
				t.Fatalf("remove reference = %#v/%q/%q/%q", image, reference, environment, gotDir)
			}
			effects = append(effects, "remove-reference")
			return nil
		},
		commit: func(operation *deploy.OperationLock, expected *deploy.EnvironmentGenerationState, candidate deploy.StateV1) error {
			committed = operation
			effects = append(effects, "commit-state")
			return operation.CommitStateV1(expected, candidate)
		},
		warnings: &warnings,
		pruneHistory: func(op *deploy.OperationLock) error {
			if op != committed || op.RequireHeld() != nil {
				t.Fatal("prune did not use the held commit operation")
			}
			effects = append(effects, "prune")
			if pruneErr != nil {
				return pruneErr
			}
			return op.PruneRunHistoryV1()
		},
		cleanupStorage: func(op *deploy.OperationLock, store providerstore.Store, lock *deploy.BuildLockV1) error {
			effects = append(effects, "cleanup")
			return cleanupValidatedBuildStorage(op, store, lock)
		},
		stageSame: func(ctx context.Context, desired DesiredStateStageInputV1) (deploy.DesiredStateUpdateResult, error) {
			effects = append(effects, "delegate")
			return StageDesiredStateV1(ctx, desired)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if pruneErr == nil {
		requireStageHistoryPrunedV1(t, dir)
		if warnings.Len() != 0 || result.HistoryPruneError != nil {
			t.Fatalf("unexpected warning: %q, %v", warnings.String(), result.HistoryPruneError)
		}
	} else {
		if !errors.Is(result.HistoryPruneError, pruneErr) || !strings.HasPrefix(warnings.String(), "warning: run history maintenance deferred") || warnings.Len() > 700 {
			t.Fatalf("maintenance error=%v, warning=%q", result.HistoryPruneError, warnings.String())
		}
		if after, err := os.ReadFile(filepath.Join(dir, ".reploy", "run-history.json")); err != nil || !bytes.Equal(after, before) {
			t.Fatalf("history changed on failure: %v", err)
		}
	}
	if same {
		if !reflect.DeepEqual(effects, []string{"delegate"}) {
			t.Fatalf("same-environment effects = %v", effects)
		}
		return
	}
	if !reflect.DeepEqual(effects, []string{"stop", "remove-reference", "commit-state", "prune", "cleanup"}) {
		t.Fatalf("effects = %#v", effects)
	}
	if !result.Changed || result.State.Current != nil || result.State.Staging == nil || !reflect.DeepEqual(result.State.Overlay, deploy.EmptyRequestOverlayV1()) {
		t.Fatalf("result = %#v", result)
	}
	document, err := blueprint.DecodeResolvedDocumentV1(result.State.Blueprint)
	if err != nil {
		t.Fatal(err)
	}
	if document.Environment.ID != "replacement" {
		t.Fatalf("environment = %q", document.Environment.ID)
	}
}

func TestForceReplaceStagedDesiredStateKeepsOldAuthorityWhenStateCommitFails(t *testing.T) {
	dir, operation, store, _, state := currentBuildFixture(t, true)
	oldDocument, _ := testSelectedPlatformDocumentV1(t)
	oldDocument.Environment.ID = "demo"
	state.Blueprint = testResolvedBlueprintV1(t, oldDocument)
	state.BlueprintSource = "blueprint: old\n"
	state.Staging = &deploy.StagingStateV1{Schema: deploy.StagingStateSchemaV1}
	if err := operation.CommitStateV1(state.Current, state); err != nil {
		t.Fatal(err)
	}
	if err := operation.Unlock(); err != nil {
		t.Fatal(err)
	}

	replacement, _ := testSelectedPlatformDocumentV1(t)
	replacement.Environment.ID = "replacement"
	wantCommit := errors.New("state write failed")
	removed := false
	_, err := forceReplaceStagedDesiredStateV1(t.Context(), ForceReplaceStagedDesiredStateInputV1{
		DesiredState: DesiredStateStageInputV1{DeploymentDir: dir, Document: replacement, BlueprintSource: "blueprint: replacement\n"},
	}, forceReplaceStagedDesiredStateBackendV1{
		acquire:  deploy.AcquireOperationLock,
		newStore: func(string) (providerstore.Store, error) { return store, nil },
		recoverPending: func(context.Context, *deploy.OperationLock, providerstore.Store, *deploy.EnvironmentGenerationState, string, string) (bool, error) {
			return false, nil
		},
		admit: func(_ context.Context, _ string, operation *deploy.OperationLock, _ ControlAdmissionInputV1) (AdmittedControlV1, error) {
			return AdmittedControlV1{Operation: operation, Marker: deploy.ControlMarkerV1{ID: "control-0000000000000001"}}, nil
		},
		complete: func(operation *deploy.OperationLock, _ string, _ *deploy.ControlLeaseV1) error {
			return operation.Unlock()
		},
		stopOwned: func(context.Context, *deploy.OperationLock, deploy.StateV1, string, RunOptions) error { return nil },
		removeReference: func(context.Context, providers.RealizedImageV1, string, string, string) error {
			removed = true
			return nil
		},
		commit: func(*deploy.OperationLock, *deploy.EnvironmentGenerationState, deploy.StateV1) error {
			return wantCommit
		},
		pruneHistory: func(*deploy.OperationLock) error {
			t.Fatal("pruned after failed commit")
			return nil
		},
		stageSame: func(context.Context, DesiredStateStageInputV1) (deploy.DesiredStateUpdateResult, error) {
			return deploy.DesiredStateUpdateResult{}, nil
		},
	})
	if !errors.Is(err, wantCommit) || !removed {
		t.Fatalf("commit error = %v, removed reference = %t", err, removed)
	}
	locked, lockErr := deploy.AcquireOperationLock(t.Context(), dir)
	if lockErr != nil {
		t.Fatal(lockErr)
	}
	defer locked.Unlock()
	retained, found, readErr := locked.ReadStateV1()
	if readErr != nil || !found || !reflect.DeepEqual(retained.Current, state.Current) {
		t.Fatalf("retained state = %#v, found=%t, error=%v", retained, found, readErr)
	}
}
