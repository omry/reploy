package dockerdeploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/canonical"
	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/providers/registry"
)

func TestStageDesiredStateV1WritesUnbuiltStateWithoutNativeProbeForSinglePlatform(t *testing.T) {
	dir := t.TempDir()
	document := targetPlatformDocument(t, "linux/amd64")

	result, err := StageDesiredStateV1(t.Context(), DesiredStateStageInputV1{DeploymentDir: dir, Document: document, Create: true})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || result.State.Current != nil || result.State.Platform.Canonical != "linux/amd64" {
		t.Fatalf("result = %#v", result)
	}
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	state, found, err := operation.ReadStateV1()
	if err != nil {
		t.Fatal(err)
	}
	if !found || !reflect.DeepEqual(state, result.State) {
		t.Fatalf("stored state = %#v, found = %v", state, found)
	}
}

func TestStageDesiredStateV1ProbesNativeOnlyForAmbiguousDefault(t *testing.T) {
	document := targetPlatformDocument(t, "linux/amd64", "linux/arm64")
	probeCalls := 0
	var selected blueprint.Platform
	result, err := stageDesiredStateV1(t.Context(), DesiredStateStageInputV1{
		DeploymentDir: t.TempDir(), Document: document,
	}, desiredStateStageBackendV1{
		probeNative: func(context.Context) (blueprint.Platform, error) {
			probeCalls++
			return targetPlatform(t, "linux/arm64"), nil
		},
		setState: func(_ context.Context, _ string, _ blueprint.Document, platform blueprint.Platform, _ string, create bool, _ *deploy.PackageOverridesV1) (deploy.DesiredStateUpdateResult, error) {
			if create {
				t.Fatal("update unexpectedly requested create-only publication")
			}
			selected = platform
			return deploy.DesiredStateUpdateResult{Changed: true}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || probeCalls != 1 || selected.Canonical != "linux/arm64" {
		t.Fatalf("result/probe/selected = %#v/%d/%#v", result, probeCalls, selected)
	}
}

func TestStageDesiredStateV1ExplicitPlatformSkipsNativeProbe(t *testing.T) {
	document := targetPlatformDocument(t, "linux/amd64", "linux/arm64")
	var selected blueprint.Platform
	_, err := stageDesiredStateV1(t.Context(), DesiredStateStageInputV1{
		DeploymentDir: t.TempDir(), Document: document, ExplicitPlatform: "linux/arm64",
	}, desiredStateStageBackendV1{
		setState: func(_ context.Context, _ string, _ blueprint.Document, platform blueprint.Platform, _ string, create bool, _ *deploy.PackageOverridesV1) (deploy.DesiredStateUpdateResult, error) {
			if create {
				t.Fatal("update unexpectedly requested create-only publication")
			}
			selected = platform
			return deploy.DesiredStateUpdateResult{}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if selected.Canonical != "linux/arm64" {
		t.Fatalf("selected = %#v", selected)
	}
}

func TestStageDesiredStateV1PreservesNoopState(t *testing.T) {
	dir := t.TempDir()
	document := targetPlatformDocument(t, "linux/amd64")
	if _, err := deploy.SetDesiredStateV1(t.Context(), dir, document, targetPlatform(t, "linux/amd64"), registry.ValidatePackageRequest); err != nil {
		t.Fatal(err)
	}

	result, err := StageDesiredStateV1(t.Context(), DesiredStateStageInputV1{DeploymentDir: dir, Document: document})
	if err != nil {
		t.Fatal(err)
	}
	if result.Changed {
		t.Fatal("unchanged desired state was rewritten")
	}
}

func TestStageDesiredStateV1CreateRefusesExistingState(t *testing.T) {
	dir := t.TempDir()
	document := targetPlatformDocument(t, "linux/amd64")
	input := DesiredStateStageInputV1{DeploymentDir: dir, Document: document, Create: true}
	if _, err := StageDesiredStateV1(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	document.Blueprint.Version = "replacement"
	input.Document = document
	if _, err := StageDesiredStateV1(t.Context(), input); !errors.Is(err, deploy.ErrDesiredStateAlreadyExists) {
		t.Fatalf("second create error = %v", err)
	}
}

func TestRestageCurrentDesiredPlatformV1RetriesHistoryMaintenance(t *testing.T) {
	dir := t.TempDir()
	document := targetPlatformDocument(t, "linux/amd64", "linux/arm64")
	document.Environment.Settings = &blueprint.EnvironmentSettings{RunHistory: &blueprint.RunHistorySettings{Limit: 1}}
	if _, err := deploy.SetDesiredStateV1(t.Context(), dir, document, targetPlatform(t, "linux/amd64"), registry.ValidatePackageRequest); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".reploy", "run-history.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := restageCurrentDesiredPlatformV1(t.Context(), dir, "linux/arm64", nil)
	if err != nil || !result.Changed || result.HistoryPruneError == nil {
		t.Fatalf("changed=%v maintenance=%v err=%v", result.Changed, result.HistoryPruneError, err)
	}
	for _, platform := range []string{"linux/arm64", "linux/amd64"} {
		writeStageRunHistoryV1(t, dir, 3)
		result, err = restageCurrentDesiredPlatformV1(t.Context(), dir, platform, nil)
		if err != nil || result.HistoryPruneError != nil || result.Changed != (platform == "linux/amd64") {
			t.Fatalf("platform %s: changed=%v maintenance=%v err=%v", platform, result.Changed, result.HistoryPruneError, err)
		}
		requireStageHistoryPrunedV1(t, dir)
	}
}

func TestRestageCurrentDesiredPlatformV1UsesNativeMatchForStoredBlueprint(t *testing.T) {
	dir := t.TempDir()
	document := targetPlatformDocument(t, "linux/amd64", "linux/arm64")
	if _, err := deploy.SetDesiredStateV1(t.Context(), dir, document, targetPlatform(t, "linux/amd64"), registry.ValidatePackageRequest); err != nil {
		t.Fatal(err)
	}
	probeCalls := 0
	result, err := restageCurrentDesiredPlatformV1(t.Context(), dir, "", func(context.Context) (blueprint.Platform, error) {
		probeCalls++
		return targetPlatform(t, "linux/arm64"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if probeCalls != 1 || !result.Changed || result.State.Platform.Canonical != "linux/arm64" {
		t.Fatalf("probe/result = %d/%#v", probeCalls, result)
	}
}

func TestRestageCurrentDesiredPlatformV1SkipsProbeForExplicitOrSingleTarget(t *testing.T) {
	tests := []struct {
		name     string
		document blueprint.Document
		explicit string
	}{
		{name: "explicit", document: targetPlatformDocument(t, "linux/amd64", "linux/arm64"), explicit: "linux/arm64"},
		{name: "single", document: targetPlatformDocument(t, "linux/amd64")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := deploy.SetDesiredStateV1(t.Context(), dir, test.document, test.document.Blueprint.Compatibility.Platforms[0], registry.ValidatePackageRequest); err != nil {
				t.Fatal(err)
			}
			result, err := restageCurrentDesiredPlatformV1(t.Context(), dir, test.explicit, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := test.document.Blueprint.Compatibility.Platforms[0]
			if test.explicit != "" {
				want = targetPlatform(t, test.explicit)
			}
			if result.State.Platform != want {
				t.Fatalf("result = %#v, want platform %#v", result, want)
			}
		})
	}
}

func TestForceRestageLegacyRejectsUndeclaredMappingOverridesBeforeEffects(t *testing.T) {
	dir := t.TempDir()
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := operation.Unlock(); err != nil {
		t.Fatal(err)
	}
	resolved, err := json.Marshal(map[string]any{
		"schema":   blueprint.ResolvedDocumentSchemaV1,
		"document": map[string]any{"Environment": map[string]any{"ID": "legacy-demo", "Components": map[string]any{}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	source := "blueprint: {schema: 1, version: 0.1.0, compatibility: {platforms: [linux/amd64]}}\nenvironment:\n  id: legacy-demo\n  components:\n    base: {image: debian:12-slim}\ndocker: {}\n"
	content, err := json.Marshal(map[string]any{
		"schema": deploy.StateSchemaV1, "blueprint": string(resolved), "blueprint_source": source,
		"platform": targetPlatform(t, "linux/amd64"), "current": nil, "deployment": nil,
		"staging": map[string]any{"schema": deploy.StagingStateSchemaV1},
		"overlay": map[string]any{"schema": deploy.RequestOverlaySchemaV1, "selected_options": []any{}, "direct_packages": []any{}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, StateFileName), content, 0o600); err != nil {
		t.Fatal(err)
	}
	overrides := "environment:\n  id: legacy-demo\n  runtime:\n    identity_mapping:\n      uids: [{container_start: 0, host_start: 100000, count: 16}]\n"
	if err := os.WriteFile(filepath.Join(dir, deploy.PackageOverridesFilename), []byte(overrides), 0o600); err != nil {
		t.Fatal(err)
	}
	before := identityGuardTreeV1(t, dir)
	_, err = ForceRestageCurrentDesiredPlatformV1(t.Context(), dir, "linux/amd64", RunOptions{})
	if err == nil || !strings.Contains(err.Error(), "override requires a blueprint declaration") {
		t.Fatalf("forced legacy recovery bypassed mapping validation: %v", err)
	}
	if after := identityGuardTreeV1(t, dir); !reflect.DeepEqual(before, after) {
		t.Fatal("rejected forced recovery changed deployment metadata")
	}
}

func TestForceRecoverLegacyComponentsStagingInvalidatesAndCleansPriorGeneration(t *testing.T) {
	dir := t.TempDir()
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	previous := &deploy.EnvironmentGenerationState{
		Reference: "reploy/env/legacy-demo:g-old",
	}
	recovered := deploy.StateV1{
		Current: nil,
		Staging: &deploy.StagingStateV1{Schema: deploy.StagingStateSchemaV1},
	}
	order := []string{}
	result, err := forceRecoverLegacyComponentsStagingV1(
		t.Context(),
		dir,
		"",
		RunOptions{DockerPreflightTimeout: 9 * time.Second},
		forceLegacyComponentsStagingBackendV1{
			acquire: func(context.Context, string) (*deploy.OperationLock, error) {
				order = append(order, "acquire")
				return operation, nil
			},
			prepare: func(
				_ *deploy.OperationLock,
				_ deploy.DesiredPlatformSelector,
				preserve bool,
			) (deploy.LegacyComponentsStagingRecoveryV1, error) {
				order = append(order, "prepare")
				if !preserve {
					t.Fatal("implicit recovery did not preserve the selected platform")
				}
				return deploy.LegacyComponentsStagingRecoveryV1{
					State:               recovered,
					PreviousCurrent:     previous,
					PreviousEnvironment: "legacy-demo",
				}, nil
			},
			admit: func(
				_ context.Context,
				gotDir string,
				gotOperation *deploy.OperationLock,
				input ControlAdmissionInputV1,
			) (AdmittedControlV1, error) {
				order = append(order, "admit")
				if gotDir != dir || gotOperation != operation ||
					input.Mode != ControlAdmissionForceV1 ||
					input.GenerationReference != previous.Reference ||
					input.DockerPreflightTimeout != 9*time.Second {
					t.Fatalf("admission = %q/%p/%#v", gotDir, gotOperation, input)
				}
				return AdmittedControlV1{
					Operation: operation,
					Marker:    deploy.ControlMarkerV1{ID: "control-0000000000000001"},
				}, nil
			},
			complete: func(got *deploy.OperationLock, marker string, _ *deploy.ControlLeaseV1) error {
				order = append(order, "complete")
				if got != operation || marker != "control-0000000000000001" {
					t.Fatalf("completion = %p/%q", got, marker)
				}
				return got.Unlock()
			},
			validateReference: func(reference, environment, gotDir string) error {
				order = append(order, "validate")
				if reference != previous.Reference ||
					environment != "legacy-demo" ||
					gotDir != dir {
					t.Fatalf(
						"validate = %q/%q/%q",
						reference,
						environment,
						gotDir,
					)
				}
				return nil
			},
			stopOwned: func(
				_ context.Context,
				got *deploy.OperationLock,
				environment string,
				gotDir string,
				options RunOptions,
			) error {
				order = append(order, "stop")
				if got != operation || gotDir != dir ||
					environment != "legacy-demo" ||
					options.DockerPreflightTimeout != 9*time.Second {
					t.Fatalf(
						"stop = %p/%q/%q/%#v",
						got,
						environment,
						gotDir,
						options,
					)
				}
				return nil
			},
			commit: func(
				got *deploy.OperationLock,
				recovery deploy.LegacyComponentsStagingRecoveryV1,
			) error {
				order = append(order, "commit")
				if got != operation || recovery.State.Current != nil {
					t.Fatalf("commit = %p/%#v", got, recovery)
				}
				return nil
			},
			removeReference: func(
				_ context.Context,
				reference string,
				environment string,
				gotDir string,
			) error {
				order = append(order, "remove")
				if reference != previous.Reference ||
					environment != "legacy-demo" ||
					gotDir != dir {
					t.Fatalf(
						"remove = %q/%q/%q",
						reference,
						environment,
						gotDir,
					)
				}
				return nil
			},
			syncControl: func(context.Context, string) (bool, error) {
				order = append(order, "sync")
				return true, nil
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{
		"acquire", "prepare", "validate", "admit", "stop",
		"remove", "commit", "complete", "sync",
	}
	if !result.Changed || result.State.Current != nil ||
		!reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("result/order = %#v/%#v", result, order)
	}
}

func TestStopLegacyStagedWorkloadForRecoveryUsesDeploymentIdentity(t *testing.T) {
	dir := t.TempDir()
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	if err := os.WriteFile(
		filepath.Join(dir, StateFileName),
		[]byte(`{"schema":"state-v1","Blueprint":{"Document":{"Environment":{"Components":{}}}}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(dir, DockerEnvFileName),
		[]byte("REPLOY_CONTAINER_NAME=unrelated-project\n"),
		0o644,
	); err != nil {
		t.Fatal(err)
	}
	wantProject, err := legacyStagedComposeProjectNameV1("legacy-demo", dir)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	err = stopLegacyStagedWorkloadForRecoveryWithV1(
		t.Context(),
		operation,
		"legacy-demo",
		dir,
		RunOptions{DockerPreflightTimeout: 11 * time.Second},
		func(ctx context.Context, project string, timeout time.Duration) error {
			calls++
			if ctx != t.Context() ||
				project != wantProject ||
				timeout != 11*time.Second {
				t.Fatalf("project removal = %v/%q/%s", ctx, project, timeout)
			}
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("project removal calls = %d", calls)
	}
}

func TestStopLegacyStagedWorkloadForRecoveryHandlesMissingRuntimeInputs(t *testing.T) {
	dir := t.TempDir()
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	calls := 0
	wantProject, err := legacyStagedComposeProjectNameV1("legacy-demo", dir)
	if err != nil {
		t.Fatal(err)
	}
	err = stopLegacyStagedWorkloadForRecoveryWithV1(
		t.Context(),
		operation,
		"legacy-demo",
		dir,
		RunOptions{},
		func(_ context.Context, project string, _ time.Duration) error {
			calls++
			if project != wantProject {
				t.Fatalf("project = %q, want %q", project, wantProject)
			}
			return nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("project removal calls = %d", calls)
	}
}

// writeStageRunHistoryV1 seeds terminal history records at hourly times.
func writeStageRunHistoryV1(t *testing.T, dir string, count int) []byte {
	t.Helper()
	boot, err := deploy.CurrentBootSessionIDV1()
	if err != nil {
		t.Fatal(err)
	}
	history := deploy.NewRunHistoryV1()
	for index := range count {
		at := time.Date(2026, 1, 1, index, 0, 0, 0, time.UTC).Format(time.RFC3339)
		history.EffectiveNow = at
		history.Records = append(history.Records, deploy.RunHistoryRecordV1{SettledAt: at, Run: deploy.AppInvocationV1{
			RunID: fmt.Sprintf("run-%016x", index+1), CommandName: "export", Environment: "demo",
			GenerationReference: "g", BuildIdentity: "sha256:" + strings.Repeat("a", 64), BootSession: boot,
			Phase: deploy.AppRunPhaseCanceledV1, Started: deploy.AppRunStartedNoV1, TerminalCause: deploy.AppRunCauseCanceledV1,
			CleanupState: deploy.AppRunCleanupNotNeededV1,
		}})
	}
	content, err := canonical.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deploy.DecodeRunHistoryV1(content); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".reploy", "run-history.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return content
}

func TestStageDesiredStateV1PrunesOnlyItsOwnHistoryAfterCommit(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	writeStageRunHistoryV1(t, dir, 3)
	otherHistory := writeStageRunHistoryV1(t, other, 3)
	document := targetPlatformDocument(t, "linux/amd64")
	document.Environment.Settings = &blueprint.EnvironmentSettings{RunHistory: &blueprint.RunHistorySettings{Limit: 1}}
	if _, err := StageDesiredStateV1(t.Context(), DesiredStateStageInputV1{DeploymentDir: dir, Document: document, Create: true}); err != nil {
		t.Fatal(err)
	}
	requireStageHistoryPrunedV1(t, dir)
	if after, _ := os.ReadFile(filepath.Join(other, ".reploy", "run-history.json")); !bytes.Equal(after, otherHistory) {
		t.Fatal("stage pruned another deployment's history")
	}
}

func requireStageHistoryPrunedV1(t *testing.T, dir string) {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, ".reploy", "run-history.json"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := deploy.DecodeRunHistoryV1(content)
	if err != nil || len(history.Records) != 1 || history.Records[0].Run.RunID != "run-0000000000000003" || history.EvictedCount != "2" {
		t.Fatalf("staged history = %#v, %v", history, err)
	}
}

func TestStageDesiredStateV1PrunesInitialOverridesAndUnchangedSettings(t *testing.T) {
	dir := t.TempDir()
	doc := targetPlatformDocument(t, "linux/amd64")
	doc.Environment.ID = "demo"
	doc.Environment.Settings = &blueprint.EnvironmentSettings{RunHistory: &blueprint.RunHistorySettings{Limit: 1}}
	input := DesiredStateStageInputV1{DeploymentDir: dir, Document: doc, Create: true, BlueprintSource: "environment: demo",
		InitialOverrides: &deploy.PackageOverridesV1{Environment: deploy.PackageOverridesEnvironmentV1{ID: "demo", PackageOverrides: map[string]map[string]deploy.PackageOverrideChoiceV1{}}}}
	for _, changed := range []bool{true, false} {
		writeStageRunHistoryV1(t, dir, 3)
		result, err := StageDesiredStateV1(t.Context(), input)
		if err != nil || result.Changed != changed || result.HistoryPruneError != nil {
			t.Fatalf("stage changed=%v, maintenance=%v, err=%v", result.Changed, result.HistoryPruneError, err)
		}
		competitor, err := deploy.AcquireOperationLock(t.Context(), dir)
		if err != nil {
			t.Fatal(err)
		}
		requireStageHistoryPrunedV1(t, dir)
		if err := competitor.Unlock(); err != nil {
			t.Fatal(err)
		}
		input.Create, input.InitialOverrides = false, nil
	}
}

func TestStageDesiredStateV1HistoryWarningAfterSuccessfulPublicationOnly(t *testing.T) {
	dir := t.TempDir()
	writeStageRunHistoryV1(t, dir, 1)
	path := filepath.Join(dir, ".reploy", "run-history.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	backend := defaultDesiredStateStageBackendV1()
	backend.warnings = &warnings
	input := DesiredStateStageInputV1{DeploymentDir: dir, Document: targetPlatformDocument(t, "linux/amd64"), Create: true}
	result, err := stageDesiredStateV1(t.Context(), input, backend)
	if err != nil || !result.Changed || result.HistoryPruneError == nil || !strings.HasPrefix(warnings.String(), "warning: run history maintenance deferred") {
		t.Fatalf("stage changed=%v, err=%v, warning=%q", result.Changed, err, warnings.String())
	}
	warnings.Reset()
	if _, err := stageDesiredStateV1(t.Context(), input, backend); !errors.Is(err, deploy.ErrDesiredStateAlreadyExists) || warnings.Len() != 0 {
		t.Fatalf("refused create: err=%v, warning=%q", err, warnings.String())
	}
	writeErr := errors.New("state commit failed")
	backend.setState = func(context.Context, string, blueprint.Document, blueprint.Platform, string, bool, *deploy.PackageOverridesV1) (deploy.DesiredStateUpdateResult, error) {
		return deploy.DesiredStateUpdateResult{}, writeErr
	}
	if _, err := stageDesiredStateV1(t.Context(), input, backend); !errors.Is(err, writeErr) || warnings.Len() != 0 {
		t.Fatalf("failed commit: err=%v, warning=%q", err, warnings.String())
	}
	if content, err := os.ReadFile(path); err != nil || string(content) != "{" {
		t.Fatalf("corrupt history changed: %q, %v", content, err)
	}
}

func TestRunHistoryMaintenanceWarningV1UnconfirmedWrite(t *testing.T) {
	for _, outcome := range []error{deploy.ErrRunHistoryPrunePublishedV1, deploy.ErrRunHistoryPruneUnknownV1} {
		var warnings bytes.Buffer
		warnRunHistoryMaintenanceV1(&warnings, fmt.Errorf("%w: %s", outcome, strings.Repeat("x", 900)))
		got := warnings.String()
		if !strings.HasPrefix(got, "warning: "+outcome.Error()) || strings.Contains(got, "previous history is retained") || len(got) > 530 {
			t.Fatalf("unconfirmed update warning = %q", got)
		}
	}
}
