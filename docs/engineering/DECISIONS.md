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
- Limits: current GitHub documentation states standard hosted runners are free for public repositories but usage, concurrency and storage limits still apply: <https://docs.github.com/actions/using-jobs/choosing-the-runner-for-a-job> and <https://docs.github.com/actions/reference/limits>. No account-specific allowance is asserted.
- Decision: use standard `ubuntu-24.04` hosted jobs, finite 10/15-minute timeouts, one concurrency group that cancels superseded runs, read-only `contents` permission, and actions pinned to commit SHAs. The one-time lockfile bootstrap artifact is retained for one day; routine qualification uses `npm ci`, no dependency cache and no build artifacts. Go `1.27.5` tests and Linux/Windows builds run in CI; local builds/installs remain blocked by resource admission.
- Limitations: Windows results are cross-builds, not native runtime qualification; this job does not qualify encryption, TLS, UI, performance, or production readiness.
- Qualification evidence: public candidate `82956cfd01d23e6838b7b233f2d09619f1a77c90` passed `go test ./...` and Windows amd64/386 cross-builds in Actions run `52217475685` on a standard `ubuntu-24.04` hosted runner. See `docs/engineering/EVIDENCE.md`.
- Next action: the web shell is qualified under DEC-0B-EMBEDDED-WEB; continue with the smallest Phase 0C storage/encryption feasibility task.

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
- Next action: follow the Phase 0C storage/encryption candidate comparison recorded below; retain unresolved platform/security gates.

## DEC-PUBLIC-SAFETY — public-reference classification (2026-12-27)

- Status: RESOLVED; affected scope: public-history safety review of the master specification and generated references.
- Evidence: direct inspection found public SAT legal documentation and a public WhatsApp FAQ URL in master specification §19 and generated section 19. The numeric URL path is a public document identifier. Router/modem references in the qualification requirements are generic and do not identify an actual installation or expose a private address, device identifier, or secret.
- Decision: public manufacturer names, product references, official documentation URLs, and public document identifiers are not confidential by themselves. No master or generated-section change is warranted; retain these functional references and verify the generated files byte-exactly.
- Limits: actual customer/employee data, credentials, private keys, account billing identifiers, private installation network details, and personal identifying information remain sensitive and must not be published. At the time this review concluded, no visibility change or push had occurred.
- Next action: resolved by the later clean public publication; preserve this finding as historical evidence.

## DEC-0B-EMBEDDED-WEB — embedded Svelte foundation (2026-12-28 UTC)

- Status: QUALIFIED remotely for the Phase 0B slice; affected requirements: Phase card 0B, master specification §13 TECH-01/02 and §17. No restaurant domain functionality or production readiness is implied.
- Decision: keep one Go process and serve `internal/webui/dist/site` via `//go:embed all:dist` and the existing method-aware HTTP mux. Vite compiles static files; the executable serves them without Node.js, source files, a separate frontend server, an external asset directory or a CDN. `/healthz` and `/version` remain separate API routes, and only explicit loopback demo mode is available.
- Toolchain: `@sveltejs/vite-plugin-svelte` 7.4.0, Svelte 5.63.0, `svelte-check` 4.8.1, TypeScript 6.0.3 and Vite 8.4.2 are exact development dependencies in the committed npm lockfile; qualification used Node 24.22.3/npm 11.19.1. No SvelteKit, UI framework or runtime Node dependency was added.
- CI evidence: run [52219757368](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52219757368) generated the initial lockfile artifact (bootstrap job passed; qualification correctly skipped). Candidate `5f31c70f3f2662fbe50a725f884d9fe54c84444c` passed initial qualification in run [52219878850](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52219878850); warning cleanup candidate `073662b801140557dbc696e0e5881777b10fb8ee` passed run [52220155130](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52220155130), then candidate `49d733fcb06b8732f9492669166cd2ac6f257da4` passed run [52220550300](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52220550300). Final candidate `4b9de51e767d333718f3fcea63f386f9b641e452` passed all steps in run [52221077223](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52221077223); final Svelte/TypeScript check reported 0 errors and 0 warnings.
- Verification: `npm ci`, `npm run check`, `npm run build`, `go test ./...`, Linux amd64 build and Windows amd64/386 cross-builds passed. The bounded Linux smoke test ran the copied executable from an isolated temporary working directory with an empty `PATH`; it verified embedded HTML/JS/CSS, MIME types, `/healthz`, `/version`, unknown-resource 404, unsupported-method 405, rejection of production/non-loopback startup, and successful SIGTERM shutdown.
- Measurements from final run `52221077223`: uncompressed frontend assets 44,043 bytes; Linux amd64 executable 10,048,296 bytes; Windows amd64 cross-build 10,189,824 bytes; Windows 386 cross-build 9,999,872 bytes. These are build outputs, not performance or native-Windows evidence.
- Limits: CI did not run a browser or block host WAN access; the interface has no external asset/CDN dependency, but browser/graphical/accessibility testing remains pending. OPS-01 desktop launch, automatic browser opening, mDNS and installer behavior are not part of this demo. Native Windows runtime, Windows 386 runtime, storage encryption, recovery, trusted TLS, performance, TCR and production readiness remain unqualified. See `docs/engineering/EVIDENCE.md`.
- Next action: Phase 0C / 0C.1 — compare maintained SQLite and encryption/VFS candidates against license, maintenance, Linux/Windows amd64/386, CGO, key rejection, WAL/temp persistence, encrypted backup/restore and plaintext exposure before implementation.

## DEC-0C.1 — SQLite and encrypted persistence feasibility (2026-12-27)

- Status: OPEN; no provider selected. Scope: master specification §§12, 13 TECH-02/04, 14 OPS-05, and 18.
- Evidence: source-backed matrix and test plan in `docs/engineering/STORAGE-FEASIBILITY.md`; exact examined tags include `modernc.org/sqlite` v1.63.0, `ncruces/go-sqlite3` v0.39.1, SQLCipher Community v4.22.0, SQLite3MultipleCiphers v2.8.0, `mattn/go-sqlite3` v1.14.55, `sjzar/go-sqlcipher` v0.0.6, and `mutecomm/go-sqlcipher` v4.4.2.
- Finding: `ncruces` + Adiantum is the only shortlisted CGO-free experimental candidate, not a production decision. Linux amd64 and Windows amd64 appear in the driver test matrix; Windows 386 is only expected to work and not CI-tested. Adiantum provides file encryption but no page-level authenticated integrity, and backup/key/recovery behavior is not yet qualified.
- Alternatives: SQLCipher 4.22.0 offers page HMAC and documented WAL/journal coverage, but current Go wrappers are either stale or bundle SQLCipher 4.12.0, require CGO, and lack Windows amd64/386 qualification. SQLite3MultipleCiphers 2.8.0 offers authenticated schemes but has no upstream-maintained Go integration, and its temporary-file docs are inconsistent. `modernc.org/sqlite` alone is plaintext and its Windows 386 support is scheduled to end after 2027-01-12.
- Constraints: Windows 386 and encryption remain required. Do not freeze an obsolete driver to preserve 386, accept standard plaintext SQLite, use paid SEE, or approve CGO without the owner's explicit decision. Key recovery/key custody, crash durability and encrypted restore are still open.
- Next action: Phase 0C.2 experimental CI qualification is recorded in DEC-0C.2 and `STORAGE-FEASIBILITY.md`; keep production dependencies unchanged pending owner review of the remaining security and integration tradeoffs.

## DEC-0C.2 — Isolated encrypted SQLite qualification (2026-12-28 UTC)

- Status: QUALIFIED for the isolated experiment only; no production provider selected. Scope: master specification §§12, 13 TECH-02/04, 14 OPS-05, 18; Phase 0C.2. Production `go.mod`, imports, schema and business logic remain unchanged.
- Candidate: separate module `experiments/sqlite-encryption/`, pinned to `github.com/ncruces/go-sqlite3` v0.39.1 and first-party Adiantum VFS. `go.sum`, exact module graph and `go-licenses` report are committed; run `52227452292` passed `go mod tidy -diff`, `go mod verify` (“all modules verified”), and the source-reviewed license inventory check.
- Exact result: candidate commit `fd8c13e29da491306132a8446712762c7264694e` passed Actions run `52227452292` on standard `ubuntu-24.04` and `windows-2025` runners. Linux amd64 (`CGO_ENABLED=0`) passed the full suite including interrupted-writer recovery. Native hosted Windows amd64 passed all storage tests; the Linux-specific process-interruption test was skipped. Windows 386 (`CGO_ENABLED=0`) compiled and executed on the hosted Windows 64-bit runner with 32-bit compatibility; `TEST_PROCESS` reported `GOOS=windows GOARCH=386`, and the storage suite passed. This is not physical Windows 10 qualification.
- Functional and file evidence: synthetic runtime keys; committed transaction survived close/reopen; rollback worked; two distinct controlled connections read correctly; SQLite `integrity_check` returned `ok`; an actual wrong-key query failed after connection ping in `mode=rw` without changing the existing main/WAL/journal/SHM hashes. Online `Backup` wrote through an encrypted destination VFS with an independent key; `Restore` wrote a fresh encrypted destination with a third key. Correct keys reopened backup/restore; wrong-key backup read failed without mutation. Nonempty WAL, rollback journal, and temporary files were observed on all three hosted process targets; the sentinel was absent from main DB, WAL, journal, temp, backup, and restored artifacts.
- Recovery scope: Linux test spilled modified pages while a nonempty encrypted rollback journal existed, killed only the test-owned writer process, reopened the database, verified rollback plus integrity, journal removal, and byte-identical restored encrypted file. This is process-interruption/hot-journal evidence only—not physical power-loss, storage-controller, or device durability evidence.
- Limitations: Adiantum does not authenticate every page; sentinel absence is supporting evidence, not cryptographic proof. No claims are made against malicious modification, rollback attacks, or a compromised unlocked process. Key custody/recovery, memory cleansing, production backup policy, physical Windows 10 behavior, broader integrity guarantees, and complete provenance of every translated supporting-library source remain unqualified. The `go-licenses` `Unknown` row for `go-sqlite3-wasm/v6` was checked against its exact MIT-0 license and mixed-source README; see `experiments/sqlite-encryption/LICENSE_REVIEW.md` for the caveat and sources.
- Next action: owner review of whether Adiantum's confidentiality-only integrity properties, the license-provenance caveat, and remaining key/recovery/platform gates meet product requirements. Do not integrate the candidate or relax any gate without an explicit decision.

## DEC-0C.3 — Storage security and adoption readiness (2026-12-27)

- Status: PROPOSED; no production provider is accepted. Scope: master specification §12, §13 TECH-02/04, §14 OPS-05, §18; evidence and threat model in `docs/engineering/STORAGE-SECURITY.md`.
- Recommendation: option A, conditionally. Adiantum is suitable for the explicitly narrow threat of offline copying/theft of encrypted DB, WAL, rollback-journal, temporary-file, and backup artifacts when the key is unavailable. The hosted tests support this classification but are not a cryptographic proof. Do not claim authenticated page integrity, malicious-tamper detection, anti-rollback, or protection of an unlocked host.
- Owner decisions required: (1) accept that confidentiality-only threat model or require authenticated storage and thereby select option C for further research; (2) approve a distinct owner unlock credential and separately held offline recovery credential, including irrecoverable-loss behavior; (3) define whether restore freshness is a manual reconciliation policy or requires an external trusted monotonic witness; and (4) accept the unresolved parser source-revision and final-notice audit gate.
- Key proposal: random installation data and backup-authentication keys; Argon2id-derived key-encryption keys and a standardized authenticated key-protection format; independent offline recovery envelope; optional Windows DPAPI convenience must never replace portable recovery. This is conceptual only and does not specify or implement a custom cryptographic file format.
- Backup proposal: retain qualified SQLite online backup to an encrypted destination; authenticate the closed encrypted backup plus canonical manifest with a separate keyed MAC. A valid MAC detects modification but does not prevent replacement by an older valid backup; OPS-05 restore must protect current data and require explicit freshness/reconciliation checks.
- Blocking gates: key/recovery implementation and usability; complete package/file-level notices and resolution of the unpinned parser input; storage durability beyond process-kill recovery; authorized physical Windows 10 amd64/386 qualification; and low-end hardware performance/resource measurement. Preserve CGO=0 and Windows 386; no production code or dependency changes in this slice.
- Evidence: exact tagged-source review and design references in `STORAGE-SECURITY.md`; existing Phase 0C.2 candidate `fd8c13e29da491306132a8446712762c7264694e`, run `52227452292`, remains the only runtime qualification. This documentation slice ran no tests, builds, benchmarks, or CI.
- Next action: obtain the owner decisions above. If option A is accepted, perform a separately reviewed key-envelope/recovery and backup-authentication design/prototype in an isolated module before any production integration; if authenticated storage is required, investigate a maintained alternative without relaxing Windows 386, CGO, encryption, or portability constraints.
