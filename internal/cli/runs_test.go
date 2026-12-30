package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/dockerdeploy"
)

func TestRunsHelpAndTopLevelHelp(t *testing.T) {
	code, stdout, stderr := runCLI("runs", "--help")
	if code != 0 || stderr != "" {
		t.Fatalf("runs help: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, want := range []string{"runs list", "runs inspect RUN_ID", "runs stop RUN_ID", "--all", "--format FORMAT", "--timeout DURATION"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("runs help missing %q:\n%s", want, stdout)
		}
	}
	code, stdout, stderr = runCLI("--help")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "runs         List, inspect or stop app commands and shell sessions") {
		t.Fatalf("top-level help: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func runTextPointer(value string) *string { return &value }

func TestRunsListPrintsRowsAndHistoryColumns(t *testing.T) {
	old := dockerListRuns
	t.Cleanup(func() { dockerListRuns = old })
	exit := 7
	app := dockerdeploy.RunFactsV1{RunID: "run-0000000000000001", Kind: runTextPointer("app"), CommandName: runTextPointer("export"), CleanupState: "pending", ReasonCodes: []string{}}
	settled := app
	settled.RunID, settled.ExitCode, settled.CleanupState = "run-0000000000000002", &exit, "verified-absent"
	var gotDir string
	var gotAll bool
	var left time.Duration
	dockerListRuns = func(ctx context.Context, dir string, all bool) (dockerdeploy.RunsListV1, error) {
		deadline, _ := ctx.Deadline()
		gotDir, gotAll, left = dir, all, time.Until(deadline)
		list := dockerdeploy.RunsListV1{Schema: dockerdeploy.RunsListSchemaV1, Runs: []dockerdeploy.RunListEntryV1{{Status: "orphaned", RunFactsV1: app}}}
		if all {
			list.Runs = append(list.Runs, dockerdeploy.RunListEntryV1{Status: "exited", RunFactsV1: settled})
		}
		return list, nil
	}
	code, stdout, stderr := runCLI("runs", "list", "--dir", "deployment")
	want := "ID                    STATUS    KIND  NAME\nrun-0000000000000001  orphaned  app   export\n"
	if code != 0 || stdout != want || stderr != "" || gotDir != "deployment" || gotAll || left <= 8*time.Second || left > 10*time.Second {
		t.Fatalf("list: code=%d dir=%q all=%t left=%s stdout=%q stderr=%q", code, gotDir, gotAll, left, stdout, stderr)
	}
	code, stdout, stderr = runCLI("runs", "list", "--dir=deployment", "--all", "--timeout=1m")
	want = "ID                    STATUS    KIND  NAME    EXIT  CLEANUP\n" +
		"run-0000000000000001  orphaned  app   export  -     pending\n" +
		"run-0000000000000002  exited    app   export  7     verified-absent\n"
	if code != 0 || stdout != want || stderr != "" || !gotAll || left <= 50*time.Second {
		t.Fatalf("list --all: code=%d all=%t left=%s stdout=%q stderr=%q", code, gotAll, left, stdout, stderr)
	}
	code, stdout, _ = runCLI("runs", "list", "--dir", "deployment", "--format", "json")
	var decoded map[string]any
	if err := json.Unmarshal([]byte(stdout), &decoded); err != nil || code != 0 || decoded["schema"] != "runs-list-v1" || len(decoded["runs"].([]any)) != 1 {
		t.Fatalf("list JSON: code=%d %v\n%s", code, err, stdout)
	}

	dockerListRuns = func(context.Context, string, bool) (dockerdeploy.RunsListV1, error) {
		return dockerdeploy.RunsListV1{}, nil
	}
	for option, want := range map[string]string{"--format=text": "No active or waiting runs.\n", "--all": "No recorded runs.\n"} {
		if code, stdout, stderr := runCLI("runs", "list", "--dir", "deployment", option); code != 0 || stdout != want || stderr != "" {
			t.Fatalf("empty list %s: code=%d stdout=%q stderr=%q", option, code, stdout, stderr)
		}
	}
}

func TestRunsInspectPrintsKnownFactsAndUnavailableRuns(t *testing.T) {
	old := dockerInspectRun
	t.Cleanup(func() { dockerInspectRun = old })
	run := dockerdeploy.RunObservationV1{Schema: dockerdeploy.RunInspectSchemaV1, Found: true, EngineReachable: "no", RunFactsV1: dockerdeploy.RunFactsV1{
		RunID: "run-0000000000000001", Phase: "creating", ReasonCodes: []string{"engine-unreachable", "uncertain-create"},
	}}
	var gotTimeout time.Duration
	dockerInspectRun = func(_ context.Context, _ string, _ string, timeout time.Duration) (dockerdeploy.RunObservationV1, error) {
		gotTimeout = timeout
		return run, nil
	}
	// An unreachable engine is still a valid observation.
	code, stdout, stderr := runCLI("--docker-timeout", "9s", "runs", "inspect", run.RunID, "--dir", "deployment")
	if code != 0 || stderr != "" || gotTimeout != 9*time.Second || !strings.Contains(stdout, "Reasons:           engine-unreachable, uncertain-create\n") || strings.Contains(stdout, "Exit code") {
		t.Fatalf("inspect: code=%d timeout=%s stdout=%q stderr=%q", code, gotTimeout, stdout, stderr)
	}
	run.Found, run.EvictedCount = false, 4
	code, stdout, stderr = runCLI("runs", "inspect", run.RunID, "--dir", "deployment")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "does not show whether it ran") || !strings.Contains(stdout, "removed from history: 4") {
		t.Fatalf("missing run: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestRunsReadFailuresUseStableJSONCodes(t *testing.T) {
	oldList, oldInspect := dockerListRuns, dockerInspectRun
	t.Cleanup(func() { dockerListRuns, dockerInspectRun = oldList, oldInspect })
	for want, cause := range map[string]error{
		"request-timeout": context.DeadlineExceeded, "deployment-missing": fs.ErrNotExist,
		"access-denied": fs.ErrPermission, "state-unavailable": errors.New("secret detail"),
	} {
		failure := fmt.Errorf("private path: %w", cause)
		dockerListRuns = func(context.Context, string, bool) (dockerdeploy.RunsListV1, error) {
			return dockerdeploy.RunsListV1{}, failure
		}
		dockerInspectRun = func(context.Context, string, string, time.Duration) (dockerdeploy.RunObservationV1, error) {
			return dockerdeploy.RunObservationV1{}, failure
		}
		for _, args := range [][]string{{"runs", "list"}, {"runs", "inspect", "run-0000000000000001"}} {
			code, stdout, stderr := runCLI(append(args, "--dir", "deployment", "--format", "json")...)
			var got runsErrorV1
			if err := json.Unmarshal([]byte(stdout), &got); err != nil || code != 1 || got.Schema != "runs-error-v1" || got.Operation != args[1] ||
				(got.RunID != nil) != (len(args) == 3) || len(got.ErrorCodes) != 1 || got.ErrorCodes[0] != want || strings.Contains(stdout, "private") || !strings.Contains(stderr, failure.Error()) {
				t.Fatalf("%v: code=%d stdout=%q stderr=%q", args, code, stdout, stderr)
			}
		}
		if existing := t.TempDir(); errors.Is(cause, fs.ErrNotExist) {
			if err := os.Mkdir(filepath.Join(existing, ".reploy"), 0o700); err != nil {
				t.Fatal(err)
			}
			if _, stdout, _ := runCLI("runs", "list", "--dir", existing, "--format=json"); !strings.Contains(stdout, `"state-unavailable"`) {
				t.Fatalf("existing deployment = %s", stdout)
			}
		}
		if code, stdout, _ := runCLI("runs", "list", "--dir", "deployment"); code != 1 || stdout != "" {
			t.Fatalf("text failure: code=%d stdout=%q", code, stdout)
		}
	}
}

func TestRunsStopForwardsTimeoutAndReportsFoundOrAbsent(t *testing.T) {
	old := dockerStopLiveRun
	t.Cleanup(func() { dockerStopLiveRun = old })
	var gotDir string
	var gotID string
	var gotTimeout time.Duration
	dockerStopLiveRun = func(_ context.Context, dir string, id string, timeout time.Duration) (dockerdeploy.LiveRunStopResultV1, error) {
		gotDir, gotID, gotTimeout = dir, id, timeout
		return dockerdeploy.LiveRunStopResultV1{Found: true, Run: deploy.LiveRunV1{ID: id, Status: deploy.LiveRunStatusWaitingV1, Kind: deploy.LiveRunKindShellV1}}, nil
	}
	code, stdout, stderr := runCLI("--docker-timeout", "9s", "runs", "stop", "run-0000000000000001", "--dir=deployment")
	if code != 0 || stderr != "" || gotDir != "deployment" || gotID != "run-0000000000000001" || gotTimeout != 9*time.Second || stdout != "Canceled waiting shell run-0000000000000001.\n" {
		t.Fatalf("found stop: code=%d dir=%q id=%q timeout=%s stdout=%q stderr=%q", code, gotDir, gotID, gotTimeout, stdout, stderr)
	}
	dockerStopLiveRun = func(_ context.Context, _ string, id string, _ time.Duration) (dockerdeploy.LiveRunStopResultV1, error) {
		return dockerdeploy.LiveRunStopResultV1{Found: true, Run: deploy.LiveRunV1{ID: id, Status: deploy.LiveRunStatusActiveV1, Kind: deploy.LiveRunKindAppV1}}, nil
	}
	code, stdout, stderr = runCLI("runs", "stop", "run-0000000000000002", "--dir", "deployment")
	if code != 0 || stderr != "" || stdout != "Stopped active app run-0000000000000002.\n" {
		t.Fatalf("active stop: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	dockerStopLiveRun = func(context.Context, string, string, time.Duration) (dockerdeploy.LiveRunStopResultV1, error) {
		return dockerdeploy.LiveRunStopResultV1{}, nil
	}
	code, stdout, stderr = runCLI("runs", "stop", "run-0000000000000003", "--dir", "deployment")
	if code != 0 || stderr != "" || stdout != "No active run found for run-0000000000000003; it may have already finished.\n" {
		t.Fatalf("absent stop: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestRunsStopReportsRecoveryBeforeStopError(t *testing.T) {
	old := dockerStopLiveRun
	t.Cleanup(func() { dockerStopLiveRun = old })
	dockerStopLiveRun = func(_ context.Context, _ string, _ string, _ time.Duration) (dockerdeploy.LiveRunStopResultV1, error) {
		return dockerdeploy.LiveRunStopResultV1{
			Recovery: deploy.LiveRunRecoveryV1{Removed: []deploy.RecoveredLiveRunV1{{
				Run: deploy.LiveRunV1{
					ID: "run-0000000000000002", Kind: deploy.LiveRunKindShellV1,
					Name: "shell",
				},
				Reason: deploy.LiveRunRecoveryAbandonedOwnerV1,
			}}},
		}, errors.New("target container removal failed")
	}
	code, stdout, stderr := runCLI(
		"runs", "stop", "run-0000000000000001", "--dir", "deployment",
	)
	if code != 1 || stdout != "" ||
		!strings.Contains(stderr, "skipped abandoned shell \"shell\" (run-0000000000000002)") ||
		!strings.Contains(stderr, "reploy runs stop error: target container removal failed") {
		t.Fatalf("stop recovery error: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestRunsRejectsInvalidUsageBeforeBackend(t *testing.T) {
	oldList, oldInspect, oldStop := dockerListRuns, dockerInspectRun, dockerStopLiveRun
	t.Cleanup(func() { dockerListRuns, dockerInspectRun, dockerStopLiveRun = oldList, oldInspect, oldStop })
	dockerListRuns = func(context.Context, string, bool) (dockerdeploy.RunsListV1, error) { panic("backend called") }
	dockerInspectRun = func(context.Context, string, string, time.Duration) (dockerdeploy.RunObservationV1, error) {
		panic("backend called")
	}
	dockerStopLiveRun = func(context.Context, string, string, time.Duration) (dockerdeploy.LiveRunStopResultV1, error) {
		panic("backend called")
	}
	for _, args := range [][]string{
		{"runs"},
		{"runs", "unknown"},
		{"runs", "list", "extra"},
		{"runs", "stop"},
		{"runs", "stop", "invalid"},
		{"runs", "stop", "run-0000000000000001", "run-0000000000000002"},
		{"runs", "list", "--dir="},
		{"runs", "list", "--format", "yaml"},
		{"runs", "list", "--timeout", "0s"},
		{"runs", "list", "--timeout", "soon"},
		{"runs", "list", "--timeout"},
		{"runs", "inspect"},
		{"runs", "inspect", "invalid"},
		{"runs", "inspect", "run-0000000000000001", "--all"},
		{"runs", "stop", "run-0000000000000001", "--format", "json"},
	} {
		code, stdout, stderr := runCLI(args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "reploy runs") {
			t.Fatalf("invalid args %v: code=%d stdout=%q stderr=%q", args, code, stdout, stderr)
		}
	}
}
