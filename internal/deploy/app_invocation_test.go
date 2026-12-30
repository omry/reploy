package deploy

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/omry/reploy/internal/canonical"
)

func appRunTestLockV1(t *testing.T) (string, *OperationLock) {
	t.Helper()
	dir := t.TempDir()
	lock, err := AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Unlock() })
	return dir, lock
}

func appOwnerFixtureV1(t *testing.T, id string) AppInvocationV1 {
	t.Helper()
	boot, err := CurrentBootSessionIDV1()
	if err != nil {
		t.Fatal(err)
	}
	return AppInvocationV1{
		RunID: id, CommandName: "export", Environment: "demo", GenerationReference: "reploy/env/demo:g-current",
		BuildIdentity: "sha256:" + strings.Repeat("a", 64), BootSession: boot,
		Phase: AppRunPhaseAdmittingV1, Started: AppRunStartedNoV1, CleanupState: AppRunCleanupNotNeededV1,
	}
}

func createdAppOwnerFixtureV1(t *testing.T, id string) AppInvocationV1 {
	owner := appOwnerFixtureV1(t, id)
	owner.Phase, owner.Endpoint, owner.DaemonID = AppRunPhaseCreatedV1, "unix:///var/run/docker.sock", "daemon-1"
	owner.ContainerName, owner.ContainerID = "reploy-app-"+id, strings.Repeat("b", 64)
	owner.CleanupState = AppRunCleanupPendingV1
	return owner
}

func settledAppOwnerFixtureV1(t *testing.T, id string) AppInvocationV1 {
	owner := createdAppOwnerFixtureV1(t, id)
	owner.Phase, owner.Started, owner.TerminalCause = AppRunPhaseExitedV1, AppRunStartedYesV1, AppRunCauseExitedV1
	owner.ExitCode, owner.FinishedAt, owner.CleanupState = "0", "2026-01-01T00:00:00Z", AppRunCleanupVerifiedAbsentV1
	return owner
}

func commitAppOwnersV1(t *testing.T, lock *OperationLock, owners ...AppInvocationV1) LiveRunQueueV1 {
	t.Helper()
	queue := NewLiveRunQueueV1()
	queue.AppInvocations = owners
	if err := lock.CommitLiveRunQueueV1(queue); err != nil {
		t.Fatal(err)
	}
	return queue
}

func TestAppInvocationV1RejectsPartialInvalidAndOversizeRecords(t *testing.T) {
	quotes := strings.Repeat(`"`, maxAppTextBytesV1)
	for name, mutate := range map[string]func(*AppInvocationV1){
		"run ID":             func(owner *AppInvocationV1) { owner.RunID = "run-1" },
		"boot session":       func(owner *AppInvocationV1) { owner.BootSession = "" },
		"unsafe command":     func(owner *AppInvocationV1) { owner.CommandName = "bad\nname" },
		"long command":       func(owner *AppInvocationV1) { owner.CommandName = strings.Repeat("x", maxAppTextBytesV1+1) },
		"build identity":     func(owner *AppInvocationV1) { owner.BuildIdentity = "sha256:abc" },
		"phase":              func(owner *AppInvocationV1) { owner.Phase = "paused" },
		"started for phase":  func(owner *AppInvocationV1) { owner.Started = AppRunStartedYesV1 },
		"cleanup":            func(owner *AppInvocationV1) { owner.CleanupState = "done" },
		"partial endpoint":   func(owner *AppInvocationV1) { owner.Phase, owner.DaemonID = AppRunPhaseCreatingV1, "" },
		"remote endpoint":    func(owner *AppInvocationV1) { owner.Endpoint = "tcp://example:2375" },
		"short container ID": func(owner *AppInvocationV1) { owner.ContainerID = "abc" },
		"admitting resource": func(owner *AppInvocationV1) { owner.Phase, owner.ContainerID = AppRunPhaseAdmittingV1, "" },
		"creating without plan": func(owner *AppInvocationV1) {
			*owner = appOwnerFixtureV1(t, owner.RunID)
			owner.Phase = AppRunPhaseCreatingV1
		},
		"created without ID": func(owner *AppInvocationV1) { owner.ContainerID = "" },
		"canceled with ID":   func(owner *AppInvocationV1) { owner.Phase = AppRunPhaseCanceledV1 },
		"abandoned without":  func(owner *AppInvocationV1) { owner.Phase, owner.ContainerID = AppRunPhaseAbandonedV1, "" },
		"known container without cleanup": func(owner *AppInvocationV1) {
			*owner = settledAppOwnerFixtureV1(t, owner.RunID)
			owner.CleanupState = AppRunCleanupNotNeededV1
		},
		"abandon before create": func(owner *AppInvocationV1) {
			*owner = appOwnerFixtureV1(t, owner.RunID)
			owner.Phase, owner.TerminalCause = AppRunPhaseAbandonedV1, AppRunCauseAbandonedUnverifiedV1
			owner.ControlIntent, owner.CleanupState = AppRunIntentAbandonV1, AppRunCleanupUnknownV1
		},
		"cause value":      func(owner *AppInvocationV1) { owner.Phase, owner.TerminalCause = AppRunPhaseExitedV1, "done" },
		"cause while live": func(owner *AppInvocationV1) { owner.TerminalCause = AppRunCauseExitedV1 },
		"abandon cause only": func(owner *AppInvocationV1) {
			owner.Phase, owner.TerminalCause = AppRunPhaseStoppedV1, AppRunCauseAbandonedUnverifiedV1
		},
		"intent value":           func(owner *AppInvocationV1) { owner.ControlIntent = "kill" },
		"abandon known resource": func(owner *AppInvocationV1) { owner.ControlIntent = AppRunIntentAbandonV1 },
		"exit leading zero":      func(owner *AppInvocationV1) { owner.ExitCode = "07" },
		"exit range":             func(owner *AppInvocationV1) { owner.ExitCode = "256" },
		"exit without container": func(owner *AppInvocationV1) { *owner = appOwnerFixtureV1(t, owner.RunID); owner.ExitCode = "0" },
		"client exit sign":       func(owner *AppInvocationV1) { owner.ClientExitCode = "+1" },
		"offset time":            func(owner *AppInvocationV1) { owner.FinishedAt = "2026-01-01T08:00:00+08:00" },
		"fractional time":        func(owner *AppInvocationV1) { owner.FinishedAt = "2026-01-01T00:00:00.5Z" },
		"retention while live":   func(owner *AppInvocationV1) { owner.RetentionAt = "2026-01-01T00:00:00Z" },
		"unknown reason":         func(owner *AppInvocationV1) { owner.ReasonCodes = []string{"raw-stderr"} },
		"unsorted reasons":       func(owner *AppInvocationV1) { owner.ReasonCodes = []string{"uncertain-create", "client-lease-lost"} },
		"duplicate reasons":      func(owner *AppInvocationV1) { owner.ReasonCodes = []string{"uncertain-create", "uncertain-create"} },
		"too many reasons": func(owner *AppInvocationV1) {
			owner.ReasonCodes = append(append([]string{}, appRunReasonsV1...), appRunReasonsV1[:3]...)
		},
		"encoded bytes over 8KiB": func(owner *AppInvocationV1) {
			owner.CommandName, owner.Environment, owner.DaemonID, owner.ContainerName = quotes, quotes, quotes, quotes
		},
	} {
		t.Run(name, func(t *testing.T) {
			owner := createdAppOwnerFixtureV1(t, "run-0000000000000001")
			mutate(&owner)
			if err := validateAppInvocationV1(owner); err == nil {
				t.Fatalf("accepted %#v", owner)
			}
		})
	}
	if err := validateAppInvocationV1(settledAppOwnerFixtureV1(t, "run-0000000000000001")); err != nil {
		t.Fatal(err)
	}
}

func TestAppInvocationV1CanonicalNumbersAndTimesRoundTrip(t *testing.T) {
	for code, want := range map[int]string{0: "0", 7: "7", 255: "255", 256: "", -1: ""} {
		got, observed := FormatAppExitCodeV1(code)
		if got != want || observed != (want != "") {
			t.Fatalf("exit %d = %q, %t", code, got, observed)
		}
		parsed, err := ParseAppExitCodeV1(got)
		if err != nil || (parsed == nil) != (want == "") || parsed != nil && *parsed != code {
			t.Fatalf("parse %q = %v, %v", got, parsed, err)
		}
	}
	if _, err := ParseAppExitCodeV1("07"); err == nil {
		t.Fatal("parsed a noncanonical exit code")
	}
	for _, invalid := range []string{"00", "-0", " 1", "1e2", "18446744073709551616"} {
		if _, err := parseCanonicalDecimalV1(invalid, ^uint64(0)); err == nil {
			t.Fatalf("accepted decimal %q", invalid)
		}
	}
	at, err := parseCanonicalTimeV1("2026-12-11T09:30:00Z")
	if err != nil || formatCanonicalTimeV1(at) != "2026-12-11T09:30:00Z" {
		t.Fatalf("time round trip = %v, %v", at, err)
	}
	queue := NewLiveRunQueueV1()
	queue.AppInvocations = []AppInvocationV1{settledAppOwnerFixtureV1(t, "run-0000000000000001")}
	content, err := EncodeLiveRunQueueV1(queue)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeLiveRunQueueV1(content)
	if err != nil || !reflect.DeepEqual(decoded, queue) || !bytes.Contains(content, []byte(`"exit_code":"0"`)) {
		t.Fatalf("round trip = %#v, %v\n%s", decoded, err, content)
	}
}

func TestMergeAppInvocationV1PreservesFirstTerminalFacts(t *testing.T) {
	existing := settledAppOwnerFixtureV1(t, "run-0000000000000001")
	existing.CleanupState = AppRunCleanupPendingV1
	late := existing
	late.Phase, late.TerminalCause, late.ExitCode, late.ControlIntent = AppRunPhaseStoppedV1, AppRunCauseStoppedV1, "137", AppRunIntentStopV1
	late.ReasonCodes = []string{"client-lease-lost"}
	merged, err := mergeAppInvocationV1(existing, late)
	if err != nil || merged.Phase != AppRunPhaseExitedV1 || merged.TerminalCause != AppRunCauseExitedV1 ||
		merged.ExitCode != "0" || merged.ControlIntent != AppRunIntentStopV1 || len(merged.ReasonCodes) != 1 {
		t.Fatalf("merged = %#v, %v", merged, err)
	}
	uncertain := createdAppOwnerFixtureV1(t, "run-0000000000000001")
	uncertain.Phase, uncertain.ContainerID, uncertain.ControlIntent = AppRunPhaseCreatingV1, "", AppRunIntentStopV1
	abandon := uncertain
	abandon.Phase, abandon.TerminalCause, abandon.ControlIntent = AppRunPhaseAbandonedV1, AppRunCauseAbandonedUnverifiedV1, AppRunIntentAbandonV1
	abandon.CleanupState = AppRunCleanupUnknownV1
	if merged, err := mergeAppInvocationV1(uncertain, abandon); err != nil || merged.ControlIntent != AppRunIntentAbandonV1 {
		t.Fatalf("abandon over stop = %#v, %v", merged, err)
	}
	for name, mutate := range map[string]func(*AppInvocationV1){
		"identity":     func(next *AppInvocationV1) { next.GenerationReference = "other" },
		"container ID": func(next *AppInvocationV1) { next.ContainerID = strings.Repeat("c", 64) },
		"frozen":       func(next *AppInvocationV1) { next.ReasonCodes = []string{"client-lease-lost"} },
		"invalid":      func(next *AppInvocationV1) { next.ExitCode = "" },
	} {
		frozen := settledAppOwnerFixtureV1(t, "run-0000000000000001")
		frozen.RetentionAt = "2026-01-02T00:00:00Z"
		if name == "invalid" {
			frozen = createdAppOwnerFixtureV1(t, frozen.RunID)
			frozen.Phase, frozen.ContainerName, frozen.Endpoint, frozen.DaemonID, frozen.ContainerID = AppRunPhaseAdmittingV1, "", "", "", ""
			next := frozen
			next.Phase = AppRunPhaseRunningV1
			if _, err := mergeAppInvocationV1(frozen, next); err == nil {
				t.Fatal("merge produced a running owner without its container")
			}
			continue
		}
		next := frozen
		mutate(&next)
		if _, err := mergeAppInvocationV1(frozen, next); err == nil {
			t.Fatalf("%s change accepted", name)
		}
	}
}

func TestMergeAppInvocationV1PreservesIntentTerminalCause(t *testing.T) {
	for intent, wantCause := range map[string]string{
		AppRunIntentStopV1:   AppRunCauseStoppedV1,
		AppRunIntentCancelV1: AppRunCauseCanceledV1,
	} {
		t.Run("intent first/"+intent, func(t *testing.T) {
			existing := createdAppOwnerFixtureV1(t, "run-0000000000000001")
			existing.Phase, existing.Started, existing.ControlIntent = AppRunPhaseRunningV1, AppRunStartedYesV1, intent
			naturalExit := existing
			naturalExit.Phase, naturalExit.TerminalCause = AppRunPhaseExitedV1, AppRunCauseExitedV1
			naturalExit.ExitCode, naturalExit.FinishedAt = "137", "2026-01-01T00:00:00Z"
			naturalExit.ClientExitCode, naturalExit.CleanupState = "1", AppRunCleanupVerifiedAbsentV1

			merged, err := mergeAppInvocationV1(existing, naturalExit)
			if err != nil || merged.TerminalCause != wantCause || merged.ControlIntent != intent ||
				merged.ExitCode != naturalExit.ExitCode || merged.FinishedAt != naturalExit.FinishedAt ||
				merged.ClientExitCode != naturalExit.ClientExitCode || merged.CleanupState != naturalExit.CleanupState {
				t.Fatalf("intent-first merge = %#v, %v; want cause %q and compatible exit facts", merged, err, wantCause)
			}
		})

		t.Run("natural exit first/"+intent, func(t *testing.T) {
			existing := settledAppOwnerFixtureV1(t, "run-0000000000000001")
			existing.CleanupState = AppRunCleanupPendingV1
			lateIntent := existing
			lateIntent.ControlIntent = intent
			lateIntent.TerminalCause = wantCause

			merged, err := mergeAppInvocationV1(existing, lateIntent)
			if err != nil || merged.TerminalCause != AppRunCauseExitedV1 || merged.ControlIntent != intent ||
				merged.ExitCode != existing.ExitCode || merged.FinishedAt != existing.FinishedAt {
				t.Fatalf("natural-exit-first merge = %#v, %v; want natural cause to remain durable", merged, err)
			}
		})
	}
}

func TestAllocateAppRunIDV1ChecksRetainedRecordsAndRefusesExhaustion(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	queue := NewLiveRunQueueV1()
	queue.Runs = []LiveRunV1{{ID: "run-0000000000000001", Kind: LiveRunKindShellV1, Name: "shell", GenerationReference: "g", Status: LiveRunStatusActiveV1}}
	queue.Cleanup = []LiveRunContainerCleanupV1{{Container: "c", RunID: "run-0000000000000002", Kind: LiveRunKindAppV1, Name: "app", Reason: LiveRunRecoveryLegacyEntryV1}}
	queue.ControlledSessions = []ControlledSessionOwnershipV1{controlledSessionOwnershipFixtureV1(dir, "run-0000000000000003", "g")}
	queue.ControlledSessions[0].BootSession = appOwnerFixtureV1(t, "run-0000000000000004").BootSession
	queue.AppInvocations = []AppInvocationV1{appOwnerFixtureV1(t, "run-0000000000000004")}
	if err := lock.CommitLiveRunQueueV1(queue); err != nil {
		t.Fatal(err)
	}
	writeRunHistoryFixtureV1(t, dir, runHistoryRecordFixtureV1(t, "run-0000000000000005", "2026-01-01T00:00:00Z"))
	ids := func(values ...byte) *bytes.Reader {
		var random []byte
		for _, value := range values {
			random = append(random, 0, 0, 0, 0, 0, 0, 0, value)
		}
		return bytes.NewReader(random)
	}
	original := appRunIDRandomV1
	t.Cleanup(func() { appRunIDRandomV1 = original })
	appRunIDRandomV1 = ids(1, 2, 3, 4, 5, 1, 2, 9)
	if id, err := lock.AllocateAppRunIDV1(); err != nil || id != "run-0000000000000009" {
		t.Fatalf("allocated %q, %v", id, err)
	}
	appRunIDRandomV1 = ids(1, 2, 3, 4, 5, 1, 2, 3, 9)
	if id, err := lock.AllocateAppRunIDV1(); err == nil {
		t.Fatalf("ninth attempt allocated %q", id)
	}
}

func TestAdmitAppInvocationV1RequiresLeaseAndCapsProtectedOwners(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	owner := appOwnerFixtureV1(t, "run-0000000000000001")
	if _, err := lock.AdmitAppInvocationV1(owner); err == nil {
		t.Fatal("admitted without a held lease")
	}
	lease, err := lock.AcquireLiveRunLeaseV1(owner.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	owner.Phase, owner.ExitCode = AppRunPhaseRunningV1, "3"
	admitted, err := lock.AdmitAppInvocationV1(owner)
	if err != nil || admitted.Phase != AppRunPhaseAdmittingV1 || admitted.ExitCode != "" {
		t.Fatalf("admitted = %#v, %v", admitted, err)
	}
	if _, err := lock.AdmitAppInvocationV1(owner); err == nil {
		t.Fatal("duplicate admission accepted")
	}
	earlier := appOwnerFixtureV1(t, "run-0000000000000000")
	earlierLease, err := lock.AcquireLiveRunLeaseV1(earlier.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer earlierLease.Release()
	if _, err := lock.AdmitAppInvocationV1(earlier); err != nil {
		t.Fatal(err)
	}
	if queue, _, err := lock.ReadLiveRunQueueV1(); err != nil || len(queue.AppInvocations) != 2 || queue.AppInvocations[0].RunID != earlier.RunID {
		t.Fatalf("sorted admission = %#v, %v", queue.AppInvocations, err)
	}
	owners := make([]AppInvocationV1, 0, maxAppInvocationsV1)
	for index := range maxAppInvocationsV1 {
		protected := appOwnerFixtureV1(t, fmt.Sprintf("run-1%015x", index))
		protected.Phase = []string{AppRunPhaseAdmittingV1, AppRunPhaseWaitingV1}[index%2]
		if index%4 == 2 {
			protected = createdAppOwnerFixtureV1(t, protected.RunID)
			protected.Phase, protected.Started, protected.CleanupState = AppRunPhaseExitedV1, AppRunStartedYesV1, AppRunCleanupFailedV1
		}
		owners = append(owners, protected)
	}
	full := commitAppOwnersV1(t, lock, owners...)
	before, _ := os.ReadFile(filepath.Join(dir, ".reploy", liveRunQueueFilenameV1))
	next := appOwnerFixtureV1(t, "run-0000000000000002")
	nextLease, err := lock.AcquireLiveRunLeaseV1(next.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer nextLease.Release()
	if _, err := lock.AdmitAppInvocationV1(next); err == nil || !strings.Contains(err.Error(), "256") {
		t.Fatalf("capacity admission = %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, ".reploy", liveRunQueueFilenameV1))
	if !bytes.Equal(before, after) || len(full.AppInvocations) != maxAppInvocationsV1 {
		t.Fatal("refused admission changed protected ownership")
	}
	full.AppInvocations = append(full.AppInvocations, next)
	if err := ValidateLiveRunQueueV1(full); err == nil {
		t.Fatal("queue accepted more than 256 owners")
	}
}

func TestRecordAppInvocationV1NeverRecreatesRetiredOwner(t *testing.T) {
	_, lock := appRunTestLockV1(t)
	owner := createdAppOwnerFixtureV1(t, "run-0000000000000001")
	owner.Phase = AppRunPhaseCreatingV1
	owner.ContainerID = ""
	commitAppOwnersV1(t, lock, owner)
	created := createdAppOwnerFixtureV1(t, owner.RunID)
	if merged, err := lock.RecordAppInvocationV1(created); err != nil || merged.ContainerID != created.ContainerID {
		t.Fatalf("record = %#v, %v", merged, err)
	}
	if _, err := lock.RecordAppInvocationV1(created); err != nil {
		t.Fatalf("idempotent record = %v", err)
	}
	if _, err := lock.RecordAppInvocationV1(appOwnerFixtureV1(t, "run-0000000000000002")); err == nil {
		t.Fatal("recorded an owner that was never admitted")
	}
	if err := lock.CommitLiveRunQueueV1(NewLiveRunQueueV1()); err != nil {
		t.Fatal(err)
	}
	if _, err := lock.RecordAppInvocationV1(created); err == nil {
		t.Fatal("stale client recreated a retired owner")
	}
}

func TestRecordAppInvocationV1ConfirmsDurabilityForUnchangedFacts(t *testing.T) {
	_, lock := appRunTestLockV1(t)
	owner := createdAppOwnerFixtureV1(t, "run-0000000000000001")
	commitAppOwnersV1(t, lock, owner)

	originalSync := syncAtomicStateFileDirectory
	t.Cleanup(func() { syncAtomicStateFileDirectory = originalSync })
	wantErr := errors.New("directory sync failed")
	syncAtomicStateFileDirectory = func(string) error { return wantErr }
	if _, err := lock.RecordAppInvocationV1(owner); !errors.Is(err, wantErr) {
		t.Fatalf("unchanged record error = %v, want %v", err, wantErr)
	}

	syncAtomicStateFileDirectory = originalSync
	if _, err := lock.RecordAppInvocationV1(owner); err != nil {
		t.Fatalf("unchanged record retry = %v", err)
	}
}

func TestReadAppRunSnapshotV1ObservesWithoutMutation(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	held, released, missing := "run-0000000000000001", "run-0000000000000002", "run-0000000000000003"
	heldLease, err := lock.AcquireLiveRunLeaseV1(held)
	if err != nil {
		t.Fatal(err)
	}
	defer heldLease.Release()
	releasedLease, err := lock.AcquireLiveRunLeaseV1(released)
	if err != nil {
		t.Fatal(err)
	}
	if err := releasedLease.abandonForTest(); err != nil {
		t.Fatal(err)
	}
	queue := NewLiveRunQueueV1()
	queue.Runs = []LiveRunV1{liveRunFixture(held, false)}
	queue.Runs[0].Status = LiveRunStatusActiveV1
	queue.AppInvocations = []AppInvocationV1{appOwnerFixtureV1(t, held), appOwnerFixtureV1(t, released), appOwnerFixtureV1(t, missing)}
	const leftover, session = "run-00000000000000ee", "run-00000000000000ef"
	queue.ControlledSessions = []ControlledSessionOwnershipV1{controlledSessionOwnershipFixtureV1(dir, session, "g")}
	queue.ControlledSessions[0].BootSession = queue.AppInvocations[0].BootSession
	queue.Cleanup = []LiveRunContainerCleanupV1{{Container: "old", RunID: leftover, Kind: LiveRunKindShellV1, Name: "shell", Reason: LiveRunRecoveryAbandonedOwnerV1}}
	if err := lock.CommitLiveRunQueueV1(queue); err != nil {
		t.Fatal(err)
	}
	writeRunHistoryFixtureV1(t, dir, runHistoryRecordFixtureV1(t, "run-0000000000000009", "2026-01-01T00:00:00Z"))
	if err := lock.Unlock(); err != nil {
		t.Fatal(err)
	}
	before := deploymentStateDigestV1(t, dir)
	reader, err := AcquireExistingOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := reader.ReadAppRunSnapshotV1()
	if unlockErr := reader.Unlock(); err != nil || unlockErr != nil {
		t.Fatal(errors.Join(err, unlockErr))
	}
	want := map[string]QueueEntryLeaseStateV1{held: QueueEntryLeaseHeldV1, released: QueueEntryLeaseReleasedV1, missing: QueueEntryLeaseMissingV1, leftover: QueueEntryLeaseMissingV1, session: QueueEntryLeaseMissingV1}
	if !reflect.DeepEqual(snapshot.Leases, want) || !reflect.DeepEqual(snapshot.Queue, queue) || len(snapshot.History.Records) != 1 {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	if after := deploymentStateDigestV1(t, dir); after != before {
		t.Fatalf("read changed state:\n%s\n%s", before, after)
	}
}

// deploymentStateDigestV1 lists every state file with its bytes.
func deploymentStateDigestV1(t *testing.T, dir string) string {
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
		fmt.Fprintf(&digest, "%q %#x", relative, uint32(info.Mode()))
		if info.Mode().IsRegular() {
			fmt.Fprintf(&digest, " %d:", info.Size())
			// On Windows, reading an empty lock file can conflict with
			// the lock on byte zero. Size alone proves the file is empty.
			if info.Size() > 0 && info.Mode().Perm()&0o444 != 0 {
				content, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				digest.Write(content)
			}
		}
		digest.WriteByte('\n')
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return digest.String()
}

func TestAppInvocationV1OwnerLimitIncludesWaitingAndTerminal(t *testing.T) {
	queue := NewLiveRunQueueV1()
	for i := range 256 {
		id := fmt.Sprintf("run-%016x", i)
		owner := settledAppOwnerFixtureV1(t, id)
		if i%2 == 0 {
			owner = appOwnerFixtureV1(t, id)
			owner.Phase = AppRunPhaseWaitingV1
		}
		queue.AppInvocations = append(queue.AppInvocations, owner)
	}
	if err := ValidateLiveRunQueueV1(queue); err != nil {
		t.Fatal(err)
	}
	queue.AppInvocations = append(queue.AppInvocations, appOwnerFixtureV1(t, "run-0000000000000100"))
	if err := ValidateLiveRunQueueV1(queue); err == nil {
		t.Fatal("accepted 257 protected owners")
	}
}

func TestAppInvocationV1BoundsProjectedBytes(t *testing.T) {
	owner := settledAppOwnerFixtureV1(t, "run-0000000000000001")
	owner.RetentionAt = "2026-01-02T00:00:00Z"
	quotes := strings.Repeat(`"`, 1024)
	owner.CommandName, owner.Environment, owner.DaemonID = quotes, quotes, quotes
	owner.GenerationReference = strings.Repeat("g", 1024)
	owner.ContainerName = "a"
	content, err := canonical.Marshal(projectRunHistoryRecordV1(owner))
	if err != nil {
		t.Fatal(err)
	}
	padding := 8192 - len(content)
	if padding < 0 || padding > 1022 {
		t.Fatalf("unexpected projection size %d", len(content))
	}
	owner.ContainerName += strings.Repeat("a", padding)
	if err := validateAppInvocationV1(owner); err != nil {
		t.Fatalf("8 KiB projection rejected: %v", err)
	}
	owner.ContainerName += "a"
	if err := requireAppRecordFitsV1(owner); err != nil {
		t.Fatalf("owner itself should still fit: %v", err)
	}
	if err := validateAppInvocationV1(owner); err == nil {
		t.Fatal("accepted a projection one byte over 8 KiB")
	}
}

func TestAppRunOperationsRequireOperationLock(t *testing.T) {
	var lock *OperationLock
	_, allocateErr := lock.AllocateAppRunIDV1()
	_, admitErr := lock.AdmitAppInvocationV1(AppInvocationV1{})
	_, recordErr := lock.RecordAppInvocationV1(AppInvocationV1{})
	_, snapshotErr := lock.ReadAppRunSnapshotV1()
	_, settleErr := lock.SettleAppInvocationV1("run-0000000000000001")
	for _, err := range []error{allocateErr, admitErr, recordErr, snapshotErr, settleErr, lock.PruneRunHistoryV1(), lock.PublishAppRunIDFileV1("receipt", "run-0000000000000001")} {
		if err == nil || !strings.Contains(err.Error(), "operation lock") {
			t.Fatalf("nil lock error = %v", err)
		}
	}
}

func corruptAppRunStateFileV1(t *testing.T, dir string, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".reploy", name), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireAppRunErrorsV1(t *testing.T, label string, errs ...error) {
	t.Helper()
	for index, err := range errs {
		if err == nil {
			t.Fatalf("%s operation %d succeeded", label, index)
		}
	}
}

func TestAppRunOperationsRefuseTerminalAuthority(t *testing.T) {
	dir, lock, state := terminalGuardFixtureV1(t)
	terminalGuardMustV1(t, lock.BeginTerminalRemovalV1(state))
	_, allocateErr := lock.AllocateAppRunIDV1()
	_, admitErr := lock.AdmitAppInvocationV1(appOwnerFixtureV1(t, "run-0000000000000001"))
	publishErr := lock.PublishAppRunIDFileV1(filepath.Join(t.TempDir(), "receipt"), "run-0000000000000001")
	requireAppRunErrorsV1(t, "bound terminal", allocateErr, admitErr, publishErr)
	terminalGuardMustV1(t, lock.Unlock())
	unbound, err := AcquireExistingOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unbound.Unlock()
	_, recordErr := unbound.RecordAppInvocationV1(appOwnerFixtureV1(t, "run-0000000000000001"))
	_, settleErr := unbound.SettleAppInvocationV1("run-0000000000000001")
	requireAppRunErrorsV1(t, "unbound terminal", recordErr, settleErr, unbound.PruneRunHistoryV1())
}

func TestAppRunOperationsRefuseCorruptStateWithoutChange(t *testing.T) {
	owner := appOwnerFixtureV1(t, "run-0000000000000001")
	t.Run("queue", func(t *testing.T) {
		dir, lock := appRunTestLockV1(t)
		writeRunHistoryFixtureV1(t, dir, runHistoryRecordFixtureV1(t, "run-0000000000000009", historyTimeV1(1)))
		corruptAppRunStateFileV1(t, dir, liveRunQueueFilenameV1)
		before := deploymentStateDigestV1(t, dir)
		_, allocateErr := lock.AllocateAppRunIDV1()
		_, admitErr := lock.AdmitAppInvocationV1(owner)
		_, recordErr := lock.RecordAppInvocationV1(owner)
		_, snapshotErr := lock.ReadAppRunSnapshotV1()
		_, settleErr := lock.SettleAppInvocationV1(owner.RunID)
		publishErr := lock.PublishAppRunIDFileV1(filepath.Join(t.TempDir(), "receipt"), owner.RunID)
		requireAppRunErrorsV1(t, "corrupt queue", allocateErr, admitErr, recordErr, snapshotErr, settleErr, publishErr, lock.PruneRunHistoryV1())
		if deploymentStateDigestV1(t, dir) != before {
			t.Fatal("refused operation changed corrupt state")
		}
	})
	t.Run("history", func(t *testing.T) {
		dir, lock := appRunTestLockV1(t)
		commitAppOwnersV1(t, lock, owner)
		corruptAppRunStateFileV1(t, dir, runHistoryFilenameV1)
		_, allocateErr := lock.AllocateAppRunIDV1()
		_, snapshotErr := lock.ReadAppRunSnapshotV1()
		requireAppRunErrorsV1(t, "corrupt history", allocateErr, snapshotErr)
	})
}

func TestAppRunOperationsRefuseInvalidInputsAndFailedWrites(t *testing.T) {
	dir, lock := appRunTestLockV1(t)
	original, originalReplace := appRunIDRandomV1, replaceAtomicStateFile
	t.Cleanup(func() { appRunIDRandomV1, replaceAtomicStateFile = original, originalReplace })
	appRunIDRandomV1 = bytes.NewReader(nil)
	_, allocateErr := lock.AllocateAppRunIDV1()
	invalid := appOwnerFixtureV1(t, "run-0000000000000001")
	invalid.CommandName = "bad\nname"
	_, invalidErr := lock.AdmitAppInvocationV1(invalid)
	_, settleErr := lock.SettleAppInvocationV1("run-1")
	requireAppRunErrorsV1(t, "invalid input", allocateErr, invalidErr, settleErr)

	owner := appOwnerFixtureV1(t, "run-0000000000000001")
	lease, err := lock.AcquireLiveRunLeaseV1(owner.RunID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	replaceAtomicStateFile = func(string, string) error { return errors.New("injected queue write failure") }
	_, admitErr := lock.AdmitAppInvocationV1(owner)
	replaceAtomicStateFile = originalReplace
	if _, err := lock.AdmitAppInvocationV1(owner); err != nil {
		t.Fatal(err)
	}
	identity := owner
	identity.Environment = "other"
	_, mergeErr := lock.RecordAppInvocationV1(identity)
	waiting := owner
	waiting.Phase = AppRunPhaseWaitingV1
	replaceAtomicStateFile = func(string, string) error { return errors.New("injected queue write failure") }
	_, recordErr := lock.RecordAppInvocationV1(waiting)
	replaceAtomicStateFile = originalReplace
	requireAppRunErrorsV1(t, "write or merge", admitErr, mergeErr, recordErr)
	if queue, _, err := lock.ReadLiveRunQueueV1(); err != nil || queue.AppInvocations[0].Phase != AppRunPhaseAdmittingV1 {
		t.Fatalf("failed record changed ownership: %#v, %v", queue, err)
	}

	if err := os.Mkdir(filepath.Join(dir, ".reploy", "run-0000000000000002"+controlLeaseSuffixV1), 0o700); err != nil {
		t.Fatal(err)
	}
	commitAppOwnersV1(t, lock, owner, appOwnerFixtureV1(t, "run-0000000000000002"))
	_, probeErr := lock.ReadAppRunSnapshotV1()
	requireAppRunErrorsV1(t, "non-regular lease", probeErr, lock.RequireQueueEntryLeaseHeldV1("run-0000000000000002"))
	terminalGuardMustV1(t, lock.Unlock())
	_, unlockedErr := lock.ReadAppRunSnapshotV1()
	requireAppRunErrorsV1(t, "released lock", unlockedErr)
}

func TestAppRunPublicationReturnsCancellationWriteFailure(t *testing.T) {
	lock, owner := admittedRunIDFileOwnerV1(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "attempt.runid")
	if err := CheckRunIDFileTargetV1(target); err != nil {
		t.Fatal(err)
	}
	// A caller creates the destination between preflight and publication.
	if err := os.WriteFile(target, []byte("already claimed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	original := replaceAtomicStateFile
	t.Cleanup(func() { replaceAtomicStateFile = original })
	writeErr := errors.New("failed to save cancellation")
	replaceAtomicStateFile = func(string, string) error { return writeErr }
	err := lock.PublishAppRunIDFileV1(target, owner.RunID)
	replaceAtomicStateFile = original
	if !errors.Is(err, writeErr) || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("missing publication or cancellation error: %v", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "already claimed\n" {
		t.Fatalf("caller file = %q, %v", data, err)
	}
	queue, found, err := lock.ReadLiveRunQueueV1()
	if err != nil || !found || !reflect.DeepEqual(queue.AppInvocations, []AppInvocationV1{owner}) {
		t.Fatalf("lost admitting owner after failed cancellation: %#v, %v", queue, err)
	}
}
