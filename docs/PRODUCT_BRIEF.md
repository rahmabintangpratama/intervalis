# Product Brief

## Vision

Intervalis is a lightweight, self-hosted platform for defining, scheduling, executing, and operating programmable workflows and data pipelines. It makes execution state, versioning, resource use, and recovery visible in one small deployment.

## Users and problem

Initial users are trusted internal technical operators and developers who maintain scripts and recurring work. They need one place to version scripts, compose dependent tasks, schedule runs, provide scoped connections/secrets, diagnose failures, and recover safely without operating a large orchestration stack.

## Product goals

- Durable, inspectable scheduling and execution with explicit retry and uncertain-outcome semantics.
- Language-independent scripts in ephemeral, resource-limited OCI containers.
- Declarative, versioned DAG workflows and usable desktop, tablet, and mobile experiences.
- Low idle overhead, simple self-hosted deployment, and protection for existing host workloads.
- Secure defaults appropriate to trusted internal use and clear boundaries for higher-risk workloads.

## Non-goals for the initial release

- Kubernetes, distributed broker infrastructure, or mandatory Redis/Kafka.
- A general-purpose hostile multi-tenant sandbox or guarantee that containers alone isolate hostile users.
- Universal exactly-once execution or rollback of external side effects.
- ML-driven resource prediction, autoscaling, or a generalized pluggable execution framework.
- Replacing or modifying external business applications or production systems as part of development.

## Initial release scope

Build an integrated vertical path from script publication through durable workflow execution in OCI containers, then extend it to schedules, resource policies, operations, connections/secrets, access control, and responsive UI. A listed capability is a product requirement, not a claim that current code implements it. See `PRODUCT_SPEC.md` for scope and acceptance.

## Positioning

An operator-oriented, single-host-friendly orchestrator: visible state and controlled execution, with a small number of understandable services and no mandatory cluster infrastructure.
