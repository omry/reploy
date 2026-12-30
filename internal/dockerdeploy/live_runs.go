package dockerdeploy

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/omry/reploy/internal/deploy"
)

// stopLegacyRunV1 stops a run without recorded app ownership. The caller holds
// the operation lock. found is false when recovery already removed the run.
func stopLegacyRunV1(
	ctx context.Context,
	operation *deploy.OperationLock,
	id string,
	dockerPreflightTimeout time.Duration,
	notice io.Writer,
	removeContainer commandRunner,
) (found bool, err error) {
	if _, err := recoverLiveRunQueueV1(ctx, operation, notice, removeContainer); err != nil {
		return false, err
	}
	queue, _, err := operation.ReadLiveRunQueueV1()
	if err != nil {
		return false, err
	}
	run, found := findLiveRunV1(queue, id)
	if !found {
		return false, nil
	}
	if run.Status == deploy.LiveRunStatusActiveV1 {
		if ownership, found := controlledSessionOwnershipForLiveRunV1(queue, run.ID); found {
			removeContainer, err = commandRunnerForPinnedDockerEndpointV1(ownership.DockerEndpoint, removeContainer)
			if err != nil {
				return true, fmt.Errorf("bind controlled-session Docker endpoint for live run %q: %w", run.ID, err)
			}
		}
		for _, container := range liveRunContainerTargetsV1(queue, run) {
			removeErr := removeContainer(
				TemporaryContainerCleanupCommand(container),
				RunOptions{Context: ctx, DockerPreflightTimeout: dockerPreflightTimeout, waitDelay: dockerProbeWaitDelayV1},
			)
			if removeErr != nil && !isMissingContainerCleanupError(removeErr) {
				return true, fmt.Errorf("stop live run container %q: %w", container, removeErr)
			}
		}
	}
	_, removed, err := operation.RemoveLiveRunV1(id)
	if err == nil && !removed {
		err = fmt.Errorf("live run %q disappeared while the operation lock was held", id)
	}
	return true, err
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

// liveRunContainerTargetsV1 returns every exact container owned by a live run.
// Workload-first ordering leaves the controller available to observe workload
// termination for as long as possible. Controlled-session ownership remains
// durable until its supervisor or recovery verifies complete cleanup.
func liveRunContainerTargetsV1(queue deploy.LiveRunQueueV1, run deploy.LiveRunV1) []string {
	targets := make([]string, 0, 2)
	if run.Container != "" {
		targets = append(targets, run.Container)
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
