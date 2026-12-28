# Engineering evidence log

The Phase 0B Go demo and embedded Svelte web foundation passed exact-SHA hosted qualification. Production/platform gates remain open. Append only executed results; distinguish implementation from qualification. This public log omits personal paths, account-administrative information, and previous private Git history.

Entry template:
- Phase/slice:
- Git SHA and dirty state or exact source versions:
- Requirements / test case:
- Environment and command:
- Resource admission / TCR / cgroup or CI:
- Exit status and measured result:
- Evidence path or CI run URL:
- Result: PASS / FAIL / BLOCKED / SKIPPED (scope explicit)
- Limitations and next action:

## 2026-12-27 — Phase 0 / slice 0A

- TCR command-line and syntax checks passed in the initial handoff; runtime containment and cleanup were not exercised.
- The protected RAM reserve was not met, so no local build, dependency installation, or application test was run. Exact host measurements and paths are excluded from this public log.
- The new worktree has a clean single-commit `develop` history; no prior Git metadata or commits were imported.

## 2026-12-27 — Phase 0B source and migration

- Requirements: Go demo lifecycle, explicit demo mode, loopback-only HTTP, health/version endpoints, bounded server settings, graceful shutdown, and focused tests; master specification sections 02, 13, and 17.
- Implementation: copied the current source/documentation worktree without `.git` metadata. The CLI/server, handlers, tests, AGPL license, policies, revision 0.4 specification, generated sections, phase cards, and engineering guidance are present in the new worktree; the original worktree is untouched.
- Validation: no Go tests, compilation, server execution, TCR runtime probe, or graphical workload has run. The available local resource admission remains below policy; use remote CI for the candidate.
- Specification/license: `python3 tools/split-spec.py` and `python3 tools/split-spec.py --check` exited 0 after sanitization; 20 exact sections and front matter were generated and verified, master SHA-256 `8d1fa82ae975708314ff6425b386768a0a3dfe78104a1a34453b81de14de07a7`. The copied canonical GNU AGPL v3 text retains its previously verified SHA-256 `0d96a4ff68ad6d4b6f1f30f713b18d5184912ba8dd389f86aa7710db079abcb0`.
- Result: BLOCKED — content scan, source-completeness comparison, specification consistency, owner confirmation, staged review, and commit-metadata review passed; repository creation and exact-SHA Actions qualification remain pending.

## 2026-12-27 — CI approach

- Use one standard `ubuntu-24.04` hosted job with a finite timeout, controlled concurrency, read-only token permissions, pinned actions, focused Go tests, and Windows amd64/386 cross-builds.
- Do not use larger or paid runners, dependency caches, or artifact uploads. GitHub documents standard hosted runners as free for public repositories while retaining concurrency and workflow limits.
- No qualification result is claimed until the new public repository runs the workflow against the exact published candidate SHA.

## Previous remote CI attempt — no tests executed (2026-12-27)

- A prior hosted job stopped before any workflow step, so it produced no test or compilation result.
- This clean public history does not import the previous run record. Do not treat it as a pass or as a code-test failure.

## 2026-12-27 — Phase 0B implementation

- The demo CLI/server, explicit demo mode, loopback-only binding, `/healthz`, `/version`, bounded server settings, graceful shutdown, and focused tests are present in the copied worktree.
- Tests, compilation, and runtime behavior are not verified. Local Go workloads remain blocked by the resource reserve; the bounded remote workflow is the qualification path.
- SQLite storage, production TLS, encryption, Windows native validation, graphical tests, and all production-readiness gates remain open.

## 2026-12-27 — Open-source migration

- Requirements: `AGPL-3.0-only`, free official distribution and updates, permission for personal and commercial use under the license, voluntary commercial transparency, and accessible offline-capable UX-06.
- License: canonical GNU AGPL v3 text is preserved at `LICENSE`; its SHA-256 was verified in the prior worktree. No legal-text changes are intended.
- History: only the sanitized source and public-safe documentation are to be published; prior Git history, workflow records, and account-administrative details are excluded.
- Result: BLOCKED — owner confirmation is complete; repository creation and exact-SHA Actions results remain pending.

## 2026-12-27 — Migration admission and owner check

- Storage: source, Go/npm/pnpm cache paths, and temporary storage were checked for available bytes and inodes. The measured headroom admits the small source-only copy and Git metadata; local dependency installation and builds remain prohibited by the RAM reserve. Machine-specific measurements are omitted here.
- Completeness: the candidate has 57 files, matching the source file set. No paths are missing or extra, and every file outside the documented module, identity, sanitized specification, and engineering-record edits is byte-identical to the source worktree. No `.git` metadata was copied.
- Publication-safety scan: 57 text files scanned; no private-key, token, credential-literal, URL-userinfo, email, personal-path, stale repository/run ID, or account-billing match. No binary files or build-artifact suffixes were found. A final scan did find a vendor-specific network/router reference and a long numeric URL identifier in master §19 and generated section 19; values are omitted here and publication is blocked pending sanitization.
- Owner/repository check: the owner confirmed `Leonisaurov`; read-only GitHub lookup for `Leonisaurov/punto-de-venta` returned HTTP 404, while both previously identified repositories remain private. At that check the remote was absent; the clean local `develop` root commit was created afterward.
- Result: BLOCKED — the canonical owner is confirmed, the staged-content review passed, and the clean root commit is `dd39a57ef953c82f675fa739ce0b7eabd7e0f587`; final reference sanitization and re-audit are required. No remote repository has been created or pushed.
- Staged review: 57 new files; no ignored cache/artifact entries. `git diff --cached --check` exited 2 with warnings only for the 20 byte-exact generated sections’ terminal separator lines; `python3 tools/split-spec.py --check` passed, and the same whitespace check excluding generated sections exited 0.
- Workspace layout: the read-only development-tree checker exceeded 120 seconds without output and was terminated. No result is claimed and it was not retried; the candidate has local Git metadata on `develop` and the parent index lists it under the Go category.
- Commit metadata: `git show -s` verified the sole root commit author is `Leonisaurov` with an ID-based GitHub `noreply` address and the requested Junie co-author trailer. `git status --short --branch` is clean; no remotes or tags exist.

## 2026-12-27 — targeted publication-reference review

- Inspected the two cited entries in master specification §19 and generated section 19. They are public SAT legal documentation and a public WhatsApp FAQ; the long numeric URL path is a document locator, not a credential or account identifier.
- Related specification mentions of routers/modems describe generic future qualification, not a real installation, private network address, MAC address, serial number, or secret. No specification changes or regeneration were needed; public references and functional requirements are preserved.
- Classification: the prior scan findings were false positives for confidentiality. Public manufacturer/vendor names and public documentation identifiers are not sensitive absent installation-specific or personal data.
- Verification: `python3 tools/split-spec.py --check` in the candidate exited 0; all 20 exact sections and front matter match (master SHA-256 `8d1fa82ae975708314ff6425b386768a0a3dfe78104a1a34453b81de14de07a7`). A tracked-tree scan of 57 candidate files found no private-key, token, credential, email, personal-path, private IPv4, or MAC patterns and no binary files. The scoped `git diff --check HEAD -- . ':(exclude)docs/spec/sections/**'` exited 0; generated sections were not altered.
- Publication state at this review: the candidate remains a local single-root-commit `develop` history with no remote. The public repository is not yet created and no push or visibility change has occurred.

## 2026-12-27 — public publication and exact-SHA Phase 0B CI

- Repository: <https://github.com/Leonisaurov/punto-de-venta> is independently verified public; `develop` is the default branch. The two previous repositories remain private. No prior private Git history was transferred.
- Published candidate SHA: `82956cfd01d23e6838b7b233f2d09619f1a77c90`, the clean single-root initial commit on `develop`.
- CI: workflow `Go foundation`, run [52217475685](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52217475685), ran on standard `ubuntu-24.04` hosted infrastructure against that exact SHA and completed successfully in 1m02s. The `go test ./...` step passed; both `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build ./...` and `GOOS=windows GOARCH=386 CGO_ENABLED=0 go build ./...` passed. No account billing restriction blocked this public run; no paid runner or service was enabled.
- Result scope: this verifies the Go tests and cross-compilation only. It is not native Windows execution, Windows 386 runtime compatibility, Linux 386 qualification, frontend build, encryption/storage, trusted TLS, performance, graphical, or production-readiness evidence.
- Local constraints: no local Go build/test or dependency installation was performed; RAM admission remains below policy. The workspace layout checker timed out earlier and was not repeated. TCR runtime and isolated graphical qualification remain pending.
- Next smallest Phase 0B task: build a minimal Svelte/TypeScript/Vite shell, embed its static output in the Go executable, and add bounded CI coverage without adding a production Node runtime. Continue to keep all production security gates explicit.

## 2026-12-28 UTC — Phase 0B embedded frontend qualification

- Requirements: Phase card 0B; master specification §13 TECH-01/02 and §17. Master specification revision 0.4 and UX-06 were not changed.
- Lockfile bootstrap: run [52219757368](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52219757368) on source candidate `9d8ebf02c601f56e068e93e4dc3f43b5b81345d1` passed the bounded `frontend-lock` job and uploaded the generated npm lockfile; `qualify` was skipped because no lockfile was committed yet. The lockfile was committed before running `npm ci` qualification.
- Exact dependency versions: `@sveltejs/vite-plugin-svelte` 7.4.0; Svelte 5.63.0; `svelte-check` 4.8.1; TypeScript 6.0.3; Vite 8.4.2. CI runtime: Node 24.22.3 and npm 11.19.1. Final `npm ci` succeeded; `svelte-check` reported 0 errors and 0 warnings.
- Architecture: Svelte/TypeScript/Vite outputs `internal/webui/dist/site`, embedded by `internal/webui` using `//go:embed all:dist`. The Go HTTP mux retains distinct `GET /healthz` and `GET /version` routes and serves frontend files at `GET /`; the UI requests those local endpoints for its live service status and actual installed version. Runtime has no Node, source tree, external asset directory, frontend server, CDN or operational fake controls. This does not yet implement the OPS-01 desktop launcher, automatic browser opening, mDNS or installer.
- Candidate `073662b801140557dbc696e0e5881777b10fb8ee` passed run [52220155130](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52220155130) after correcting Svelte warnings; candidate `49d733fcb06b8732f9492669166cd2ac6f257da4` passed run [52220550300](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52220550300). The final accessibility adjustment removes redundant `aria-live` from `role="status"` while retaining `aria-atomic="true"`; commit `4b9de51e767d333718f3fcea63f386f9b641e452` passed all steps in run [52221077223](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52221077223) on standard `ubuntu-24.04`. Final `npm ci`, Svelte/TypeScript check, Vite build, `go test ./...`, Linux amd64 build, Windows amd64/386 cross-builds, isolated Linux runtime smoke test and size reporting all passed; `svelte-check` reported 0 errors and 0 warnings. Candidate `5f31c70f3f2662fbe50a725f884d9fe54c84444c` passed earlier run [52219878850](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52219878850), where two non-failing Svelte warnings were first observed.
- Runtime smoke: the Linux executable was copied and launched from a temporary directory with no frontend sources/assets and an empty `PATH` (no Node). The test retrieved embedded HTML, JavaScript and CSS with expected content types; validated health/version JSON, 404 for missing paths/assets, 405 for unsupported method, rejected production mode and a non-loopback bind, and exited cleanly after SIGTERM. This is Linux runtime evidence only; Windows was cross-compiled, not executed.
- Build sizes from final run `52221077223`: frontend static assets (uncompressed total) 44,043 bytes; Linux amd64 executable 10,048,296 bytes; Windows amd64 executable 10,189,824 bytes; Windows 386 executable 9,999,872 bytes. No performance claim is made from sizes.
- Result: PASS for this Phase 0B demo/web foundation only. No local Go tests/builds, npm installation, browser or graphical workload ran. The smoke did not disable host Internet; the interface uses root-relative local API/assets and has no external asset/CDN references. Native Windows/386 runtime, browser accessibility/layout, TCR, graphical, trusted TLS/network, SQLite encryption/key/recovery, durable storage and real-data readiness remain pending.
- Next smallest Phase 0C task: create a source-backed comparison matrix of maintained SQLite drivers and encryption/VFS providers, covering licenses, maintenance, Linux amd64/Windows amd64/386, CGO preference, key rejection, WAL/journal/temp persistence, encrypted backup/restore and absence of plaintext fixtures. Shortlist before adding a provider or implementing production storage.

## 2026-12-27 — Phase 0C.1 SQLite/encryption source review

- Scope: master specification §§12, 13 TECH-02/04, 14 OPS-05 and 18; source review only. Reviewed clean base `develop` SHA `6f58147934d30d6dad243020d08cd4e6c6ab1dcc`. No production code, provider dependency, schema, or master specification requirement changed.
- Sources: canonical upstream repositories, exact release/tag documentation, release histories, architecture matrices, SQLCipher's official security/license pages, and SQLite3MultipleCiphers' installation/VFS/cipher documentation. Reviewed tags: `modernc.org/sqlite` v1.63.0 (changelog dated 2026-11-22, tag commit `65d59984f4cd1416aad39e11a0d25c20e7f190b5`); `ncruces/go-sqlite3` v0.39.1 (tag commit `2059907b75dbb998210c6b5d89aa1b78b172507e`); SQLCipher Community v4.22.0 (December 2026, peeled tag commit `9c847bda1c2a24f1fdec634399529253163766fc`); SQLite3MultipleCiphers v2.8.0 (peeled tag commit `42f4aaa5d6a7b6a34a03dfb5fd9dd1560c6d96d7`); `mattn/go-sqlite3` v1.14.55 (tag commit `b6d58bda59ecdf82b18cb99f23cdc8ddbf9e870f`); `sjzar/go-sqlcipher` v0.0.6 (tag commit `ec73037db3051b9038d175ebb5fabae8fbea6af5`); `mutecomm/go-sqlcipher` v4.4.2 (tag commit `25f68adb9fb3bc95229bee7e3498a6ca2f3e752d`).
- Findings: `modernc.org/sqlite` v1.63.0 is CGO-free and includes Windows 386, but current upstream policy deprecates it with removal planned after 2027-01-12. `ncruces` is CGO-free with integrated Adiantum/XTS VFS; Windows 386 is expected, not CI-tested. Adiantum covers DB/WAL/rollback journal and temporary files with random temp keys, excludes super-journals, and does not provide page-level authentication. SQLCipher 4 provides per-page HMAC and main/WAL/journal encryption; temp storage must be forced to memory, encrypted-to-encrypted backup is supported, and the binding/build path is conditional on CGO. SQLite3MultipleCiphers 2.8.0 offers AEAD, but its source docs conflict on temporary-file/subjournal coverage and its Go binding is separate/unqualified.
- Classification: no candidate is yet evidenced as satisfying the full Linux amd64 + Windows amd64/386 + encryption + durability + encrypted backup/restore gate. `ncruces/go-sqlite3` v0.39.1 + Adiantum is the narrow CGO-free CI probe candidate only; no provider is selected for production.
- Retrieval / commands: read-only web searches and direct source fetches returned upstream excerpts; `git ls-remote` tag-ref lookups for candidate versions exited 0 and yielded the revisions recorded above. The sorted tag lookups for `sjzar` and `mutecomm` also exited 0. No code checkout occurred. Some `pkg.go.dev`, Go proxy, GitHub raw/API and vendor-page fetches returned HTTP 429/400 and were not treated as evidence; equivalent upstream docs/release sources are linked in `STORAGE-FEASIBILITY.md`.
- Verification: no `go test`, build, dependency install, benchmark, local TCR probe, or CI run was performed. No runtime, architecture, backup, wrong-key or cryptographic qualification is claimed.
- Resources: no substantial local process was launched; the prior local RAM admission remains below policy, and no new host measurement was taken. TCR runtime enforcement remains unqualified.
- Result: PASS for source triage only. The bounded isolated Phase 0C.2 CI reproducer and its results are recorded below; production integration remains blocked on owner review and unresolved security decisions.

## 2026-12-28 UTC — Phase 0C.2 isolated Adiantum qualification

- Scope: master specification §§12, 13 TECH-02/04, 14 OPS-05 and 18; isolated test module only. No production `go.mod`, imports, schema, application logic or business requirements changed. All records used synthetic data; keys were generated at runtime and never logged or placed in arguments.
- Exact candidate: `fd8c13e29da491306132a8446712762c7264694e`, published on `develop`, using `github.com/ncruces/go-sqlite3` v0.39.1 and first-party Adiantum VFS. Nested `go.mod`/`go.sum`, complete module graph and dependency license inventory are committed. Actions run [52227452292](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52227452292) verified `go mod tidy -diff`, `go mod verify` (`all modules verified`), and the license report against its reviewed inventory.
- Linux amd64: hosted `ubuntu-24.04`, Go 1.27.5, `CGO_ENABLED=0`; full `go test -mod=readonly -v ./...` passed. Passed encrypted creation, committed transaction/reopen, rollback, distinct concurrent connections, integrity check, wrong-key actual query plus artifact-hash preservation, WAL, rollback journal, online encrypted backup/restore, temporary-file scan, and the Linux-only interrupted-writer recovery test.
- Windows amd64: native hosted `windows-2025`, Go 1.27.5, `CGO_ENABLED=0`; storage suite passed, including online backup/restore and an observed nonempty temporary file with no sentinel. The Linux-specific process-interruption test was skipped by design. This is hosted Windows, not physical Windows 10 qualification.
- Windows 386: compiled the test executable with `GOOS=windows GOARCH=386 CGO_ENABLED=0`, then executed it on the hosted Windows x64 runner after confirming 32-bit compatibility files. The process reported `TEST_PROCESS GOOS=windows GOARCH=386`; storage suite passed, including temporary-file inspection. The Linux-only process-interruption test was skipped by design; this is not physical Windows 10 evidence.
- File confidentiality and backup: nonempty WAL and rollback-journal files were observed before closing their connections; a nonempty temporary SQLite file was observed in each platform's private fixture. The synthetic sentinel was absent from the main DB, WAL, journal, temp file, encrypted online backup, and restored DB. SQLite `Backup` wrote through an encrypted destination VFS using a second random key; `Restore` wrote a fresh encrypted database under a third key. Correct keys reopened and verified records plus `PRAGMA integrity_check`; an actual wrong-key query failed and before/after hashes preserved the database and sidecars.
- Process recovery: the Linux test forced an uncommitted page spill, confirmed a changed DB file and nonempty rollback journal, killed only its child writer, then reopened and verified rollback, integrity, journal removal, and byte-identical restoration. This demonstrates application-process interruption recovery only; no power-loss, storage-device, controller-cache or Windows crash-durability claim is made.
- Dependency licenses: `THIRD_PARTY_LICENSES.csv` reports MIT and BSD-3-Clause dependencies plus `Unknown` for the local module and mixed-provenance `go-sqlite3-wasm/v6`. The local module is covered by the repository AGPL-3.0-only license; the exact upstream wasm tag's MIT-0 license, translation provenance caveat and SQLite public-domain status are recorded in `experiments/sqlite-encryption/LICENSE_REVIEW.md`. No complete file-by-file audit of every generated supporting-library source is claimed.
- Result: PASS for the isolated functional, hosted runtime and compilation gates above—not a production provider decision or cryptographic security proof. Adiantum does not authenticate every page; plaintext-sentinel checks do not prove cryptographic strength. Malicious modification, rollback attacks, compromised unlocked processes, key custody/recovery, memory cleansing, production backup policy, physical Windows 10 behavior, authenticated integrity and power-loss durability remain unresolved. No local builds, Go tests or dependency installations were run because local resource admission remains restricted.
- Next action: owner review of the integrity tradeoff, license provenance note, key/recovery design and remaining platform/durability gates. Keep production storage architecture and dependencies unchanged pending that decision.
