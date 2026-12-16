package deploy

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/canonical"
)

const RunHistorySchemaV1 = "run-history-v1"

const runHistoryFilenameV1 = "run-history.json"

// The file bound admits the maximum retained limit plus every protected
// owner whose projection awaits retirement.
const (
	maxRunHistoryRecordsV1 = blueprint.MaxRunHistoryLimit + maxAppInvocationsV1
	maxRunHistoryBytesV1   = 16*1024 + maxRunHistoryRecordsV1*(maxAppRecordBytesV1+2)
)

var runHistoryNowV1 = time.Now

// RunHistoryV1 is the bounded terminal projection of ordinary app runs. It
// is not control authority; live ownership remains authoritative.
type RunHistoryV1 struct {
	Schema string `json:"schema"`
	// EffectiveNow is the monotonic retention clock.
	EffectiveNow string `json:"effective_now"`
	// EvictedCount saturates at the uint64 maximum.
	EvictedCount string               `json:"evicted_count"`
	Records      []RunHistoryRecordV1 `json:"records"`
}

// RunHistoryRecordV1 retains a terminal owner with exactly one of SettledAt
// or AbandonedAt. Records sort by that retention time, then run ID.
type RunHistoryRecordV1 struct {
	Run         AppInvocationV1 `json:"run"`
	SettledAt   string          `json:"settled_at,omitempty"`
	AbandonedAt string          `json:"abandoned_at,omitempty"`
}

func NewRunHistoryV1() RunHistoryV1 {
	return RunHistoryV1{Schema: RunHistorySchemaV1, EvictedCount: "0", Records: []RunHistoryRecordV1{}}
}

// RetentionAt returns the record's terminal retention time.
func (record RunHistoryRecordV1) RetentionAt() string {
	return record.SettledAt + record.AbandonedAt
}

// OldestRetainedAt returns the oldest retained retention time, or "" when
// no record is retained.
func (history RunHistoryV1) OldestRetainedAt() string {
	if len(history.Records) == 0 {
		return ""
	}
	return history.Records[0].RetentionAt()
}

func projectRunHistoryRecordV1(owner AppInvocationV1) RunHistoryRecordV1 {
	record := RunHistoryRecordV1{Run: owner}
	record.Run.RetentionAt = ""
	if owner.Phase == AppRunPhaseAbandonedV1 {
		record.AbandonedAt = owner.RetentionAt
	} else {
		record.SettledAt = owner.RetentionAt
	}
	return record
}

func validateRunHistoryV1(history RunHistoryV1) error {
	if history.Schema != RunHistorySchemaV1 {
		return fmt.Errorf("run history schema must be %q", RunHistorySchemaV1)
	}
	if _, err := parseCanonicalDecimalV1(history.EvictedCount, math.MaxUint64); err != nil {
		return fmt.Errorf("run history evicted count: %w", err)
	}
	if _, err := parseCanonicalTimeV1(history.EffectiveNow); err != nil {
		return fmt.Errorf("run history effective time: %w", err)
	}
	if history.Records == nil || len(history.Records) > maxRunHistoryRecordsV1 {
		return fmt.Errorf("run history records must be an array of at most %d entries", maxRunHistoryRecordsV1)
	}
	seen := map[string]bool{}
	for index, record := range history.Records {
		owner := record.Run
		owner.RetentionAt = record.RetentionAt()
		if record.Run.RetentionAt != "" || record.SettledAt != "" && record.AbandonedAt != "" ||
			(record.AbandonedAt != "") != (owner.Phase == AppRunPhaseAbandonedV1) {
			return fmt.Errorf("run history record %d must use exactly one matching settled or abandoned time", index)
		}
		if err := validateAppInvocationV1(owner); err != nil || owner.RetentionAt == "" {
			return fmt.Errorf("run history record %d is not a terminal projection: %v", index, err)
		}
		if owner.RetentionAt > history.EffectiveNow {
			return fmt.Errorf("run history record %d is newer than the effective clock", index)
		}
		if seen[owner.RunID] {
			return fmt.Errorf("run history repeats run ID %q", owner.RunID)
		}
		seen[owner.RunID] = true
		if index > 0 && compareRunHistoryRecordsV1(history.Records[index-1], record) > 0 {
			return fmt.Errorf("run history records must be sorted by retention time and run ID")
		}
	}
	return nil
}

func DecodeRunHistoryV1(content []byte) (RunHistoryV1, error) {
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.DisallowUnknownFields()
	var history RunHistoryV1
	if err := decoder.Decode(&history); err != nil {
		return RunHistoryV1{}, fmt.Errorf("decode run history: %w", err)
	}
	if err := validateRunHistoryV1(history); err != nil {
		return RunHistoryV1{}, fmt.Errorf("validate run history: %w", err)
	}
	encoded, err := canonical.Marshal(history)
	if err != nil || !bytes.Equal(encoded, content) {
		return RunHistoryV1{}, fmt.Errorf("run history is not canonical JSON")
	}
	return history, nil
}

// readRunHistoryPathV1 reads at most one byte beyond the bound before
// decoding. An absent file is empty history; reads never repair.
func readRunHistoryPathV1(path string) (RunHistoryV1, bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		// Windows can report a missing path when the parent is a regular file.
		// Only a missing history file in an existing state directory is empty.
		dir := filepath.Dir(path)
		parent, err := os.Lstat(dir)
		if err != nil {
			return RunHistoryV1{}, false, fmt.Errorf("inspect run history directory: %w", err)
		}
		if !parent.IsDir() {
			return RunHistoryV1{}, false, fmt.Errorf("run history parent must be a directory: %s", dir)
		}
		return NewRunHistoryV1(), false, nil
	}
	if err != nil {
		return RunHistoryV1{}, false, fmt.Errorf("inspect run history: %w", err)
	}
	if !info.Mode().IsRegular() {
		return RunHistoryV1{}, false, fmt.Errorf("run history path must be a regular file: %s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return RunHistoryV1{}, false, fmt.Errorf("read run history: %w", err)
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, maxRunHistoryBytesV1+1))
	if err != nil {
		return RunHistoryV1{}, false, fmt.Errorf("read run history: %w", err)
	}
	if len(content) > maxRunHistoryBytesV1 {
		return RunHistoryV1{}, false, fmt.Errorf("run history exceeds %d bytes", maxRunHistoryBytesV1)
	}
	history, err := DecodeRunHistoryV1(content)
	return history, err == nil, err
}

func writeRunHistoryPathV1(path string, history RunHistoryV1) error {
	if err := validateRunHistoryV1(history); err != nil {
		return fmt.Errorf("encode run history: %w", err)
	}
	content, err := canonical.Marshal(history)
	if err != nil {
		return fmt.Errorf("encode run history: %w", err)
	}
	if err := writeAtomicStateFile(path, content, 0o600); err != nil {
		return fmt.Errorf("commit run history: %w", err)
	}
	return nil
}

// An interrupted settlement can leave the newest retention time only in
// the live queue. Canonical UTC times order lexically.
func ratchetRunHistoryClockV1(previous string, queue LiveRunQueueV1, wall time.Time) string {
	effective := max(previous, formatCanonicalTimeV1(wall))
	for _, owner := range queue.AppInvocations {
		effective = max(effective, owner.RetentionAt)
	}
	return effective
}

// SettleAppInvocationV1 publishes a verified or abandoned owner's terminal
// projection, then retires its live ownership and scheduling row. Each step
// is a separate atomic write, so a retry repairs any interrupted prefix with
// the first retention time and facts. Callers prune afterwards.
func (lock *OperationLock) SettleAppInvocationV1(id string) (bool, error) {
	if lock == nil {
		return false, fmt.Errorf("settle app run requires an operation lock")
	}
	if err := ValidateLiveRunIDV1(id); err != nil {
		return false, err
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireRetirementLocked(); err != nil {
		return false, err
	}
	directory, err := lock.controlLeaseDirectoryLockedV1()
	if err != nil {
		return false, err
	}
	queuePath := filepath.Join(directory, liveRunQueueFilenameV1)
	historyPath := filepath.Join(directory, runHistoryFilenameV1)
	queue, _, err := readLiveRunQueuePathV1(queuePath)
	if err != nil {
		return false, err
	}
	index := slices.IndexFunc(queue.AppInvocations, func(owner AppInvocationV1) bool { return owner.RunID == id })
	if index < 0 {
		return false, nil
	}
	owner := queue.AppInvocations[index]
	if !appRunProjectableV1(owner) {
		return false, fmt.Errorf("app run %q has no verified cleanup or abandonment; ownership is retained", id)
	}
	history, _, err := readRunHistoryPathV1(historyPath)
	if err != nil {
		return false, err
	}
	recorded := slices.IndexFunc(history.Records, func(old RunHistoryRecordV1) bool { return old.Run.RunID == id })
	if recorded >= 0 && !sameRunHistoryRecordV1(history.Records[recorded], projectRunHistoryRecordV1(owner)) {
		return false, fmt.Errorf("run history already holds conflicting facts for %q; live ownership is retained", id)
	}
	effective := ratchetRunHistoryClockV1(history.EffectiveNow, queue, runHistoryNowV1())
	if owner.RetentionAt == "" {
		owner.RetentionAt = effective
		queue.AppInvocations[index] = owner
		if err := commitLiveRunQueuePathV1(queuePath, queue); err != nil {
			return false, err
		}
	}
	record := projectRunHistoryRecordV1(owner)
	if recorded < 0 {
		if len(history.Records) == maxRunHistoryRecordsV1 {
			// A crash after retirement can leave more eligible records than
			// any policy retains. Reclaim only that excess in this same write.
			// This owner has no projection, so at least one slot will open.
			settings := blueprint.RunHistorySettings{Limit: blueprint.MaxRunHistoryLimit}
			if err := retainRunHistoryV1(&history, appInvocationIDsV1(queue), settings, effective); err != nil {
				return false, err
			}
		}
		insert, _ := slices.BinarySearchFunc(history.Records, record, compareRunHistoryRecordsV1)
		history.Records = slices.Insert(history.Records, insert, record)
		history.EffectiveNow = effective
		if err := writeRunHistoryPathV1(historyPath, history); err != nil {
			return false, err
		}
	} else if err := syncAtomicStateFileDirectory(directory); err != nil {
		// A previous replacement may be visible despite a failed sync.
		return false, fmt.Errorf("confirm run history before retirement: %w", err)
	}
	updated, _, err := removeLiveQueueEntryV1(queue, id, LiveRunKindAppV1)
	if err != nil {
		return false, err
	}
	updated.AppInvocations = slices.Delete(updated.AppInvocations, index, index+1)
	if err := lock.commitRemovalQueueLockedV1(queuePath, queue, &updated); err != nil {
		return false, err
	}
	if state, err := probeQueueEntryLeaseV1(directory, id); err != nil || state != QueueEntryLeaseReleasedV1 {
		return true, err
	}
	return true, removeQueueEntryLeasePathV1(filepath.Join(directory, id+controlLeaseSuffixV1))
}

func compareRunHistoryRecordsV1(left RunHistoryRecordV1, right RunHistoryRecordV1) int {
	return cmp.Or(cmp.Compare(left.RetentionAt(), right.RetentionAt()), cmp.Compare(left.Run.RunID, right.Run.RunID))
}

func sameRunHistoryRecordV1(left RunHistoryRecordV1, right RunHistoryRecordV1) bool {
	leftContent, leftErr := canonical.Marshal(left)
	rightContent, rightErr := canonical.Marshal(right)
	return leftErr == nil && rightErr == nil && bytes.Equal(leftContent, rightContent)
}

// A failed atomic write can leave the replacement visible if the final
// directory sync fails. Neither outcome below guarantees the old history.
var (
	ErrRunHistoryPrunePublishedV1 = errors.New("updated run history is visible but durability is uncertain")
	ErrRunHistoryPruneUnknownV1   = errors.New("run history update outcome is unknown")
)

// PruneRunHistoryV1 applies the current state's retention settings. Live
// owners are protected and never counted; only actual removals advance the
// saturating evicted count. An absent history file stays absent.
func (lock *OperationLock) PruneRunHistoryV1() error {
	if lock == nil {
		return fmt.Errorf("prune run history requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireRetirementLocked(); err != nil {
		return err
	}
	directory, err := lock.controlLeaseDirectoryLockedV1()
	if err != nil {
		return err
	}
	settings := blueprint.RunHistorySettings{Limit: blueprint.DefaultRunHistoryLimit}
	state, found, err := readStateV1Path(filepath.Join(directory, stateFilenameV1))
	if err != nil {
		return fmt.Errorf("read run history settings: %w", err)
	}
	if found {
		document, err := blueprint.DecodeResolvedDocumentV1(state.Blueprint)
		if err != nil {
			return fmt.Errorf("read run history settings: %w", err)
		}
		settings = document.Environment.EffectiveRunHistory()
	}
	return pruneRunHistoryPathV1(directory, settings, runHistoryNowV1())
}

func pruneRunHistoryPathV1(directory string, settings blueprint.RunHistorySettings, wall time.Time) error {
	historyPath := filepath.Join(directory, runHistoryFilenameV1)
	history, found, err := readRunHistoryPathV1(historyPath)
	if err != nil || !found {
		return err
	}
	queue, _, err := readLiveRunQueuePathV1(filepath.Join(directory, liveRunQueueFilenameV1))
	if err != nil {
		return err
	}
	previous := history
	effective := ratchetRunHistoryClockV1(history.EffectiveNow, queue, wall)
	if err := retainRunHistoryV1(&history, appInvocationIDsV1(queue), settings, effective); err != nil {
		return err
	}
	if len(previous.Records) == len(history.Records) && previous.EffectiveNow == history.EffectiveNow {
		// A prior prune may have replaced the file but failed to sync the directory.
		if err := syncAtomicStateFileDirectory(directory); err != nil {
			return fmt.Errorf("%w: %w", ErrRunHistoryPrunePublishedV1, err)
		}
		return nil
	}
	if err := writeRunHistoryPathV1(historyPath, history); err != nil {
		// The atomic writer reports replacement and directory sync errors alike.
		// Check the canonical state under the same lock, only on the error path.
		visible, found, readErr := readRunHistoryPathV1(historyPath)
		switch {
		case found && reflect.DeepEqual(visible, previous):
			return err
		case found && reflect.DeepEqual(visible, history):
			return fmt.Errorf("%w: %w", ErrRunHistoryPrunePublishedV1, err)
		default:
			return fmt.Errorf("%w: %w", ErrRunHistoryPruneUnknownV1, errors.Join(err, readErr))
		}
	}
	return nil
}

func retainRunHistoryV1(history *RunHistoryV1, protected map[string]bool, settings blueprint.RunHistorySettings, effective string) error {
	now, err := parseCanonicalTimeV1(effective)
	if err != nil {
		return err
	}
	excess := -settings.Limit
	for _, record := range history.Records {
		if !protected[record.Run.RunID] {
			excess++
		}
	}
	retained := make([]RunHistoryRecordV1, 0, len(history.Records))
	evicted := uint64(0)
	for _, record := range history.Records {
		if protected[record.Run.RunID] {
			retained = append(retained, record)
			continue
		}
		retention, err := parseCanonicalTimeV1(record.RetentionAt())
		if err != nil {
			return err
		}
		aged := settings.MaxAgeSeconds > 0 && now.Sub(retention) > time.Duration(settings.MaxAgeSeconds)*time.Second
		if excess > 0 || aged {
			excess--
			evicted++
			continue
		}
		retained = append(retained, record)
	}
	count, err := parseCanonicalDecimalV1(history.EvictedCount, math.MaxUint64)
	if err != nil {
		return err
	}
	if count > math.MaxUint64-evicted {
		count = math.MaxUint64
	} else {
		count += evicted
	}
	history.EvictedCount = strconv.FormatUint(count, 10)
	history.EffectiveNow = effective
	history.Records = retained
	return nil
}
