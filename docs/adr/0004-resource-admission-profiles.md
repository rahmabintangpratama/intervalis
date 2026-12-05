# ADR 0004: Explicit resource admission profiles

- Status: Accepted
- Date: 2026-12-05

## Context

Linux Pressure Stall Information (PSI) can be absent from a container or VM namespace even when Docker exposes cgroup v2 resource controls. Treating all missing PSI as equivalent to missing capacity prevents development execution in some legitimate environments. Conversely, globally allowing admission without PSI could expose co-located workloads to unmeasured pressure. The Runner also must not infer sibling task capacity from its own constrained cgroup.

## Decision

Use one resource admission engine with three named policies: `development`, `dedicated`, and `shared`. The default is `shared`, which requires host PSI. Development and dedicated profiles remain strict unless `INTERVALIS_ALLOW_PRESSURE_FALLBACK=true` is explicitly configured. Shared rejects this fallback. In fallback mode, absent PSI yields degraded telemetry; malformed PSI and missing, invalid, or stale capacity measurements still block admission.

Before any profile admits work, Runner verifies the Docker daemon is Linux on cgroup v2, reports CPU quota, memory, swap and PID limit support, and has matching CPU and memory capacity to the observed execution environment. Per-attempt CPU, memory, swap, PID, timeout and bounded tmpfs limits remain enforced, together with the aggregate reservation and concurrency policy. Core execution also remains explicitly disabled by default. If the cgroup ancestry hides its host parent, capacity does not match the task runtime, or enforcement cannot be verified, execution waits.

## Alternatives considered

- Require PSI for every deployment: maximally conservative but blocks constrained development environments even when their capacity and hard limits are measurable.
- Ignore all unavailable telemetry: unsafe for shared hosts and cannot distinguish optional pressure hints from mandatory capacity evidence.
- Add a universal force-admission flag: rejected because it bypasses the operator policy and safety invariants.

## Consequences

Development can run in isolated environments with absent PSI only through explicit opt-in and verified limits. Shared hosts retain strict pressure requirements and remain conditionally supported pending representative workload validation. Docker capability flags verify daemon support, while actual task limits are still inspected from created containers and must be tested end to end. Storage admission beyond the per-attempt bounded tmpfs and image-cache operations remains an operational limitation.
