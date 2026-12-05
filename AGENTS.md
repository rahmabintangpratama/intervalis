# Engineering Instructions

Intervalis is a self-hosted workflow and data-pipeline orchestrator. `docs/PRODUCT_BRIEF.md` defines product intent, `docs/PRODUCT_SPEC.md` defines behavior, `docs/TECHNICAL_SPEC.md` defines implementation contracts, and `docs/DESIGN.md` defines UI direction. ADRs record consequential decisions. Read the relevant documents and inspect the current code before changing it.

## Architecture and boundaries

- One Go module with independently runnable Core and Runner; Svelte/TypeScript UI builds to static assets.
- PostgreSQL is the durable state and queue. Core alone accesses control-plane data; Runner uses an authenticated private API.
- Runner launches one constrained OCI container per attempt. Never expose control-plane credentials or the Docker socket to task containers.
- Preserve immutable published definitions, ownership, leases, fencing, explicit unknown outcomes, and at-least-once limitations.
- No required Redis, Kafka, Kubernetes, or broker. Add infrastructure only for a demonstrated requirement and record material deviations in `docs/adr/`.
- Treat 2 vCPU / 2 GiB shared hosts as a conditional, unvalidated target. Protect co-located production workloads and keep scheduled execution disabled there until workload-specific acceptance passes.

## Engineering practice

- Keep changes focused, English source/comments/docs, and avoid speculative packages or generated artifacts in Git.
- Keep Intervalis general-purpose; do not add unnecessary references to private products, organizations, or environments. Preserve unrelated workspace changes and never alter external production systems, user data, or the Doop canvas.
- Write repository content in English. Other languages belong in an intentional i18n implementation.
- Use synthetic data and disposable environments for destructive, failure, security, and resource tests.
- Test changed behavior and integration boundaries. Report passed, failed, skipped, blocked, and unverified checks accurately.
- Review rendered UI at desktop/tablet/mobile sizes and both themes; source inspection alone is not UI verification.
- Follow `docs/DESIGN.md` and the installed Anti-Slop rules for interface and user-facing copy. Verify actual rendered screens; automated checks do not replace visual review.
- Do not use blocking native browser dialogs (`window.confirm`, `alert`, or `prompt`) for application workflows. Use accessible Svelte dialogs or non-blocking feedback, with keyboard and DOM-automation support.
- Design shared components for long identifiers, wrapping names, responsive sizing, and stable alignment. Preserve full identifiers through accessible disclosure/copy where visually truncated.
- Agents must own distinct files/components or coordinate before overlapping edits. The lead integrates and verifies work; agent completion is not evidence by itself.
- Keep durable context in the maintained specifications, code, tests, and Git history. Temporary checkpoints should be concise and removed when obsolete.

## Security and definition of done

Treat scripts as faulty and potentially malicious despite the trusted-internal-user initial model. Enforce server-side workspace authorization, scoped secrets, image/runtime pinning, least privilege, timeouts, process/storage/memory/CPU limits, network policy, log redaction, and audited sensitive actions. OCI isolation is not a hostile multi-tenant security boundary.

A feature is done when its behavior is integrated, appropriate tests pass, errors and recovery states are represented, documentation matches actual code, and the UI works at required viewports. Do not claim production readiness without corresponding security, reliability, backup/restore, operations, and performance evidence.

## Commands

Use commands documented in `README.md` after implementation provides them. Do not invent successful build/test results.

## antislop

For interface, copy, accessibility, mobile-layout, or code-comment work, read `.agents/skills/antislop.md` and the relevant skill in `.agents/skills/`. The installed release is 4.0.2. Resolve the session mode before work; this project requires actual rendered review and the skill's Delivery Gate.
