package dockerdeploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omry/reploy/internal/blueprint"
	"github.com/omry/reploy/internal/deploy"
)

func TestRecoverLiveRunQueueV1DefersAndRetriesExactContainerCleanup(t *testing.T) {
	dir := t.TempDir()
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	run := liveRunAdmissionFixtureV1("run-0000000000000001", false)
	if _, err := operation.AdmitLiveRunV1(run, false); err != nil {
		t.Fatal(err)
	}
	container := "demo-" + run.ID
	if err := operation.RecordLiveRunContainerV1(run.ID, container); err != nil {
		t.Fatal(err)
	}
	want := errors.New("Docker daemon is restarting")
	var notice bytes.Buffer
	recovery, err := recoverLiveRunQueueV1(t.Context(), operation, &notice, func(spec CommandSpec, _ RunOptions) error {
		if !reflect.DeepEqual(spec, TemporaryContainerCleanupCommand(container)) {
			t.Fatalf("cleanup command = %#v", spec)
		}
		return want
	})
	if err != nil || len(recovery.Removed) != 1 {
		t.Fatalf("first recovery = %#v, %v", recovery, err)
	}
	for _, text := range []string{
		"skipped abandoned app command \"export\" (" + run.ID + ")",
		"deferred cleanup of recovered app \"export\" container \"" + container + "\"",
	} {
		if !strings.Contains(notice.String(), text) {
			t.Fatalf("recovery notice missing %q: %q", text, notice.String())
		}
	}
	queue, _, err := operation.ReadLiveRunQueueV1()
	if err != nil || len(queue.Runs) != 0 || len(queue.Cleanup) != 1 || queue.Cleanup[0].Container != container {
		t.Fatalf("deferred cleanup queue = %#v, %v", queue, err)
	}
	calls := 0
	if _, err := recoverLiveRunQueueV1(t.Context(), operation, nil, func(spec CommandSpec, _ RunOptions) error {
		calls++
		if !reflect.DeepEqual(spec, TemporaryContainerCleanupCommand(container)) {
			t.Fatalf("retry command = %#v", spec)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	queue, found, err := operation.ReadLiveRunQueueV1()
	if err != nil || found || calls != 1 || len(queue.Cleanup) != 0 {
		t.Fatalf("cleanup retry = %#v, found=%t calls=%d error=%v", queue, found, calls, err)
	}
	if err := operation.Unlock(); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverLiveRunQueueV1BlocksControllerAdmissionUntilSessionCleanupVerifiesAbsent(t *testing.T) {
	input, planBackend := controlledSessionPlanFixtureV1(t)
	plan, err := planControlledSessionV1(input, planBackend)
	if err != nil {
		t.Fatal(err)
	}
	operations := map[string]*deploy.OperationLock{}
	leases := map[string]*deploy.QueueEntryLeaseV1{}
	for _, participant := range []struct {
		dir        string
		name       string
		generation string
	}{
		{dir: plan.Controller.DeploymentDirectory, name: plan.Controller.DeploymentID, generation: plan.Controller.GenerationReference},
		{dir: plan.Workload.DeploymentDirectory, name: plan.Workload.DeploymentID, generation: plan.Workload.GenerationReference},
	} {
		operation, err := deploy.AcquireOperationLock(t.Context(), participant.dir)
		if err != nil {
			t.Fatal(err)
		}
		operations[participant.dir] = operation
		lease, err := operation.AcquireLiveRunLeaseV1(plan.LiveRunID)
		if err != nil {
			t.Fatal(err)
		}
		leases[participant.dir] = lease
		if status, err := operation.AdmitLiveRunV1(deploy.LiveRunV1{
			ID: plan.LiveRunID, Kind: deploy.LiveRunKindShellV1, Name: participant.name,
			GenerationReference: participant.generation, Exclusive: true,
		}, false); err != nil || status != deploy.LiveRunStatusActiveV1 {
			t.Fatalf("participant admission = %q, %v", status, err)
		}
	}
	ownership := controlledSessionOwnershipFromPlanV1(plan, "unix:///var/run/docker.sock", "", "")
	for _, dir := range []string{plan.Controller.DeploymentDirectory, plan.Workload.DeploymentDirectory} {
		if _, err := operations[dir].RecordControlledSessionOwnershipV1(ownership); err != nil {
			t.Fatalf("record ownership in %q: %v", dir, err)
		}
		if err := operations[dir].Unlock(); err != nil {
			t.Fatal(err)
		}
		if err := leases[dir].Release(); err != nil {
			t.Fatal(err)
		}
	}

	controllerOperation, err := deploy.AcquireOperationLock(t.Context(), plan.Controller.DeploymentDirectory)
	if err != nil {
		t.Fatal(err)
	}
	want := errors.New("Docker cleanup failed")
	if _, err := recoverLiveRunQueueWithinV1(
		t.Context(), controllerOperation, nil,
		func(CommandSpec, RunOptions) error { return want },
		time.Second, nil,
	); !errors.Is(err, want) || !strings.Contains(err.Error(), "recovery remains incomplete") {
		t.Fatalf("failed controller recovery error = %v", err)
	}
	queue, _, err := controllerOperation.ReadLiveRunQueueV1()
	if err != nil || len(queue.Runs) != 0 || len(queue.ControlledSessions) != 1 {
		t.Fatalf("retained controller reservation = %#v, %v", queue, err)
	}

	if _, err := recoverLiveRunQueueWithinV1(
		t.Context(), controllerOperation, nil,
		func(spec CommandSpec, options RunOptions) error {
			if len(spec.Args) >= 2 && spec.Args[0] == "container" && spec.Args[1] == "inspect" {
				_, _ = fmt.Fprintln(options.Stderr, "Error: No such container")
				return errors.New("inspect failed")
			}
			return nil
		},
		time.Second, nil,
	); err != nil {
		t.Fatal(err)
	}
	queue, found, err := controllerOperation.ReadLiveRunQueueV1()
	if err != nil || found || len(queue.ControlledSessions) != 0 {
		t.Fatalf("completed controller recovery = %#v, found=%t, %v", queue, found, err)
	}
	if err := controllerOperation.Unlock(); err != nil {
		t.Fatal(err)
	}
}

func TestCleanupControlledSessionRecoveryV1AcceptsParticipantFilesystemAlias(t *testing.T) {
	input, planBackend := controlledSessionPlanFixtureV1(t)
	plan, err := planControlledSessionV1(input, planBackend)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := deploy.AcquireOperationLock(t.Context(), plan.Controller.DeploymentDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()

	alias := filepath.Join(t.TempDir(), "controller-alias")
	if err := os.Symlink(plan.Controller.DeploymentDirectory, alias); err != nil {
		t.Skipf("create deployment alias: %v", err)
	}
	ownership := controlledSessionOwnershipFromPlanV1(plan, controlledSessionTestDockerEndpointV1, "", "")
	ownership.ControllerDeploymentDirectory = alias
	resources := newControlledSessionRecoveryContainersV1(ownership)
	if err := cleanupControlledSessionRecoveryV1(t.Context(), operation, ownership, resources.run, nil); err != nil {
		t.Fatal(err)
	}
	if len(resources.byID) != 0 {
		t.Fatalf("controlled-session containers remain = %#v", resources.byID)
	}
}

func TestCleanupControlledSessionRecoveryV1DoesNotRequireOtherParticipant(t *testing.T) {
	input, planBackend := controlledSessionPlanFixtureV1(t)
	plan, err := planControlledSessionV1(input, planBackend)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := deploy.AcquireOperationLock(t.Context(), plan.Workload.DeploymentDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()

	ownership := controlledSessionOwnershipFromPlanV1(plan, controlledSessionTestDockerEndpointV1, "", "")
	ownership.ControllerDeploymentDirectory = filepath.Join(t.TempDir(), "missing-controller")
	resources := newControlledSessionRecoveryContainersV1(ownership)
	if err := cleanupControlledSessionRecoveryV1(t.Context(), operation, ownership, resources.run, nil); err != nil {
		t.Fatal(err)
	}
	if len(resources.byID) != 0 {
		t.Fatalf("controlled-session containers remain = %#v", resources.byID)
	}
}

func TestRecoverLiveRunQueueV1BoundsCleanupAcrossInventory(t *testing.T) {
	dir := t.TempDir()
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	queue := deploy.NewLiveRunQueueV1()
	queue.Cleanup = []deploy.LiveRunContainerCleanupV1{
		{
			Container: "demo-run-0000000000000001", RunID: "run-0000000000000001",
			Kind: deploy.LiveRunKindAppV1, Name: "first", Reason: deploy.LiveRunRecoveryCleanupFailedV1,
		},
		{
			Container: "demo-run-0000000000000002", RunID: "run-0000000000000002",
			Kind: deploy.LiveRunKindAppV1, Name: "second", Reason: deploy.LiveRunRecoveryCleanupFailedV1,
		},
	}
	if err := operation.CommitLiveRunQueueV1(queue); err != nil {
		t.Fatal(err)
	}
	var notice bytes.Buffer
	calls := 0
	started := time.Now()
	_, err = recoverLiveRunQueueWithinV1(
		t.Context(),
		operation,
		&notice,
		func(_ CommandSpec, options RunOptions) error {
			calls++
			<-options.Context.Done()
			return options.Context.Err()
		},
		20*time.Millisecond,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 500*time.Millisecond {
		t.Fatalf("bounded cleanup took %s", elapsed)
	}
	if calls != 1 || !strings.Contains(notice.String(), "deferred remaining recovered container cleanup") {
		t.Fatalf("bounded cleanup calls=%d notice=%q", calls, notice.String())
	}
	loaded, _, err := operation.ReadLiveRunQueueV1()
	if err != nil || len(loaded.Cleanup) != 2 {
		t.Fatalf("bounded cleanup inventory = %#v, %v", loaded.Cleanup, err)
	}
}

func TestRecoverLiveRunQueueV1ReportsScheduledCleanupWhenDockerIsNotQueried(t *testing.T) {
	dir := t.TempDir()
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	run := liveRunAdmissionFixtureV1("run-0000000000000001", false)
	if _, err := operation.AdmitLiveRunV1(run, false); err != nil {
		t.Fatal(err)
	}
	container := "demo-" + run.ID
	if err := operation.RecordLiveRunContainerV1(run.ID, container); err != nil {
		t.Fatal(err)
	}
	var notice bytes.Buffer
	if _, err := recoverLiveRunQueueWithinV1(
		context.Background(), operation, &notice, nil, time.Second, nil,
	); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notice.String(), "scheduled cleanup for transient container \""+container+"\"") {
		t.Fatalf("scheduled cleanup notice = %q", notice.String())
	}
}

func TestRecoverLiveRunQueueV1PreservesLiveOwnerAcrossDockerInterruption(t *testing.T) {
	dir := t.TempDir()
	operation, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	run := liveRunAdmissionFixtureV1("run-0000000000000001", false)
	lease := holdLiveRunLeaseV1(t, operation, run.ID)
	if lease == nil {
		t.Fatal("live-run lease is missing")
	}
	if _, err := operation.AdmitLiveRunV1(run, false); err != nil {
		t.Fatal(err)
	}
	dockerCalls := 0
	recovery, err := recoverLiveRunQueueV1(t.Context(), operation, nil, func(CommandSpec, RunOptions) error {
		dockerCalls++
		return errors.New("Docker daemon unavailable")
	})
	if err != nil || len(recovery.Removed) != 0 || dockerCalls != 0 {
		t.Fatalf("live-owner recovery = %#v, Docker calls=%d, error=%v", recovery, dockerCalls, err)
	}
	queue, _, err := operation.ReadLiveRunQueueV1()
	if err != nil || len(queue.Runs) != 1 || queue.Runs[0].ID != run.ID {
		t.Fatalf("preserved queue = %#v, %v", queue, err)
	}
}

func TestRecoverLiveRunQueueV1CleansPartialControlledSessionByVerifiedName(t *testing.T) {
	plan := controlledSessionControllerIntegrationPlanV1(t, "test-image", []string{"/controller"})
	operation, err := deploy.AcquireOperationLock(t.Context(), plan.Workload.DeploymentDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	run := liveRunAdmissionFixtureV1(plan.LiveRunID, false)
	run.Kind = deploy.LiveRunKindShellV1
	run.GenerationReference = plan.Workload.GenerationReference
	if _, err := operation.AdmitLiveRunV1(run, false); err != nil {
		t.Fatal(err)
	}
	ownership := controlledSessionOwnershipFromPlanV1(plan, controlledSessionTestDockerEndpointV1, "", "")
	recorded, err := operation.RecordControlledSessionOwnershipV1(ownership)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(recorded.ChannelDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	containers := newControlledSessionRecoveryContainersV1(recorded)
	var notice bytes.Buffer
	recovery, err := recoverLiveRunQueueV1(t.Context(), operation, &notice, containers.run)
	if err != nil || len(recovery.ControlledSessions) != 1 {
		t.Fatalf("controlled-session recovery = %#v, error=%v", recovery, err)
	}
	if len(containers.byID) != 0 {
		t.Fatalf("controlled-session containers remain = %#v", containers.byID)
	}
	if _, err := os.Lstat(recorded.ChannelDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("controlled-session channel remains: %v", err)
	}
	queue, found, err := operation.ReadLiveRunQueueV1()
	if err != nil || found || len(queue.Runs) != 0 || len(queue.ControlledSessions) != 0 {
		t.Fatalf("queue after controlled-session recovery = %#v, found=%t, error=%v", queue, found, err)
	}
	wantInspects := []string{recorded.Workload.Name, dockerWorkloadTestContainerIDV1, recorded.Controller.Name, dockerControllerTestContainerIDV1}
	if !reflect.DeepEqual(containers.inspects, wantInspects) {
		t.Fatalf("controlled-session inspect targets = %#v", containers.inspects)
	}
}

func TestRecoverLiveRunQueueV1CleansLegacyControlledSessionWithoutDockerEndpoint(t *testing.T) {
	plan := controlledSessionControllerIntegrationPlanV1(t, "test-image", []string{"/controller"})
	operation, err := deploy.AcquireOperationLock(t.Context(), plan.Workload.DeploymentDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	bootSession, err := deploy.CurrentBootSessionIDV1()
	if err != nil {
		t.Fatal(err)
	}
	ownership := controlledSessionOwnershipFromPlanV1(
		plan, controlledSessionTestDockerEndpointV1, dockerControllerTestContainerIDV1, dockerWorkloadTestContainerIDV1,
	)
	ownership.BootSession = bootSession
	ownership.DockerEndpoint = ""
	queue := deploy.NewLiveRunQueueV1()
	queue.ControlledSessions = []deploy.ControlledSessionOwnershipV1{ownership}
	if err := operation.CommitLiveRunQueueV1(queue); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ownership.ChannelDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	containers := newControlledSessionRecoveryContainersV1(ownership)
	containers.endpoint = controlledSessionTestDockerEndpointV1
	resolved := 0
	recovery, err := recoverLiveRunQueueWithinV1(
		t.Context(), operation, nil, containers.run, liveRunRecoveryCleanupTimeoutV1,
		func(context.Context) (string, error) {
			resolved++
			return controlledSessionTestDockerEndpointV1, nil
		},
	)
	if err != nil || len(recovery.ControlledSessions) != 1 {
		t.Fatalf("legacy controlled-session recovery = %#v, error=%v", recovery, err)
	}
	if resolved != 1 {
		t.Fatalf("legacy Docker endpoint resolutions = %d", resolved)
	}
	if len(containers.byID) != 0 {
		t.Fatalf("legacy controlled-session containers remain = %#v", containers.byID)
	}
	if _, found, err := operation.ReadLiveRunQueueV1(); err != nil || found {
		t.Fatalf("legacy queue remains: found=%t, error=%v", found, err)
	}
}

func TestRecoverLiveRunQueueV1PreservesDurableCrashReceiptAfterResourceCleanup(t *testing.T) {
	plan := controlledSessionControllerIntegrationPlanV1(t, "test-image", []string{"/controller"})
	operation, err := deploy.AcquireOperationLock(t.Context(), plan.Workload.DeploymentDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	run := liveRunAdmissionFixtureV1(plan.LiveRunID, false)
	run.Kind = deploy.LiveRunKindShellV1
	run.GenerationReference = plan.Workload.GenerationReference
	if _, err := operation.AdmitLiveRunV1(run, false); err != nil {
		t.Fatal(err)
	}
	ownership := controlledSessionOwnershipFromPlanV1(plan, controlledSessionTestDockerEndpointV1, dockerControllerTestContainerIDV1, dockerWorkloadTestContainerIDV1)
	recorded, err := operation.RecordControlledSessionOwnershipV1(ownership)
	if err != nil {
		t.Fatal(err)
	}
	target, err := operation.PrepareControlledSessionIncidentReceiptV1(recorded.ChannelDirectory, recorded.LiveRunID)
	if err != nil {
		t.Fatal(err)
	}
	receipt := controlledSessionIncidentRetrievalFixtureV1(recorded.LiveRunID)
	receipt.BootSession = recorded.BootSession
	if err := deploy.WriteControlledSessionIncidentReceiptV1(target.File(), receipt); err != nil {
		t.Fatal(err)
	}
	if err := target.Close(); err != nil {
		t.Fatal(err)
	}
	containers := newControlledSessionRecoveryContainersV1(recorded)
	if _, err := recoverLiveRunQueueV1(t.Context(), operation, nil, containers.run); err != nil {
		t.Fatal(err)
	}
	queue, found, err := operation.ReadLiveRunQueueV1()
	if err != nil || found || len(queue.ControlledSessions) != 0 {
		t.Fatalf("queue after recovery = %#v, found=%t, error=%v", queue, found, err)
	}
	receipts, err := operation.ReadControlledSessionIncidentReceiptsV1()
	if err != nil || len(receipts) != 1 || !reflect.DeepEqual(receipts[0], receipt) {
		t.Fatalf("receipt after recovery = %#v, error=%v", receipts, err)
	}
	removed, err := operation.AcknowledgeControlledSessionIncidentReceiptV1(recorded.LiveRunID)
	if err != nil || !removed {
		t.Fatalf("acknowledge recovered receipt = %t, %v", removed, err)
	}
}

func TestRecoverLiveRunQueueV1RetainsControlledSessionAfterLabelMismatchAndRetries(t *testing.T) {
	plan := controlledSessionControllerIntegrationPlanV1(t, "test-image", []string{"/controller"})
	operation, err := deploy.AcquireOperationLock(t.Context(), plan.Workload.DeploymentDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	run := liveRunAdmissionFixtureV1(plan.LiveRunID, false)
	run.Kind = deploy.LiveRunKindShellV1
	run.GenerationReference = plan.Workload.GenerationReference
	if _, err := operation.AdmitLiveRunV1(run, false); err != nil {
		t.Fatal(err)
	}
	ownership := controlledSessionOwnershipFromPlanV1(plan, controlledSessionTestDockerEndpointV1, dockerControllerTestContainerIDV1, dockerWorkloadTestContainerIDV1)
	recorded, err := operation.RecordControlledSessionOwnershipV1(ownership)
	if err != nil {
		t.Fatal(err)
	}
	containers := newControlledSessionRecoveryContainersV1(recorded)
	containers.byID[dockerWorkloadTestContainerIDV1].labels["io.reploy.session.live-run"] = "run-ffffffffffffffff"
	var notice bytes.Buffer
	if _, err := recoverLiveRunQueueV1(t.Context(), operation, &notice, containers.run); err == nil ||
		!strings.Contains(err.Error(), "recovery remains incomplete") ||
		!strings.Contains(err.Error(), "ownership label") {
		t.Fatalf("label-mismatch recovery error = %v", err)
	}
	queue, found, err := operation.ReadLiveRunQueueV1()
	if err != nil || !found || len(queue.Runs) != 0 || len(queue.ControlledSessions) != 1 || queue.ControlledSessions[0] != recorded {
		t.Fatalf("retained controlled-session recovery = %#v, found=%t, error=%v", queue, found, err)
	}
	if !strings.Contains(notice.String(), "ownership label \"io.reploy.session.live-run\" does not match") {
		t.Fatalf("controlled-session recovery notice = %q", notice.String())
	}
	containers.byID[dockerWorkloadTestContainerIDV1].labels["io.reploy.session.live-run"] = recorded.LiveRunID
	if _, err := recoverLiveRunQueueV1(t.Context(), operation, nil, containers.run); err != nil {
		t.Fatal(err)
	}
	queue, found, err = operation.ReadLiveRunQueueV1()
	if err != nil || found || len(queue.ControlledSessions) != 0 {
		t.Fatalf("retried controlled-session recovery = %#v, found=%t, error=%v", queue, found, err)
	}
}

func TestRecoverLiveRunQueueV1ReportsSessionAndAppRecoveryFailuresTogether(t *testing.T) {
	plan := controlledSessionControllerIntegrationPlanV1(t, "test-image", []string{"/controller"})
	operation, err := deploy.AcquireOperationLock(t.Context(), plan.Workload.DeploymentDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	run := liveRunAdmissionFixtureV1(plan.LiveRunID, false)
	run.Kind = deploy.LiveRunKindShellV1
	run.GenerationReference = plan.Workload.GenerationReference
	if _, err := operation.AdmitLiveRunV1(run, false); err != nil {
		t.Fatal(err)
	}
	if _, err := operation.RecordControlledSessionOwnershipV1(controlledSessionOwnershipFromPlanV1(
		plan, controlledSessionTestDockerEndpointV1, dockerControllerTestContainerIDV1, dockerWorkloadTestContainerIDV1,
	)); err != nil {
		t.Fatal(err)
	}
	queue, _, err := operation.ReadLiveRunQueueV1()
	if err != nil {
		t.Fatal(err)
	}
	owner := newAppDaemonV1(t).owner(t, 2, deploy.AppRunPhaseWaitingV1, deploy.AppRunStartedNoV1, "")
	owner.Endpoint, owner.DaemonID, owner.ContainerName, owner.ContainerID = "", "", "", ""
	owner.CleanupState = deploy.AppRunCleanupNotNeededV1
	queue.AppInvocations = append(queue.AppInvocations, owner)
	if err := operation.CommitLiveRunQueueV1(queue); err != nil {
		t.Fatal(err)
	}
	// Session cleanup fails, and the queue is unreadable when app recovery starts.
	sessionFailure := errors.New("session cleanup failed")
	queuePath := filepath.Join(filepath.Dir(operation.Path()), "live-runs.json")
	_, err = recoverLiveRunQueueV1(t.Context(), operation, nil, func(CommandSpec, RunOptions) error {
		if writeErr := os.WriteFile(queuePath, []byte("{"), 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
		return sessionFailure
	})
	if !errors.Is(err, sessionFailure) || strings.TrimSpace(err.Error()) == sessionFailure.Error() ||
		strings.Contains(err.Error(), "recovery remains incomplete") {
		t.Fatalf("combined recovery error = %v", err)
	}
}

func TestRecoverLiveRunQueueV1DiscoversAndRemovesOwnedNetworkByFrozenName(t *testing.T) {
	plan := controlledSessionControllerIntegrationPlanV1(t, "test-image", []string{"/controller"})
	operation, err := deploy.AcquireOperationLock(t.Context(), plan.Workload.DeploymentDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	run := liveRunAdmissionFixtureV1(plan.LiveRunID, false)
	run.Kind = deploy.LiveRunKindShellV1
	run.GenerationReference = plan.Workload.GenerationReference
	if _, err := operation.AdmitLiveRunV1(run, false); err != nil {
		t.Fatal(err)
	}
	ownership := controlledSessionOwnershipFromPlanV1(plan, controlledSessionTestDockerEndpointV1, "", "")
	ownership.NetworkName = "reploy-session-" + plan.LiveRunID
	recorded, err := operation.RecordControlledSessionOwnershipV1(ownership)
	if err != nil {
		t.Fatal(err)
	}
	resources := newControlledSessionRecoveryContainersV1(recorded)
	resources.byID = map[string]*controlledSessionRecoveryContainerFixtureV1{}
	resources.byName = map[string]*controlledSessionRecoveryContainerFixtureV1{}
	if _, err := recoverLiveRunQueueV1(t.Context(), operation, nil, resources.run); err != nil {
		t.Fatal(err)
	}
	if resources.network != nil {
		t.Fatalf("recovered network remains = %#v", resources.network)
	}
	wantNetworkInspects := []string{recorded.NetworkName, strings.Repeat("e", 64)}
	if !reflect.DeepEqual(resources.networkInspects, wantNetworkInspects) {
		t.Fatalf("network inspect targets = %#v, want %#v", resources.networkInspects, wantNetworkInspects)
	}
	if _, found, err := operation.ReadLiveRunQueueV1(); err != nil || found {
		t.Fatalf("recovered network ownership remains: found=%t, error=%v", found, err)
	}
}

func TestRecoverLiveRunQueueV1RetainsLabelMismatchedNetworkAndRetries(t *testing.T) {
	plan := controlledSessionControllerIntegrationPlanV1(t, "test-image", []string{"/controller"})
	operation, err := deploy.AcquireOperationLock(t.Context(), plan.Workload.DeploymentDirectory)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	run := liveRunAdmissionFixtureV1(plan.LiveRunID, false)
	run.Kind = deploy.LiveRunKindShellV1
	run.GenerationReference = plan.Workload.GenerationReference
	if _, err := operation.AdmitLiveRunV1(run, false); err != nil {
		t.Fatal(err)
	}
	ownership := controlledSessionOwnershipFromPlanV1(
		plan, controlledSessionTestDockerEndpointV1, dockerControllerTestContainerIDV1, dockerWorkloadTestContainerIDV1,
	)
	ownership.NetworkID = strings.Repeat("e", 64)
	ownership.NetworkName = "reploy-session-" + plan.LiveRunID
	recorded, err := operation.RecordControlledSessionOwnershipV1(ownership)
	if err != nil {
		t.Fatal(err)
	}
	resources := newControlledSessionRecoveryContainersV1(recorded)
	resources.network.labels["io.reploy.session.live-run"] = "run-ffffffffffffffff"
	var notice bytes.Buffer
	if _, err := recoverLiveRunQueueV1(t.Context(), operation, &notice, resources.run); err == nil ||
		!strings.Contains(err.Error(), "recovery remains incomplete") ||
		!strings.Contains(err.Error(), "ownership labels") {
		t.Fatalf("network-mismatch recovery error = %v", err)
	}
	if resources.network == nil || !strings.Contains(notice.String(), "network") || !strings.Contains(notice.String(), "ownership labels") {
		t.Fatalf("mismatched network was not retained: network=%#v notice=%q", resources.network, notice.String())
	}
	queue, found, err := operation.ReadLiveRunQueueV1()
	if err != nil || !found || len(queue.ControlledSessions) != 1 {
		t.Fatalf("retained network ownership = %#v, found=%t, error=%v", queue.ControlledSessions, found, err)
	}
	resources.network.labels["io.reploy.session.live-run"] = recorded.LiveRunID
	if _, err := recoverLiveRunQueueV1(t.Context(), operation, nil, resources.run); err != nil {
		t.Fatal(err)
	}
	if resources.network != nil {
		t.Fatalf("retried network remains = %#v", resources.network)
	}
}

type controlledSessionRecoveryContainerFixtureV1 struct {
	id     string
	name   string
	labels map[string]string
}

type controlledSessionRecoveryNetworkFixtureV1 struct {
	id      string
	name    string
	labels  map[string]string
	members map[string]dockerSessionNetworkContainerV1
}

type controlledSessionRecoveryContainersV1 struct {
	byID            map[string]*controlledSessionRecoveryContainerFixtureV1
	byName          map[string]*controlledSessionRecoveryContainerFixtureV1
	inspects        []string
	endpoint        string
	network         *controlledSessionRecoveryNetworkFixtureV1
	networkInspects []string
}

func newControlledSessionRecoveryContainersV1(ownership deploy.ControlledSessionOwnershipV1) *controlledSessionRecoveryContainersV1 {
	containers := &controlledSessionRecoveryContainersV1{
		byID:     map[string]*controlledSessionRecoveryContainerFixtureV1{},
		byName:   map[string]*controlledSessionRecoveryContainerFixtureV1{},
		endpoint: ownership.DockerEndpoint,
	}
	for _, input := range []struct {
		ownership deploy.ControlledSessionContainerOwnershipV1
		id        string
	}{
		{ownership: ownership.Controller, id: dockerControllerTestContainerIDV1},
		{ownership: ownership.Workload, id: dockerWorkloadTestContainerIDV1},
	} {
		container := &controlledSessionRecoveryContainerFixtureV1{
			id: input.id, name: input.ownership.Name,
			labels: map[string]string{
				"io.reploy.session.build":       input.ownership.BuildIdentity,
				"io.reploy.session.environment": input.ownership.DeploymentID,
				"io.reploy.session.generation":  input.ownership.GenerationReference,
				"io.reploy.session.live-run":    ownership.LiveRunID,
				"io.reploy.session.role":        input.ownership.Role,
			},
		}
		containers.byID[container.id] = container
		containers.byName[container.name] = container
	}
	if ownership.NetworkName != "" {
		networkID := ownership.NetworkID
		if networkID == "" {
			networkID = strings.Repeat("e", 64)
		}
		containers.network = &controlledSessionRecoveryNetworkFixtureV1{
			id: networkID, name: ownership.NetworkName,
			labels: map[string]string{
				"io.reploy.session.live-run": ownership.LiveRunID,
				"io.reploy.session.role":     deploy.ControlledSessionNetworkRoleV1,
			},
			members: map[string]dockerSessionNetworkContainerV1{},
		}
	}
	return containers
}

func (containers *controlledSessionRecoveryContainersV1) run(spec CommandSpec, options RunOptions) error {
	if host, found := commandSpecEnvironmentValueV1(spec, "DOCKER_HOST"); !found || host != containers.endpoint {
		return fmt.Errorf("controlled-session recovery command used Docker endpoint %q, want %q", host, containers.endpoint)
	}
	if contextName, found := commandSpecEnvironmentValueV1(spec, "DOCKER_CONTEXT"); !found || contextName != "" {
		return fmt.Errorf("controlled-session recovery command retained Docker context %q", contextName)
	}
	if len(spec.Args) >= 2 && spec.Args[0] == "container" && spec.Args[1] == "inspect" {
		target := spec.Args[len(spec.Args)-1]
		containers.inspects = append(containers.inspects, target)
		container := containers.byID[target]
		if container == nil {
			container = containers.byName[target]
		}
		if container == nil {
			return errors.New("No such container")
		}
		labels, err := json.Marshal(container.labels)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(options.Stdout, "%q %s", container.id, labels)
		return err
	}
	if len(spec.Args) >= 2 && spec.Args[0] == "container" && spec.Args[1] == "rm" {
		id := spec.Args[len(spec.Args)-1]
		container := containers.byID[id]
		if container == nil {
			return errors.New("No such container")
		}
		delete(containers.byID, container.id)
		delete(containers.byName, container.name)
		return nil
	}
	if len(spec.Args) >= 2 && spec.Args[0] == "network" && spec.Args[1] == "inspect" {
		target := spec.Args[len(spec.Args)-1]
		containers.networkInspects = append(containers.networkInspects, target)
		network := containers.network
		if network == nil || target != network.id && target != network.name {
			return errors.New("No such network")
		}
		labels, err := json.Marshal(network.labels)
		if err != nil {
			return err
		}
		members, err := json.Marshal(network.members)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(options.Stdout, "%q %q %s %s", network.id, network.name, labels, members)
		return err
	}
	if len(spec.Args) >= 2 && spec.Args[0] == "network" && spec.Args[1] == "rm" {
		id := spec.Args[len(spec.Args)-1]
		if containers.network == nil || containers.network.id != id {
			return errors.New("No such network")
		}
		containers.network = nil
		return nil
	}
	return fmt.Errorf("unexpected controlled-session recovery command: %#v", spec)
}

func TestRecoverLiveRunQueueV1SettlesLostAppRuns(t *testing.T) {
	daemon := newAppDaemonV1(t)
	next := 0
	owner := func(phase, started, state string, change func(*deploy.AppInvocationV1)) deploy.AppInvocationV1 {
		next++
		result := daemon.owner(t, next, phase, started, state)
		if change != nil {
			change(&result)
		}
		return result
	}
	preCreate := func(owner *deploy.AppInvocationV1) {
		owner.Endpoint, owner.DaemonID, owner.ContainerName, owner.ContainerID = "", "", "", ""
		owner.CleanupState = deploy.AppRunCleanupNotNeededV1
	}
	unknownID := func(owner *deploy.AppInvocationV1) { owner.ContainerID = "" }
	const lost = "client-lease-lost"
	type want struct {
		retained                    bool
		phase, started, cause, exit string
		reasons                     []string
	}
	exited, stopped, canceled := deploy.AppRunPhaseExitedV1, deploy.AppRunPhaseStoppedV1, deploy.AppRunPhaseCanceledV1
	yes, no, unknown := deploy.AppRunStartedYesV1, deploy.AppRunStartedNoV1, deploy.AppRunStartedUnknownV1
	cases := []struct {
		name  string
		owner deploy.AppInvocationV1
		want  want
	}{
		{"admitting", owner(deploy.AppRunPhaseAdmittingV1, no, "", preCreate),
			want{false, canceled, no, deploy.AppRunCauseCanceledV1, "", []string{"canceled-before-create", lost}}},
		{"waiting before a restart", owner(deploy.AppRunPhaseWaitingV1, no, "", func(owner *deploy.AppInvocationV1) {
			preCreate(owner)
			owner.BootSession = "boot-earlier"
		}), want{false, canceled, no, deploy.AppRunCauseCanceledV1, "", []string{"canceled-before-create", lost, "prior-boot-session"}}},
		{"create with no container yet", owner(deploy.AppRunPhaseCreatingV1, no, "", unknownID),
			want{true, deploy.AppRunPhaseCreatingV1, no, "", "", []string{lost, "uncertain-create"}}},
		{"delayed create", owner(deploy.AppRunPhaseCreatingV1, no, "created", unknownID),
			want{false, stopped, no, deploy.AppRunCauseStoppedV1, "", []string{lost}}},
		{"delayed create that ran", owner(deploy.AppRunPhaseCreatingV1, no, "running", unknownID),
			want{false, stopped, yes, deploy.AppRunCauseStoppedV1, "137", []string{lost}}},
		{"running", owner(deploy.AppRunPhaseRunningV1, yes, "running", nil),
			want{false, stopped, yes, deploy.AppRunCauseStoppedV1, "137", []string{lost}}},
		{"exited with unknown cause", owner(deploy.AppRunPhaseRunningV1, yes, "exited", nil),
			want{false, exited, yes, "", "7", []string{lost}}},
		{"exited after a cancel intent", owner(deploy.AppRunPhaseRunningV1, yes, "exited", func(owner *deploy.AppInvocationV1) {
			owner.ControlIntent = deploy.AppRunIntentCancelV1
		}), want{false, stopped, yes, deploy.AppRunCauseCanceledV1, "7", []string{lost}}},
		{"absent with a recorded result", owner(deploy.AppRunPhaseExitedV1, yes, "", func(owner *deploy.AppInvocationV1) {
			owner.TerminalCause, owner.ExitCode = deploy.AppRunCauseExitedV1, "3"
		}), want{false, exited, yes, deploy.AppRunCauseExitedV1, "3", []string{lost}}},
		{"absent with no result", owner(deploy.AppRunPhaseStartingV1, unknown, "", nil),
			want{false, exited, unknown, "", "", []string{lost, "exit-unobserved"}}},
		{"absent terminal without retention", owner(deploy.AppRunPhaseCanceledV1, no, "", func(owner *deploy.AppInvocationV1) {
			owner.TerminalCause = deploy.AppRunCauseCanceledV1
			owner.Endpoint, owner.DaemonID, owner.ContainerName, owner.ContainerID = "", "", "", ""
			owner.CleanupState = deploy.AppRunCleanupNotNeededV1
		}), want{false, canceled, no, deploy.AppRunCauseCanceledV1, "", []string{lost}}},
		{"settled but not published", owner(deploy.AppRunPhaseExitedV1, yes, "", func(owner *deploy.AppInvocationV1) {
			owner.TerminalCause, owner.ExitCode = deploy.AppRunCauseExitedV1, "0"
			owner.CleanupState, owner.RetentionAt = deploy.AppRunCleanupVerifiedAbsentV1, "2026-01-02T03:04:05Z"
		}), want{false, exited, yes, deploy.AppRunCauseExitedV1, "0", nil}},
		{"abandoned with a late container", owner(deploy.AppRunPhaseCreatingV1, no, "running", func(owner *deploy.AppInvocationV1) {
			owner.ContainerID, owner.ControlIntent = "", deploy.AppRunIntentAbandonV1
		}), want{false, deploy.AppRunPhaseAbandonedV1, no, deploy.AppRunCauseAbandonedUnverifiedV1, "", nil}},
		{"container with another owner", owner(deploy.AppRunPhaseRunningV1, yes, "running", func(owner *deploy.AppInvocationV1) {
			daemon.containers[owner.ContainerID].labels = nil
		}), want{true, deploy.AppRunPhaseRunningV1, yes, "", "", []string{lost, "ownership-mismatch"}}},
		{"held lease", owner(deploy.AppRunPhaseRunningV1, yes, "running", nil),
			want{true, deploy.AppRunPhaseRunningV1, yes, "", "", nil}},
	}
	owners := make([]deploy.AppInvocationV1, len(cases))
	for i, test := range cases {
		owners[i] = test.owner
	}
	operation := commitAppOwnersV1(t, owners...)
	if holdLiveRunLeaseV1(t, operation, owners[len(owners)-1].RunID) == nil {
		t.Fatal("app lease is missing")
	}
	var notice bytes.Buffer
	recover := func() {
		t.Helper()
		if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, &notice, daemon.run, 20*time.Second, nil); err != nil {
			t.Fatal(err)
		}
	}
	recover()
	live, retired := appRunFactsV1(t, operation)
	for _, test := range cases {
		facts, retained := live[test.owner.RunID]
		if !retained {
			facts = retired[test.owner.RunID].Run
		}
		got := want{retained, facts.Phase, facts.Started, facts.TerminalCause, facts.ExitCode, facts.ReasonCodes}
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: got %+v, want %+v", test.name, got, test.want)
		}
	}
	// Only the abandoned, foreign and leased containers may remain.
	if len(daemon.containers) != 3 {
		t.Errorf("containers after recovery = %v", daemon.containers)
	}
	for text, count := range map[string]int{"stopping app": 2, "deferred cleanup of recovered app": 2} {
		if strings.Count(notice.String(), text) != count {
			t.Errorf("notice %q count differs from %d: %s", text, count, notice.String())
		}
	}
	// A repeated recovery changes nothing and does not repeat its warnings.
	notice.Reset()
	commands := len(daemon.commands)
	recover()
	again, _ := appRunFactsV1(t, operation)
	if !reflect.DeepEqual(again, live) || len(daemon.commands) != commands || notice.Len() != 0 {
		t.Errorf("second recovery = %+v, commands %v, notice %q", again, daemon.commands[commands:], notice.String())
	}
}

// Runs recorded with each kind of engine ID can share an endpoint. This engine
// answers as the kind it was asked for, so a wrong check retains a run.
func TestRecoverLiveRunQueueV1ChecksTheRecordedKindOfEngineID(t *testing.T) {
	daemon := newAppDaemonV1(t)
	const storage = "podman-storage:/var/lib/containers/storage"
	running, yes := deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1
	docker, podman := daemon.owner(t, 1, running, yes, "running"), daemon.owner(t, 2, running, yes, "running")
	podman.DaemonID = storage
	operation := commitAppOwnersV1(t, docker, podman)
	run := func(spec CommandSpec, options RunOptions) error {
		if spec.Args[0] == "info" {
			daemon.mutex.Lock()
			if daemon.id, daemon.podman = docker.DaemonID, false; spec.Args[2] != "{{.ID}}" {
				daemon.id, daemon.podman = storage, true
			}
			daemon.mutex.Unlock()
		}
		return daemon.run(spec, options)
	}
	if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, io.Discard, run, 20*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if live, retired := appRunFactsV1(t, operation); len(live) != 0 || len(retired) != 2 || len(daemon.containers) != 0 {
		t.Fatalf("live %+v, retired %+v, containers %v", live, retired, daemon.containers)
	}
}

// budgetEndsAfterChecksV1 reports expiry once the budget was checked the given
// number of times, so a test can end the budget between two runs.
type budgetEndsAfterChecksV1 struct {
	context.Context
	remaining int
}

func (ctx *budgetEndsAfterChecksV1) Err() error {
	if ctx.remaining == 0 {
		return context.DeadlineExceeded
	}
	ctx.remaining--
	return nil
}

func TestRecoverAppInvocationsV1FinishesStartedRunThenDefersRest(t *testing.T) {
	daemon := newAppDaemonV1(t)
	var owners []deploy.AppInvocationV1
	for index := 1; index <= 2; index++ {
		owner := daemon.owner(t, index, deploy.AppRunPhaseWaitingV1, deploy.AppRunStartedNoV1, "")
		owner.Endpoint, owner.DaemonID, owner.ContainerName, owner.ContainerID = "", "", "", ""
		owner.CleanupState = deploy.AppRunCleanupNotNeededV1
		owners = append(owners, owner)
	}
	operation := commitAppOwnersV1(t, owners...)
	var notice bytes.Buffer
	ctx := &budgetEndsAfterChecksV1{Context: t.Context(), remaining: 2}
	if err := recoverAppInvocationsV1(ctx, operation, &notice, nil); err != nil {
		t.Fatal(err)
	}
	live, retired := appRunFactsV1(t, operation)
	if len(live) != 1 || len(retired) != 1 || strings.Count(notice.String(), "deferred remaining recovered app cleanup") != 1 {
		t.Fatalf("live %+v, retired %+v, notice %q", live, retired, notice.String())
	}
	for _, owner := range owners {
		if facts, waiting := live[owner.RunID]; waiting && !reflect.DeepEqual(facts, owner) {
			t.Fatalf("deferred run changed: %+v", facts)
		}
	}
}

func TestFinishAppRunWithoutEngineV1DeduplicatesRecoveryReasons(t *testing.T) {
	owner := deploy.AppInvocationV1{
		Phase:        deploy.AppRunPhaseExitedV1,
		CleanupState: deploy.AppRunCleanupVerifiedAbsentV1,
		ReasonCodes:  []string{"client-lease-lost", "prior-boot-session"},
	}
	next, ready := finishAppRunWithoutEngineV1(owner, []string{"client-lease-lost", "prior-boot-session"})
	if !ready || !slices.Equal(next.ReasonCodes, owner.ReasonCodes) {
		t.Fatalf("deduplicated recovery reasons = %v, ready %v", next.ReasonCodes, ready)
	}
}

func TestRecoverLiveRunQueueV1BoundsLostAppRuns(t *testing.T) {
	daemon := newAppDaemonV1(t)
	first := daemon.owner(t, 1, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running")
	second := daemon.owner(t, 2, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running")
	waiting := daemon.owner(t, 3, deploy.AppRunPhaseWaitingV1, deploy.AppRunStartedNoV1, "")
	waiting.Endpoint, waiting.DaemonID, waiting.ContainerName, waiting.ContainerID = "", "", "", ""
	waiting.CleanupState = deploy.AppRunCleanupNotNeededV1
	operation := commitAppOwnersV1(t, first, second, waiting)
	probes := 0
	daemon.before = func(_ string, options RunOptions) error {
		probes++
		<-options.Context.Done()
		return options.Context.Err()
	}
	var notice bytes.Buffer
	started := time.Now()
	if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, &notice, daemon.run, time.Second, nil); err != nil {
		t.Fatal(err)
	}
	live, retired := appRunFactsV1(t, operation)
	if elapsed := time.Since(started); elapsed > 5*time.Second || probes != 1 {
		t.Fatalf("recovery took %s with %d probes", elapsed, probes)
	}
	// Recovery starts at a random run, so either one can use the budget.
	untouched := 0
	for _, owner := range []deploy.AppInvocationV1{first, second} {
		if reflect.DeepEqual(live[owner.RunID], owner) {
			untouched++
		} else if !slices.Contains(live[owner.RunID].ReasonCodes, "engine-timeout") {
			t.Fatalf("run %s = %+v", owner.RunID, live[owner.RunID])
		}
	}
	if len(live) != 2 || len(retired) != 1 || untouched != 1 ||
		!strings.Contains(notice.String(), "deferred remaining recovered app cleanup") {
		t.Fatalf("live %+v, retired %+v, notice %q", live, retired, notice.String())
	}
	// The next command finishes the work once the engine responds.
	daemon.before = nil
	if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, nil, daemon.run, 20*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if live, retired = appRunFactsV1(t, operation); len(live) != 0 || len(retired) != 3 || len(daemon.containers) != 0 {
		t.Fatalf("live %+v, retired %+v", live, retired)
	}
}

func TestRecoverLiveRunQueueV1DefersLocalSettlementPastBudget(t *testing.T) {
	daemon := newAppDaemonV1(t)
	waiting := daemon.owner(t, 1, deploy.AppRunPhaseWaitingV1, deploy.AppRunStartedNoV1, "")
	waiting.Endpoint, waiting.DaemonID, waiting.ContainerName, waiting.ContainerID = "", "", "", ""
	waiting.CleanupState = deploy.AppRunCleanupNotNeededV1
	operation := commitAppOwnersV1(t, waiting)
	daemon.before = func(string, RunOptions) error {
		t.Error("recovery called Docker without remaining budget")
		return nil
	}
	var notice bytes.Buffer
	if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, &notice, daemon.run, 0, nil); err != nil {
		t.Fatal(err)
	}
	live, retired := appRunFactsV1(t, operation)
	if len(retired) != 0 || !reflect.DeepEqual(live[waiting.RunID], waiting) ||
		strings.Count(notice.String(), "skipped app run recovery") != 1 {
		t.Fatalf("live %+v, retired %+v, notice %q", live, retired, notice.String())
	}
	// The next command settles the deferred run.
	daemon.before = nil
	if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, nil, daemon.run, 20*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if live, retired = appRunFactsV1(t, operation); len(live) != 0 || len(retired) != 1 {
		t.Fatalf("live %+v, retired %+v", live, retired)
	}
}

func TestRecoverLiveRunQueueV1ReachesRunsBehindStuckRun(t *testing.T) {
	daemon := newAppDaemonV1(t)
	stuck := daemon.owner(t, 1, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running")
	later := daemon.owner(t, 2, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running")
	operation := commitAppOwnersV1(t, stuck, later)
	attempt := func() map[string]deploy.AppInvocationV1 {
		t.Helper()
		if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, nil, func(spec CommandSpec, options RunOptions) error {
			if spec.Args[1] == "stop" && spec.Args[len(spec.Args)-1] == stuck.ContainerID {
				<-options.Context.Done()
				return options.Context.Err()
			}
			return daemon.run(spec, options)
		}, 700*time.Millisecond, nil); err != nil {
			t.Fatal(err)
		}
		live, _ := appRunFactsV1(t, operation)
		return live
	}
	// Each attempt reaches the later run first with a chance of one half.
	attempts := 0
	for live := attempt(); len(live) != 1; live = attempt() {
		if attempts++; attempts == 40 {
			t.Fatalf("the stuck run held back the later run: %+v", live)
		}
	}
}

func TestRecoverLiveRunQueueV1ReportsEachDeferralOnce(t *testing.T) {
	daemon := newAppDaemonV1(t)
	operation := commitAppOwnersV1(t,
		daemon.owner(t, 1, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running"),
		daemon.owner(t, 2, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running"),
	)
	daemon.before = func(_ string, options RunOptions) error {
		<-options.Context.Done()
		return options.Context.Err()
	}
	var notice bytes.Buffer
	attempt := func() {
		t.Helper()
		if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, &notice, daemon.run, 400*time.Millisecond, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Each attempt times out on the run that it reaches first.
	for attempts := 0; strings.Count(notice.String(), "deferred cleanup of recovered app") != 2; attempts++ {
		if attempts == 40 {
			t.Fatalf("recovery never reached both runs: %q", notice.String())
		}
		attempt()
	}
	reported := notice.String()
	attempt()
	if notice.String() != reported || strings.Count(reported, "deferred remaining recovered app cleanup") != 2 {
		t.Fatalf("notice = %q, then %q", reported, notice.String())
	}
}

func TestRecoverLiveRunQueueV1ReportsNewFailureAfterEarlierDeferral(t *testing.T) {
	daemon := newAppDaemonV1(t)
	operation := commitAppOwnersV1(t, daemon.owner(t, 1, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running"))
	failure, failed := "", errors.New("Docker refused the command")
	daemon.before = func(command string, _ RunOptions) error {
		if command == failure {
			return failed
		}
		return nil
	}
	for _, step := range []struct{ failure, want string }{
		{"info --format", "unreachable"},
		{"container stop", "still running after stop"},
	} {
		failure = step.failure
		var notice bytes.Buffer
		if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, &notice, daemon.run, 20*time.Second, nil); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(notice.String(), "deferred cleanup of recovered app") || !strings.Contains(notice.String(), step.want) {
			t.Fatalf("%s failure: notice = %q", step.failure, notice.String())
		}
	}
}

func TestRecoverLiveRunQueueV1PrunesHistoryAfterSettlement(t *testing.T) {
	daemon := newAppDaemonV1(t)
	owner := daemon.owner(t, 5000, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running")
	operation := commitAppOwnersV1(t, owner)
	writeStageRunHistoryV1(t, filepath.Dir(filepath.Dir(operation.Path())), blueprint.DefaultRunHistoryLimit)
	if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, nil, daemon.run, 20*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err := operation.ReadAppRunSnapshotV1()
	if err != nil {
		t.Fatal(err)
	}
	history := snapshot.History
	if len(history.Records) != blueprint.DefaultRunHistoryLimit || history.EvictedCount != "1" ||
		!slices.ContainsFunc(history.Records, func(record deploy.RunHistoryRecordV1) bool { return record.Run.RunID == owner.RunID }) {
		t.Fatalf("history has %d records and evicted %q", len(history.Records), history.EvictedCount)
	}
}

func TestRecoverLiveRunQueueV1FitsOutputWaitInSharedBudget(t *testing.T) {
	daemon := newAppDaemonV1(t)
	owner := daemon.owner(t, 1, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running")
	operation := commitAppOwnersV1(t, owner)
	// The wrapper's child keeps the output open for eight seconds after the
	// wrapper itself is killed at the deadline.
	wrapper := writeFakeCommand(t, t.TempDir(), "docker", "#!/bin/sh\nsleep 8\n", "@exit /b 1\r\n")
	const budget = 2 * time.Second
	var first, latest time.Time
	var missingDeadline bool
	record := func(options RunOptions) {
		now := time.Now()
		if first.IsZero() {
			first = now
		}
		deadline, ok := options.Context.Deadline()
		if !ok {
			missingDeadline = true
			return
		}
		// exec.Cmd starts its WaitDelay when the context expires.
		if end := deadline.Add(options.waitDelay); end.After(latest) {
			latest = end
		}
	}
	daemon.before = func(_ string, options RunOptions) error {
		record(options)
		return nil
	}
	run := func(spec CommandSpec, options RunOptions) error {
		if len(spec.Args) >= 2 && spec.Args[0] == "container" && spec.Args[1] == "stop" {
			record(options)
			spec.Name = wrapper
			return runCommandRaw(spec, options)
		}
		return daemon.run(spec, options)
	}
	started := time.Now()
	if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, nil, run, budget, nil); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Since(started)
	if missingDeadline || first.IsZero() {
		t.Fatalf("an engine command ran without a deadline (first call %v)", first)
	}
	if latest.After(first.Add(budget)) {
		t.Errorf("engine work may run %s past the first command, budget %s", latest.Sub(first), budget)
	}
	if elapsed > 5*time.Second {
		t.Errorf("recovery took %s while the wrapper's child held the output", elapsed)
	}
	live, retired := appRunFactsV1(t, operation)
	facts := live[owner.RunID]
	if len(live) != 1 || len(retired) != 0 || facts.ControlIntent != deploy.AppRunIntentStopV1 ||
		facts.CleanupState != deploy.AppRunCleanupPendingV1 {
		t.Fatalf("live %+v, retired %+v", live, retired)
	}
	// A working stop command settles the run on the next recovery.
	daemon.before = nil
	if _, err := recoverLiveRunQueueWithinV1(t.Context(), operation, nil, daemon.run, 20*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if live, retired = appRunFactsV1(t, operation); len(live) != 0 || len(retired) != 1 || len(daemon.containers) != 0 {
		t.Fatalf("live %+v, retired %+v", live, retired)
	}
}

func TestRecoverLiveRunQueueV1ConcurrentAttemptsSettleOnceUnderLock(t *testing.T) {
	daemon := newAppDaemonV1(t)
	owner := daemon.owner(t, 1, deploy.AppRunPhaseRunningV1, deploy.AppRunStartedYesV1, "running")
	dir := t.TempDir()
	setup, err := deploy.AcquireOperationLock(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	queue := deploy.NewLiveRunQueueV1()
	queue.AppInvocations = []deploy.AppInvocationV1{owner}
	if err := setup.CommitLiveRunQueueV1(queue); err != nil {
		t.Fatal(err)
	}
	if err := setup.Unlock(); err != nil {
		t.Fatal(err)
	}
	held, release := make(chan struct{}), make(chan struct{})
	var hold, open sync.Once
	t.Cleanup(func() { open.Do(func() { close(release) }) })
	daemon.before = func(command string, _ RunOptions) error {
		if command == "container stop" {
			hold.Do(func() {
				close(held)
				<-release
			})
		}
		return nil
	}
	attempt := func(ctx context.Context) error {
		operation, err := deploy.AcquireOperationLock(ctx, dir)
		if err != nil {
			return err
		}
		defer operation.Unlock()
		_, err = recoverLiveRunQueueWithinV1(ctx, operation, nil, daemon.run, 20*time.Second, nil)
		return err
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var done sync.WaitGroup
	errs := make([]error, 2)
	start := func(index int) {
		done.Add(1)
		go func() {
			defer done.Done()
			errs[index] = attempt(ctx)
		}()
	}
	start(0)
	select {
	case <-held:
	case <-ctx.Done():
		t.Fatal("first attempt never reached container stop")
	}
	// The held attempt owns the lock, so a bounded acquisition fails.
	shortCtx, shortCancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	if blocked, err := deploy.AcquireOperationLock(shortCtx, dir); err == nil {
		_ = blocked.Unlock()
		t.Error("a second attempt acquired the lock while the first held it")
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("blocked acquisition error = %v", err)
	}
	shortCancel()
	start(1)
	open.Do(func() { close(release) })
	done.Wait()
	for index, err := range errs {
		if err != nil {
			t.Errorf("attempt %d: %v", index, err)
		}
	}
	// Results are read only after both attempts end.
	counts := map[string]int{}
	for _, command := range daemon.commands {
		counts[command]++
	}
	if counts["container stop"] != 1 || counts["container rm"] != 1 || len(daemon.commands) != 2 || len(daemon.containers) != 0 {
		t.Errorf("commands %v, containers %v", daemon.commands, daemon.containers)
	}
	operation, err := deploy.AcquireOperationLock(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer operation.Unlock()
	snapshot, err := operation.ReadAppRunSnapshotV1()
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Queue.AppInvocations) != 0 || len(snapshot.History.Records) != 1 {
		t.Fatalf("live %+v, history %+v", snapshot.Queue.AppInvocations, snapshot.History.Records)
	}
	run := snapshot.History.Records[0].Run
	if run.RunID != owner.RunID || run.ExitCode != "137" || run.FinishedAt != "2026-01-02T03:04:05Z" ||
		run.TerminalCause != deploy.AppRunCauseStoppedV1 || run.CleanupState != deploy.AppRunCleanupVerifiedAbsentV1 {
		t.Fatalf("history record %+v", run)
	}
}
