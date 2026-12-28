# Punto de Venta — engineering instructions

## Work in small, verifiable slices

This is an original restaurant point-of-sale project, not a clone. The user-facing language is Spanish. The authoritative requirements are in `docs/spec/punto-de-venta-especificacion-maestra.md` (revision 0.4); generated sections and their map are in `docs/spec/sections/` and `docs/spec/INDEX.md`. Read only the sections needed for the active task, and do not recursively dump the repository.

At the start of each session:

1. Inspect Git status, branch, existing changes, and applicable instructions; preserve existing work.
2. Read `docs/engineering/CHECKPOINT.md` and `DECISIONS.md`.
3. Read `docs/engineering/RESOURCE_POLICY.md` before workloads beyond inexpensive inspection.
4. Read the active phase card and only relevant specification sections. Always preserve cross-domain invariants in section 02.
5. Choose one small, testable slice; implement it, run admitted checks, record evidence, and update the checkpoint before advancing.

## Product constraints

- Go modular monolith, embedded SQLite, Svelte + TypeScript + Vite, and static assets embedded in the executable; no Electron, production Node runtime, microservices, paid services, or cloud dependency for restaurant operation.
- Windows 10 amd64 and 386 are required targets; Linux amd64 is the development baseline. Prefer CGO-free implementations, but encryption and architecture compatibility remain qualification gates. No homemade cryptography, silent plaintext fallback, or unsupported production-readiness claims.
- Preserve server authority, exact monetary units, atomic domain changes, durable events, idempotence, permission checks, immutable sale/correction history, safe migrations, and recovery. Do not drop inventory or post-sale invoicing requirements or pull future features into initial scope.
- Keep the UI original, accessible, and touch-first. Preferences never grant permissions. Real data requires qualified storage encryption and trusted local TLS; demo/test data must be fictitious and isolated.
- The first release does not issue or certify CFDI. Fiscal-request calculation depends on a confirmed profile, not an assumption based on customer type.

## Resource safety and evidence

Follow `docs/engineering/RESOURCE_POLICY.md`. TCR is a development aid, not a production dependency or hard memory limit. Do not weaken resource reserves or bypass failed containment. Prefer bounded GitHub Actions for substantial builds and platform qualification; do not use paid runners without authorization. Never use a developer's live desktop, browser profile, real data, or unrelated processes. Avoid privileged/global changes and heavy local emulators.

Keep `docs/engineering/CHECKPOINT.md`, `DECISIONS.md`, and `EVIDENCE.md` concise and current. Record exact changed files, commands, results, limitations, and the next smallest task. Distinguish implemented work from verified behavior. Do not mark a gate passed based on plans, partial checks, or emulation alone.

Do not perform destructive Git operations, overwrite existing work, publish private data, or publish to a protected branch. Make changes small and reviewable; do not scaffold unrelated modules.

## Standing owner authorization

For routine work in the canonical repository `Leonisaurov/punto-de-venta`, the owner has authorized Git status, log, diff, fetch and pull; local branch management; staging relevant project files; local commits; pushes to authorized branches including `develop`; and creating/monitoring GitHub Actions runs and correcting implementation failures. Engineering documentation and checkpoints may be published with these changes without repeated confirmation. This standing authorization does not permit destructive history rewriting, force-pushes, repository deletion or visibility changes, secret exposure, paid services, or modifications to unrelated repositories. Mandatory tool-level permission controls still apply.
