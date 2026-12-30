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
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/omry/reploy/internal/deploy"
	"github.com/omry/reploy/internal/dockerdeploy"
)

var dockerListRuns = dockerdeploy.ListRunsV1
var dockerInspectRun = dockerdeploy.InspectRunV1
var dockerStopRun = dockerdeploy.StopRunV1
var dockerAbandonRun = dockerdeploy.AbandonRunV1

const (
	defaultRunsReadTimeout    = 10 * time.Second
	defaultRunsControlTimeout = 30 * time.Second
)

type dockerRunsOptions struct {
	Dir         string
	DirExplicit bool
	RunID       string
	All         bool
	JSON        bool
	Timeout     time.Duration
	Acknowledge bool
}

// runsErrorV1 replaces a run result when no observation could be made. It
// names only stable codes; details go to standard error.
type runsErrorV1 struct {
	Schema     string   `json:"schema"`
	Operation  string   `json:"operation"`
	RunID      *string  `json:"run_id"`
	ErrorCodes []string `json:"error_codes"`
}

func runDockerRuns(args []string, stdout io.Writer, stderr io.Writer, globalOptions globalDeploymentOptions) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "reploy runs usage error: expected command")
		printRunsShortUsage(stderr)
		return 2
	}
	if isHelpArg(args[0]) {
		printRunsHelp(stdout)
		return 0
	}
	action := args[0]
	if action != "list" && action != "inspect" && action != "stop" && action != "abandon" {
		fmt.Fprintf(stderr, "reploy runs usage error: unknown command: %s\n", action)
		printRunsShortUsage(stderr)
		return 2
	}
	if len(args) > 1 && isHelpArg(args[1]) {
		printRunsHelp(stdout)
		return 0
	}
	options, err := parseDockerRunsOptions(action, args[1:])
	if err != nil {
		fmt.Fprintf(stderr, "reploy runs %s usage error: %v\n", action, err)
		printRunsShortUsage(stderr)
		return 2
	}
	options.Dir = resolveImplicitDeploymentDir(options.Dir, options.DirExplicit, io.Discard)

	ctx, cancel := context.WithTimeout(context.Background(), options.Timeout)
	defer cancel()
	return executeDockerRuns(ctx, action, options, stdout, stderr, globalOptions.DockerTimeout)
}

func executeDockerRuns(ctx context.Context, action string, options dockerRunsOptions, stdout io.Writer, stderr io.Writer, dockerTimeout time.Duration) int {
	var result any
	var printText func()
	var err error
	// observed is false when the request ended before it could read the state.
	code, observed := 0, true
	switch action {
	case "list":
		var list dockerdeploy.RunsListV1
		list, err = dockerListRuns(ctx, options.Dir, options.All)
		result, printText, observed = list, func() { printRunsList(stdout, list, options.All) }, err == nil
	case "inspect":
		var run dockerdeploy.RunObservationV1
		run, err = dockerInspectRun(ctx, options.Dir, options.RunID, dockerTimeout)
		result, printText, observed = run, func() { printRunObservation(stdout, run) }, err == nil
	case "stop":
		var stop dockerdeploy.RunStopV1
		stop, err = dockerStopRun(ctx, options.Dir, options.RunID, dockerTimeout, stderr)
		result, printText, observed = stop, func() { printRunStop(stdout, stop) }, err == nil || stop.Found
	case "abandon":
		var abandon dockerdeploy.RunAbandonV1
		abandon, err = dockerAbandonRun(ctx, options.Dir, options.RunID, dockerTimeout, stderr)
		result, printText, observed = abandon, func() { printRunAbandon(stdout, abandon) }, err == nil || len(abandon.ErrorCodes) != 0
	}
	if err != nil {
		code = 1
		fmt.Fprintf(stderr, "reploy runs %s error: %v\n", action, err)
	}
	if !observed {
		failure := runsErrorV1{Schema: "runs-error-v1", Operation: action, ErrorCodes: []string{runsErrorCode(options.Dir, err)}}
		if options.RunID != "" {
			failure.RunID = &options.RunID
		}
		result, printText = failure, func() {}
	}
	if !options.JSON {
		printText()
		return code
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(result); err != nil {
		fmt.Fprintf(stderr, "reploy runs %s error: write result: %v\n", action, err)
		return 1
	}
	return code
}

func runsErrorCode(dir string, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "request-timeout"
	case errors.Is(err, fs.ErrNotExist):
		if _, err := os.Stat(filepath.Join(dir, ".reploy")); errors.Is(err, fs.ErrNotExist) {
			return "deployment-missing"
		}
	case errors.Is(err, fs.ErrPermission):
		return "access-denied"
	}
	return "state-unavailable"
}

func parseDockerRunsOptions(action string, args []string) (dockerRunsOptions, error) {
	options := dockerRunsOptions{Dir: dockerdeploy.DefaultDeploymentDir, Timeout: defaultRunsReadTimeout}
	if action == "stop" || action == "abandon" {
		options.Timeout = defaultRunsControlTimeout
	}
	for index := 0; index < len(args); index++ {
		arg := args[index]
		name, value, inline := strings.Cut(arg, "=")
		if name == "--dir" || name == "--format" || name == "--timeout" {
			if !inline {
				var ok bool
				if value, ok = optionValue(args, &index); !ok {
					return dockerRunsOptions{}, fmt.Errorf("%s requires a value", name)
				}
			}
		}
		switch {
		case name == "--dir":
			options.Dir = value
			options.DirExplicit = true
		case name == "--format":
			if value != "text" && value != "json" {
				return dockerRunsOptions{}, fmt.Errorf("--format must be text or json")
			}
			options.JSON = value == "json"
		case name == "--timeout":
			timeout, err := time.ParseDuration(value)
			if err != nil || timeout <= 0 {
				return dockerRunsOptions{}, fmt.Errorf("--timeout must be a positive duration such as 10s")
			}
			options.Timeout = timeout
		case arg == "--all" && action == "list":
			options.All = true
		case arg == "--acknowledge-unverified" && action == "abandon":
			options.Acknowledge = true
		default:
			if strings.HasPrefix(arg, "-") {
				return dockerRunsOptions{}, fmt.Errorf("unknown option: %s", arg)
			}
			if action == "list" {
				return dockerRunsOptions{}, fmt.Errorf("list does not accept arguments")
			}
			if options.RunID != "" {
				return dockerRunsOptions{}, fmt.Errorf("RUN_ID may only be provided once")
			}
			options.RunID = arg
		}
	}
	if options.Dir == "" {
		return dockerRunsOptions{}, fmt.Errorf("--dir must not be empty")
	}
	if action != "list" {
		if options.RunID == "" {
			return dockerRunsOptions{}, fmt.Errorf("RUN_ID is required")
		}
		if err := deploy.ValidateLiveRunIDV1(options.RunID); err != nil {
			return dockerRunsOptions{}, err
		}
	}
	if action == "abandon" && !options.Acknowledge {
		return dockerRunsOptions{}, fmt.Errorf("--acknowledge-unverified is required: a delayed container can still appear, and you must then remove it")
	}
	return options, nil
}

func printRunsList(output io.Writer, list dockerdeploy.RunsListV1, all bool) {
	if len(list.Runs) == 0 {
		if all {
			fmt.Fprintln(output, "No recorded runs.")
		} else {
			fmt.Fprintln(output, "No active or waiting runs.")
		}
		return
	}
	writer := tabwriter.NewWriter(output, 0, 0, 2, ' ', 0)
	header := "ID\tSTATUS\tKIND\tNAME"
	if all {
		header += "\tEXIT\tCLEANUP"
	}
	fmt.Fprintln(writer, header)
	for _, run := range list.Runs {
		fmt.Fprintf(writer, "%s\t%s\t%s\t%s", run.RunID, run.Status, runText(run.Kind), runText(run.CommandName))
		if all {
			fmt.Fprintf(writer, "\t%s\t%s", runNumber(run.ExitCode), run.CleanupState)
		}
		fmt.Fprintln(writer)
	}
	_ = writer.Flush()
}

func printRunObservation(output io.Writer, run dockerdeploy.RunObservationV1) {
	if !run.Found {
		fmt.Fprintf(output, "No record of %s. This does not show whether it ran.\n", run.RunID)
		fmt.Fprintf(output, "Oldest retained run: %s; removed from history: %d\n", runText(run.OldestRetainedAt), run.EvictedCount)
		return
	}
	writer := tabwriter.NewWriter(output, 0, 0, 2, ' ', 0)
	for _, line := range [][2]string{
		{"Run", run.RunID}, {"Availability", run.Availability}, {"Kind", runText(run.Kind)}, {"Assurance", runText(run.Assurance)},
		{"Command", runText(run.CommandName)}, {"Generation", runText(run.GenerationReference)},
		{"Phase", run.Phase}, {"Started", run.Started}, {"Exit code", runNumber(run.ExitCode)}, {"Client exit code", runNumber(run.ClientExitCode)},
		{"Terminal cause", runText(run.TerminalCause)}, {"Process", run.ProcessState}, {"Container", run.ContainerState},
		{"Cleanup", run.CleanupState}, {"Engine reachable", run.EngineReachable}, {"Finished", runText(run.FinishedAt)},
		{"Settled", runText(run.SettledAt)}, {"Abandoned", runText(run.AbandonedAt)},
		{"Recorded state at", run.SnapshotAt}, {"Engine observed at", runText(run.ObservedAt)}, {"Reasons", strings.Join(run.ReasonCodes, ", ")},
	} {
		if line[1] != "" && line[1] != "-" {
			fmt.Fprintf(writer, "%s:\t%s\n", line[0], line[1])
		}
	}
	_ = writer.Flush()
}

func printRunStop(output io.Writer, stop dockerdeploy.RunStopV1) {
	if stop.Result == nil {
		fmt.Fprintf(output, "%s: unavailable; no record shows whether it ran\n", stop.RunID)
		return
	}
	fmt.Fprintf(output, "%s: %s; process=%s; cleanup=%s\n", stop.RunID, stop.Action, stop.Result.ProcessState, stop.Result.CleanupState)
}

func printRunAbandon(output io.Writer, abandon dockerdeploy.RunAbandonV1) {
	if abandon.ManagementReleased {
		fmt.Fprintf(output, "%s: abandoned; cleanup unverified\n", abandon.RunID)
	}
}

func runText(value *string) string {
	if value == nil {
		return "-"
	}
	return *value
}

func runNumber(value *int) string {
	if value == nil {
		return "-"
	}
	return strconv.Itoa(*value)
}

func printRunsShortUsage(output io.Writer) {
	fmt.Fprintln(output, "Usage: reploy [--docker-timeout DURATION] runs list [--dir DIR] [--all] [--format text|json] [--timeout DURATION]")
	fmt.Fprintln(output, "       reploy [--docker-timeout DURATION] runs inspect RUN_ID [--dir DIR] [--format text|json] [--timeout DURATION]")
	fmt.Fprintln(output, "       reploy [--docker-timeout DURATION] runs stop RUN_ID [--dir DIR] [--format text|json] [--timeout DURATION]")
	fmt.Fprintln(output, "       reploy [--docker-timeout DURATION] runs abandon RUN_ID --acknowledge-unverified [--dir DIR] [--format text|json] [--timeout DURATION]")
	fmt.Fprintln(output, "Run 'reploy runs --help' for live-run help.")
}

func printRunsHelp(output io.Writer) {
	fmt.Fprint(output, strings.TrimLeft(`
Usage: reploy [--docker-timeout DURATION] runs list [OPTIONS]
       reploy [--docker-timeout DURATION] runs inspect RUN_ID [OPTIONS]
       reploy [--docker-timeout DURATION] runs stop RUN_ID [OPTIONS]
       reploy [--docker-timeout DURATION] runs abandon RUN_ID --acknowledge-unverified [OPTIONS]

List, inspect, stop or abandon app commands and shell sessions. List and inspect
change nothing. Finished app commands stay in a bounded history.

Commands:
  list            List active and waiting runs in queue order
  inspect RUN_ID  Show one run, and ask Docker about its container
  stop RUN_ID     Stop and clean up a run, or cancel a waiting one
  abandon RUN_ID  Stop tracking an app whose container was never confirmed

An orphaned run lost its Reploy client. Its container may still be running.
Repeat a stop that did not complete. It continues and never starts work.

Abandon is only for an app run that stop cannot settle, because Docker never
confirmed whether it created the container. Reploy then forgets the run without
proof of cleanup. A delayed container can still appear, and you must remove it.

Options:
  --dir DIR           Deployment directory, default current deployment or reploy-staging
  --all               With list, also show unresolved and finished runs
  --format FORMAT     Print text (default) or json
  --timeout DURATION  Limit the whole request, default 10s for list and inspect,
                      30s for stop and abandon
  --acknowledge-unverified
                      Required by abandon
  -h, --help          Show live-run help
`, "\n"))
}
