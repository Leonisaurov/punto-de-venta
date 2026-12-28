# Phase 0C.5 — Initial encrypted storage boundary

Status: hosted synthetic-data qualification passed for exact candidate `6aed00c4375b698a5339e4cbf9d6b8a29b651ded` in run `52245255400`. This package is authorized exclusively for synthetic-data tests. It is not connected to the HTTP server, user accounts, restaurant configuration, sales, orders, inventory, cash management, or other live application paths. Real-data use and production readiness remain explicitly false.

## Boundary and behavior

`internal/storage` uses the approved experimental direction, `github.com/ncruces/go-sqlite3` v0.39.1 with the first-party Adiantum VFS. It imports the driver's `database/sql` registration and Adiantum VFS registration; it does not import the isolated experiment module or its key-envelope/backup packages. The bounded CI workflow verifies the package lock and license inventory, prints the per-target test-package graph, and rejects the optional parser; see `LICENSE_REVIEW.md` and `EVIDENCE.md` for the observed closure and retained `Unknown` classification.

- `Create(ctx, path, key)` accepts an injected nonzero 32-byte key, reserves a new path exclusively, and initializes an encrypted database. Existing database or sidecar paths are never replaced.
- `Open(ctx, path, key)` requires an existing regular, nonempty file and uses SQLite URI `mode=rw`; it never opens in create mode. It performs an actual schema read before migration so missing/wrong keys and unreadable files fail closed.
- `Store.Transaction` owns explicit transaction boundaries and rolls back callback failures; `Close` owns and closes the single-connection pool. `SchemaVersion` reports SQLite `user_version`.
- Schema version 1 is one atomic migration: it creates only a minimal `storage_metadata` table and sets `PRAGMA user_version`. There are no business-domain tables. Unsupported versions and failed migrations return sanitized sentinel errors and do not intentionally modify existing databases.
- The implementation leaves SQLite's driver defaults for journal and synchronization behavior unchanged. No WAL switch, weakened synchronous setting, benchmark, backup implementation, or production key custody is introduced here.

The SQLite DSN necessarily holds an encoded key in process memory while the database handle is active. The package does not log the DSN or key, but Go/runtime memory cleansing is not guaranteed. Keys in this slice are injected synthetic test values only; `age` envelopes, owner unlock, recovery UX, and safe key-file rotation are not integrated.

## Dependency and distribution gate

The exact linked package graph is emitted in the hosted CI job summaries for each target; module versions and the package-scoped `go-licenses` inventory are checked against committed files. The optional `github.com/ncruces/go-sqlite3-wasm/v6/parser` must remain absent. The pre-existing `Unknown` classification for mixed-provenance `go-sqlite3-wasm/v6` must remain visible; this slice does not claim complete source provenance, legal clearance, or binary-distribution readiness. See [`LICENSE_REVIEW.md`](../../experiments/sqlite-encryption/LICENSE_REVIEW.md) and [`STORAGE-FEASIBILITY.md`](STORAGE-FEASIBILITY.md).

Binary distribution remains blocked until source-level notice/provenance work for the exact linked package graph and final binary is resolved. Passing source integration and hosted synthetic runtime tests do not remove that gate.

## Qualification plan and status

The focused tests use runtime-generated synthetic keys and records. They cover create/reopen, commit and rollback, persistence after closing and reopening a separate handle, wrong/missing keys, nonreplacement of existing files, rejection of plaintext-only and invalid existing files, unsupported versions, failed-migration rollback, repeated migration, and sentinel absence from the encrypted database and any present WAL/journal/SHM artifacts.

The CI workflow is bounded to standard `ubuntu-24.04` and `windows-2025` runners, Go 1.27.5, `CGO_ENABLED=0`, finite timeouts, one concurrency group, read-only repository permissions, and one-day lock/frontend artifacts. A single frontend job runs `npm ci`, Svelte/TypeScript checks and the Vite build, then shares the built assets with all Go test jobs. Windows amd64 and 386 jobs execute tests on hosted Windows; these results do not qualify physical Windows 10. The existing Go foundation workflow separately checks the embedded frontend, application regressions, Linux executable, and Windows cross-builds.

The lock/license bootstrap passed in Actions run `52243254302` on source candidate `adb0934215596bc724e09dee44b83af9e54927be`; it generated the root checksums, module-version list, and package-scoped inventory and found the optional parser absent in its Linux package graph. Run `52243706607` on lock candidate `25bc806b9dde00d184de754fe399f51c1143e47a` exposed a test-helper collision, missing frontend assets in the new workflow, and Windows line-ending differences; the follow-up fixed these issues. Final candidate `6aed00c4375b698a5339e4cbf9d6b8a29b651ded` passed run `52245255400`: lock/license verification, frontend checks/build, full Go tests, and Linux amd64 plus hosted Windows amd64/386 execution with `CGO_ENABLED=0`. Process logs confirmed all three `GOOS/GOARCH` values. The existing Phase 0B build/smoke workflow passed run `52245255303`; the Phase 0C.2 experiment workflow passed run `52245255266`. Physical Windows 10, power-loss/storage-device durability, active-page authentication, cryptographic anti-rollback, production key custody, trusted TLS, permissions/audit integration, full notices/legal review, and real-data readiness remain unqualified or blocked. Adiantum does not authenticate active database pages or prevent rollback of a valid snapshot.

## Next gate

The next step is Phase 0C.6's bounded hosted qualification of the portable key-custody integration below. If it passes, the next smallest slice is synthetic-only integration of the already-qualified authenticated backup/restore code; do not connect either boundary to live operations or real-data paths.

## Phase 0C.6 — portable key custody source integration

Status: implementation and tests are present locally; hosted dependency bootstrap and Linux/Windows qualification are pending. This does not authorize real data, production readiness, HTTP key operations, business persistence, or binary distribution.

`internal/keyenvelope` reuses the already-qualified Phase 0C.4 `age` v1.4.0 design and version-1 fixed-size key bundle; production code does not import the nested experimental module. The main module adds only the direct `filippo.io/age` dependency. The bundle contains random installation identity, database key, and the independent backup-authentication key, but no employee password, PIN, session, or TLS secret. The envelope retains the fixed scrypt work factor 16 (approximately 64 MiB), maximum accepted factor 16, 64 KiB input bound, and version rejection. No custom cryptographic primitive or encryption container was introduced.

`internal/keycustody.Vault` provides explicit locked/unlocked states and these synthetic-only lifecycle operations:

- `Initialize` exclusively creates a new installation directory, encrypted database through `storage.Create`, owner envelope, and independent recovery envelope; it returns the recovery credential once. Existing directories are never adopted or regenerated.
- `Open` returns a locked manager without creating files. `UnlockOwner` authenticates the existing owner envelope and opens the existing database through `storage.Open`; a missing, wrong-key, or mismatched database leaves the manager locked and does not recreate storage.
- `ChangePassphrase` verifies the current envelope and wraps the same key bundle under the new passphrase, without rewriting the database or independent recovery envelope.
- `Recover` uses the independent recovery credential to open the existing database before establishing a replacement owner envelope. It can explicitly recreate a missing or malformed owner envelope, but never creates/replaces the database or repairs recovery material.
- `Lock`/`Close` close the owned store and clear the package's key arrays; Go/runtime/OS memory erasure is not guaranteed. `WithStore` serializes access and callers must not retain its handle.

The installation directory is created with mode `0700` where supported and envelope files with `0600`; envelope creation uses exclusive file creation, complete writes, file sync, and close. A process-interrupted initialization may leave partial files: another `Initialize` refuses the existing directory rather than rotating keys, and no completeness or recovery is inferred from filenames alone. Owner-envelope changes write and sync a same-directory temporary file, then use Linux `rename` or Windows `ReplaceFileW`; on operation failure the existing recovery path remains available. Parent-directory metadata durability and physical power-loss behavior are not qualified, and this code makes no atomicity or power-loss durability claim. Unsupported platforms fail envelope replacement rather than removing the previous file first.

Synthetic tests cover initialization, actual encrypted database creation/reopen, passphrase change with byte-identical database and recovery envelope, fresh-directory portable recovery of the same record, explicit lifecycle, incorrect credentials, missing/corrupt/unsupported envelopes, missing or mismatched databases, repeated/partial initialization, failed update preservation, and absence of raw keys/recovery secrets/plaintext sentinels in covered files. The hosted run must additionally execute the existing storage and application suites, verify the expanded package/license closure (with parser absent and wasm provenance still `Unknown`), confirm process architecture, and run with `CGO_ENABLED=0` on Linux amd64, hosted Windows amd64 and hosted Windows 386. These checks have not yet run for this source candidate.

Remaining gates are production credential/recovery UX and recovery-kit verification, complete source notices/provenance and binary distribution, physical Windows 10, physical power-loss durability, low-resource hardware, TLS, authorization/audit integration, authenticated active-page integrity, anti-rollback, and real-data readiness. Adiantum remains limited to the owner-approved confidentiality-focused at-rest threat model.
