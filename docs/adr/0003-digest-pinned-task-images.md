# ADR 0003: Require Digest-Pinned Task Images

- Status: Accepted
- Date: 2026-12-05

## Context

Run reproducibility and dependency supply-chain safety require the same runtime image bytes to be used when a task is retried. Mutable tags can resolve to a different image over time. The early local execution slice used a Python tag for convenience.

## Decision

Core rejects configured task image references unless they include a valid `@sha256:<64-hex-digits>` digest. Mutable references are available only when `DEV_ALLOW_MUTABLE_IMAGES=true` is explicitly set for disposable development. Published execution definitions must capture the image digest.

## Alternatives considered

- Allow mutable tags everywhere: simpler local setup, but makes retries and historical execution non-reproducible.
- Resolve a tag to a digest during job submission: useful later, but requires registry resolution, credentials, and image policy that the initial slice does not implement.

## Consequences

Operators must verify and configure approved digest references. Local development can explicitly opt into mutable tags. Registry authentication and automated tag resolution remain future work; no credentials are accepted from the UI.
