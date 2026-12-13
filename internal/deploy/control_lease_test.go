package deploy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func deploymentLeaseStateDigestV1(t *testing.T, dir string) string {
	t.Helper()
	var digest strings.Builder
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(&digest, "%q %q %#x", relative, info.Mode().String(), uint32(info.Mode()))
		if info.Mode().IsRegular() && info.Mode().Perm()&0o444 != 0 {
			content, err := os.ReadFile(path)
			if err != nil {
				if errors.Is(err, fs.ErrPermission) {
					digest.WriteString(" unreadable\n")
					return nil
				}
				return err
			}
			fmt.Fprintf(&digest, " readable:%d:", len(content))
			digest.Write(content)
		} else {
			digest.WriteString(" contents-not-read")
		}
		digest.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return digest.String()
}

func TestProbeQueueEntryLeaseV1NeverCreatesOrUnlinksLeases(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	state := filepath.Join(dir, ".reploy")
	held, err := lock.AcquireLiveRunLeaseV1("run-0000000000000001")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	released, err := lock.AcquireLiveRunLeaseV1("run-0000000000000002")
	if err != nil {
		t.Fatal(err)
	}
	if err := released.abandonForTest(); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]QueueEntryLeaseStateV1{
		"run-0000000000000001": QueueEntryLeaseHeldV1,
		"run-0000000000000002": QueueEntryLeaseReleasedV1,
		"run-0000000000000003": QueueEntryLeaseMissingV1,
	} {
		before := deploymentStateDigestV1(t, dir)
		if got, err := probeQueueEntryLeaseV1(state, id); err != nil || got != want {
			t.Fatalf("probe %s = %q, %v", id, got, err)
		}
		if deploymentStateDigestV1(t, dir) != before {
			t.Fatalf("probe %s changed lease files", id)
		}
	}
	if err := lock.RequireQueueEntryLeaseHeldV1("run-0000000000000002"); err == nil {
		t.Fatal("released lease reported held")
	}
	if _, err := os.Stat(filepath.Join(state, "run-0000000000000002"+controlLeaseSuffixV1)); err != nil {
		t.Fatalf("ownership check removed a released lease: %v", err)
	}
	if err := os.Mkdir(filepath.Join(state, "run-0000000000000004"+controlLeaseSuffixV1), 0o700); err != nil {
		t.Fatal(err)
	}
	before := deploymentLeaseStateDigestV1(t, state)
	if _, err := probeQueueEntryLeaseV1(state, "run-0000000000000004"); err == nil {
		t.Fatal("probe accepted a non-regular lease")
	}
	if after := deploymentLeaseStateDigestV1(t, state); after != before {
		t.Fatal("invalid lease probe changed the state directory")
	}
}

func TestProbeQueueEntryLeaseV1RefusesUnopenableLease(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("requires POSIX permission enforcement")
	}
	dir, lock := appRunTestLockV1(t)
	path := filepath.Join(dir, ".reploy", "run-0000000000000001"+controlLeaseSuffixV1)
	if err := os.WriteFile(path, nil, 0o000); err != nil {
		t.Fatal(err)
	}
	state := filepath.Dir(path)
	before := deploymentLeaseStateDigestV1(t, state)
	if _, err := probeQueueEntryLeaseV1(filepath.Dir(path), "run-0000000000000001"); err == nil {
		t.Fatal("probed an unopenable lease")
	}
	if after := deploymentLeaseStateDigestV1(t, state); after != before {
		t.Fatal("unreadable lease probe changed the state directory")
	}
	before = deploymentLeaseStateDigestV1(t, state)
	if err := lock.RequireQueueEntryLeaseHeldV1("run-0000000000000001"); err == nil {
		t.Fatal("unopenable lease reported held")
	}
	if after := deploymentLeaseStateDigestV1(t, state); after != before {
		t.Fatal("unreadable ownership probe changed the state directory")
	}
}
