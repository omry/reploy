package deploy

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func liveRunFixture(id string, exclusive bool) LiveRunV1 {
	return LiveRunV1{
		ID: id, Kind: LiveRunKindAppV1, Name: "export",
		GenerationReference: "reploy/env/demo:g-current", Exclusive: exclusive,
	}
}

func TestNewLiveRunIDV1UsesOpaqueRandomBytes(t *testing.T) {
	id, err := newLiveRunIDV1(bytes.NewReader([]byte{0, 1, 2, 3, 4, 5, 6, 255}))
	if err != nil {
		t.Fatal(err)
	}
	if id != "run-00010203040506ff" {
		t.Fatalf("run ID = %q", id)
	}
	if _, err := newLiveRunIDV1(bytes.NewReader(nil)); err == nil {
		t.Fatal("short randomness was accepted")
	}
}

func TestNewControlMarkerIDV1UsesSeparateOpaqueNamespace(t *testing.T) {
	id, err := newControlMarkerIDV1(bytes.NewReader([]byte{0, 1, 2, 3, 4, 5, 6, 255}))
	if err != nil {
		t.Fatal(err)
	}
	if id != "control-00010203040506ff" {
		t.Fatalf("control marker ID = %q", id)
	}
	if err := ValidateLiveRunIDV1(id); err == nil {
		t.Fatal("internal control marker was accepted as a public run ID")
	}
	if _, err := newControlMarkerIDV1(bytes.NewReader(nil)); err == nil {
		t.Fatal("short randomness was accepted")
	}
}

func TestAdmitLiveRunV1AllowsConcurrentRunsAndRejectsImmediateExclusiveConflict(t *testing.T) {
	queue := NewLiveRunQueueV1()
	first := liveRunFixture("run-0000000000000001", false)
	second := liveRunFixture("run-0000000000000002", false)
	var err error
	queue, status, err := AdmitLiveRunV1(queue, first, false)
	if err != nil || status != LiveRunStatusActiveV1 {
		t.Fatalf("first admission = %#v, %v", status, err)
	}
	queue, status, err = AdmitLiveRunV1(queue, second, false)
	if err != nil || status != LiveRunStatusActiveV1 || len(queue.Runs) != 2 {
		t.Fatalf("second admission = %#v, %#v, %v", queue, status, err)
	}
	before := queue
	_, status, err = AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000003", true), false)
	if !errors.Is(err, ErrLiveRunConflict) || status != "" || !reflect.DeepEqual(queue, before) {
		t.Fatalf("exclusive conflict = %#v, %q, %v", queue, status, err)
	}
}

func TestAdmitLiveRunV1RejectsUnsafeDisplayName(t *testing.T) {
	bad := liveRunFixture("run-0000000000000001", false)
	bad.Name = "export\x1b[2J"
	if _, _, err := AdmitLiveRunV1(NewLiveRunQueueV1(), bad, false); err == nil || !strings.Contains(err.Error(), "safe text") {
		t.Fatalf("unsafe live run name error = %v", err)
	}
}

func TestLiveRunQueueV1PreservesFIFOAcrossExclusiveAndConcurrentWaiters(t *testing.T) {
	queue := NewLiveRunQueueV1()
	queue, _, _ = AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000001", false), false)
	queue, status, err := AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000002", true), true)
	if err != nil || status != LiveRunStatusWaitingV1 {
		t.Fatalf("exclusive waiter = %q, %v", status, err)
	}
	queue, status, err = AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000003", false), true)
	if err != nil || status != LiveRunStatusWaitingV1 {
		t.Fatalf("concurrent waiter = %q, %v", status, err)
	}
	queue, removed, err := RemoveLiveRunV1(queue, "run-0000000000000001")
	if err != nil || !removed || queue.Runs[0].ID != "run-0000000000000002" || queue.Runs[0].Status != LiveRunStatusReadyV1 || queue.Runs[1].Status != LiveRunStatusWaitingV1 {
		t.Fatalf("exclusive promotion = %#v, removed=%t, err=%v", queue, removed, err)
	}
	queue, err = ActivateReadyLiveRunV1(queue, "run-0000000000000002")
	if err != nil || queue.Runs[0].Status != LiveRunStatusActiveV1 {
		t.Fatalf("exclusive claim = %#v, err=%v", queue, err)
	}
	queue, removed, err = RemoveLiveRunV1(queue, "run-0000000000000002")
	if err != nil || !removed || len(queue.Runs) != 1 || queue.Runs[0].ID != "run-0000000000000003" || queue.Runs[0].Status != LiveRunStatusReadyV1 {
		t.Fatalf("concurrent promotion = %#v, removed=%t, err=%v", queue, removed, err)
	}
}

func TestLiveRunQueueV1PreservesFIFOAcrossHiddenControlMarker(t *testing.T) {
	queue := NewLiveRunQueueV1()
	queue, _, _ = AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000001", false), false)
	marker := ControlMarkerV1{
		ID: "control-0000000000000001", Operation: ControlOperationInstallV1,
		GenerationReference: "reploy/env/demo:g-current",
	}
	queue, status, err := AdmitControlMarkerV1(queue, marker, true)
	if err != nil || status != LiveRunStatusWaitingV1 {
		t.Fatalf("control admission = %q, %v", status, err)
	}
	queue, status, err = AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000002", false), true)
	if err != nil || status != LiveRunStatusWaitingV1 {
		t.Fatalf("run behind control = %q, %v", status, err)
	}
	queue, removed, err := RemoveLiveRunV1(queue, "run-0000000000000001")
	if err != nil || !removed || queue.Runs[0].Kind != LiveRunKindControlV1 || queue.Runs[0].Status != LiveRunStatusReadyV1 || queue.Runs[1].Status != LiveRunStatusWaitingV1 {
		t.Fatalf("control promotion = %#v, removed=%t, err=%v", queue, removed, err)
	}
	markers := ControlMarkersV1(queue)
	if len(markers) != 1 || markers[0].ID != marker.ID || markers[0].Operation != marker.Operation || markers[0].Status != LiveRunStatusReadyV1 {
		t.Fatalf("control markers = %#v", markers)
	}
	queue, removed, err = RemoveControlMarkerV1(queue, marker.ID)
	if err != nil || !removed || len(queue.Runs) != 1 || queue.Runs[0].ID != "run-0000000000000002" || queue.Runs[0].Status != LiveRunStatusReadyV1 {
		t.Fatalf("run promotion = %#v, removed=%t, err=%v", queue, removed, err)
	}
}

func TestControlMarkerV1RejectsImmediateConflictAndInvalidPublicShapes(t *testing.T) {
	queue := NewLiveRunQueueV1()
	queue, _, _ = AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000001", false), false)
	marker := ControlMarkerV1{
		ID: "control-0000000000000001", Operation: ControlOperationStopV1,
		GenerationReference: "reploy/env/demo:g-current",
	}
	before := cloneLiveRunQueueV1(queue)
	if _, _, err := AdmitControlMarkerV1(queue, marker, false); !errors.Is(err, ErrLiveRunConflict) || !reflect.DeepEqual(queue, before) {
		t.Fatalf("immediate control conflict changed queue: %#v, %v", queue, err)
	}
	for _, candidate := range []ControlMarkerV1{
		{ID: "run-0000000000000002", Operation: ControlOperationStopV1, GenerationReference: "g-current"},
		{ID: "control-0000000000000002", Operation: "down", GenerationReference: "g-current"},
		{ID: "control-0000000000000003", Operation: ControlOperationStopV1},
	} {
		if _, _, err := AdmitControlMarkerV1(NewLiveRunQueueV1(), candidate, true); err == nil {
			t.Fatalf("invalid control marker accepted: %#v", candidate)
		}
	}
}

func TestCancelWaitingLiveRunsV1PreservesActiveRunsAndControlOrder(t *testing.T) {
	queue := NewLiveRunQueueV1()
	active := liveRunFixture("run-0000000000000001", false)
	firstWaiter := liveRunFixture("run-0000000000000002", true)
	laterWaiter := liveRunFixture("run-0000000000000003", false)
	queue, _, _ = AdmitLiveRunV1(queue, active, false)
	queue, _, _ = AdmitLiveRunV1(queue, firstWaiter, true)
	marker := ControlMarkerV1{
		ID: "control-0000000000000001", Operation: ControlOperationInstallV1,
		GenerationReference: active.GenerationReference,
	}
	queue, _, _ = AdmitControlMarkerV1(queue, marker, true)
	queue, _, _ = AdmitLiveRunV1(queue, laterWaiter, true)
	updated, canceled, err := CancelWaitingLiveRunsV1(queue)
	if err != nil {
		t.Fatal(err)
	}
	if len(canceled) != 2 || canceled[0].ID != firstWaiter.ID || canceled[1].ID != laterWaiter.ID {
		t.Fatalf("canceled runs = %#v", canceled)
	}
	if len(updated.Runs) != 2 || updated.Runs[0].ID != active.ID || updated.Runs[0].Status != LiveRunStatusActiveV1 || updated.Runs[1].ID != marker.ID || updated.Runs[1].Status != LiveRunStatusWaitingV1 {
		t.Fatalf("retained queue = %#v", updated)
	}
	updated, removed, err := RemoveLiveRunV1(updated, active.ID)
	if err != nil || !removed || updated.Runs[0].ID != marker.ID || updated.Runs[0].Status != LiveRunStatusReadyV1 {
		t.Fatalf("control promotion = %#v, removed=%t, error=%v", updated, removed, err)
	}
}

func TestCancelWaitingLiveRunsV1CancelsUnclaimedReadyRun(t *testing.T) {
	queue := NewLiveRunQueueV1()
	first := liveRunFixture("run-0000000000000001", true)
	ready := liveRunFixture("run-0000000000000002", false)
	queue, _, _ = AdmitLiveRunV1(queue, first, false)
	queue, _, _ = AdmitLiveRunV1(queue, ready, true)
	queue, _, _ = RemoveLiveRunV1(queue, first.ID)
	if queue.Runs[0].Status != LiveRunStatusReadyV1 {
		t.Fatalf("reserved queue = %#v", queue)
	}
	updated, canceled, err := CancelWaitingLiveRunsV1(queue)
	if err != nil || len(canceled) != 1 || canceled[0].ID != ready.ID || len(updated.Runs) != 0 {
		t.Fatalf("ready cancellation = %#v, canceled=%#v, error=%v", updated, canceled, err)
	}
}

func TestRemoveLiveRunV1ReservesConcurrentWaitersInFIFOOrder(t *testing.T) {
	queue := NewLiveRunQueueV1()
	queue, _, _ = AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000001", false), false)
	queue, _, _ = AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000002", true), true)
	queue, _, _ = AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000003", false), true)
	queue, _, _ = AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000004", false), true)
	queue, removed, err := RemoveLiveRunV1(queue, "run-0000000000000002")
	if err != nil || !removed || len(queue.Runs) != 3 {
		t.Fatalf("cancel = %#v, removed=%t, err=%v", queue, removed, err)
	}
	if queue.Runs[0].Status != LiveRunStatusActiveV1 || queue.Runs[1].Status != LiveRunStatusReadyV1 || queue.Runs[2].Status != LiveRunStatusWaitingV1 {
		t.Fatalf("first concurrent reservation = %#v", queue)
	}
	queue, err = ActivateReadyLiveRunV1(queue, queue.Runs[1].ID)
	if err != nil || queue.Runs[1].Status != LiveRunStatusActiveV1 || queue.Runs[2].Status != LiveRunStatusReadyV1 {
		t.Fatalf("second concurrent reservation = %#v, err=%v", queue, err)
	}
	queue, err = ActivateReadyLiveRunV1(queue, queue.Runs[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range queue.Runs {
		if run.Status != LiveRunStatusActiveV1 {
			t.Fatalf("claimed concurrent runs = %#v", queue)
		}
	}
}

func TestRemoveLiveRunV1DistinguishesInvalidAndAbsentIDsWithoutHistory(t *testing.T) {
	queue := NewLiveRunQueueV1()
	if _, _, err := RemoveLiveRunV1(queue, "invalid"); err == nil || !strings.Contains(err.Error(), "run ID") {
		t.Fatalf("invalid ID error = %v", err)
	}
	result, found, err := RemoveLiveRunV1(queue, "run-0000000000000001")
	if err != nil || found || !reflect.DeepEqual(result, queue) {
		t.Fatalf("absent removal = %#v, found=%t, err=%v", result, found, err)
	}
}

func TestValidateLiveRunQueueV1RejectsNoncanonicalOrUnsafeState(t *testing.T) {
	valid := NewLiveRunQueueV1()
	valid.Runs = []LiveRunV1{{
		ID: "run-0000000000000001", Kind: LiveRunKindShellV1, Name: "shell",
		GenerationReference: "reploy/env/demo:g-current",
		Status:              LiveRunStatusActiveV1,
		Exclusive:           true,
		WritableMount:       "data",
		Container:           "reploy-demo-command-1",
	}}
	if err := ValidateLiveRunQueueV1(valid); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*LiveRunQueueV1){
		func(value *LiveRunQueueV1) { value.Schema = "old" },
		func(value *LiveRunQueueV1) { value.Runs = nil },
		func(value *LiveRunQueueV1) { value.Runs = append(value.Runs, value.Runs[0]) },
		func(value *LiveRunQueueV1) { value.Runs[0].Status = "done" },
		func(value *LiveRunQueueV1) { value.Runs[0].Exclusive = false },
		func(value *LiveRunQueueV1) { value.Runs[0].GenerationReference = "" },
		func(value *LiveRunQueueV1) { value.Runs[0].Status = LiveRunStatusWaitingV1 },
	} {
		value := cloneLiveRunQueueV1(valid)
		mutate(&value)
		if err := ValidateLiveRunQueueV1(value); err == nil {
			t.Fatalf("invalid queue accepted: %#v", value)
		}
	}
}

func TestValidateLiveRunQueueV1RejectsActiveEntryAfterReadyReservation(t *testing.T) {
	queue := NewLiveRunQueueV1()
	first := liveRunFixture("run-0000000000000001", false)
	second := liveRunFixture("run-0000000000000002", false)
	first.Status = LiveRunStatusReadyV1
	second.Status = LiveRunStatusActiveV1
	queue.Runs = []LiveRunV1{first, second}

	if err := ValidateLiveRunQueueV1(queue); err == nil || !strings.Contains(err.Error(), "after a ready reservation") {
		t.Fatalf("invalid ready ordering error = %v", err)
	}
}

func TestLiveRunQueueV1AbsentAppInvocationsKeepsLegacyBytes(t *testing.T) {
	queue := NewLiveRunQueueV1()
	queue.Runs = []LiveRunV1{liveRunFixture("run-0000000000000001", false)}
	queue.Runs[0].Status = LiveRunStatusActiveV1
	content, err := EncodeLiveRunQueueV1(queue)
	want := `{"runs":[{"exclusive":false,"generation_reference":"reploy/env/demo:g-current","id":"run-0000000000000001","kind":"app","name":"export","status":"active"}],"schema":"live-run-queue-v1"}`
	if err != nil || string(content) != want {
		t.Fatalf("legacy bytes = %s, %v", content, err)
	}
	if clone := cloneLiveRunQueueV1(queue); clone.AppInvocations != nil {
		t.Fatal("clone materialized an empty app array")
	}
	explicitEmpty := strings.Replace(want, `{"runs"`, `{"app_invocations":[],"runs"`, 1)
	if _, err := DecodeLiveRunQueueV1([]byte(explicitEmpty)); err == nil {
		t.Fatal("accepted a noncanonical empty app array")
	}
}

func TestValidateLiveRunQueueV1RejectsModernOwnerConflicts(t *testing.T) {
	owner := appOwnerFixtureV1(t, "run-0000000000000001")
	for name, mutate := range map[string]func(*LiveRunQueueV1){
		"partial owner": func(queue *LiveRunQueueV1) { queue.AppInvocations[0].Endpoint = "unix:///var/run/docker.sock" },
		"duplicate":     func(queue *LiveRunQueueV1) { queue.AppInvocations = append(queue.AppInvocations, owner) },
		"unsorted": func(queue *LiveRunQueueV1) {
			queue.AppInvocations = []AppInvocationV1{appOwnerFixtureV1(t, "run-0000000000000002"), owner}
		},
		"legacy cleanup": func(queue *LiveRunQueueV1) {
			queue.Cleanup = []LiveRunContainerCleanupV1{{Container: "c", RunID: owner.RunID, Kind: LiveRunKindAppV1, Name: "export", Reason: LiveRunRecoveryAbandonedOwnerV1}}
		},
		"session": func(queue *LiveRunQueueV1) {
			session := controlledSessionOwnershipFixtureV1(t.TempDir(), owner.RunID, "g")
			session.BootSession = owner.BootSession
			queue.ControlledSessions = []ControlledSessionOwnershipV1{session}
		},
		"named row": func(queue *LiveRunQueueV1) { queue.Runs[0].Container = "reploy-app" },
		"shell row": func(queue *LiveRunQueueV1) { queue.Runs[0].Kind = LiveRunKindShellV1 },
	} {
		t.Run(name, func(t *testing.T) {
			queue := NewLiveRunQueueV1()
			queue.Runs = []LiveRunV1{liveRunFixture(owner.RunID, false)}
			queue.Runs[0].Status = LiveRunStatusActiveV1
			queue.AppInvocations = []AppInvocationV1{owner}
			if err := ValidateLiveRunQueueV1(queue); err != nil {
				t.Fatal(err)
			}
			mutate(&queue)
			if err := ValidateLiveRunQueueV1(queue); err == nil {
				t.Fatal("accepted conflicting modern ownership")
			}
		})
	}
}

func TestLiveRunQueueV1TransitionsRetainAppOwners(t *testing.T) {
	queue := NewLiveRunQueueV1()
	queue.AppInvocations = []AppInvocationV1{appOwnerFixtureV1(t, "run-0000000000000001"), appOwnerFixtureV1(t, "run-0000000000000002")}
	queue, _, err := AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000001", true), false)
	if err != nil {
		t.Fatal(err)
	}
	queue, _, err = AdmitLiveRunV1(queue, liveRunFixture("run-0000000000000002", false), true)
	if err != nil {
		t.Fatal(err)
	}
	queue, _, err = AdmitControlMarkerV1(queue, ControlMarkerV1{ID: "control-0000000000000001", Operation: ControlOperationStopV1, GenerationReference: "g"}, true)
	if err != nil {
		t.Fatal(err)
	}
	owners := queue.AppInvocations
	steps := map[string]func(LiveRunQueueV1) (LiveRunQueueV1, error){
		"remove run": func(queue LiveRunQueueV1) (LiveRunQueueV1, error) {
			result, _, err := RemoveLiveRunV1(queue, "run-0000000000000001")
			return result, err
		},
		"activate ready": func(queue LiveRunQueueV1) (LiveRunQueueV1, error) {
			result, _, err := RemoveLiveRunV1(queue, "run-0000000000000001")
			if err != nil {
				return result, err
			}
			return ActivateReadyLiveRunV1(result, "run-0000000000000002")
		},
		"cancel waiting": func(queue LiveRunQueueV1) (LiveRunQueueV1, error) {
			result, _, err := CancelWaitingLiveRunsV1(queue)
			return result, err
		},
		"remove marker": func(queue LiveRunQueueV1) (LiveRunQueueV1, error) {
			result, _, err := RemoveControlMarkerV1(queue, "control-0000000000000001")
			return result, err
		},
	}
	for name, step := range steps {
		result, err := step(queue)
		if err != nil || !reflect.DeepEqual(result.AppInvocations, owners) {
			t.Fatalf("%s lost app owners: %#v, %v", name, result.AppInvocations, err)
		}
	}
}
