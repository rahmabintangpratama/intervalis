# ADR 0005: Workspace ownership and authorization

- Status: Accepted
- Date: 2026-12-05

## Context

Instance-wide roles alone do not isolate scripts, workflows, schedules, and execution history when multiple users share an Intervalis installation. Authorization must be checked at the API boundary and retained in data access and relational integrity.

## Decision

Keep instance-level admin/operator/viewer accounts for installation and account administration. Add workspace owner/editor/viewer memberships. Owners manage membership, editors create and mutate workspace resources, and viewers read workspace resources. Instance administrators can access all workspaces as owners. The selected workspace is bound to each public resource request after server-side membership validation.

Migrate existing resources and historical audit records into a `Default workspace`, preserving IDs and execution history. Map existing admin/operator/viewer accounts to owner/editor/viewer membership. New managed accounts receive the corresponding default-workspace membership; authenticated users may create a workspace and become its owner. Enforce workspace consistency for task/run/attempt and schedule/occurrence parent relationships with composite foreign keys. Keep instance account audit separate from workspace-scoped audit.

## Alternatives considered

- Treat instance roles as tenant roles: rejected because it provides no workspace boundary.
- Add a generalized policy/permission engine: rejected because the current product needs only three explicit workspace roles.
- Split workspaces into separate databases: rejected because it adds operational overhead and duplicates the existing PostgreSQL control plane.

## Consequences

Resource queries and mutations must carry a validated workspace scope; missing membership cannot be inferred from a client-visible ID. Existing installations require a transactional migration but not a database reset. Instance administrators retain broad operational access. Workspace deletion is allowed only when no workspace-owned product resources exist; memberships are removed, audit rows are retained as instance history, and the default workspace is protected because unscoped store operations rely on it. Database foreign keys remain a final guard against concurrent resource creation. Disposable integration tests cover empty deletion, resource rejection, authorization, and retained audit history.
