# Phase 1B.1 — catalog schema and value contracts

Status: schema/value primitives were qualified for synthetic use on candidate `10c856b0acd7b9678271057bfeb4a54b6b772884` (storage run `52266374442`; application/build/smoke run `52266374336`). Phase 1B.2's service candidate `43c3bbd684e543a8368c526d3a2c5863fc5c711f` and Phase 1B.3 candidate `a14037271e975e4b8a51b397263cdbcda2ee18bb` passed hosted qualification; schema version remains 2. No authentication, business HTTP endpoint, UI, or real-data path is added.

## Migration ownership

`internal/storage` remains the sole owner of SQLite `PRAGMA user_version` and the ordered migration chain. Version 1 remains the existing singleton `storage_metadata` table. Version 2 is added as an atomic migration from v1; all new DDL and the `user_version` update commit together or roll back together. The existing v1 metadata and other user records are not rewritten. A new empty database applies v0→v1 and then v1→v2; reopening v2 is idempotent, and unsupported future versions fail closed. Migration failure does not replace the database.

## Catalog rows

`categories` contains a 128-bit opaque identifier encoded as 32 lowercase hexadecimal characters, a nonempty trimmed name, `is_active` constrained to 0/1, and a positive integer `version` starting at 1. `products` has the same identity/name/state/version contract plus a required category foreign key, exact `base_price_minor`, `currency_code`, and `currency_scale`. IDs are immutable after insertion. Category and product deletion is rejected; records are archived instead. Product/category references also use `ON DELETE RESTRICT`; archiving does not cascade to related rows.

Names are trimmed at the storage boundary. Active category names are unique globally; active product names are unique within a category. Both indexes use SQLite `NOCASE` (ASCII case-folding); archived rows are excluded, so their names may be reused. Names remain case-sensitive for non-ASCII characters because SQLite's built-in `NOCASE` only folds ASCII. No SKU, barcode, or product code is required. Product and category active state is independent; normal Phase 1B.2 product selectors require both rows active, while explicit historical reads may include archived records.

SQLite foreign-key enforcement is explicitly enabled and read back on the storage connection during open and before each `Store.Transaction`. The connection pool remains limited to one open connection. The relationship is thus enforced for every transaction supplied through the storage boundary, rather than relying on SQLite's default.

## Exact money

`internal/money` represents signed `int64` minor units together with an explicitly constructed three-uppercase-ASCII-letter currency code and scale 0–18. `internal/catalog.ValidateBasePrice` rejects invalid or negative amounts while permitting zero. Decimal parsing is string-based, rejects excess precision and overflow, and performs no binary floating-point conversion, rounding, or currency conversion. The scale bound keeps decimal-to-int64 conversion representable; it is not an allowed-currency list.

Each product row stores its amount's currency code and scale beside its integer value, so a later restaurant configuration change cannot silently reinterpret an existing integer. The Phase 1B.2 service requires the configured unit to match product creation and price-change inputs. A future configuration change that alters units must be an explicit, transactional reprice/reinterpret operation with audit and outbox records; the previous amount and unit must remain in the resulting history. The v2 schema does not yet include restaurant configuration, enforce cross-row currency uniformity, or implement that operation. `MXN`/scale 2 occurs only in synthetic fixtures, not as a schema default or permanent product restriction.

## Transactional persistence primitives

- `audit_records` stores an actor ID, action, entity reference, timestamp, and details text. Updates and deletes are rejected; there is no actor table or authentication. The synthetic-only `internal/catalogservice` writes each successful mutation's actor, action, entity, timestamp, and previous/result snapshot in the same transaction.
- `outbox_events` stores a stable event ID, event/aggregate identity and version, timestamp, and payload. The event identity/payload cannot be changed or deleted; only `published_at` may be updated by future delivery code. The catalog service appends matching durable events but adds no broker, worker, queue, or event-sourcing framework.
- `idempotency_records` uses `(scope, idempotency_key)` as its primary key and stores a 32-byte request fingerprint, result text, and creation time. The catalog service scopes keys to the canonical actor within the installation database, authorizes before replay, returns identical original results, and rejects conflicting reuse. Retention remains unimplemented.
- Category/product `version` columns are positive integers initialized to 1. Catalog service mutations use expected-version predicates, increment atomically, and return a distinct stale-version conflict; versions at `MaxInt64` are not incremented.

The schema remains central and migration-owned by `internal/storage`. Phase 1B.2's `internal/catalogservice` is the only implemented mutation boundary: it owns one `Store.Transaction` containing permission evaluation, idempotency, state/version reads, catalog mutation, audit/outbox, and saved command result. `internal/catalog` exposes transaction-scoped persistence functions but does not authorize callers. No event dispatch or external side effect belongs inside the transaction. See `CATALOG-SERVICE-CONTRACT.md` for command/error details and the unresolved actor-resolution boundary.

## Qualification and limitations

Tests use actual encrypted SQLite files, temporary installations, and synthetic principals/data. In addition to the Phase 1B.1 migration/constraint/money and Phase 1B.2 service tests, Phase 1B.3 covers concurrent idempotent requests and optimistic updates, restart/retry without a service cache, audit/idempotency/update rollback, context cancellation/deadlines, and catalog plus durable-history backup/restore preservation. Exact candidate and CI outcomes are recorded in `EVIDENCE.md` and `CATALOG-SERVICE-CONTRACT.md`.

Phase 1B.2 adds only a synthetic service-level authorization boundary; it does not add authentication, persisted identity/policy resolution, or a live caller. The conditional Adiantum threat model is unchanged: active pages still lack authenticated integrity and cryptographic anti-rollback. Production readiness, real-data authorization, binary distribution, physical Windows 10, physical power-loss durability, trusted TLS, and representative low-resource hardware remain unqualified or blocked.

No additional storage-only phase is intended. Phase 1B.3 completed its finite catalog qualification. The proposed next slice is Phase 1C.2 — persistent actor identity and permission resolution; see [`ACTOR-IDENTITY-PLAN.md`](ACTOR-IDENTITY-PLAN.md). Schema v2 remains unchanged until that work is authorized and implemented.
