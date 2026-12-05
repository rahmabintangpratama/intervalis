# ADR 0002: PostgreSQL as Durable State and Queue

- Status: Accepted
- Date: 2026-12-05

## Context

Scheduled occurrences, task attempts, retries, leases and ownership must survive process restarts and remain transactionally related to workflow state. The product must remain lightweight and can reuse an existing PostgreSQL service.

## Decision

PostgreSQL is the source of truth and durable queue. Implement a minimal queue integrated with execution state using short atomic claim transactions, row locking/`SKIP LOCKED`, unique occurrence identities, lease expiry, heartbeat and fencing. Notifications may wake pollers but never replace durable polling/reconciliation. Support a separate Intervalis database and least-privilege role on an existing server.

## Alternatives considered

- River: useful PostgreSQL-backed queue library, but generic cancellation is cooperative and does not itself guarantee termination of an OCI container; separate queue state risks duplicating attempt lifecycle.
- Separate Redis/Kafka broker: unnecessary infrastructure and cross-store consistency for the initial release.
- In-memory queue: loses durability and recovery.

## Consequences

The application owns queue state transitions and must test concurrency, stale ownership, retention, vacuum and backpressure. Delivery is not universal exactly-once; uncertain external effects require idempotency or explicit reconciliation.
