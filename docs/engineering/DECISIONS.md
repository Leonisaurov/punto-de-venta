# Decision ledger

Source: master specification revision 0.4. No production feature or platform gate is qualified by the current demo implementation.

Agreed: Go modular monolith, embedded SQLite, Svelte/TypeScript/Vite, local-first operation, Windows 10 amd64 and 386 targets, Linux development, low resource use, original accessible UX, encrypted persistence, recoverable backups, authorization, audit history, and exact monetary arithmetic. The master specification is authoritative.

Open: database driver and encryption compatibility (386/CGO), key unlock/recovery, SSE vs. WebSocket, trusted TLS/mDNS, printer/hardware/browser versions, release signing, configuration format, and fiscal-profile validation. See master specification §18. Do not silently relax a required gate or assume an unconfirmed fiscal profile.

For each later decision append one compact entry:
- ID, date, status (PROPOSED / ACCEPTED / BLOCKED / QUALIFIED), affected requirement IDs and source section
- alternatives, rationale, supporting evidence path/command/commit
- constraints, limitations, user approval if needed, next action


## DEC-0B-CI — bounded GitHub Actions for the new project (2026-12-27)

- Status: ACCEPTED; affected scope: Phase 0B Go foundation and `RESOURCE_POLICY.md` §§1–2, 5.
- Evidence: the owner confirmed `Leonisaurov` as the canonical account. A read-only check returned 404 for `Leonisaurov/punto-de-venta`; the two previously identified repositories remain private.
- Limits: current GitHub documentation states standard hosted runners are free and unlimited for public repositories, hosted jobs are capped at 6 hours, standard concurrency is plan-dependent (20 jobs on Free), and storage limits vary: <https://docs.github.com/actions/using-jobs/choosing-the-runner-for-a-job> and <https://docs.github.com/actions/reference/limits>. This workflow uses a 10-minute timeout, one concurrency group, and no cache/artifacts; no account-specific allowance is asserted.
- Decision: use one `ubuntu-24.04` standard job per run, 10-minute timeout, one concurrency group that cancels superseded runs, read-only `GITHUB_TOKEN`, pinned actions, and Go `1.27.5`. Run focused tests plus Windows amd64/386 cross-builds; no larger/self-hosted runners, artifact uploads or dependency cache. Local builds/installs remain blocked by resource admission.
- Limitations: Windows results are cross-builds, not native runtime qualification; this job does not qualify encryption, TLS, UI, performance, or production readiness.
- Qualification evidence: public candidate `82956cfd01d23e6838b7b233f2d09619f1a77c90` passed `go test ./...` and Windows amd64/386 cross-builds in Actions run `52217475685` on a standard `ubuntu-24.04` hosted runner. See `docs/engineering/EVIDENCE.md`.
- Next action: continue Phase 0B with the minimal Svelte/TypeScript/Vite shell embedded in the Go executable and a bounded CI build; do not perform local dependency installation while resource admission is denied.

## Previous remote CI attempt — no tests executed (2026-12-27)

- A prior hosted job stopped before any workflow step, so it produced no test or compilation result.
- This clean public history does not import the previous run record. Do not treat it as a pass or as a code-test failure.

## DEC-OPEN-SOURCE — License and distribution policy (2026-12-27)

- Status: ACCEPTED; scope: official project distribution, licensing, contribution policy, commercial transparency and project identity.
- Decision: the project uses GNU AGPL version 3 only (`AGPL-3.0-only`). Official distribution and updates are free; personal and commercial use are permitted under the license; no mandatory subscriptions, external accounts, commercial services, or upstream contributions are introduced. The canonical public repository is `Leonisaurov/punto-de-venta`.
- Commercial transparency: independent providers may charge for independently provided services. Clear pricing, attribution and identification of modified distributions are voluntary recommendations, not additional AGPL conditions.
- Evidence: canonical license text from `https://www.gnu.org/licenses/agpl-3.0.txt`; `LICENSE`, `README.md`, `COMMERCIAL-POLICY.md`, `CONTRIBUTING.md`, `TRADEMARK.md` and `SECURITY.md` in the local worktree.
- Limitations: the new public history must not include the earlier private Git history or its administrative records. Release signing remains open in master specification §18.
- Next action: create the canonical public repository after the final availability check; then record the public repository state and actual CI evidence.

## DEC-CANONICAL-REPO — clean public repository (2026-12-27)

- Status: ACCEPTED; affected scope: module/URL identity and clean-history publication.
- Evidence: the owner confirmed `Leonisaurov`; the candidate path returned HTTP 404 before creation. After publication, GitHub reports `Leonisaurov/punto-de-venta` public with default branch `develop`; the two earlier repositories remain private.
- Decision: use `Leonisaurov/punto-de-venta` as the canonical public project. The local module, imports, and official links match this target. Do not import any prior `.git` metadata or history.
- Result: the single-root clean history was published at `82956cfd01d23e6838b7b233f2d09619f1a77c90`; exact-SHA Actions run `52217475685` passed. No private history was transferred.
- Next action: proceed with the remaining Phase 0B web shell slice; retain the unresolved platform/security gates.

## DEC-PUBLIC-SAFETY — public-reference classification (2026-12-27)

- Status: RESOLVED; affected scope: public-history safety review of the master specification and generated references.
- Evidence: direct inspection found public SAT legal documentation and a public WhatsApp FAQ URL in master specification §19 and generated section 19. The numeric URL path is a public document identifier. Router/modem references in the qualification requirements are generic and do not identify an actual installation or expose a private address, device identifier, or secret.
- Decision: public manufacturer names, product references, official documentation URLs, and public document identifiers are not confidential by themselves. No master or generated-section change is warranted; retain these functional references and verify the generated files byte-exactly.
- Limits: actual customer/employee data, credentials, private keys, account billing identifiers, private installation network details, and personal identifying information remain sensitive and must not be published. At the time this review concluded, no visibility change or push had occurred.
- Next action: finish the tracked-tree audit, amend the unpublished local root commit, then create and publish the authorized public repository and run exact-SHA CI.
