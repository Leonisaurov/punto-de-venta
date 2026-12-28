# Phase 0C.5 — Initial encrypted storage boundary

Status: implementation candidate only; hosted qualification is pending. This package is authorized exclusively for synthetic-data tests. It is not connected to the HTTP server, user accounts, restaurant configuration, sales, orders, inventory, cash management, or other live application paths. Real-data use and production readiness remain explicitly false.

## Boundary and behavior

`internal/storage` uses the approved experimental direction, `github.com/ncruces/go-sqlite3` v0.39.1 with the first-party Adiantum VFS. It imports the driver's `database/sql` registration and Adiantum VFS registration; it does not import the isolated experiment module or its key-envelope/backup packages. The package lock, exact transitive module graph, and optional-parser exclusion must be verified by the bounded CI workflow before qualification is claimed.

- `Create(ctx, path, key)` accepts an injected nonzero 32-byte key, reserves a new path exclusively, and initializes an encrypted database. Existing database or sidecar paths are never replaced.
- `Open(ctx, path, key)` requires an existing regular, nonempty file and uses SQLite URI `mode=rw`; it never opens in create mode. It performs an actual schema read before migration so missing/wrong keys and unreadable files fail closed.
- `Store.Transaction` owns explicit transaction boundaries and rolls back callback failures; `Close` owns and closes the single-connection pool. `SchemaVersion` reports SQLite `user_version`.
- Schema version 1 is one atomic migration: it creates only a minimal `storage_metadata` table and sets `PRAGMA user_version`. There are no business-domain tables. Unsupported versions and failed migrations return sanitized sentinel errors and do not intentionally modify existing databases.
- The implementation leaves SQLite's driver defaults for journal and synchronization behavior unchanged. No WAL switch, weakened synchronous setting, benchmark, backup implementation, or production key custody is introduced here.

The SQLite DSN necessarily holds an encoded key in process memory while the database handle is active. The package does not log the DSN or key, but Go/runtime memory cleansing is not guaranteed. Keys in this slice are injected synthetic test values only; `age` envelopes, owner unlock, recovery UX, and safe key-file rotation are not integrated.

## Dependency and distribution gate

The exact linked package graph is emitted in the hosted CI job summaries for each target; module versions and the package-scoped `go-licenses` inventory are checked against committed files. The optional `github.com/ncruces/go-sqlite3-wasm/v6/parser` must remain absent. The pre-existing `Unknown` classification for mixed-provenance `go-sqlite3-wasm/v6` must remain visible; this slice does not claim complete source provenance, legal clearance, or binary-distribution readiness. See [`LICENSE_REVIEW.md`](../../experiments/sqlite-encryption/LICENSE_REVIEW.md) and [`STORAGE-FEASIBILITY.md`](STORAGE-FEASIBILITY.md).

Binary distribution remains blocked until source-level notice/provenance work for the exact linked package graph and final binary is resolved. Source integration and hosted synthetic runtime results, if they pass, do not remove that gate.

## Qualification plan and status

The focused tests use runtime-generated synthetic keys and records. They cover create/reopen, commit and rollback, persistence after closing and reopening a separate handle, wrong/missing keys, nonreplacement of existing files, rejection of plaintext-only and invalid existing files, unsupported versions, failed-migration rollback, repeated migration, and sentinel absence from the encrypted database and any present WAL/journal/SHM artifacts.

The CI workflow is bounded to standard `ubuntu-24.04` and `windows-2025` runners, Go 1.27.5, `CGO_ENABLED=0`, finite timeouts, one concurrency group, read-only repository permissions, and one-day lock/frontend artifacts. A single frontend job runs `npm ci`, Svelte/TypeScript checks and the Vite build, then shares the built assets with all Go test jobs. Windows amd64 and 386 jobs execute tests on hosted Windows; these results do not qualify physical Windows 10. The existing Go foundation workflow separately checks the embedded frontend, application regressions, Linux executable, and Windows cross-builds.

The lock/license bootstrap passed in Actions run `52243254302` on source candidate `adb0934215596bc724e09dee44b83af9e54927be`; it generated the root checksums, module-version list, and package-scoped inventory and found the optional parser absent in its Linux package graph. Run `52243706607` on lock candidate `25bc806b9dde00d184de754fe399f51c1143e47a` passed the lock/license job, but the Linux test job exposed a test-helper redeclaration/arity error and a homepage 404 because that first workflow version did not build/download frontend assets; hosted Windows amd64 and 386 stopped on `go mod tidy -diff` line-ending differences before tests. The separate Phase 0B workflow run `52243706637` passed frontend checks/build and failed only at Go compilation due to the same helper collision. The new frontend artifact job and `.gitattributes` address these CI setup defects; no Phase 0C.5 qualification result exists yet. Physical Windows 10, power-loss/storage-device durability, active-page authentication, cryptographic anti-rollback, production key custody, trusted TLS, permissions/audit integration, full notices/legal review, and real-data readiness remain unqualified or blocked. Adiantum does not authenticate active database pages or prevent rollback of a valid snapshot.

## Next gate

Commit the targeted helper rename, LF attributes and frontend artifact dependency, then execute the acceptance suite on that exact candidate SHA across Linux amd64 and hosted Windows amd64/386. Confirm the homepage route using the built frontend artifacts; if it still fails, diagnose that path with focused evidence. If all required jobs pass, the next smallest proposal is a separate synthetic-only integration of the already-qualified portable key-envelope and owner recovery lifecycle; it must not be connected to real restaurant data without the outstanding production gates and owner authorization.
