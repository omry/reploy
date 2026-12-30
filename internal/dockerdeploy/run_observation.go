package dockerdeploy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/omry/reploy/internal/deploy"
)

const (
	RunInspectSchemaV1 = "run-inspect-v1"
	RunsListSchemaV1   = "runs-list-v1"

	RunAvailabilityActiveV1      = "active"
	RunAvailabilityUnresolvedV1  = "unresolved"
	RunAvailabilitySettledV1     = "settled"
	RunAvailabilityAbandonedV1   = "abandoned"
	RunAvailabilityUnavailableV1 = "unavailable"

	// RunStatusOrphanedV1 marks live ownership whose client is gone. Its
	// workload may still be running.
	RunStatusOrphanedV1 = "orphaned"
)

const runUnknownV1 = "unknown"

// RunFactsV1 are one run's public facts. Null means that Reploy does not know
// the value or that this kind of run does not record it.
type RunFactsV1 struct {
	RunID               string  `json:"run_id"`
	Availability        string  `json:"availability"`
	Kind                *string `json:"kind"`
	Assurance           *string `json:"assurance"` // null for an ordinary app with recorded ownership
	CommandName         *string `json:"command_name"`
	GenerationReference *string `json:"generation_reference"`
	Phase               string  `json:"phase"`
	Started             string  `json:"started"`
	// ExitCode is only ever a verified engine exit.
	ExitCode       *int     `json:"exit_code"`
	ExitSource     string   `json:"exit_source"`
	ClientExitCode *int     `json:"client_exit_code"`
	Managed        bool     `json:"managed"`
	TerminalCause  *string  `json:"terminal_cause"`
	ProcessState   string   `json:"process_state"`
	ContainerState string   `json:"container_state"`
	CleanupState   string   `json:"cleanup_state"`
	FinishedAt     *string  `json:"finished_at"`
	SettledAt      *string  `json:"settled_at"`
	AbandonedAt    *string  `json:"abandoned_at"`
	ReasonCodes    []string `json:"reason_codes"`
}

// RunHistoryCoverageV1 describes retained history only. It cannot show whether
// an unavailable run ever ran.
type RunHistoryCoverageV1 struct {
	OldestRetainedAt *string `json:"oldest_retained_at"`
	EvictedCount     uint64  `json:"evicted_count"`
}

type RunObservationV1 struct {
	Schema string `json:"schema"`
	Found  bool   `json:"found"`
	RunFactsV1
	EngineReachable string  `json:"engine_reachable"` // yes, no or not-probed
	SnapshotAt      string  `json:"snapshot_at"`
	ObservedAt      *string `json:"observed_at"`
	RunHistoryCoverageV1
}

type RunListEntryV1 struct {
	Status string `json:"status"`
	// SchedulingStatus is null for a run without a queue row.
	SchedulingStatus *string `json:"scheduling_status"`
	RunFactsV1
}

type RunsListV1 struct {
	Schema     string           `json:"schema"`
	SnapshotAt string           `json:"snapshot_at"`
	Runs       []RunListEntryV1 `json:"runs"`
	RunHistoryCoverageV1
}

type runObservationBackendV1 struct {
	acquire func(context.Context, string) (*deploy.OperationLock, error)
	run     commandRunner
	now     func() time.Time
}

var defaultRunObservationBackendV1 = runObservationBackendV1{
	acquire: deploy.AcquireExistingOperationLock, run: runCommandWithoutDockerPreflight, now: time.Now,
}

// ListRunsV1 reads queued, live and, with all, retained finished runs. It
// changes nothing and never contacts an engine.
func ListRunsV1(ctx context.Context, deploymentDir string, all bool) (RunsListV1, error) {
	return listRunsV1(ctx, deploymentDir, all, defaultRunObservationBackendV1)
}

func listRunsV1(ctx context.Context, deploymentDir string, all bool, backend runObservationBackendV1) (RunsListV1, error) {
	snapshot, err := readRunSnapshotV1(ctx, deploymentDir, backend)
	if err != nil {
		return RunsListV1{}, fmt.Errorf("list runs: %w", err)
	}
	list := RunsListV1{
		Schema: RunsListSchemaV1, SnapshotAt: snapshot.at, Runs: []RunListEntryV1{}, RunHistoryCoverageV1: snapshot.coverage,
	}
	for _, row := range snapshot.Queue.Runs {
		if row.Kind == deploy.LiveRunKindControlV1 {
			continue
		}
		status := string(row.Status)
		if row.Status == deploy.LiveRunStatusReadyV1 {
			status = string(deploy.LiveRunStatusWaitingV1)
		}
		facts, _ := snapshot.facts(row.ID)
		entry := RunListEntryV1{Status: status, SchedulingStatus: &status, RunFactsV1: facts}
		if facts.Availability != RunAvailabilityActiveV1 {
			entry.Status = RunStatusOrphanedV1
		}
		list.Runs = append(list.Runs, entry)
	}
	if !all {
		return list, nil
	}
	for _, runID := range snapshot.unscheduled() {
		facts, _ := snapshot.facts(runID)
		entry := RunListEntryV1{Status: RunAvailabilityUnresolvedV1, RunFactsV1: facts}
		if snapshot.Leases[runID] != deploy.QueueEntryLeaseHeldV1 {
			entry.Status = RunStatusOrphanedV1
		}
		list.Runs = append(list.Runs, entry)
	}
	for _, record := range slices.Backward(snapshot.History.Records) {
		// An interrupted retirement leaves both copies. The live one counts.
		if _, live := snapshot.Leases[record.Run.RunID]; live {
			continue
		}
		facts, _ := snapshot.facts(record.Run.RunID)
		list.Runs = append(list.Runs, RunListEntryV1{Status: facts.Phase, RunFactsV1: facts})
	}
	return list, nil
}

// InspectRunV1 reads one run and, when it can still have a container, asks the
// recorded engine about exactly that container. It changes nothing. ctx bounds
// the whole request, and dockerTimeout also bounds its engine part.
func InspectRunV1(ctx context.Context, deploymentDir string, runID string, dockerTimeout time.Duration) (RunObservationV1, error) {
	return inspectRunV1(ctx, deploymentDir, runID, dockerTimeout, defaultRunObservationBackendV1)
}

func inspectRunV1(ctx context.Context, deploymentDir string, runID string, dockerTimeout time.Duration, backend runObservationBackendV1) (RunObservationV1, error) {
	if err := deploy.ValidateLiveRunIDV1(runID); err != nil {
		return RunObservationV1{}, err
	}
	snapshot, err := readRunSnapshotV1(ctx, deploymentDir, backend)
	if err != nil {
		return RunObservationV1{}, fmt.Errorf("inspect run: %w", err)
	}
	observation, _ := snapshot.observation(runID)
	owner, live := snapshot.owner(runID)
	if !live || owner.Endpoint == "" || owner.CleanupState == deploy.AppRunCleanupVerifiedAbsentV1 || owner.CleanupState == deploy.AppRunCleanupNotNeededV1 {
		return observation, nil
	}
	limit := effectiveDockerPreflightTimeout(dockerTimeout)
	if deadline, bounded := ctx.Deadline(); bounded {
		// Keep the output wait of the last Docker command inside the request.
		limit = min(limit, time.Until(deadline)-dockerProbeWaitDelayV1)
	}
	if limit <= 0 {
		observation.addReasons("engine-timeout")
		return observation, nil
	}
	probe, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	engine, err := openRecordedAppEngineV1(probe, owner.Endpoint, owner.DaemonID, backend.run)
	var container appContainerObservationV1
	if err == nil {
		container, err = engine.observe(owner)
	}
	observed := formatRunTimeV1(backend.now())
	observation.ObservedAt = &observed
	observation.EngineReachable = "yes"
	applyContainerObservationV1(&observation, container, err)
	return observation, nil
}

func applyContainerObservationV1(observation *RunObservationV1, container appContainerObservationV1, err error) {
	facts := &observation.RunFactsV1
	unreachable := appEngineUnansweredV1(err)
	if unreachable {
		observation.EngineReachable = "no"
	} else if err == nil || errors.Is(err, errAppCreateUncertainV1) {
		// The recorded engine's answer replaces what an earlier command could
		// not learn.
		facts.ReasonCodes = slices.DeleteFunc(facts.ReasonCodes, func(reason string) bool {
			return slices.Contains([]string{"engine-timeout", "engine-unreachable", "ownership-mismatch", "uncertain-create"}, reason)
		})
	}
	facts.ProcessState, facts.ContainerState = runUnknownV1, runUnknownV1
	switch {
	case errors.Is(err, errAppOwnershipMismatchV1):
		facts.ContainerState = "mismatch"
		facts.addReasons(appDeferralReasonsV1(err)...)
	case unreachable, errors.Is(err, errAppCreateUncertainV1):
		facts.addReasons(appDeferralReasonsV1(err)...)
	case container.State == "created":
		facts.ContainerState = "present-created"
		if facts.Started != deploy.AppRunStartedYesV1 {
			facts.ProcessState, facts.Started = "not-started", deploy.AppRunStartedNoV1
		}
	case container.State == "running":
		facts.ProcessState, facts.ContainerState, facts.Started = "running", "present-running", deploy.AppRunStartedYesV1
	case container.State == "exited":
		facts.ProcessState, facts.ContainerState, facts.Started = "exited", "present-exited", deploy.AppRunStartedYesV1
		if facts.ExitCode == nil {
			facts.setExit(container.ExitCode)
		}
		if facts.FinishedAt == nil {
			facts.FinishedAt = optionalRunTextV1(container.FinishedAt)
		}
	case container.State == "absent":
		facts.ProcessState, facts.ContainerState = "absent", "absent"
	}
	if facts.ExitCode != nil && container.State != "running" {
		facts.ProcessState = "exited" // a recorded exit stays true without its container
	} else if container.State == "exited" || container.State == "absent" && facts.Started != deploy.AppRunStartedNoV1 {
		facts.addReasons("exit-unobserved")
	}
}

func appEngineUnansweredV1(err error) bool {
	return errors.Is(err, errAppEngineUnreachableV1) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

type runSnapshotV1 struct {
	deploy.AppRunSnapshotV1
	at, boot string
	coverage RunHistoryCoverageV1
}

func readRunSnapshotV1(ctx context.Context, deploymentDir string, backend runObservationBackendV1) (snapshot runSnapshotV1, err error) {
	dir, err := filepath.Abs(deploymentDir)
	if err != nil {
		return snapshot, fmt.Errorf("resolve deployment directory: %w", err)
	}
	operation, err := backend.acquire(ctx, dir)
	if err != nil {
		return snapshot, err
	}
	snapshot, err = captureRunSnapshotV1(operation, backend.now())
	return snapshot, errors.Join(err, operation.Unlock())
}

// captureRunSnapshotV1 reads one coherent state under the caller's lock.
func captureRunSnapshotV1(operation *deploy.OperationLock, now time.Time) (snapshot runSnapshotV1, err error) {
	if snapshot.boot, err = deploy.CurrentBootSessionIDV1(); err != nil {
		return snapshot, err
	}
	snapshot.at = formatRunTimeV1(now)
	if snapshot.AppRunSnapshotV1, err = operation.ReadAppRunSnapshotV1(); err != nil {
		return snapshot, err
	}
	snapshot.coverage.OldestRetainedAt = optionalRunTextV1(snapshot.History.OldestRetainedAt())
	snapshot.coverage.EvictedCount, err = strconv.ParseUint(snapshot.History.EvictedCount, 10, 64)
	return snapshot, err
}

func (snapshot runSnapshotV1) owner(runID string) (deploy.AppInvocationV1, bool) {
	return appOwnerV1(snapshot.Queue, runID)
}

func appOwnerV1(queue deploy.LiveRunQueueV1, runID string) (deploy.AppInvocationV1, bool) {
	for _, owner := range queue.AppInvocations {
		if owner.RunID == runID {
			return owner, true
		}
	}
	return deploy.AppInvocationV1{}, false
}

// lostReasons explains an owner whose client is gone, and is empty otherwise.
func (snapshot runSnapshotV1) lostReasons(owner deploy.AppInvocationV1) []string {
	if snapshot.Leases[owner.RunID] == deploy.QueueEntryLeaseHeldV1 {
		return nil
	}
	return lostAppRunReasonsV1(owner, snapshot.boot)
}

// observation returns the recorded facts of a run, before any engine answer.
func (snapshot runSnapshotV1) observation(runID string) (RunObservationV1, bool) {
	observation := RunObservationV1{
		Schema: RunInspectSchemaV1, EngineReachable: "not-probed", SnapshotAt: snapshot.at, RunHistoryCoverageV1: snapshot.coverage,
	}
	observation.RunFactsV1, observation.Found = snapshot.facts(runID)
	return observation, observation.Found
}

// facts returns what the snapshot alone shows about a run. Live state wins
// over history.
func (snapshot runSnapshotV1) facts(runID string) (RunFactsV1, bool) {
	facts := RunFactsV1{
		RunID: runID, Availability: RunAvailabilityUnavailableV1, Phase: runUnknownV1, Started: runUnknownV1, ExitSource: "unobserved",
		ProcessState: runUnknownV1, ContainerState: runUnknownV1, CleanupState: runUnknownV1, ReasonCodes: []string{},
	}
	if owner, live := snapshot.owner(runID); live {
		facts.addApp(owner)
		facts.addLive(snapshot.Leases[runID], owner.BootSession, snapshot.boot)
		if owner.RetentionAt != "" {
			facts.addReasons("history-publication-pending")
		}
		return facts, true
	}
	row, found := findLiveRunV1(snapshot.Queue, runID)
	if !found {
		// A shell, session or legacy app can lose its queue row while its
		// cleanup is still recorded.
		if session, leftover := controlledSessionOwnershipForLiveRunV1(snapshot.Queue, runID); leftover {
			row = deploy.LiveRunV1{Kind: deploy.LiveRunKindShellV1, BootSession: session.BootSession, Status: deploy.LiveRunStatusActiveV1}
			found, facts.CleanupState = true, deploy.AppRunCleanupPendingV1
		}
		for _, cleanup := range snapshot.Queue.Cleanup {
			if cleanup.RunID != runID {
				continue
			}
			row = deploy.LiveRunV1{Kind: cleanup.Kind, Name: cleanup.Name, Status: deploy.LiveRunStatusActiveV1}
			found, facts.CleanupState = true, deploy.AppRunCleanupPendingV1
			switch cleanup.Reason {
			case deploy.LiveRunRecoveryCleanupFailedV1:
				facts.CleanupState = deploy.AppRunCleanupFailedV1
			case deploy.LiveRunRecoveryPriorSessionV1:
				facts.addReasons("prior-boot-session")
			}
		}
	}
	if found {
		assurance := "legacy"
		if row.Kind == deploy.LiveRunKindAppV1 {
			assurance = "legacy-unverified"
		} else if _, controlled := controlledSessionOwnershipForLiveRunV1(snapshot.Queue, runID); controlled {
			assurance = "controlled-session"
		}
		facts.Kind, facts.Assurance = optionalRunTextV1(string(row.Kind)), &assurance
		facts.CommandName, facts.GenerationReference = optionalRunTextV1(row.Name), optionalRunTextV1(row.GenerationReference)
		facts.addLive(snapshot.Leases[runID], row.BootSession, snapshot.boot)
		if row.Status != deploy.LiveRunStatusActiveV1 {
			facts.Phase, facts.Started = deploy.AppRunPhaseWaitingV1, deploy.AppRunStartedNoV1
			facts.ProcessState, facts.ContainerState, facts.CleanupState = "not-started", "not-created", deploy.AppRunCleanupNotNeededV1
		}
		return facts, true
	}
	index := slices.IndexFunc(snapshot.History.Records, func(record deploy.RunHistoryRecordV1) bool { return record.Run.RunID == runID })
	if index < 0 {
		return facts, false
	}
	record := snapshot.History.Records[index]
	facts.addApp(record.Run)
	facts.SettledAt, facts.AbandonedAt = optionalRunTextV1(record.SettledAt), optionalRunTextV1(record.AbandonedAt)
	facts.Availability = RunAvailabilitySettledV1
	if record.AbandonedAt != "" {
		facts.Availability = RunAvailabilityAbandonedV1
	}
	return facts, true
}

// unscheduled lists the live runs without a queue row. Only their cleanup
// remains.
func (snapshot runSnapshotV1) unscheduled() []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(snapshot.Leases)), func(runID string) bool {
		_, scheduled := findLiveRunV1(snapshot.Queue, runID)
		return scheduled
	})
}

func (facts *RunFactsV1) addApp(owner deploy.AppInvocationV1) {
	facts.Kind = optionalRunTextV1(string(deploy.LiveRunKindAppV1))
	facts.CommandName, facts.GenerationReference = optionalRunTextV1(owner.CommandName), optionalRunTextV1(owner.GenerationReference)
	facts.Phase, facts.Started, facts.CleanupState = owner.Phase, owner.Started, owner.CleanupState
	facts.TerminalCause, facts.FinishedAt = optionalRunTextV1(owner.TerminalCause), optionalRunTextV1(owner.FinishedAt)
	facts.setExit(owner.ExitCode)
	facts.ClientExitCode, _ = deploy.ParseAppExitCodeV1(owner.ClientExitCode)
	facts.addReasons(owner.ReasonCodes...)
	absent := owner.CleanupState == deploy.AppRunCleanupVerifiedAbsentV1
	switch {
	case owner.ExitCode != "":
		facts.ProcessState = "exited"
	case owner.Started == deploy.AppRunStartedNoV1 && (absent || owner.CleanupState == deploy.AppRunCleanupNotNeededV1):
		facts.ProcessState = "not-started"
	case absent:
		facts.ProcessState = "absent"
	}
	switch {
	case absent:
		facts.ContainerState = "absent"
	case owner.CleanupState == deploy.AppRunCleanupNotNeededV1:
		facts.ContainerState = "not-created"
	}
}

// addLive records whether a client still holds the run. A lost lease does not
// show that the workload stopped.
func (facts *RunFactsV1) addLive(lease deploy.QueueEntryLeaseStateV1, boot string, currentBoot string) {
	facts.Managed, facts.Availability = true, RunAvailabilityActiveV1
	if lease != deploy.QueueEntryLeaseHeldV1 {
		facts.Availability = RunAvailabilityUnresolvedV1
		facts.addReasons("client-lease-lost")
	}
	if boot != "" && boot != currentBoot {
		facts.addReasons("prior-boot-session")
	}
}

func (facts *RunFactsV1) setExit(code string) {
	if facts.ExitCode, _ = deploy.ParseAppExitCodeV1(code); facts.ExitCode != nil {
		facts.ExitSource = "engine"
	}
}

func (facts *RunFactsV1) addReasons(reasons ...string) {
	if len(reasons) == 0 {
		return // keeps an empty list, which JSON must not show as null
	}
	merged := slices.Concat(facts.ReasonCodes, reasons)
	slices.Sort(merged)
	facts.ReasonCodes = slices.Compact(merged)
}

func optionalRunTextV1(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func formatRunTimeV1(at time.Time) string { return at.UTC().Truncate(time.Second).Format(time.RFC3339) }
