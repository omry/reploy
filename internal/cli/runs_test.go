package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/omry/reploy/internal/dockerdeploy"
)

func TestRunsHelpAndTopLevelHelp(t *testing.T) {
	code, stdout, stderr := runCLI("runs", "--help")
	if code != 0 || stderr != "" {
		t.Fatalf("runs help: code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, want := range []string{"runs list", "runs inspect RUN_ID", "runs stop RUN_ID", "runs abandon RUN_ID --acknowledge-unverified", "--all", "--format FORMAT", "--timeout DURATION"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("runs help missing %q:\n%s", want, stdout)
		}
	}
	code, stdout, stderr = runCLI("--help")
	if code != 0 || stderr != "" || !strings.Contains(stdout, "runs         List, inspect, stop or abandon app commands and shell sessions") {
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

func TestRunsStopAndAbandonReportTheirResult(t *testing.T) {
	oldStop, oldAbandon := dockerStopRun, dockerAbandonRun
	t.Cleanup(func() { dockerStopRun, dockerAbandonRun = oldStop, oldAbandon })
	const id = "run-0000000000000001"
	run := &dockerdeploy.RunObservationV1{Found: true, RunFactsV1: dockerdeploy.RunFactsV1{RunID: id, ProcessState: "exited", CleanupState: "verified-absent"}}
	var stop dockerdeploy.RunStopV1
	var abandon dockerdeploy.RunAbandonV1
	var failure error
	var gotDocker, left time.Duration
	check := func(ctx context.Context, dir string, runID string, docker time.Duration, notice io.Writer) {
		deadline, _ := ctx.Deadline()
		gotDocker, left = docker, time.Until(deadline)
		if dir != "deployment" || runID != id {
			t.Errorf("request = %q, %q", dir, runID)
		}
		fmt.Fprint(notice, "warning: recovered\n")
	}
	dockerStopRun = func(ctx context.Context, dir string, runID string, docker time.Duration, notice io.Writer) (dockerdeploy.RunStopV1, error) {
		check(ctx, dir, runID, docker, notice)
		return stop, failure
	}
	dockerAbandonRun = func(ctx context.Context, dir string, runID string, docker time.Duration, notice io.Writer) (dockerdeploy.RunAbandonV1, error) {
		check(ctx, dir, runID, docker, notice)
		return abandon, failure
	}
	for _, test := range []struct {
		name     string
		stop     dockerdeploy.RunStopV1
		abandon  *dockerdeploy.RunAbandonV1
		failure  error
		code     int
		text     string
		jsonText string
	}{
		{"stopped", dockerdeploy.RunStopV1{Schema: "run-stop-v1", RunID: id, Found: true, Action: "stopped", Complete: true, Result: run, ErrorCodes: []string{}}, nil, nil, 0,
			id + ": stopped; process=exited; cleanup=verified-absent\n", `"complete": true`},
		{"unavailable", dockerdeploy.RunStopV1{Schema: "run-stop-v1", RunID: id, Action: "none", ErrorCodes: []string{}}, nil, nil, 0,
			id + ": unavailable; no record shows whether it ran\n", `"result": null`},
		{"incomplete", dockerdeploy.RunStopV1{Schema: "run-stop-v1", RunID: id, Found: true, Action: "none", Result: run, ErrorCodes: []string{"engine-timeout"}}, nil, errors.New("private detail"), 1,
			id + ": none; process=exited; cleanup=verified-absent\n", `"engine-timeout"`},
		{"no state", dockerdeploy.RunStopV1{}, nil, context.DeadlineExceeded, 1, "", `"runs-error-v1"`},
		{"abandoned", dockerdeploy.RunStopV1{}, &dockerdeploy.RunAbandonV1{Schema: "run-abandon-v1", RunID: id, Found: true, Action: "abandoned", ManagementReleased: true, Result: run, ErrorCodes: []string{}}, nil, 0,
			id + ": abandoned; cleanup unverified\n", `"cleanup_verified": false`},
		{"not abandoned", dockerdeploy.RunStopV1{}, &dockerdeploy.RunAbandonV1{Schema: "run-abandon-v1", RunID: id, Action: "none", ErrorCodes: []string{"run-unavailable"}}, errors.New("private detail"), 1,
			"", `"run-unavailable"`},
	} {
		stop, failure = test.stop, test.failure
		args := []string{"--docker-timeout", "9s", "runs", "stop", id, "--dir=deployment"}
		if test.abandon != nil {
			abandon = *test.abandon
			args = []string{"--docker-timeout", "9s", "runs", "abandon", id, "--acknowledge-unverified", "--dir=deployment"}
		}
		code, stdout, stderr := runCLI(args...)
		if code != test.code || stdout != test.text || !strings.HasPrefix(stderr, "warning: recovered\n") || gotDocker != 9*time.Second || left <= 28*time.Second || left > 30*time.Second {
			t.Errorf("%s: code=%d docker=%s left=%s stdout=%q stderr=%q", test.name, code, gotDocker, left, stdout, stderr)
		}
		code, stdout, stderr = runCLI(append(args, "--format=json", "--timeout=5s")...)
		if code != test.code || !json.Valid([]byte(stdout)) || !strings.Contains(stdout, test.jsonText) || strings.Contains(stdout, "private") ||
			(test.failure != nil) != strings.Contains(stderr, "error: ") || left > 5*time.Second {
			t.Errorf("%s JSON: code=%d left=%s stdout=%q stderr=%q", test.name, code, left, stdout, stderr)
		}
	}
}

func TestRunsRejectsInvalidUsageBeforeBackend(t *testing.T) {
	oldList, oldInspect, oldStop, oldAbandon := dockerListRuns, dockerInspectRun, dockerStopRun, dockerAbandonRun
	t.Cleanup(func() {
		dockerListRuns, dockerInspectRun, dockerStopRun, dockerAbandonRun = oldList, oldInspect, oldStop, oldAbandon
	})
	dockerListRuns = func(context.Context, string, bool) (dockerdeploy.RunsListV1, error) { panic("backend called") }
	dockerInspectRun = func(context.Context, string, string, time.Duration) (dockerdeploy.RunObservationV1, error) {
		panic("backend called")
	}
	dockerStopRun = func(context.Context, string, string, time.Duration, io.Writer) (dockerdeploy.RunStopV1, error) {
		panic("backend called")
	}
	dockerAbandonRun = func(context.Context, string, string, time.Duration, io.Writer) (dockerdeploy.RunAbandonV1, error) {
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
		{"runs", "stop", "run-0000000000000001", "--format", "yaml"},
		{"runs", "stop", "run-0000000000000001", "--acknowledge-unverified"},
		{"runs", "abandon", "run-0000000000000001"},
		{"runs", "abandon", "--acknowledge-unverified"},
	} {
		code, stdout, stderr := runCLI(args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "reploy runs") {
			t.Fatalf("invalid args %v: code=%d stdout=%q stderr=%q", args, code, stdout, stderr)
		}
	}
}
