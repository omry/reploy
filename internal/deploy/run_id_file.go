package deploy

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/omry/reploy/internal/fsowner"
)

const runIDFileTemporaryPrefixV1 = ".reploy-run-id-"

// Platform publication steps are variables so tests can fault each boundary.
var (
	placeRunIDFileV1                = placeRunIDFileNativeV1
	syncRunIDFileParentV1           = syncRunIDFileParentNativeV1
	applyRunIDFileOwnerV1           = fsowner.Owner.File
	runIDFileRandomV1     io.Reader = rand.Reader
)

func splitRunIDFileTargetV1(path string) (string, string, error) {
	if path == "" {
		return "", "", fmt.Errorf("run ID file path is empty")
	}
	dir, name := filepath.Split(path)
	if name == "" || name == "." || name == ".." {
		return "", "", fmt.Errorf("run ID file must name a file below an existing directory")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", "", fmt.Errorf("resolve run ID file: %w", err)
	}
	parent := filepath.Dir(absolute)
	// Abs cleans ".." lexically. The caller may traverse a missing directory
	// or a symlink whose parent differs from the cleaned path's parent.
	if dir != "" {
		requested, err := os.Stat(dir)
		if err != nil {
			return "", "", fmt.Errorf("resolve run ID file directory: %w", err)
		}
		resolved, err := os.Stat(parent)
		if err != nil || !os.SameFile(requested, resolved) {
			return "", "", fmt.Errorf("run ID file directory changed: %s", dir)
		}
	}
	return parent, name, nil
}

// CheckRunIDFileTargetV1 refuses an existing caller path of any type,
// including an empty file, directory or symlink, before a run is allocated.
// The parent directory must already exist.
func CheckRunIDFileTargetV1(path string) error {
	parent, name, err := splitRunIDFileTargetV1(path)
	if err != nil {
		return err
	}
	root, _, err := fsowner.OpenDirectory(parent)
	if err != nil {
		return fmt.Errorf("open run ID file directory: %w", err)
	}
	defer root.Close()
	return requireRunIDFileAbsentV1(root, name, path)
}

func requireRunIDFileAbsentV1(root *os.Root, name string, path string) error {
	if _, err := root.Lstat(name); !os.IsNotExist(err) {
		return fmt.Errorf("run ID file %s already exists or cannot be inspected: %v", path, err)
	}
	return nil
}

func requireRunIDFileParentV1(root *os.Root, parent string) error {
	held, err := root.Stat(".")
	if err != nil {
		return err
	}
	current, err := os.Lstat(parent)
	if err != nil || !current.IsDir() || !os.SameFile(held, current) {
		return fmt.Errorf("run ID file directory changed: %s", parent)
	}
	return nil
}

// PublishAppRunIDFileV1 durably publishes "<RUN_ID>\n" at a fresh caller path
// after admitting ownership exists. On failure it never removes the caller
// path and records the owner as canceled before create, so the workload can
// never start.
func (lock *OperationLock) PublishAppRunIDFileV1(path string, id string) error {
	if lock == nil {
		return fmt.Errorf("publish run ID file requires an operation lock")
	}
	lock.mutex.Lock()
	defer lock.mutex.Unlock()
	if err := lock.requireWritableLocked(); err != nil {
		return err
	}
	queuePath, err := lock.liveRunQueuePathLockedV1()
	if err != nil {
		return err
	}
	queue, _, err := readLiveRunQueuePathV1(queuePath)
	if err != nil {
		return err
	}
	index := slices.IndexFunc(queue.AppInvocations, func(owner AppInvocationV1) bool { return owner.RunID == id })
	if index < 0 || queue.AppInvocations[index].Phase != AppRunPhaseAdmittingV1 {
		return fmt.Errorf("run ID file publication requires admitting ownership of %q", id)
	}
	publishErr := publishRunIDFileV1(path, id)
	if publishErr == nil {
		return nil
	}
	owner := queue.AppInvocations[index]
	owner.Phase, owner.TerminalCause = AppRunPhaseCanceledV1, AppRunCauseCanceledV1
	owner.ReasonCodes = mergeAppRunReasonsV1(owner.ReasonCodes, []string{AppRunReasonIDFilePublicationFailedV1})
	queue.AppInvocations[index] = owner
	return errors.Join(fmt.Errorf("publish run ID file: %w", publishErr), commitLiveRunQueuePathV1(queuePath, queue))
}

// publishRunIDFileV1 writes a complete owned temporary file below the held
// parent and publishes it without replacement. It removes only that
// temporary file, even when publication or its directory sync fails.
func publishRunIDFileV1(path string, id string) (err error) {
	parent, name, err := splitRunIDFileTargetV1(path)
	if err != nil {
		return err
	}
	root, owner, err := fsowner.OpenDirectory(parent)
	if err != nil {
		return fmt.Errorf("open run ID file directory: %w", err)
	}
	defer root.Close()
	if err := requireRunIDFileAbsentV1(root, name, path); err != nil {
		return err
	}
	var suffix [8]byte
	if _, err := io.ReadFull(runIDFileRandomV1, suffix[:]); err != nil {
		return fmt.Errorf("name run ID temporary file: %w", err)
	}
	temporary := fmt.Sprintf("%s%x.tmp", runIDFileTemporaryPrefixV1, suffix)
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create run ID temporary file: %w", err)
	}
	defer func() {
		_ = file.Close()
		if removeErr := root.Remove(temporary); removeErr != nil && !os.IsNotExist(removeErr) {
			err = errors.Join(err, fmt.Errorf("remove run ID temporary file: %w", removeErr))
		}
	}()
	if err := applyRunIDFileOwnerV1(owner, file); err != nil {
		return fmt.Errorf("apply run ID file ownership: %w", err)
	}
	if _, err := file.WriteString(id + "\n"); err != nil {
		return fmt.Errorf("write run ID temporary file: %w", err)
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return fmt.Errorf("sync run ID temporary file: %w", err)
	}
	if err := placeRunIDFileV1(root, parent, temporary, name); err != nil {
		return fmt.Errorf("publish run ID file without replacement: %w", err)
	}
	if err := syncRunIDFileParentV1(root); err != nil {
		return fmt.Errorf("sync run ID file directory after publication: %w", err)
	}
	return nil
}
