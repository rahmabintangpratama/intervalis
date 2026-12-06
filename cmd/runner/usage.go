package main

import (
	"context"
	"os/exec"
	"time"

	"github.com/intervalis/intervalis/internal/resource"
)

// Usage is diagnostic only; a five-second sample keeps Docker CLI overhead low
// without changing the OCI limits that enforce task resource boundaries.
const dockerUsageSampleInterval = 5 * time.Second
const dockerUsageCommandTimeout = 3 * time.Second

// startDockerUsageSampler tracks maxima from best-effort Docker stats samples.
// A sampling error never changes task execution or completion behavior.
func startDockerUsageSampler(parent context.Context, container string) func() *resource.ObservedUsage {
	ctx, cancel := context.WithCancel(parent)
	result := make(chan *resource.ObservedUsage, 1)
	go func() {
		defer cancel()
		ticker := time.NewTicker(dockerUsageSampleInterval)
		defer ticker.Stop()
		usage := resource.ObservedUsage{}
		sample := func(parent context.Context) {
			commandCtx, commandCancel := context.WithTimeout(parent, dockerUsageCommandTimeout)
			defer commandCancel()
			output, err := exec.CommandContext(commandCtx, "docker", "stats", "--no-stream", "--format", "{{json .}}", container).Output()
			if err != nil {
				return
			}
			observation, err := resource.ParseDockerStats(output)
			if err == nil {
				usage.Observe(observation)
			}
		}
		for {
			sample(ctx)
			select {
			case <-ctx.Done():
				// The task process exits before its managed container is stopped.
				// Take one final sample while that container still exists.
				finalCtx, finalCancel := context.WithTimeout(context.Background(), dockerUsageCommandTimeout)
				sample(finalCtx)
				finalCancel()
				if usage.Samples == 0 {
					result <- nil
				} else {
					result <- &usage
				}
				return
			case <-ticker.C:
			}
		}
	}()
	return func() *resource.ObservedUsage {
		cancel()
		return <-result
	}
}
