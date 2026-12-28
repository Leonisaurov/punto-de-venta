# Phase 1B.1 — catalog schema and value contracts

Status: qualified for synthetic-only schema/value primitives on candidate `10c856b0acd7b9678271057bfeb4a54b6b772884` (storage run `52266374442`; application/build/smoke run `52266374336`). This adds no catalog mutation commands, authentication, business HTTP endpoints, UI, or real-data path.

## Migration ownership

`internal/storage` remains the sole owner of SQLite `PRAGMA user_version` and the ordered migration chain. Version 1 remains the existing singleton `storage_metadata` table. Version 2 is added as an atomic migration from v1; all new DDL and the `user_version` update commit together or roll back together. The existing v1 metadata and other user records are not rewritten. A new empty database applies v0→v1 and then v1→v2; reopening v2 is idempotent, and unsupported future versions fail closed. Migration failure does not replace the database.

## Catalog rows

`categories` contains a 128-bit opaque identifier encoded as 32 lowercase hexadecimal characters, a nonempty trimmed name, `is_active` constrained to 0/1, and a positive integer `version` starting at 1. `products` has the same identity/name/state/version contract plus a required category foreign key, exact `base_price_minor`, `currency_code`, and `currency_scale`. IDs are immutable after insertion. Category and product deletion is rejected; records are archived instead. Product/category references also use `ON DELETE RESTRICT`; archiving does not cascade to related rows.

Names are trimmed at the storage boundary. Active category names are unique globally; active product names are unique within a category. Both indexes use SQLite `NOCASE` (ASCII case-folding); archived rows are excluded, so their names may be reused. Names remain case-sensitive for non-ASCII characters because SQLite's built-in `NOCASE` only folds ASCII. No SKU, barcode, or product code is required. Product and category active state is independent; future selectors must account for both states, and no catalog command exists in this slice.

SQLite foreign-key enforcement is explicitly enabled and read back on the storage connection during open and before each `Store.Transaction`. The connection pool remains limited to one open connection. The relationship is thus enforced for every transaction supplied through the storage boundary, rather than relying on SQLite's default.

## Exact money

`internal/money` represents signed `int64` minor units together with an explicitly constructed three-uppercase-ASCII-letter currency code and scale 0–18. `internal/catalog.ValidateBasePrice` rejects invalid or negative amounts while permitting zero. Decimal parsing is string-based, rejects excess precision and overflow, and performs no binary floating-point conversion, rounding, or currency conversion. The scale bound keeps decimal-to-int64 conversion representable; it is not an allowed-currency list.

Each product row stores its amount's currency code and scale beside its integer value, so a later restaurant configuration change cannot silently reinterpret an existing integer. Future catalog services must require a consistent configured unit for prices in active operations. A configuration change that alters units must be an explicit, transactional reprice/reinterpret operation with audit and outbox records; the previous amount and unit must remain in the resulting history. The v2 schema does not yet include restaurant configuration, enforce cross-row currency uniformity, or implement that operation. `MXN`/scale 2 occurs only in synthetic fixtures, not as a schema default or permanent product restriction.

## Transactional persistence primitives

- `audit_records` stores an actor ID, action, entity reference, timestamp, and details text. Updates and deletes are rejected; there is no actor table, fabricated owner, authentication, or writer service in this slice. Future authorized services must append audit records in the same transaction as the domain mutation.
- `outbox_events` stores a stable event ID, event/aggregate identity and version, timestamp, and payload. The event identity/payload cannot be changed or deleted; only `published_at` may be updated by future delivery code. No broker, worker, queue, or event-sourcing framework is added.
- `idempotency_records` uses `(scope, idempotency_key)` as its primary key and stores a 32-byte request fingerprint, result text, and creation time. Duplicate keys are rejected by SQLite. Retry interpretation and retention remain service-level policies.
- Category/product `version` columns are positive integers initialized to 1. Future command transactions must update with an expected-version predicate, increment the version atomically, and treat zero affected rows as a stale-version conflict.

These are schema primitives, not mutation APIs. The future application service owns a single `Store.Transaction` containing permission-relevant reads, idempotency checks, domain writes, and required audit/outbox writes. No event dispatch or external side effect belongs inside the database transaction.

## Qualification and limitations

Tests use actual encrypted SQLite files and deterministic synthetic records. They cover v1 preservation, atomic v2 migration/rollback, repeated open, unsupported versions, constraints, foreign-key enforcement, optimistic version predicates, exact money boundaries, and shared rollback of catalog/audit/outbox/idempotency rows. Existing key-custody, authenticated backup/restore, application, and frontend tests passed as regression gates. Exact run outcomes and the test-only red baseline are recorded in `EVIDENCE.md`.

This phase does not change the conditional Adiantum threat model: active pages still lack authenticated integrity and cryptographic anti-rollback. Production readiness, real-data authorization, binary distribution, physical Windows 10, physical power-loss durability, trusted TLS, authorization/actor implementation, and representative low-resource hardware remain unqualified or blocked.

No additional storage-only phase is intended. After this foundation passes its hosted matrix, the next slice is Phase 1C.1, the server-side actor and permission boundary; catalog mutation commands remain deferred until that boundary exists.
