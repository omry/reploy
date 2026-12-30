package dockerdeploy

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/omry/reploy/internal/deploy"
)

type LiveRunStopResultV1 struct {
	Found    bool
	Run      deploy.LiveRunV1
	Recovery deploy.LiveRunRecoveryV1
}

type liveRunsBackendV1 struct {
	acquire         func(context.Context, string) (*deploy.OperationLock, error)
	removeContainer commandRunner
}

func StopLiveRunV1(ctx context.Context, deploymentDir string, id string, dockerPreflightTimeout time.Duration) (LiveRunStopResultV1, error) {
	return stopLiveRunV1(ctx, deploymentDir, id, dockerPreflightTimeout, liveRunsBackendV1{
		acquire:         deploy.AcquireOperationLock,
		removeContainer: runCommand,
	})
}

func stopLiveRunV1(
	ctx context.Context,
	deploymentDir string,
	id string,
	dockerPreflightTimeout time.Duration,
	backend liveRunsBackendV1,
) (result LiveRunStopResultV1, err error) {
	if ctx == nil {
		return result, fmt.Errorf("stop live run requires a context")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if deploymentDir == "" {
		return result, fmt.Errorf("stop live run requires a deployment directory")
	}
	if err := deploy.ValidateLiveRunIDV1(id); err != nil {
		return result, err
	}
	if backend.acquire == nil || backend.removeContainer == nil {
		return result, fmt.Errorf("stop live run requires a complete backend")
	}
	dir, err := filepath.Abs(deploymentDir)
	if err != nil {
		return result, fmt.Errorf("resolve live run deployment directory: %w", err)
	}
	operation, err := backend.acquire(ctx, dir)
	if err != nil {
		return result, err
	}
	defer func() {
		if unlockErr := operation.Unlock(); err == nil && unlockErr != nil {
			err = unlockErr
		}
	}()
	result.Recovery, err = recoverLiveRunQueueV1(ctx, operation, nil, backend.removeContainer)
	if err != nil {
		return result, err
	}
	queue, _, err := operation.ReadLiveRunQueueV1()
	if err != nil {
		return result, err
	}
	run, found := findLiveRunV1(queue, id)
	if !found {
		return result, nil
	}
	result.Found = true
	result.Run = run
	if run.Status == deploy.LiveRunStatusActiveV1 {
		removeContainer := backend.removeContainer
		if ownership, found := controlledSessionOwnershipForLiveRunV1(queue, run.ID); found {
			removeContainer, err = commandRunnerForPinnedDockerEndpointV1(ownership.DockerEndpoint, removeContainer)
			if err != nil {
				return result, fmt.Errorf("bind controlled-session Docker endpoint for live run %q: %w", run.ID, err)
			}
		} else if owner, found := createdAppOwnerV1(queue, run.ID); found {
			removeContainer, err = controlAppContainerV1(operation, owner, removeContainer)
			if err != nil {
				return result, err
			}
		}
		for _, container := range liveRunContainerTargetsV1(queue, run) {
			removeErr := removeContainer(
				TemporaryContainerCleanupCommand(container),
				RunOptions{Context: ctx, DockerPreflightTimeout: dockerPreflightTimeout},
			)
			if removeErr != nil && !isMissingContainerCleanupError(removeErr) {
				return result, fmt.Errorf("stop live run container %q: %w", container, removeErr)
			}
		}
	}
	_, removed, err := operation.RemoveLiveRunV1(id)
	if err != nil {
		return result, err
	}
	if !removed {
		return result, fmt.Errorf("live run %q disappeared while the operation lock was held", id)
	}
	if result.Run.Status == deploy.LiveRunStatusReadyV1 {
		result.Run.Status = deploy.LiveRunStatusWaitingV1
	}
	return result, nil
}

func controlledSessionOwnershipForLiveRunV1(
	queue deploy.LiveRunQueueV1,
	liveRunID string,
) (deploy.ControlledSessionOwnershipV1, bool) {
	for _, ownership := range queue.ControlledSessions {
		if ownership.LiveRunID == liveRunID {
			return ownership, true
		}
	}
	return deploy.ControlledSessionOwnershipV1{}, false
}

// controlAppContainerV1 records the stop before the engine acts, so an app that
// then exits is never taken for a natural exit. It pins the recorded endpoint.
func controlAppContainerV1(operation *deploy.OperationLock, owner deploy.AppInvocationV1, run commandRunner) (commandRunner, error) {
	owner.ControlIntent = deploy.AppRunIntentStopV1
	if _, err := operation.RecordAppInvocationV1(owner); err != nil {
		return nil, fmt.Errorf("record stop of live run %q: %w", owner.RunID, err)
	}
	return commandRunnerForPinnedDockerEndpointV1(owner.Endpoint, run)
}

// createdAppOwnerV1 returns the owner of an app run whose container is known.
func createdAppOwnerV1(queue deploy.LiveRunQueueV1, runID string) (deploy.AppInvocationV1, bool) {
	for _, owner := range queue.AppInvocations {
		if owner.RunID == runID && owner.ContainerID != "" {
			return owner, true
		}
	}
	return deploy.AppInvocationV1{}, false
}

// liveRunContainerTargetsV1 returns every exact container owned by a live run.
// Workload-first ordering leaves the controller available to observe workload
// termination for as long as possible. Controlled-session ownership remains
// durable until its supervisor or recovery verifies complete cleanup.
func liveRunContainerTargetsV1(queue deploy.LiveRunQueueV1, run deploy.LiveRunV1) []string {
	targets := make([]string, 0, 2)
	if run.Container != "" {
		targets = append(targets, run.Container)
	}
	if owner, found := createdAppOwnerV1(queue, run.ID); found {
		targets = append(targets, owner.ContainerID)
	}
	if ownership, found := controlledSessionOwnershipForLiveRunV1(queue, run.ID); found {
		if ownership.Workload.ID != "" {
			targets = append(targets, ownership.Workload.ID)
		}
		if ownership.Controller.ID != "" {
			targets = append(targets, ownership.Controller.ID)
		}
	}
	return targets
}
