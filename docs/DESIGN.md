# Design System and Frontend Contract

Status: implementation reference derived from the existing Doop design; the canvas calls `design-handoff` provisional with an open audit gate. Do not modify the canvas unless explicitly requested. Existing frames are references, not proof of working behavior or final component approval.

## Direction

Precision Engineering Workspace for trusted technical operators: calm, predictable, information-dense, with purposeful split views and clear state transitions. Petrol blue focuses actions; neutral surfaces keep attention on operational state. Avoid marketing layouts, decorative gradients/glass/glow, filler copy, gratuitous cards, and ornamental motion. Prefer operational tables on larger screens and concise resource lists on mobile.

## Tokens and typography

Use CSS variables and shared theme tokens. Reference light/dark pairs:

| Role | Light | Dark |
|---|---|---|
| Ground | `#F5F6F7` | `#141719` |
| Surface | `#FFFFFF` | `#1C2023` |
| Ink | `#20272B` | `#EDF1F2` |
| Muted | `#59666D` | `#AAB7BE` |
| Line | `#DCE1E4` | `#343C41` |
| Accent | `#205D72` | `#83C5D9` |
| Success | `#216D49` | `#8BD5AA` |
| Danger | `#B23936` | `#FF9994` |
| Warning | `#925B16` | `#E8BC75` |

Geist for interface text; IBM Plex Mono for code, timestamps and IDs. Spacing unit 4px; control radius 5px; body 13px/1.5, section 15px/1.4 semibold, heading 24px/1.3 semibold, metadata 11–12px. Desktop controls 32–36px; mobile touch targets at least 44×44px or equivalent spacing. Focus uses a visible 2px accent ring. State uses text plus semantic color; cancelled/skipped are neutral.

## Responsive behavior

Reference viewports: 1440×900 primary, 1280×800 compact, 1024×768 tablet landscape, 768×1024 tablet portrait, 390×844 and 360×800 mobile. Use 100dvh and min-height:0 for nested scrolling, safe-area insets, and no page-level horizontal overflow. Only intrinsically wide regions (code/log/graph/table) may scroll horizontally.

Mobile navigation exposes Overview/Runs/Queue/More, with a drawer for remaining resources. Mobile retains script editing/testing/publishing, workflow configuration (structured task-list alternative to graph), schedules, run actions and administration appropriate to permissions; it is not monitoring-only. Keep controls reachable with the virtual keyboard and fixed navigation must not cover content.

## Shared component contracts

Implement reusable Svelte components for AppShell, navigation, Button, Field, Select, Dialog, StatusText, ResourceTable/MobileResourceList, DAG/structured task view, Editor, LogViewer, ResourceMeter, VersionInspector, empty/loading/error states and confirmation flows. All controls must perform real actions or be clearly disabled with a reason. Keep async pending/error/success state visible and durable failures on screen, not toast-only.

Owner refinements supersede older frame styling:

- Dropdown indicator position is fixed and trailing padding balanced; it must not move with selected-text length.
- Active navigation is restrained, without an excessive accent rail/border treatment.
- DAG node dimensions remain stable when selected; metadata spacing is balanced.
- Remove redundant application footer/status material.
- Mobile buttons look proportional and compact while preserving accessible target size.
- Light/dark themes share component behavior and contrast.
- Task/run counts use correct singular and plural labels. Keep a task's primary name once; IDs are secondary metadata, visually truncated only with full-value access and copy support.
- Dropdown indicators use fixed placement and balanced trailing padding. Navigation, selected DAG nodes, icons, statuses, and metadata keep stable alignment at narrow widths.
- Avoid redundant explanatory text, repeated status material, and nested bordered cards that do not communicate a distinct grouping.
- Use the local SVG icon component as the single icon family. Icons inherit `currentColor`, use the shared 12/16/20/24px sizes and consistent stroke, do not shrink, and align optically with adjacent labels. Icon-only actions need accessible names and a usable hit area; avoid Unicode icon glyphs and one-off CSS drawings.
- Disclosure controls use a fixed SVG chevron centered with the label, balanced spacing, visible keyboard focus, and a clear expanded/collapsed label or state. Technical identifiers remain visually compact with a full-value disclosure and copy action.

## Interaction, accessibility, quality

Use semantic HTML, keyboard navigation, visible focus, dialog focus trap/return/Escape, labels/errors, screen-reader status updates, reduced-motion support and permission-aware actions. Target WCAG contrast of 4.5:1 normal text and 3:1 large text/non-text controls; test 200% zoom and long identifiers. Review keyboard-only and screen-reader flows.

Do not use blocking JavaScript browser dialogs for application workflows. Use native HTML `<dialog>` semantics where practical with action-specific title, affected resource, concise consequence, explicit cancel/confirm actions, pending duplicate-submit protection, error feedback, focus restoration, keyboard support, and accessible names/descriptions. Expose stable, ordinary DOM controls for browser automation. Use inline errors, banners, or non-blocking notifications for routine outcomes instead of modal alerts.

Authentication screens use the existing operational visual identity. Initial setup collects the one-time deployment token, administrator email, and password confirmation; sign-in uses the same shared field/button patterns. Never persist passwords or display setup/session credentials after submission.

Apply relevant Anti-Slop principles as a filter for generic UI/copy/code, not as the visual direction: the Doop handoff supplies Intervalis direction; automation cannot replace actual rendered review. Avoid dead buttons, invented demo data presented as real, generic gradients, repetitive cards, vague labels, and inaccessible states. Review at the six viewports in both themes and test working interactions. Reference: [anti-slop](https://github.com/miqdadbadjuber/anti-slop).

## Doop source

Canvas: [Intervalis Product UI/UX](https://doop.design/c/i_3fW3l3VM), 12 pages and 71 frames at inspection. Read-only handoff: `design-handoff` guideline, title “DESIGN.md | Implementation handoff,” marked provisional/audit gate open. It covers foundation, app shell, workflows, scripts, schedules, execution recovery, queue/runners, runtime/secrets, access/audit, settings, and responsive states. The interactive prototype is a navigation reference, not transaction evidence.
