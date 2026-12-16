package deploy

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

const liveRunQueueFilenameV1 = "live-runs.json"

func (lock *OperationLock) ReadLiveRunQueueV1() (LiveRunQueueV1, bool, error) {
	if lock == nil {
		return LiveRunQueueV1{}, false, fmt.Errorf("read live run queue requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return LiveRunQueueV1{}, false, err
	}
	return readLiveRunQueuePathV1(path)
}

func (lock *OperationLock) CommitLiveRunQueueV1(queue LiveRunQueueV1) error {
	if lock == nil {
		return fmt.Errorf("commit live run queue requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireWritableLocked(); err != nil {
		return err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return err
	}
	return commitLiveRunQueuePathV1(path, queue)
}

func (lock *OperationLock) AdmitLiveRunV1(candidate LiveRunV1, wait bool) (LiveRunStatusV1, error) {
	if lock == nil {
		return "", fmt.Errorf("admit live run requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireWritableLocked(); err != nil {
		return "", err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return "", err
	}
	candidate.BootSession, err = CurrentBootSessionIDV1()
	if err != nil {
		return "", err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return "", err
	}
	updated, status, err := AdmitLiveRunV1(queue, candidate, wait)
	if err != nil {
		return "", err
	}
	if err := commitLiveRunQueuePathV1(path, updated); err != nil {
		return "", err
	}
	return status, nil
}

func (lock *OperationLock) AdmitControlMarkerV1(candidate ControlMarkerV1, wait bool) (LiveRunStatusV1, error) {
	if lock == nil {
		return "", fmt.Errorf("admit control marker requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireWritableLocked(); err != nil {
		return "", err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return "", err
	}
	candidate.BootSession, err = CurrentBootSessionIDV1()
	if err != nil {
		return "", err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return "", err
	}
	updated, status, err := AdmitControlMarkerV1(queue, candidate, wait)
	if err != nil {
		return "", err
	}
	if err := commitLiveRunQueuePathV1(path, updated); err != nil {
		return "", err
	}
	return status, nil
}

func (lock *OperationLock) RecordLiveRunContainerV1(id string, container string) error {
	if lock == nil {
		return fmt.Errorf("record live run container requires an operation lock")
	}
	if err := ValidateLiveRunIDV1(id); err != nil {
		return err
	}
	if !safeRecoveryIdentity(container) {
		return fmt.Errorf("live run container must be nonempty safe text")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireWritableLocked(); err != nil {
		return err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return err
	}
	for index := range queue.Runs {
		run := &queue.Runs[index]
		if run.ID != id {
			continue
		}
		if run.Status != LiveRunStatusActiveV1 {
			return fmt.Errorf("cannot record a container for unclaimed live run %q", id)
		}
		if run.Container != "" && run.Container != container {
			return fmt.Errorf("live run %q already names container %q", id, run.Container)
		}
		run.Container = container
		return commitLiveRunQueuePathV1(path, queue)
	}
	return fmt.Errorf("live run %q is not outstanding", id)
}

// RecordControlledSessionOwnershipV1 durably binds the planned resources to an
// active admitted shell and monotonically fills each exact network and
// container ID after Docker returns it. The boot identity comes from the
// admitted run already protected by this lock.
func (lock *OperationLock) RecordControlledSessionOwnershipV1(ownership ControlledSessionOwnershipV1) (ControlledSessionOwnershipV1, error) {
	if lock == nil {
		return ControlledSessionOwnershipV1{}, fmt.Errorf("record controlled session ownership requires an operation lock")
	}
	if err := ValidateLiveRunIDV1(ownership.LiveRunID); err != nil {
		return ControlledSessionOwnershipV1{}, err
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireWritableLocked(); err != nil {
		return ControlledSessionOwnershipV1{}, err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return ControlledSessionOwnershipV1{}, err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return ControlledSessionOwnershipV1{}, err
	}
	var admitted *LiveRunV1
	for index := range queue.Runs {
		if queue.Runs[index].ID == ownership.LiveRunID {
			admitted = &queue.Runs[index]
			break
		}
	}
	if admitted == nil {
		return ControlledSessionOwnershipV1{}, fmt.Errorf("live run %q is not outstanding", ownership.LiveRunID)
	}
	if admitted.Status != LiveRunStatusActiveV1 || admitted.Kind != LiveRunKindShellV1 {
		return ControlledSessionOwnershipV1{}, fmt.Errorf("controlled session live run %q must be an active shell", ownership.LiveRunID)
	}
	if admitted.Container != "" {
		return ControlledSessionOwnershipV1{}, fmt.Errorf("controlled session live run %q already names container %q", ownership.LiveRunID, admitted.Container)
	}
	ownership.BootSession = admitted.BootSession
	if err := validateCurrentControlledSessionOwnershipV1(ownership); err != nil {
		return ControlledSessionOwnershipV1{}, err
	}
	deploymentDirectory := filepath.Dir(filepath.Dir(path))
	var participant ControlledSessionContainerOwnershipV1
	var role string
	switch deploymentDirectory {
	case ownership.ControllerDeploymentDirectory:
		participant = ownership.Controller
		role = "controller"
	case ownership.WorkloadDeploymentDirectory:
		participant = ownership.Workload
		role = "workload"
	default:
		return ControlledSessionOwnershipV1{}, fmt.Errorf(
			"controlled session ownership does not name deployment directory %q", deploymentDirectory,
		)
	}
	if admitted.GenerationReference != participant.GenerationReference {
		return ControlledSessionOwnershipV1{}, fmt.Errorf("controlled session %s generation does not match admitted live run %q", role, ownership.LiveRunID)
	}
	insert := sort.Search(len(queue.ControlledSessions), func(index int) bool {
		return queue.ControlledSessions[index].LiveRunID >= ownership.LiveRunID
	})
	if insert < len(queue.ControlledSessions) && queue.ControlledSessions[insert].LiveRunID == ownership.LiveRunID {
		merged, err := mergeControlledSessionOwnershipV1(queue.ControlledSessions[insert], ownership)
		if err != nil {
			return ControlledSessionOwnershipV1{}, fmt.Errorf("live run %q already has different controlled-session ownership: %w", ownership.LiveRunID, err)
		}
		if merged == queue.ControlledSessions[insert] {
			return merged, nil
		}
		queue.ControlledSessions[insert] = merged
		if err := commitLiveRunQueuePathV1(path, queue); err != nil {
			return ControlledSessionOwnershipV1{}, err
		}
		return merged, nil
	}
	queue.ControlledSessions = append(queue.ControlledSessions, ControlledSessionOwnershipV1{})
	copy(queue.ControlledSessions[insert+1:], queue.ControlledSessions[insert:])
	queue.ControlledSessions[insert] = ownership
	if err := commitLiveRunQueuePathV1(path, queue); err != nil {
		return ControlledSessionOwnershipV1{}, err
	}
	return ownership, nil
}

func mergeControlledSessionOwnershipV1(
	existing ControlledSessionOwnershipV1,
	requested ControlledSessionOwnershipV1,
) (ControlledSessionOwnershipV1, error) {
	existingPlan := existing
	requestedPlan := requested
	existingPlan.NetworkID = ""
	requestedPlan.NetworkID = ""
	existingPlan.Controller.ID = ""
	existingPlan.Workload.ID = ""
	requestedPlan.Controller.ID = ""
	requestedPlan.Workload.ID = ""
	if existingPlan != requestedPlan {
		return ControlledSessionOwnershipV1{}, fmt.Errorf("immutable resource plan changed")
	}
	merged := existing
	mergeID := func(current string, next string, resource string) (string, error) {
		if next == "" {
			return current, nil
		}
		if current != "" && current != next {
			return "", fmt.Errorf("%s ID changed", resource)
		}
		return next, nil
	}
	var err error
	merged.NetworkID, err = mergeID(existing.NetworkID, requested.NetworkID, "network")
	if err != nil {
		return ControlledSessionOwnershipV1{}, err
	}
	merged.Controller.ID, err = mergeID(existing.Controller.ID, requested.Controller.ID, "controller container")
	if err != nil {
		return ControlledSessionOwnershipV1{}, err
	}
	merged.Workload.ID, err = mergeID(existing.Workload.ID, requested.Workload.ID, "workload container")
	if err != nil {
		return ControlledSessionOwnershipV1{}, err
	}
	if err := validateCurrentControlledSessionOwnershipV1(merged); err != nil {
		return ControlledSessionOwnershipV1{}, err
	}
	return merged, nil
}

// CompleteControlledSessionV1 atomically removes a verified-clean session's
// ownership record and admitted run. Failed cleanup must not call this method.
func (lock *OperationLock) CompleteControlledSessionV1(id string) (bool, error) {
	if lock == nil {
		return false, fmt.Errorf("complete controlled session requires an operation lock")
	}
	if err := ValidateLiveRunIDV1(id); err != nil {
		return false, err
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireRetirementLocked(); err != nil {
		return false, err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return false, err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return false, err
	}
	updated, runRemoved, err := RemoveLiveRunV1(queue, id)
	if err != nil {
		return false, err
	}
	ownershipRemoved := false
	for index, ownership := range updated.ControlledSessions {
		if ownership.LiveRunID != id {
			continue
		}
		updated.ControlledSessions = append(updated.ControlledSessions[:index], updated.ControlledSessions[index+1:]...)
		ownershipRemoved = true
		break
	}
	if !runRemoved && !ownershipRemoved {
		return false, nil
	}
	if err := lock.commitRemovalQueueLockedV1(path, queue, &updated); err != nil {
		return false, err
	}
	return true, nil
}

func (lock *OperationLock) RemoveLiveRunV1(id string) (LiveRunQueueV1, bool, error) {
	if lock == nil {
		return LiveRunQueueV1{}, false, fmt.Errorf("remove live run requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireRetirementLocked(); err != nil {
		return LiveRunQueueV1{}, false, err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return LiveRunQueueV1{}, false, err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return LiveRunQueueV1{}, false, err
	}
	updated, removed, err := RemoveLiveRunV1(queue, id)
	if err != nil || !removed {
		return updated, removed, err
	}
	if err := lock.commitRemovalQueueLockedV1(path, queue, &updated); err != nil {
		return LiveRunQueueV1{}, false, err
	}
	return updated, true, nil
}

func (lock *OperationLock) RemoveControlMarkerV1(id string) (LiveRunQueueV1, bool, error) {
	if lock == nil {
		return LiveRunQueueV1{}, false, fmt.Errorf("remove control marker requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireRetirementLocked(); err != nil {
		return LiveRunQueueV1{}, false, err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return LiveRunQueueV1{}, false, err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return LiveRunQueueV1{}, false, err
	}
	updated, removed, err := RemoveControlMarkerV1(queue, id)
	if err != nil || !removed {
		return updated, removed, err
	}
	if err := lock.commitRemovalQueueLockedV1(path, queue, &updated); err != nil {
		return LiveRunQueueV1{}, false, err
	}
	return updated, true, nil
}

func (lock *OperationLock) ActivateReadyLiveRunV1(id string) error {
	if lock == nil {
		return fmt.Errorf("activate ready live run requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireWritableLocked(); err != nil {
		return err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return err
	}
	updated, err := ActivateReadyLiveRunV1(queue, id)
	if err != nil {
		return err
	}
	return commitLiveRunQueuePathV1(path, updated)
}

func (lock *OperationLock) ActivateReadyControlMarkerV1(id string) error {
	if lock == nil {
		return fmt.Errorf("activate ready control marker requires an operation lock")
	}
	if err := ValidateControlMarkerIDV1(id); err != nil {
		return err
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireWritableLocked(); err != nil {
		return err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return err
	}
	for index := range queue.Runs {
		entry := &queue.Runs[index]
		if entry.ID != id || entry.Kind != LiveRunKindControlV1 {
			continue
		}
		if entry.Status != LiveRunStatusReadyV1 {
			return fmt.Errorf("control marker %q is not ready", id)
		}
		entry.Status = LiveRunStatusActiveV1
		return commitLiveRunQueuePathV1(path, queue)
	}
	return fmt.Errorf("control marker %q is not outstanding", id)
}

func (lock *OperationLock) CancelWaitingLiveRunsV1() (LiveRunQueueV1, []LiveRunV1, error) {
	if lock == nil {
		return LiveRunQueueV1{}, nil, fmt.Errorf("cancel waiting live runs requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireRetirementLocked(); err != nil {
		return LiveRunQueueV1{}, nil, err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return LiveRunQueueV1{}, nil, err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return LiveRunQueueV1{}, nil, err
	}
	updated, canceled, err := CancelWaitingLiveRunsV1(queue)
	if err != nil || len(canceled) == 0 {
		return updated, canceled, err
	}
	if err := lock.commitRemovalQueueLockedV1(path, queue, &updated); err != nil {
		return LiveRunQueueV1{}, nil, err
	}
	return updated, canceled, nil
}

// RecoverLiveRunQueueV1 removes entries that cannot belong to a live owner in
// the current host boot session. It never replays work. Ordinary container
// identities move into non-scheduling cleanup inventory; controlled-session
// ownership remains durable and is returned for verified cleanup and retry.
func (lock *OperationLock) RecoverLiveRunQueueV1() (LiveRunRecoveryV1, error) {
	if lock == nil {
		return LiveRunRecoveryV1{}, fmt.Errorf("recover live run queue requires an operation lock")
	}
	session, err := CurrentBootSessionIDV1()
	if err != nil {
		return LiveRunRecoveryV1{}, err
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireRetirementLocked(); err != nil {
		return LiveRunRecoveryV1{}, err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return LiveRunRecoveryV1{}, err
	}
	return recoverLiveRunQueuePathV1(path, session, len(lock.retirementState) != 0)
}

func recoverLiveRunQueuePathV1(path string, session string, terminal bool) (LiveRunRecoveryV1, error) {
	if err := validateBootSessionIDV1(session); err != nil {
		return LiveRunRecoveryV1{}, err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return LiveRunRecoveryV1{}, err
	}
	directory := filepath.Dir(path)
	// A modern app owner keeps its lease file as evidence and its own exact
	// ownership, so recovery never synthesizes name-based legacy cleanup.
	owners := appInvocationIDsV1(queue)
	result := cloneLiveRunQueueV1(queue)
	result.Runs = result.Runs[:0]
	recovery := LiveRunRecoveryV1{
		Removed:            []RecoveredLiveRunV1{},
		ControlledSessions: []ControlledSessionOwnershipV1{},
	}
	for _, entry := range queue.Runs {
		reason := LiveRunRecoveryReasonV1("")
		switch {
		case entry.BootSession == "":
			reason = LiveRunRecoveryLegacyEntryV1
		case entry.BootSession != session:
			reason = LiveRunRecoveryPriorSessionV1
		default:
			var abandoned bool
			if owners[entry.ID] {
				var state QueueEntryLeaseStateV1
				state, err = probeQueueEntryLeaseV1(directory, entry.ID)
				abandoned = state != QueueEntryLeaseHeldV1
			} else {
				abandoned, err = queueEntryLeaseAbandonedV1(directory, entry.ID)
			}
			if err != nil {
				return LiveRunRecoveryV1{}, err
			}
			if abandoned {
				reason = LiveRunRecoveryAbandonedOwnerV1
			}
		}
		if reason == "" {
			if !terminal || entry.Status == LiveRunStatusActiveV1 {
				result.Runs = append(result.Runs, entry)
			}
			continue
		}
		if reason != LiveRunRecoveryAbandonedOwnerV1 && !owners[entry.ID] {
			if err := removeQueueEntryLeasePathV1(filepath.Join(directory, entry.ID+controlLeaseSuffixV1)); err != nil {
				return LiveRunRecoveryV1{}, err
			}
		}
		recovery.Removed = append(recovery.Removed, RecoveredLiveRunV1{Run: entry, Reason: reason})
		if entry.Container != "" && !owners[entry.ID] {
			result.Cleanup = append(result.Cleanup, LiveRunContainerCleanupV1{
				Container: entry.Container,
				RunID:     entry.ID,
				Kind:      entry.Kind,
				Name:      entry.Name,
				Reason:    reason,
			})
		}
	}
	if !terminal {
		promoteLiveRunsV1(&result)
	}
	sort.Slice(result.Cleanup, func(i, j int) bool {
		return result.Cleanup[i].Container < result.Cleanup[j].Container
	})
	result.Cleanup = deduplicateLiveRunCleanupV1(result.Cleanup)
	if err := ValidateLiveRunQueueV1(result); err != nil {
		return LiveRunRecoveryV1{}, fmt.Errorf("validate recovered live run queue: %w", err)
	}
	if len(recovery.Removed) != 0 || len(result.Runs) != len(queue.Runs) {
		if err := commitLiveRunQueuePathV1(path, result); err != nil {
			return LiveRunRecoveryV1{}, err
		}
	}
	retained := make(map[string]bool, len(result.Runs))
	for _, entry := range result.Runs {
		retained[entry.ID] = true
	}
	for id := range owners {
		retained[id] = true
	}
	for _, ownership := range result.ControlledSessions {
		if retained[ownership.LiveRunID] {
			continue
		}
		if ownership.BootSession == session {
			abandoned, err := queueEntryLeaseAbandonedV1(directory, ownership.LiveRunID)
			if err != nil {
				return LiveRunRecoveryV1{}, err
			}
			if !abandoned {
				continue
			}
		}
		recovery.ControlledSessions = append(recovery.ControlledSessions, ownership)
	}
	if err := removeOrphanedQueueEntryLeasesV1(directory, retained); err != nil {
		return LiveRunRecoveryV1{}, err
	}
	return recovery, nil
}

func removeOrphanedQueueEntryLeasesV1(directory string, retained map[string]bool) error {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return fmt.Errorf("list queue-entry leases for recovery: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if len(name) <= len(controlLeaseSuffixV1) ||
			name[len(name)-len(controlLeaseSuffixV1):] != controlLeaseSuffixV1 {
			continue
		}
		id := name[:len(name)-len(controlLeaseSuffixV1)]
		if validateQueueEntryLeaseIDV1(id) != nil || retained[id] {
			continue
		}
		if _, err := queueEntryLeaseAbandonedV1(directory, id); err != nil {
			return fmt.Errorf("recover orphaned queue-entry lease %q: %w", id, err)
		}
	}
	return nil
}

func deduplicateLiveRunCleanupV1(cleanup []LiveRunContainerCleanupV1) []LiveRunContainerCleanupV1 {
	if len(cleanup) < 2 {
		return cleanup
	}
	result := cleanup[:1]
	for _, entry := range cleanup[1:] {
		if entry.Container == result[len(result)-1].Container {
			continue
		}
		result = append(result, entry)
	}
	return result
}

func (lock *OperationLock) CompleteLiveRunContainerCleanupV1(container string) (bool, error) {
	if lock == nil {
		return false, fmt.Errorf("complete live run container cleanup requires an operation lock")
	}
	if !safeRecoveryIdentity(container) {
		return false, fmt.Errorf("cleanup container must be nonempty safe text")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireRetirementLocked(); err != nil {
		return false, err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return false, err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return false, err
	}
	for index, entry := range queue.Cleanup {
		if entry.Container != container {
			continue
		}
		queue.Cleanup = append(queue.Cleanup[:index], queue.Cleanup[index+1:]...)
		if err := commitLiveRunQueuePathV1(path, queue); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// CompleteLiveRunWithContainerCleanupV1 atomically removes a completed live
// run while retaining its exact container identity for a later cleanup retry.
func (lock *OperationLock) CompleteLiveRunWithContainerCleanupV1(id string, container string) (bool, error) {
	if lock == nil {
		return false, fmt.Errorf("complete live run with container cleanup requires an operation lock")
	}
	if err := ValidateLiveRunIDV1(id); err != nil {
		return false, err
	}
	if !safeRecoveryIdentity(container) {
		return false, fmt.Errorf("cleanup container must be nonempty safe text")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireRetirementLocked(); err != nil {
		return false, err
	}
	path, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return false, err
	}
	queue, _, err := readLiveRunQueuePathV1(path)
	if err != nil {
		return false, err
	}
	run := LiveRunV1{}
	for _, entry := range queue.Runs {
		if entry.ID == id && entry.Kind != LiveRunKindControlV1 {
			run = entry
			break
		}
	}
	updated, removed, err := RemoveLiveRunV1(queue, id)
	if err != nil || !removed {
		return removed, err
	}
	if run.Container != "" && run.Container != container {
		return false, fmt.Errorf("live run %q names container %q, not cleanup container %q", id, run.Container, container)
	}
	updated.Cleanup = append(updated.Cleanup, LiveRunContainerCleanupV1{
		Container: container,
		RunID:     run.ID,
		Kind:      run.Kind,
		Name:      run.Name,
		Reason:    LiveRunRecoveryCleanupFailedV1,
	})
	sort.Slice(updated.Cleanup, func(i, j int) bool {
		return updated.Cleanup[i].Container < updated.Cleanup[j].Container
	})
	updated.Cleanup = deduplicateLiveRunCleanupV1(updated.Cleanup)
	if err := lock.commitRemovalQueueLockedV1(path, queue, &updated); err != nil {
		return false, err
	}
	return true, nil
}

// RecoverAbandonedControlMarkerV1 removes lifecycle queue entries whose owner
// no longer holds its kernel-backed lease. It is valid while the deployment
// operation lock is held and recovers waiting, ready, and active entries.
func (lock *OperationLock) RecoverAbandonedControlMarkerV1() (ControlMarkerV1, bool, error) {
	recovery, err := lock.RecoverLiveRunQueueV1()
	if err != nil {
		return ControlMarkerV1{}, false, err
	}
	for _, removed := range recovery.Removed {
		if removed.Run.Kind == LiveRunKindControlV1 {
			return ControlMarkerV1{
				ID:                  removed.Run.ID,
				Operation:           ControlOperationV1(removed.Run.Name),
				GenerationReference: removed.Run.GenerationReference,
				BootSession:         removed.Run.BootSession,
				Status:              removed.Run.Status,
			}, true, nil
		}
	}
	return ControlMarkerV1{}, false, nil
}

func (lock *OperationLock) liveRunQueuePathLockedV1() (string, error) {
	if err := lock.requireHeldLocked(); err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(lock.path), liveRunQueueFilenameV1), nil
}

func readLiveRunQueuePathV1(path string) (LiveRunQueueV1, bool, error) {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return NewLiveRunQueueV1(), false, nil
	}
	if err != nil {
		return LiveRunQueueV1{}, false, fmt.Errorf("inspect live run queue: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return LiveRunQueueV1{}, false, fmt.Errorf("live run queue path must be a regular file: %s", path)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return LiveRunQueueV1{}, false, fmt.Errorf("read live run queue: %w", err)
	}
	queue, err := DecodeLiveRunQueueV1(content)
	if err != nil {
		return LiveRunQueueV1{}, false, err
	}
	return queue, true, nil
}

func commitLiveRunQueuePathV1(path string, queue LiveRunQueueV1) error {
	content, err := EncodeLiveRunQueueV1(queue)
	if err != nil {
		return err
	}
	if len(queue.Runs) == 0 && len(queue.ControlledSessions) == 0 && len(queue.Cleanup) == 0 && len(queue.AppInvocations) == 0 {
		return removeLiveRunQueuePathV1(path)
	}
	if err := writeAtomicStateFile(path, content, 0o600); err != nil {
		return fmt.Errorf("commit live run queue: %w", err)
	}
	return nil
}

func removeLiveRunQueuePathV1(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect live run queue: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("live run queue path must be a regular file: %s", path)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove live run queue: %w", err)
	}
	if err := syncAtomicStateDirectory(filepath.Dir(path)); err != nil {
		return fmt.Errorf("sync live run queue directory: %w", err)
	}
	return nil
}
