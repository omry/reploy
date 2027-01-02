package deploy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

const controlLeaseSuffixV1 = ".lease"

// QueueEntryLeaseV1 proves that the process which queued an operation is still
// alive. The kernel releases the advisory lock if that process exits, even
// when it cannot run normal cleanup.
type QueueEntryLeaseV1 struct {
	file     *os.File
	path     string
	mutex    sync.Mutex
	released bool
}

// QueueEntryLeaseStateV1 is a non-mutating lease observation.
type QueueEntryLeaseStateV1 string

const (
	QueueEntryLeaseHeldV1     QueueEntryLeaseStateV1 = "held"
	QueueEntryLeaseReleasedV1 QueueEntryLeaseStateV1 = "released"
	QueueEntryLeaseMissingV1  QueueEntryLeaseStateV1 = "missing"
)

// ControlLeaseV1 is retained as the public lifecycle-operation name.
type ControlLeaseV1 = QueueEntryLeaseV1

// AcquireControlLeaseV1 creates and holds the ownership lease for a control
// marker. The deployment operation lock prevents marker/lease publication from
// racing queue recovery.
func (lock *OperationLock) AcquireControlLeaseV1(id string) (*ControlLeaseV1, error) {
	if err := ValidateControlMarkerIDV1(id); err != nil {
		return nil, err
	}
	return lock.acquireQueueEntryLeaseV1(id)
}

// AcquireLiveRunLeaseV1 holds ownership of an app or shell queue entry.
func (lock *OperationLock) AcquireLiveRunLeaseV1(id string) (*QueueEntryLeaseV1, error) {
	if err := ValidateLiveRunIDV1(id); err != nil {
		return nil, err
	}
	return lock.acquireQueueEntryLeaseV1(id)
}

func (lock *OperationLock) acquireQueueEntryLeaseV1(id string) (*QueueEntryLeaseV1, error) {
	if lock == nil {
		return nil, fmt.Errorf("acquire queue-entry lease requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireWritableLocked(); err != nil {
		return nil, err
	}
	directory, err := lock.controlLeaseDirectoryLockedV1()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(directory, id+controlLeaseSuffixV1)
	if err := requireControlLeasePathV1(path, true); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open control lease: %w", err)
	}
	acquired, err := tryLockOperationFile(file)
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("acquire queue-entry lease: %w", err)
	}
	if !acquired {
		_ = file.Close()
		return nil, fmt.Errorf("queue-entry lease %q is already owned", id)
	}
	return &QueueEntryLeaseV1{file: file, path: path}, nil
}

// RequireQueueEntryLeaseHeldV1 verifies that an admission owner acquired the
// entry lease before publishing its durable queue record.
func (lock *OperationLock) RequireQueueEntryLeaseHeldV1(id string) error {
	if lock == nil {
		return fmt.Errorf("require queue-entry lease requires an operation lock")
	}
	if err := validateQueueEntryLeaseIDV1(id); err != nil {
		return err
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	directory, err := lock.controlLeaseDirectoryLockedV1()
	if err != nil {
		return err
	}
	state, err := probeQueueEntryLeaseV1(directory, id)
	if err != nil {
		return err
	}
	if state != QueueEntryLeaseHeldV1 {
		return fmt.Errorf("queue-entry lease %q is not held", id)
	}
	return nil
}

func validateQueueEntryLeaseIDV1(id string) error {
	if liveRunIDPatternV1.MatchString(id) || controlMarkerIDPatternV1.MatchString(id) {
		return nil
	}
	return fmt.Errorf("queue-entry lease ID must be a live-run or control-marker ID")
}

// RequireHeld verifies this lease instance and its original filesystem identity.
// Observing some other holder through RequireQueueEntryLeaseHeldV1 cannot prove
// that this caller still owns retirement across an unlocked manager stop.
func (lease *QueueEntryLeaseV1) RequireHeld() error {
	if lease == nil {
		return fmt.Errorf("queue-entry lease is not held")
	}
	lease.mutex.Lock()
	defer lease.mutex.Unlock()
	if lease.released || lease.file == nil {
		return fmt.Errorf("queue-entry lease is not held")
	}
	held, err := lease.file.Stat()
	if err != nil {
		return err
	}
	if err := requireControlLeasePathV1(lease.path, false); err != nil {
		return err
	}
	current, err := os.Open(lease.path)
	if err != nil {
		return err
	}
	defer current.Close()
	actual, err := current.Stat()
	if err != nil {
		return fmt.Errorf("stat queue-entry lease path: %w", err)
	}
	if !os.SameFile(held, actual) {
		return fmt.Errorf("queue-entry lease identity changed")
	}
	return nil
}

// Release drops the ownership lease and removes its deployment-local file.
// Repeated calls are harmless so error cleanup can use it freely.
func (lease *QueueEntryLeaseV1) Release() error {
	if lease == nil {
		return nil
	}
	lease.mutex.Lock()
	defer lease.mutex.Unlock()
	if lease.released {
		return nil
	}
	closeErr := lease.closeLocked()
	return errors.Join(closeErr, removeControlLeasePathV1(lease.path))
}

// Close releases the kernel lease while preserving its file. Terminal removal
// uses it to retain the original admission files after incomplete retirement.
func (lease *QueueEntryLeaseV1) Close() error {
	if lease == nil {
		return nil
	}
	lease.mutex.Lock()
	defer lease.mutex.Unlock()
	return lease.closeLocked()
}

func (lease *QueueEntryLeaseV1) closeLocked() error {
	if lease.released {
		return nil
	}
	lease.released = true
	unlockErr := unlockOperationFile(lease.file)
	closeErr := lease.file.Close()
	return errors.Join(
		wrapControlLeaseErrorV1("release control lease", unlockErr),
		wrapControlLeaseErrorV1("close control lease", closeErr),
	)
}

func (lock *OperationLock) controlLeaseDirectoryLockedV1() (string, error) {
	if err := lock.requireHeldLocked(); err != nil {
		return "", err
	}
	return filepath.Dir(lock.path), nil
}

// probeQueueEntryLeaseV1 observes an existing lease under the operation lock.
// It may briefly lock and unlock the file but never creates or unlinks it.
func probeQueueEntryLeaseV1(directory string, id string) (QueueEntryLeaseStateV1, error) {
	path := filepath.Join(directory, id+controlLeaseSuffixV1)
	if err := requireControlLeasePathV1(path, false); err != nil {
		if os.IsNotExist(err) {
			return QueueEntryLeaseMissingV1, nil
		}
		return "", err
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if os.IsNotExist(err) {
		return QueueEntryLeaseMissingV1, nil
	}
	if err != nil {
		return "", fmt.Errorf("open queue-entry lease for inspection: %w", err)
	}
	acquired, err := tryLockOperationFile(file)
	if err != nil || !acquired {
		_ = file.Close()
		if err != nil {
			return "", fmt.Errorf("inspect queue-entry lease ownership: %w", err)
		}
		return QueueEntryLeaseHeldV1, nil
	}
	if err := errors.Join(
		wrapControlLeaseErrorV1("release inspected queue-entry lease", unlockOperationFile(file)),
		wrapControlLeaseErrorV1("close inspected queue-entry lease", file.Close()),
	); err != nil {
		return "", err
	}
	return QueueEntryLeaseReleasedV1, nil
}

// queueEntryLeaseAbandonedV1 returns true only when the entry's lease is absent
// or its advisory lock can be acquired, and then removes the lease file. It is
// called while the operation lock is held, so a live owner cannot concurrently
// remove its entry and lease.
func queueEntryLeaseAbandonedV1(directory string, id string) (bool, error) {
	state, err := probeQueueEntryLeaseV1(directory, id)
	if err != nil || state == QueueEntryLeaseHeldV1 {
		return false, err
	}
	if err := removeQueueEntryLeasePathV1(filepath.Join(directory, id+controlLeaseSuffixV1)); err != nil {
		return false, err
	}
	return true, nil
}

func requireControlLeasePathV1(path string, allowMissing bool) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) && allowMissing {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("control lease path must be a regular file: %s", path)
	}
	return nil
}

func removeControlLeasePathV1(path string) error {
	return removeQueueEntryLeasePathV1(path)
}

func removeQueueEntryLeasePathV1(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect control lease: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("control lease path must be a regular file: %s", path)
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove control lease: %w", err)
	}
	return nil
}

func wrapControlLeaseErrorV1(action string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", action, err)
}
