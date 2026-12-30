package deploy

import (
	"crypto/rand"
	"fmt"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/omry/reploy/internal/canonical"
)

const (
	maxAppInvocationsV1   = 256
	maxAppRecordBytesV1   = 8 * 1024
	maxAppTextBytesV1     = 1024
	maxAppReasonCodesV1   = 16
	maxAppRunIDAttemptsV1 = 8
	maxAppExitCodeV1      = 255
)

// App run phases, start facts, cleanup states, terminal causes and control
// intents use the run-observation enums.
const (
	AppRunPhaseAdmittingV1 = "admitting"
	AppRunPhaseWaitingV1   = "waiting"
	AppRunPhaseCreatingV1  = "creating"
	AppRunPhaseCreatedV1   = "created"
	AppRunPhaseStartingV1  = "starting"
	AppRunPhaseRunningV1   = "running"
	AppRunPhaseExitedV1    = "exited"
	AppRunPhaseCanceledV1  = "canceled"
	AppRunPhaseStoppedV1   = "stopped"
	AppRunPhaseUnknownV1   = "unknown"
	AppRunPhaseAbandonedV1 = "abandoned"

	AppRunStartedYesV1     = "yes"
	AppRunStartedNoV1      = "no"
	AppRunStartedUnknownV1 = "unknown"

	AppRunCleanupNotNeededV1      = "not-needed"
	AppRunCleanupPendingV1        = "pending"
	AppRunCleanupVerifiedAbsentV1 = "verified-absent"
	AppRunCleanupFailedV1         = "failed"
	AppRunCleanupUnknownV1        = "unknown"

	AppRunCauseExitedV1              = "exited"
	AppRunCauseCanceledV1            = "canceled"
	AppRunCauseStoppedV1             = "stopped"
	AppRunCauseAbandonedUnverifiedV1 = "abandoned-unverified"

	AppRunIntentStopV1    = "stop"
	AppRunIntentCancelV1  = "cancel"
	AppRunIntentAbandonV1 = "abandon"

	AppRunReasonIDFilePublicationFailedV1 = "id-file-publication-failed"
)

var appRunReasonsV1 = []string{
	"admission-conflict", "canceled-before-create", "client-lease-lost", "completion-deferred",
	"container-cleanup-failed", "engine-timeout", "engine-unreachable", "exit-unobserved",
	"generation-changed", "history-publication-pending", AppRunReasonIDFilePublicationFailedV1,
	"ownership-mismatch", "prior-boot-session", "uncertain-create",
}

// Started facts permitted by phases that imply them; other phases accept any.
var appRunStartedByPhaseV1 = map[string][]string{
	AppRunPhaseAdmittingV1: {AppRunStartedNoV1}, AppRunPhaseWaitingV1: {AppRunStartedNoV1},
	AppRunPhaseCreatingV1: {AppRunStartedNoV1}, AppRunPhaseCreatedV1: {AppRunStartedNoV1},
	AppRunPhaseCanceledV1: {AppRunStartedNoV1}, AppRunPhaseRunningV1: {AppRunStartedYesV1},
	AppRunPhaseStartingV1:  {AppRunStartedNoV1, AppRunStartedUnknownV1},
	AppRunPhaseExitedV1:    {AppRunStartedYesV1, AppRunStartedNoV1, AppRunStartedUnknownV1},
	AppRunPhaseStoppedV1:   {AppRunStartedYesV1, AppRunStartedNoV1, AppRunStartedUnknownV1},
	AppRunPhaseUnknownV1:   {AppRunStartedYesV1, AppRunStartedNoV1, AppRunStartedUnknownV1},
	AppRunPhaseAbandonedV1: {AppRunStartedNoV1, AppRunStartedUnknownV1},
}

// AppInvocationV1 is non-scheduling ownership of one ordinary app invocation.
// It outlives its queue row until terminal history is durable. Numbers and
// times are canonical decimal and UTC RFC3339 strings.
type AppInvocationV1 struct {
	RunID               string   `json:"run_id"`
	CommandName         string   `json:"command_name"`
	Environment         string   `json:"environment"`
	GenerationReference string   `json:"generation_reference"`
	BuildIdentity       string   `json:"build_identity"`
	BootSession         string   `json:"boot_session"`
	Phase               string   `json:"phase"`
	Started             string   `json:"started"`
	Endpoint            string   `json:"endpoint,omitempty"`
	DaemonID            string   `json:"daemon_id,omitempty"`
	ContainerName       string   `json:"container_name,omitempty"`
	ContainerID         string   `json:"container_id,omitempty"`
	ControlIntent       string   `json:"control_intent,omitempty"`
	TerminalCause       string   `json:"terminal_cause,omitempty"`
	ExitCode            string   `json:"exit_code,omitempty"`
	FinishedAt          string   `json:"finished_at,omitempty"`
	ClientExitCode      string   `json:"client_exit_code,omitempty"`
	CleanupState        string   `json:"cleanup_state"`
	ReasonCodes         []string `json:"reason_codes,omitempty"`
	// RetentionAt is the first terminal retention time, assigned before
	// history publication so a repaired projection keeps it.
	RetentionAt string `json:"retention_at,omitempty"`
}

// AppRunSnapshotV1 is one coherent read of live ownership, terminal history
// and lease observations under the operation lock.
type AppRunSnapshotV1 struct {
	Queue   LiveRunQueueV1
	History RunHistoryV1
	Leases  map[string]QueueEntryLeaseStateV1
}

var appRunIDRandomV1 io.Reader = rand.Reader

// FormatAppExitCodeV1 converts an engine exit to its private form. A value
// outside 0..255 is unobserved rather than malformed.
func FormatAppExitCodeV1(code int) (string, bool) {
	if code < 0 || code > maxAppExitCodeV1 {
		return "", false
	}
	return strconv.Itoa(code), true
}

// ParseAppExitCodeV1 returns the public integer, or nil when unobserved.
func ParseAppExitCodeV1(value string) (*int, error) {
	if value == "" {
		return nil, nil
	}
	code, err := parseCanonicalDecimalV1(value, maxAppExitCodeV1)
	if err != nil {
		return nil, err
	}
	result := int(code)
	return &result, nil
}

func parseCanonicalDecimalV1(value string, limit uint64) (uint64, error) {
	number, err := strconv.ParseUint(value, 10, 64)
	if err != nil || strconv.FormatUint(number, 10) != value {
		return 0, fmt.Errorf("number %q must be a canonical unsigned decimal string", value)
	}
	if number > limit {
		return 0, fmt.Errorf("number %q exceeds %d", value, limit)
	}
	return number, nil
}

func formatCanonicalTimeV1(value time.Time) string {
	return value.UTC().Truncate(time.Second).Format(time.RFC3339)
}

func parseCanonicalTimeV1(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil || formatCanonicalTimeV1(parsed) != value {
		return time.Time{}, fmt.Errorf("time %q must be canonical UTC RFC3339", value)
	}
	return parsed, nil
}

func safeAppTextV1(value string) bool {
	return len(value) <= maxAppTextBytesV1 && safeRecoveryIdentity(value)
}

func appRunTerminalPhaseV1(phase string) bool {
	return phase == AppRunPhaseExitedV1 || phase == AppRunPhaseCanceledV1 ||
		phase == AppRunPhaseStoppedV1 || phase == AppRunPhaseAbandonedV1
}

// Only verified no-resource/removed or explicitly abandoned owners project.
func appRunProjectableV1(owner AppInvocationV1) bool {
	return appRunTerminalPhaseV1(owner.Phase) && (owner.Phase == AppRunPhaseAbandonedV1 ||
		owner.CleanupState == AppRunCleanupVerifiedAbsentV1 || owner.CleanupState == AppRunCleanupNotNeededV1)
}

func validateAppInvocationV1(owner AppInvocationV1) error {
	if err := ValidateLiveRunIDV1(owner.RunID); err != nil {
		return err
	}
	for label, value := range map[string]string{
		"command name": owner.CommandName, "environment": owner.Environment,
		"generation reference": owner.GenerationReference,
	} {
		if !safeAppTextV1(value) {
			return fmt.Errorf("app %s must be nonempty safe text of at most %d bytes", label, maxAppTextBytesV1)
		}
	}
	if !controlledSessionBuildIdentityPatternV1.MatchString(owner.BuildIdentity) {
		return fmt.Errorf("app build identity must be a sha256 digest")
	}
	if err := validateBootSessionIDV1(owner.BootSession); err != nil {
		return err
	}
	allowedStarted, knownPhase := appRunStartedByPhaseV1[owner.Phase]
	if !knownPhase || !slices.Contains(allowedStarted, owner.Started) {
		return fmt.Errorf("app phase %q and started %q are not a valid combination", owner.Phase, owner.Started)
	}
	if !slices.Contains([]string{AppRunCleanupNotNeededV1, AppRunCleanupPendingV1, AppRunCleanupVerifiedAbsentV1,
		AppRunCleanupFailedV1, AppRunCleanupUnknownV1}, owner.CleanupState) {
		return fmt.Errorf("app cleanup state %q is invalid", owner.CleanupState)
	}
	planned := owner.Endpoint != "" || owner.DaemonID != "" || owner.ContainerName != ""
	if planned {
		if err := validateControlledSessionDockerEndpointV1(owner.Endpoint); err != nil {
			return fmt.Errorf("app engine identity is partial: %w", err)
		}
		if !safeAppTextV1(owner.Endpoint) || !safeAppTextV1(owner.DaemonID) || !safeAppTextV1(owner.ContainerName) {
			return fmt.Errorf("app endpoint, daemon ID and container name must be recorded together as safe text")
		}
	}
	if owner.ContainerID != "" && (!planned || !controlledSessionContainerIDPatternV1.MatchString(owner.ContainerID)) {
		return fmt.Errorf("app container ID must be 64 lowercase hexadecimal characters with its engine identity")
	}
	if owner.ContainerID != "" && owner.CleanupState == AppRunCleanupNotNeededV1 {
		return fmt.Errorf("a created app container requires cleanup or verified absence")
	}
	switch owner.Phase {
	case AppRunPhaseAdmittingV1, AppRunPhaseWaitingV1:
		if planned {
			return fmt.Errorf("pre-create app phase %q cannot name engine resources", owner.Phase)
		}
	case AppRunPhaseCreatingV1:
		if !planned {
			return fmt.Errorf("creating app run requires its endpoint, daemon ID and planned name")
		}
	case AppRunPhaseCreatedV1, AppRunPhaseStartingV1, AppRunPhaseRunningV1:
		if owner.ContainerID == "" {
			return fmt.Errorf("app phase %q requires the full container ID", owner.Phase)
		}
	case AppRunPhaseCanceledV1:
		if owner.ContainerID != "" {
			return fmt.Errorf("canceled app run cannot name a created container")
		}
	case AppRunPhaseAbandonedV1:
		if owner.ControlIntent != AppRunIntentAbandonV1 || owner.CleanupState != AppRunCleanupUnknownV1 {
			return fmt.Errorf("abandoned app run requires abandon intent and unknown cleanup")
		}
	}
	if owner.TerminalCause != "" && (!slices.Contains([]string{AppRunCauseExitedV1, AppRunCauseCanceledV1,
		AppRunCauseStoppedV1, AppRunCauseAbandonedUnverifiedV1}, owner.TerminalCause) ||
		!appRunTerminalPhaseV1(owner.Phase) && owner.Phase != AppRunPhaseUnknownV1) {
		return fmt.Errorf("app terminal cause %q is invalid for phase %q", owner.TerminalCause, owner.Phase)
	}
	if (owner.TerminalCause == AppRunCauseAbandonedUnverifiedV1) != (owner.Phase == AppRunPhaseAbandonedV1) {
		return fmt.Errorf("abandoned-unverified cause and abandoned phase must be recorded together")
	}
	if owner.ControlIntent != "" && !slices.Contains([]string{AppRunIntentStopV1, AppRunIntentCancelV1, AppRunIntentAbandonV1}, owner.ControlIntent) ||
		owner.ControlIntent == AppRunIntentAbandonV1 && (!planned || owner.ContainerID != "") {
		return fmt.Errorf("app control intent %q is invalid", owner.ControlIntent)
	}
	if owner.ExitCode != "" {
		if _, err := parseCanonicalDecimalV1(owner.ExitCode, maxAppExitCodeV1); err != nil {
			return fmt.Errorf("app engine exit: %w", err)
		}
		if owner.ContainerID == "" {
			return fmt.Errorf("app engine exit requires a known container")
		}
	}
	if owner.ClientExitCode != "" {
		if _, err := parseCanonicalDecimalV1(owner.ClientExitCode, maxAppExitCodeV1); err != nil {
			return fmt.Errorf("app client exit: %w", err)
		}
	}
	for _, value := range []string{owner.FinishedAt, owner.RetentionAt} {
		if value != "" {
			if _, err := parseCanonicalTimeV1(value); err != nil {
				return err
			}
		}
	}
	if owner.RetentionAt != "" && !appRunProjectableV1(owner) {
		return fmt.Errorf("app run retention time requires verified cleanup or abandonment")
	}
	if len(owner.ReasonCodes) > maxAppReasonCodesV1 {
		return fmt.Errorf("app run records more than %d reason codes", maxAppReasonCodesV1)
	}
	for index, reason := range owner.ReasonCodes {
		if !slices.Contains(appRunReasonsV1, reason) || index > 0 && owner.ReasonCodes[index-1] >= reason {
			return fmt.Errorf("app reason codes must be known, sorted and unique")
		}
	}
	// The terminal projection must also fit, so measure it with a retention
	// time of the same canonical length.
	projected := owner
	if projected.RetentionAt == "" {
		projected.RetentionAt = formatCanonicalTimeV1(time.Unix(0, 0))
	}
	if err := requireAppRecordFitsV1(owner); err != nil {
		return err
	}
	return requireAppRecordFitsV1(projectRunHistoryRecordV1(projected))
}

func requireAppRecordFitsV1(value any) error {
	content, err := canonical.Marshal(value)
	if err != nil {
		return err
	}
	if len(content) > maxAppRecordBytesV1 {
		return fmt.Errorf("encoded app run record has %d bytes; the limit is %d", len(content), maxAppRecordBytesV1)
	}
	return nil
}

// mergeAppInvocationV1 fills unknown facts. Identity is immutable, a prior
// control intent fixes cause against a late natural exit, and durable terminal
// facts and phases persist.
func mergeAppInvocationV1(existing AppInvocationV1, next AppInvocationV1) (AppInvocationV1, error) {
	if existing.RunID != next.RunID || existing.CommandName != next.CommandName || existing.Environment != next.Environment ||
		existing.GenerationReference != next.GenerationReference || existing.BuildIdentity != next.BuildIdentity ||
		existing.BootSession != next.BootSession {
		return AppInvocationV1{}, fmt.Errorf("app run %q immutable identity changed", existing.RunID)
	}
	merged := existing
	for _, field := range []struct{ current, requested *string }{
		{&merged.Endpoint, &next.Endpoint}, {&merged.DaemonID, &next.DaemonID},
		{&merged.ContainerName, &next.ContainerName}, {&merged.ContainerID, &next.ContainerID},
	} {
		if *field.requested != "" && *field.current != "" && *field.current != *field.requested {
			return AppInvocationV1{}, fmt.Errorf("app run %q recorded engine identity changed", existing.RunID)
		}
		if *field.current == "" {
			*field.current = *field.requested
		}
	}
	for _, field := range []struct{ current, requested *string }{
		{&merged.TerminalCause, &next.TerminalCause}, {&merged.ExitCode, &next.ExitCode},
		{&merged.FinishedAt, &next.FinishedAt}, {&merged.ClientExitCode, &next.ClientExitCode},
	} {
		if *field.current == "" {
			*field.current = *field.requested
		}
	}
	if existing.TerminalCause == "" && next.TerminalCause == AppRunCauseExitedV1 {
		switch existing.ControlIntent {
		case AppRunIntentStopV1:
			merged.TerminalCause = AppRunCauseStoppedV1
		case AppRunIntentCancelV1:
			merged.TerminalCause = AppRunCauseCanceledV1
		}
	}
	if merged.ControlIntent == "" || next.ControlIntent == AppRunIntentAbandonV1 && existing.TerminalCause == "" {
		if next.ControlIntent != "" {
			merged.ControlIntent = next.ControlIntent
		}
	}
	if !appRunTerminalPhaseV1(existing.Phase) && next.Phase != "" {
		merged.Phase = next.Phase
	}
	if existing.Started != AppRunStartedYesV1 && next.Started != "" {
		merged.Started = next.Started
	}
	if existing.CleanupState != AppRunCleanupVerifiedAbsentV1 && next.CleanupState != "" {
		merged.CleanupState = next.CleanupState
	}
	merged.ReasonCodes = mergeAppRunReasonsV1(existing.ReasonCodes, next.ReasonCodes)
	if existing.RetentionAt != "" && !reflect.DeepEqual(merged, existing) {
		return AppInvocationV1{}, fmt.Errorf("app run %q terminal projection facts are frozen", existing.RunID)
	}
	if err := validateAppInvocationV1(merged); err != nil {
		return AppInvocationV1{}, fmt.Errorf("merge app run %q: %w", existing.RunID, err)
	}
	return merged, nil
}

func mergeAppRunReasonsV1(existing []string, added []string) []string {
	merged := slices.Concat(existing, added)
	sort.Strings(merged)
	merged = slices.Compact(merged)
	if len(merged) == 0 {
		return nil
	}
	return merged
}

// AllocateAppRunIDV1 returns an ID absent from every live and retained
// record. Exhaustion refuses; it never evicts ownership.
func (lock *OperationLock) AllocateAppRunIDV1() (string, error) {
	if lock == nil {
		return "", fmt.Errorf("allocate app run ID requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireWritableLocked(); err != nil {
		return "", err
	}
	_, _, used, err := lock.readAppRunIDsLockedV1()
	if err != nil {
		return "", err
	}
	for attempt := 0; attempt < maxAppRunIDAttemptsV1; attempt++ {
		id, err := newLiveRunIDV1(appRunIDRandomV1)
		if err != nil {
			return "", err
		}
		if !used[id] {
			return id, nil
		}
	}
	return "", fmt.Errorf("allocate app run ID: %d attempts collided with retained runs", maxAppRunIDAttemptsV1)
}

func (lock *OperationLock) readAppRunIDsLockedV1() (string, LiveRunQueueV1, map[string]bool, error) {
	directory, err := lock.controlLeaseDirectoryLockedV1()
	if err != nil {
		return "", LiveRunQueueV1{}, nil, err
	}
	queue, _, err := readLiveRunQueuePathV1(filepath.Join(directory, liveRunQueueFilenameV1))
	if err != nil {
		return "", LiveRunQueueV1{}, nil, err
	}
	history, _, err := readRunHistoryPathV1(filepath.Join(directory, runHistoryFilenameV1))
	if err != nil {
		return "", LiveRunQueueV1{}, nil, err
	}
	used := map[string]bool{}
	for _, run := range queue.Runs {
		used[run.ID] = true
	}
	for _, cleanup := range queue.Cleanup {
		used[cleanup.RunID] = true
	}
	for _, ownership := range queue.ControlledSessions {
		used[ownership.LiveRunID] = true
	}
	for _, owner := range queue.AppInvocations {
		used[owner.RunID] = true
	}
	for _, record := range history.Records {
		used[record.Run.RunID] = true
	}
	return directory, queue, used, nil
}

// AdmitAppInvocationV1 publishes admitting ownership for a lease-holding
// caller. Only identity fields are taken from owner. It refuses at the
// protected-owner capacity instead of evicting ownership.
func (lock *OperationLock) AdmitAppInvocationV1(owner AppInvocationV1) (AppInvocationV1, error) {
	if lock == nil {
		return AppInvocationV1{}, fmt.Errorf("admit app run requires an operation lock")
	}
	boot, err := CurrentBootSessionIDV1()
	if err != nil {
		return AppInvocationV1{}, err
	}
	admitted := AppInvocationV1{
		RunID: owner.RunID, CommandName: owner.CommandName, Environment: owner.Environment,
		GenerationReference: owner.GenerationReference, BuildIdentity: owner.BuildIdentity, BootSession: boot,
		Phase: AppRunPhaseAdmittingV1, Started: AppRunStartedNoV1, CleanupState: AppRunCleanupNotNeededV1,
	}
	if err := validateAppInvocationV1(admitted); err != nil {
		return AppInvocationV1{}, err
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireWritableLocked(); err != nil {
		return AppInvocationV1{}, err
	}
	directory, queue, used, err := lock.readAppRunIDsLockedV1()
	if err != nil {
		return AppInvocationV1{}, err
	}
	if used[admitted.RunID] {
		return AppInvocationV1{}, fmt.Errorf("app run ID %q is already recorded", admitted.RunID)
	}
	if state, err := probeQueueEntryLeaseV1(directory, admitted.RunID); err != nil || state != QueueEntryLeaseHeldV1 {
		return AppInvocationV1{}, fmt.Errorf("app run %q lease is not held: %v", admitted.RunID, err)
	}
	if len(queue.AppInvocations) >= maxAppInvocationsV1 {
		return AppInvocationV1{}, fmt.Errorf("deployment already protects %d app runs; settle or stop one first", maxAppInvocationsV1)
	}
	insert := sort.Search(len(queue.AppInvocations), func(index int) bool {
		return queue.AppInvocations[index].RunID >= admitted.RunID
	})
	queue.AppInvocations = slices.Insert(queue.AppInvocations, insert, admitted)
	if err := commitLiveRunQueuePathV1(filepath.Join(directory, liveRunQueueFilenameV1), queue); err != nil {
		return AppInvocationV1{}, err
	}
	return admitted, nil
}

// RecordAppInvocationV1 merges new facts into existing live ownership. It
// never recreates an owner that another actor already retired.
func (lock *OperationLock) RecordAppInvocationV1(next AppInvocationV1) (AppInvocationV1, error) {
	if lock == nil {
		return AppInvocationV1{}, fmt.Errorf("record app run requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireRetirementLocked(); err != nil {
		return AppInvocationV1{}, err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return AppInvocationV1{}, err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return AppInvocationV1{}, err
	}
	index := slices.IndexFunc(queue.AppInvocations, func(owner AppInvocationV1) bool { return owner.RunID == next.RunID })
	if index < 0 {
		return AppInvocationV1{}, fmt.Errorf("app run %q has no live ownership", next.RunID)
	}
	existing := queue.AppInvocations[index]
	if next.RetentionAt != "" && next.RetentionAt != existing.RetentionAt {
		return AppInvocationV1{}, fmt.Errorf("only settlement can assign the retention time for app run %q", next.RunID)
	}
	merged, err := mergeAppInvocationV1(existing, next)
	if err != nil {
		return AppInvocationV1{}, err
	}
	if len(lock.retirementState) != 0 && merged.Phase != existing.Phase &&
		slices.Contains([]string{AppRunPhaseCreatingV1, AppRunPhaseCreatedV1, AppRunPhaseStartingV1, AppRunPhaseRunningV1}, merged.Phase) {
		return AppInvocationV1{}, fmt.Errorf("terminal removal cannot advance app run %q toward start", next.RunID)
	}
	if reflect.DeepEqual(merged, existing) {
		if err := syncAtomicStateFileDirectory(filepath.Dir(path)); err != nil {
			return AppInvocationV1{}, fmt.Errorf("confirm live app run durability: %w", err)
		}
		return merged, nil
	}
	queue.AppInvocations[index] = merged
	if err := commitLiveRunQueuePathV1(path, queue); err != nil {
		return AppInvocationV1{}, err
	}
	return merged, nil
}

// ReadAppRunSnapshotV1 reads ownership and history and probes leases without
// creating, unlinking, repairing or pruning anything. It works under
// AcquireExistingOperationLock.
func (lock *OperationLock) ReadAppRunSnapshotV1() (AppRunSnapshotV1, error) {
	if lock == nil {
		return AppRunSnapshotV1{}, fmt.Errorf("read app runs requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	directory, err := lock.controlLeaseDirectoryLockedV1()
	if err != nil {
		return AppRunSnapshotV1{}, err
	}
	snapshot := AppRunSnapshotV1{Leases: map[string]QueueEntryLeaseStateV1{}}
	if snapshot.Queue, _, err = readLiveRunQueuePathV1(filepath.Join(directory, liveRunQueueFilenameV1)); err != nil {
		return AppRunSnapshotV1{}, err
	}
	if snapshot.History, _, err = readRunHistoryPathV1(filepath.Join(directory, runHistoryFilenameV1)); err != nil {
		return AppRunSnapshotV1{}, err
	}
	// A published projection can coexist with its live owner only while
	// retirement is pending. Both copies must describe the same facts.
	live := make(map[string]*AppInvocationV1, len(snapshot.Queue.AppInvocations))
	for _, run := range snapshot.Queue.Runs {
		live[run.ID] = nil
	}
	for _, cleanup := range snapshot.Queue.Cleanup {
		live[cleanup.RunID] = nil
	}
	for _, session := range snapshot.Queue.ControlledSessions {
		live[session.LiveRunID] = nil
	}
	for i := range snapshot.Queue.AppInvocations {
		owner := &snapshot.Queue.AppInvocations[i]
		live[owner.RunID] = owner
	}
	for _, record := range snapshot.History.Records {
		if owner, found := live[record.Run.RunID]; found && (owner == nil || !sameRunHistoryRecordV1(record, projectRunHistoryRecordV1(*owner))) {
			return AppRunSnapshotV1{}, fmt.Errorf("run history conflicts with live ownership for %q", record.Run.RunID)
		}
	}
	for id := range live {
		if snapshot.Leases[id], err = probeQueueEntryLeaseV1(directory, id); err != nil {
			return AppRunSnapshotV1{}, err
		}
	}
	return snapshot, nil
}

func appInvocationIDsV1(queue LiveRunQueueV1) map[string]bool {
	owners := make(map[string]bool, len(queue.AppInvocations))
	for _, owner := range queue.AppInvocations {
		owners[owner.RunID] = true
	}
	return owners
}

func validateAppInvocationsV1(queue LiveRunQueueV1) error {
	if len(queue.AppInvocations) > maxAppInvocationsV1 {
		return fmt.Errorf("live run queue protects more than %d app runs", maxAppInvocationsV1)
	}
	for index, owner := range queue.AppInvocations {
		if err := validateAppInvocationV1(owner); err != nil {
			return fmt.Errorf("live run queue app run %d: %w", index, err)
		}
		if index > 0 && queue.AppInvocations[index-1].RunID >= owner.RunID {
			return fmt.Errorf("live run queue app runs must be sorted and unique by run ID")
		}
	}
	owners := appInvocationIDsV1(queue)
	for _, cleanup := range queue.Cleanup {
		if owners[cleanup.RunID] {
			return fmt.Errorf("legacy cleanup cannot name modern app run %q", cleanup.RunID)
		}
	}
	for _, ownership := range queue.ControlledSessions {
		if owners[ownership.LiveRunID] {
			return fmt.Errorf("controlled session cannot share modern app run %q", ownership.LiveRunID)
		}
	}
	for _, run := range queue.Runs {
		if owners[run.ID] && (run.Kind != LiveRunKindAppV1 || run.Container != "") {
			return fmt.Errorf("modern app run %q scheduling row must be an app without a container", run.ID)
		}
	}
	return nil
}
