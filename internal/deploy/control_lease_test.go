package deploy

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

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
	before := deploymentStateDigestV1(t, state)
	if _, err := probeQueueEntryLeaseV1(state, "run-0000000000000004"); err == nil {
		t.Fatal("probe accepted a non-regular lease")
	}
	if after := deploymentStateDigestV1(t, state); after != before {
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
	before := deploymentStateDigestV1(t, state)
	if _, err := probeQueueEntryLeaseV1(filepath.Dir(path), "run-0000000000000001"); err == nil {
		t.Fatal("probed an unopenable lease")
	}
	if after := deploymentStateDigestV1(t, state); after != before {
		t.Fatal("unreadable lease probe changed the state directory")
	}
	before = deploymentStateDigestV1(t, state)
	if err := lock.RequireQueueEntryLeaseHeldV1("run-0000000000000001"); err == nil {
		t.Fatal("unopenable lease reported held")
	}
	if after := deploymentStateDigestV1(t, state); after != before {
		t.Fatal("unreadable ownership probe changed the state directory")
	}
}
