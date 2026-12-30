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
var dockerStopLiveRun = dockerdeploy.StopLiveRunV1

const defaultRunsReadTimeout = 10 * time.Second

type dockerRunsOptions struct {
	Dir         string
	DirExplicit bool
	RunID       string
	All         bool
	JSON        bool
	Timeout     time.Duration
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
	if action != "list" && action != "inspect" && action != "stop" {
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

	switch action {
	case "list", "inspect":
		ctx, cancel := context.WithTimeout(context.Background(), options.Timeout)
		defer cancel()
		return readDockerRuns(ctx, action, options, stdout, stderr, globalOptions.DockerTimeout)
	case "stop":
		result, err := dockerStopLiveRun(context.Background(), options.Dir, options.RunID, globalOptions.DockerTimeout)
		dockerdeploy.WriteLiveRunRecoveryNoticeV1(stderr, result.Recovery)
		if err != nil {
			fmt.Fprintf(stderr, "reploy runs stop error: %v\n", err)
			return 1
		}
		if !result.Found {
			fmt.Fprintf(stdout, "No active run found for %s; it may have already finished.\n", options.RunID)
			return 0
		}
		verb := "Stopped"
		if result.Run.Status == deploy.LiveRunStatusWaitingV1 {
			verb = "Canceled"
		}
		fmt.Fprintf(stdout, "%s %s %s %s.\n", verb, result.Run.Status, result.Run.Kind, result.Run.ID)
		return 0
	default:
		panic("validated runs action was not handled")
	}
}

func readDockerRuns(ctx context.Context, action string, options dockerRunsOptions, stdout io.Writer, stderr io.Writer, dockerTimeout time.Duration) int {
	var result any
	var printText func()
	var err error
	if action == "list" {
		var list dockerdeploy.RunsListV1
		list, err = dockerListRuns(ctx, options.Dir, options.All)
		result, printText = list, func() { printRunsList(stdout, list, options.All) }
	} else {
		var run dockerdeploy.RunObservationV1
		run, err = dockerInspectRun(ctx, options.Dir, options.RunID, dockerTimeout)
		result, printText = run, func() { printRunObservation(stdout, run) }
	}
	code := 0
	if err != nil {
		fmt.Fprintf(stderr, "reploy runs %s error: %v\n", action, err)
		failure := runsErrorV1{Schema: "runs-error-v1", Operation: action, ErrorCodes: []string{runsErrorCode(options.Dir, err)}}
		if options.RunID != "" {
			failure.RunID = &options.RunID
		}
		result, printText, code = failure, func() {}, 1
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
	for index := 0; index < len(args); index++ {
		arg := args[index]
		name, value, inline := strings.Cut(arg, "=")
		if name == "--dir" || action != "stop" && (name == "--format" || name == "--timeout") {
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
		case name == "--format" && action != "stop":
			if value != "text" && value != "json" {
				return dockerRunsOptions{}, fmt.Errorf("--format must be text or json")
			}
			options.JSON = value == "json"
		case name == "--timeout" && action != "stop":
			timeout, err := time.ParseDuration(value)
			if err != nil || timeout <= 0 {
				return dockerRunsOptions{}, fmt.Errorf("--timeout must be a positive duration such as 10s")
			}
			options.Timeout = timeout
		case arg == "--all" && action == "list":
			options.All = true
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
	fmt.Fprintln(output, "       reploy [--docker-timeout DURATION] runs stop RUN_ID [--dir DIR]")
	fmt.Fprintln(output, "Run 'reploy runs --help' for live-run help.")
}

func printRunsHelp(output io.Writer) {
	fmt.Fprint(output, strings.TrimLeft(`
Usage: reploy [--docker-timeout DURATION] runs list [OPTIONS]
       reploy [--docker-timeout DURATION] runs inspect RUN_ID [OPTIONS]
       reploy [--docker-timeout DURATION] runs stop RUN_ID [--dir DIR]

List, inspect or stop app commands and shell sessions. List and inspect change
nothing. Finished app commands stay in a bounded history.

Commands:
  list            List active and waiting runs in queue order
  inspect RUN_ID  Show one run, and ask Docker about its container
  stop RUN_ID     Stop an active run or remove a waiting run from the queue

An orphaned run lost its Reploy client. Its container may still be running.

Options:
  --dir DIR           Deployment directory, default current deployment or reploy-staging
  --all               With list, also show unresolved and finished runs
  --format FORMAT     With list or inspect, print text (default) or json
  --timeout DURATION  With list or inspect, limit the whole request, default 10s
  -h, --help          Show live-run help
`, "\n"))
}
