# ADR 0006: Explicit Docker data-root storage admission

- Status: Accepted
- Date: 2026-12-06

## Context

CPU and memory admission alone cannot show whether Docker image pulls have adequate backing storage. Runner normally cannot inspect the daemon host's filesystem from its own mount namespace. Mounting the host root would expose unrelated data and is not acceptable.

## Decision

Storage observation is opt-in through `deployments/compose.storage.yaml`. The operator identifies the exact `DockerRootDir` reported by `docker info`; Compose mounts only that directory read-only into Runner. Runner verifies the configured daemon path matches Docker's report and calls `statfs` only on the mounted path. It reports available bytes, the configured reserve, and telemetry state to Core.

The storage override defaults `INTERVALIS_MIN_DOCKER_FREE_BYTES` to 1 GiB. When a positive reserve is configured, unavailable, invalid, or stale measurements defer admission; available space below the reserve also defers admission before Runner claims work. The default Compose stack preserves current behavior when the override is absent. Execution remains disabled by default.

Runner never removes images or performs Docker pruning. The read-only mount is visible only to Runner, not task containers.

## Alternatives considered

- Mount the host root or broad filesystem paths: rejected because the Runner would see unrelated host data.
- Let Runner prune Docker images to recover space: rejected because images may be shared with unrelated workloads and operator-managed containers.
- Infer data-root space from the Runner container's own filesystem: rejected because its mount namespace may not share the daemon's backing filesystem.

## Consequences

The configured reserve is a pre-claim free-space guard, not a Docker storage quota. A large image pull or concurrent external Docker activity can consume more than the reserve; this check does not prove a pull will fit or cap Docker's total storage growth. Operators must size the reserve for their workload, monitor the daemon filesystem, and keep execution disabled until workload-specific acceptance passes. Docker Desktop, remote daemons, symlinked paths, and unmounted data roots may report storage as unavailable; a positive reserve then fails closed.
