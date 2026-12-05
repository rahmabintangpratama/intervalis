# ADR 0001: Modular Monolith with Isolated Runner

- Status: Accepted
- Date: 2026-12-05

## Context

Intervalis needs durable scheduling and operational state while executing arbitrary user-authored scripts in multiple languages. The initial target values simple self-hosted operations and must avoid coupling user code to control-plane credentials.

## Decision

Use one Go monorepo/module with Core as a modular monolith and a separately deployable authenticated Runner. Core owns control-plane PostgreSQL access. Runner executes each attempt in an ephemeral constrained OCI container. Serve the Svelte/TypeScript build as static assets, preferably embedded in Core. Support Compose and native binary/systemd profiles.

## Alternatives considered

- Microservices for each domain area: adds deployment and network failure modes without a demonstrated need.
- Execute task code inside Core: breaks the security and resource boundary.
- Mandatory Redis/Kafka/Kubernetes: adds operational requirements unnecessary for the initial single-host product.
- Persistent Node server: unnecessary for a compiled frontend.

## Consequences

Keep domain modules and interfaces inside Core; do not split services speculatively. Runner authentication, leases, cancellation and reconciliation become critical contracts. Docker control is privileged and belongs only to Runner; task containers receive no Docker socket or control-plane DB credentials. OCI isolation is not a hostile multi-tenant guarantee.
