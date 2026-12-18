package deploy

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/omry/reploy/internal/fsowner"
)

func admittedRunIDFileOwnerV1(t *testing.T) (*OperationLock, AppInvocationV1) {
	t.Helper()
	_, lock := appRunTestLockV1(t)
	owner := appOwnerFixtureV1(t, "run-0000000000000001")
	lease, err := lock.AcquireLiveRunLeaseV1(owner.RunID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lease.Release() })
	admitted, err := lock.AdmitAppInvocationV1(owner)
	if err != nil {
		t.Fatal(err)
	}
	return lock, admitted
}

func runIDFileTemporariesV1(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), runIDFileTemporaryPrefixV1) {
			names = append(names, entry.Name())
		}
	}
	return names
}

func TestPublishAppRunIDFileV1RequiresAdmittingOwnership(t *testing.T) {
	_, lock := appRunTestLockV1(t)
	target := filepath.Join(t.TempDir(), "attempt-1.runid")
	if err := lock.PublishAppRunIDFileV1(target, "run-0000000000000001"); err == nil {
		t.Fatal("published before admitting ownership")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatalf("unowned publication created the caller file: %v", err)
	}
	lock, owner := admittedRunIDFileOwnerV1(t)
	if err := CheckRunIDFileTargetV1(target); err != nil {
		t.Fatal(err)
	}
	if err := lock.PublishAppRunIDFileV1(target, owner.RunID); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(target)
	info, statErr := os.Stat(target)
	if err != nil || statErr != nil || string(content) != owner.RunID+"\n" || hasPOSIXPermissionBits() && info.Mode().Perm() != 0o600 {
		t.Fatalf("published %q mode %v: %v %v", content, info, err, statErr)
	}
	if temporaries := runIDFileTemporariesV1(t, filepath.Dir(target)); len(temporaries) != 0 {
		t.Fatalf("temporary files remain: %v", temporaries)
	}
	if err := CheckRunIDFileTargetV1(target); err == nil {
		t.Fatal("published path can be reused")
	}
}

func TestCheckRunIDFileTargetV1RefusesExistingAndUnsupportedPaths(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	targets := []string{empty, dir, filepath.Join(dir, "missing", "attempt"), "", string(filepath.Separator)}
	for _, link := range []struct{ name, target string }{{"link", empty}, {"dangling", filepath.Join(dir, "absent")}} {
		path := filepath.Join(dir, link.name)
		if err := os.Symlink(link.target, path); err == nil {
			targets = append(targets, path)
		}
	}
	for _, target := range targets {
		if err := CheckRunIDFileTargetV1(target); err == nil {
			t.Fatalf("accepted existing or unsupported target %q", target)
		}
	}
	if err := CheckRunIDFileTargetV1(filepath.Join(dir, "fresh")); err != nil {
		t.Fatal(err)
	}
}

func TestRunIDFileV1PreservesCallerPath(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.MkdirAll(filepath.Join("parent", "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	invalid := []string{"trailing/", "dot/.", "attempt/.."}
	if runtime.GOOS != "windows" {
		// Unix resolves parent components in order, including through symlinks.
		if err := os.Symlink(filepath.Join("parent", "child"), "link"); err != nil {
			t.Fatal(err)
		}
		invalid = append(invalid, "missing/../absent", "link/../redirected")
	}
	for _, path := range invalid {
		t.Run(path, func(t *testing.T) {
			if err := CheckRunIDFileTargetV1(path); err == nil {
				t.Errorf("preflight accepted %q", path)
			}
			lock, owner := admittedRunIDFileOwnerV1(t)
			if err := lock.PublishAppRunIDFileV1(path, owner.RunID); err == nil {
				t.Errorf("published to an unusable or different path for %q", path)
			}
			if name := filepath.Clean(path); name != "." {
				if _, err := os.Lstat(name); !os.IsNotExist(err) {
					t.Fatalf("unexpected file at %q: %v", name, err)
				}
			}
		})
	}
	const valid = "./parent/child/../valid.runid"
	lock, owner := admittedRunIDFileOwnerV1(t)
	if err := CheckRunIDFileTargetV1(valid); err != nil {
		t.Fatal(err)
	}
	if err := lock.PublishAppRunIDFileV1(valid, owner.RunID); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(valid); err != nil || string(data) != owner.RunID+"\n" {
		t.Fatalf("caller receipt = %q, %v", data, err)
	}
}

func TestPublishAppRunIDFileV1FailuresNeverStartOrRemoveCallerPath(t *testing.T) {
	injected := errors.New("injected publication failure")
	originalPlace, originalSync, originalOwner, originalRandom := placeRunIDFileV1, syncRunIDFileParentV1, applyRunIDFileOwnerV1, runIDFileRandomV1
	restore := func() {
		placeRunIDFileV1, syncRunIDFileParentV1, applyRunIDFileOwnerV1, runIDFileRandomV1 = originalPlace, originalSync, originalOwner, originalRandom
	}
	t.Cleanup(restore)
	for _, test := range []struct {
		name   string
		inject func(target string)
		want   string
	}{
		{name: "existing path", inject: func(target string) { _ = os.WriteFile(target, []byte("earlier\n"), 0o600) }, want: "earlier\n"},
		{name: "temporary name", inject: func(string) { runIDFileRandomV1 = bytes.NewReader(nil) }},
		{name: "missing parent", inject: func(target string) { _ = os.Remove(filepath.Dir(target)) }},
		{name: "ownership", inject: func(string) {
			applyRunIDFileOwnerV1 = func(fsowner.Owner, *os.File) error { return injected }
		}},
		{name: "link", inject: func(string) {
			placeRunIDFileV1 = func(*os.Root, string, string, string) error { return injected }
		}},
		{name: "publication race", want: "racing\n", inject: func(target string) {
			placeRunIDFileV1 = func(root *os.Root, parent string, temporary string, name string) error {
				if err := os.WriteFile(target, []byte("racing\n"), 0o600); err != nil {
					return err
				}
				return originalPlace(root, parent, temporary, name)
			}
		}},
		{name: "parent replaced", inject: func(target string) {
			placeRunIDFileV1 = func(root *os.Root, parent string, temporary string, name string) error {
				if err := os.Rename(parent, parent+"-moved"); err != nil {
					return err
				}
				if err := os.Mkdir(parent, 0o700); err != nil {
					return err
				}
				return originalPlace(root, parent, temporary, name)
			}
		}},
		{name: "sync after publication", want: "run-0000000000000001\n", inject: func(string) {
			syncRunIDFileParentV1 = func(*os.Root) error { return injected }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			defer restore()
			lock, owner := admittedRunIDFileOwnerV1(t)
			target := filepath.Join(t.TempDir(), "attempt-1.runid")
			test.inject(target)
			if err := lock.PublishAppRunIDFileV1(target, owner.RunID); err == nil {
				t.Fatal("faulted publication succeeded")
			}
			content, err := os.ReadFile(target)
			if test.want == "" && !os.IsNotExist(err) || test.want != "" && string(content) != test.want {
				t.Fatalf("caller path = %q, %v", content, err)
			}
			if temporaries := runIDFileTemporariesV1(t, filepath.Dir(target)); len(temporaries) != 0 {
				t.Fatalf("temporary files remain: %v", temporaries)
			}
			restore()
			creating := createdAppOwnerFixtureV1(t, owner.RunID)
			creating.Phase, creating.ContainerID = AppRunPhaseCreatingV1, ""
			recorded, err := lock.RecordAppInvocationV1(creating)
			if err != nil || recorded.Phase != AppRunPhaseCanceledV1 || recorded.TerminalCause != AppRunCauseCanceledV1 ||
				!slices.Contains(recorded.ReasonCodes, AppRunReasonIDFilePublicationFailedV1) {
				t.Fatalf("failed publication left a startable owner: %#v, %v", recorded, err)
			}
			if err := lock.PublishAppRunIDFileV1(filepath.Join(t.TempDir(), "retry"), owner.RunID); err == nil {
				t.Fatal("canceled owner published again")
			}
		})
	}
}

func requirePOSIXPermissionsV1(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires POSIX permission enforcement")
	}
}

func TestPublishRunIDFileV1CleansTemporaryAfterLocalFailures(t *testing.T) {
	originalPlace, originalOwner := placeRunIDFileV1, applyRunIDFileOwnerV1
	t.Cleanup(func() { placeRunIDFileV1, applyRunIDFileOwnerV1 = originalPlace, originalOwner })
	const id = "run-0000000000000001"
	for _, test := range []struct {
		name      string
		posix     bool
		inject    func(t *testing.T, parent string)
		published bool
		wantError string
	}{
		{name: "empty path", wantError: "empty"},
		{name: "unwritable parent", posix: true, wantError: "create run ID temporary file", inject: func(t *testing.T, parent string) {
			chmodRunIDParentV1(t, parent, 0o500)
		}},
		{name: "write", wantError: "write run ID temporary file", inject: func(*testing.T, string) {
			applyRunIDFileOwnerV1 = func(_ fsowner.Owner, file *os.File) error { return file.Close() }
		}},
		{name: "temporary sync", posix: true, wantError: "sync run ID temporary file", inject: func(t *testing.T, _ string) {
			// A pipe accepts the write but refuses fsync.
			applyRunIDFileOwnerV1 = func(_ fsowner.Owner, file *os.File) error {
				reader, writer, err := os.Pipe()
				if err != nil {
					return err
				}
				t.Cleanup(func() { _ = reader.Close() })
				*file = *writer
				return nil
			}
		}},
		{name: "temporary removal", posix: true, wantError: "remove run ID temporary file", inject: func(t *testing.T, parent string) {
			placeRunIDFileV1 = func(*os.Root, string, string, string) error {
				chmodRunIDParentV1(t, parent, 0o500)
				return errors.New("injected publication failure")
			}
		}},
		{name: "directory sync", posix: true, published: true, wantError: "sync run ID file directory", inject: func(t *testing.T, parent string) {
			placeRunIDFileV1 = func(root *os.Root, parent string, temporary string, name string) error {
				chmodRunIDParentV1(t, parent, 0o300)
				return originalPlace(root, parent, temporary, name)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			defer func() { placeRunIDFileV1, applyRunIDFileOwnerV1 = originalPlace, originalOwner }()
			if test.posix {
				requirePOSIXPermissionsV1(t)
			}
			parent := t.TempDir()
			target := filepath.Join(parent, "attempt-1.runid")
			if test.name == "empty path" {
				target = ""
			}
			if test.inject != nil {
				test.inject(t, parent)
			}
			err := publishRunIDFileV1(target, id)
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("publication error = %v", err)
			}
			chmodRunIDParentV1(t, parent, 0o700)
			content, readErr := os.ReadFile(filepath.Join(parent, "attempt-1.runid"))
			if test.published != (readErr == nil) || test.published && string(content) != id+"\n" {
				t.Fatalf("caller path = %q, %v", content, readErr)
			}
			if temporaries := runIDFileTemporariesV1(t, parent); len(temporaries) != 0 && test.name != "temporary removal" {
				t.Fatalf("temporary files remain: %v", temporaries)
			}
		})
	}
}

func chmodRunIDParentV1(t *testing.T, parent string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(parent, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
}

func TestCheckRunIDFileTargetV1RefusesUnresolvableRelativePath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot remove the working directory")
	}
	working := filepath.Join(t.TempDir(), "working")
	if err := os.Mkdir(working, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(working)
	if err := os.Remove(working); err != nil {
		t.Fatal(err)
	}
	if err := CheckRunIDFileTargetV1("attempt-1.runid"); err == nil {
		t.Fatal("resolved a relative path from a removed working directory")
	}
}
