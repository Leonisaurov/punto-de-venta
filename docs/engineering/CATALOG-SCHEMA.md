# Phase 1B.1/1C.2 — catalog schema and value contracts

Status: schema v1→v2 catalog foundation passed on candidate `10c856b0acd7b9678271057bfeb4a54b6b772884`; Phase 1C.2 schema v2→v3 identity migration passed on candidate `5ab672eeb20a02b992af94c7ef893a6a0208abc8` (storage run `52370127012`, application/build/smoke run `52370127069`). The current schema version is 3. No authentication, business HTTP endpoint, UI, or real-data path is added.

## Migration ownership

`internal/storage` remains the sole owner of SQLite `PRAGMA user_version` and the ordered migration chain. Version 1 remains the existing singleton `storage_metadata` table. Version 2 adds the catalog and transactional persistence tables through an atomic v1→v2 migration. Version 3 adds persistent actor/role/grant/override tables through an atomic v2→v3 migration; DDL and version update commit together or roll back together. Existing v1 metadata, catalog/history rows, key-custody, and backup data are not rewritten. A new empty database applies v0→v1→v2→v3; reopening v3 is idempotent and unsupported future versions fail closed. Migration failure does not replace the database.

## Catalog rows

`categories` contains a 128-bit opaque identifier encoded as 32 lowercase hexadecimal characters, a nonempty trimmed name, `is_active` constrained to 0/1, and a positive integer `version` starting at 1. `products` has the same identity/name/state/version contract plus a required category foreign key, exact `base_price_minor`, `currency_code`, and `currency_scale`. IDs are immutable after insertion. Category and product deletion is rejected; records are archived instead. Product/category references also use `ON DELETE RESTRICT`; archiving does not cascade to related rows.

## Persistent identity rows (schema v3)

`roles` stores stable 32-character lowercase-hex `role_id`, a nonempty trimmed descriptive `name` unique under SQLite `NOCASE`, and an enabled flag. Role names—including `owner` and `administrator`—are labels only. Role IDs cannot be updated or deleted; disabled roles remain durable. `actors` stores stable canonical `actor_id`, enabled state, and one required role assignment enforced by a foreign key. Actor IDs cannot be updated or deleted; disabled actors remain durable so audit identity is not silently discarded. Role assignment and enabled state may change.

`role_permission_grants` stores unique `(role_id, permission_id)` grants with a role foreign key. `actor_permission_overrides` stores unique `(actor_id, permission_id)` effects constrained to `allow` or `deny`; absence means inherit. Permission text must be nonempty, while the resolver rejects unknown identifiers and malformed persisted effects fail closed. Role grants and individual allows cannot establish `OwnerAuthority`. Historical `audit_records.actor_id` has intentionally not been given a foreign key: migration neither fabricates missing identities nor rewrites historical attribution.

Names are trimmed at the storage boundary. Active category names are unique globally; active product names are unique within a category. Both indexes use SQLite `NOCASE` (ASCII case-folding); archived rows are excluded, so their names may be reused. Names remain case-sensitive for non-ASCII characters because SQLite's built-in `NOCASE` only folds ASCII. No SKU, barcode, or product code is required. Product and category active state is independent; normal Phase 1B.2 product selectors require both rows active, while explicit historical reads may include archived records.

SQLite foreign-key enforcement is explicitly enabled and read back on the storage connection during open and before each `Store.Transaction`. The connection pool remains limited to one open connection. The relationship is thus enforced for every transaction supplied through the storage boundary, rather than relying on SQLite's default.

## Exact money

`internal/money` represents signed `int64` minor units together with an explicitly constructed three-uppercase-ASCII-letter currency code and scale 0–18. `internal/catalog.ValidateBasePrice` rejects invalid or negative amounts while permitting zero. Decimal parsing is string-based, rejects excess precision and overflow, and performs no binary floating-point conversion, rounding, or currency conversion. The scale bound keeps decimal-to-int64 conversion representable; it is not an allowed-currency list.

Each product row stores its amount's currency code and scale beside its integer value, so a later restaurant configuration change cannot silently reinterpret an existing integer. The Phase 1B.2 service requires the configured unit to match product creation and price-change inputs. A future configuration change that alters units must be an explicit, transactional reprice/reinterpret operation with audit and outbox records; the previous amount and unit must remain in the resulting history. The v3 schema does not yet include restaurant configuration, enforce cross-row currency uniformity, or implement that operation. `MXN`/scale 2 occurs only in synthetic fixtures, not as a schema default or permanent product restriction.

## Transactional persistence primitives

- `audit_records` stores an actor ID, action, entity reference, timestamp, and details text. Updates and deletes are rejected; its historical actor ID deliberately has no foreign key to `actors`, and no authentication is implied. The synthetic-only `internal/catalogservice` writes each successful mutation's actor, action, entity, timestamp, and previous/result snapshot in the same transaction.
- `outbox_events` stores a stable event ID, event/aggregate identity and version, timestamp, and payload. The event identity/payload cannot be changed or deleted; only `published_at` may be updated by future delivery code. The catalog service appends matching durable events but adds no broker, worker, queue, or event-sourcing framework.
- `idempotency_records` uses `(scope, idempotency_key)` as its primary key and stores a 32-byte request fingerprint, result text, and creation time. The catalog service scopes keys to the canonical actor within the installation database, authorizes before replay, returns identical original results, and rejects conflicting reuse. Retention remains unimplemented.
- Category/product `version` columns are positive integers initialized to 1. Catalog service mutations use expected-version predicates, increment atomically, and return a distinct stale-version conflict; versions at `MaxInt64` are not incremented.

The schema remains central and migration-owned by `internal/storage`. `internal/catalogservice` is the synthetic mutation boundary: it owns one `Store.Transaction` containing current persistent identity resolution, permission evaluation, idempotency, state/version reads, catalog mutation, audit/outbox, and saved command result. `internal/identity` reads through that caller-owned `*sql.Tx`; `internal/catalog` exposes transaction-scoped persistence functions but does not authorize callers. No event dispatch or external side effect belongs inside the transaction. See `CATALOG-SERVICE-CONTRACT.md` for command/error details and `AUTHORIZATION-CONTRACT.md` for trust limits.

## Qualification and limitations

Tests use actual encrypted SQLite files, temporary installations, and synthetic actors/data. Phase 1C.2 adds v2→v3 preservation, rollback, repeated open, constraints, persistent resolver and live service authorization tests; identity/grant rows are included in authenticated backup/restore snapshots. Existing Phase 1B.1 migration/constraint/money and Phase 1B.3 concurrency, restart/retry, rollback, cancellation/deadline, exact-money, and catalog/history backup/restore regressions remain in the hosted suite. Exact candidate and CI outcomes are recorded in `EVIDENCE.md` and `ACTOR-IDENTITY-PLAN.md`.

Phase 1C.2 adds persisted synthetic actor/role/permission resolution, not authentication or authenticated user identity. The conditional Adiantum threat model is unchanged: active pages still lack authenticated integrity and cryptographic anti-rollback. Production readiness, real-data authorization, binary distribution, physical Windows 10, physical power-loss durability, trusted TLS, production authentication/session security, and representative low-resource hardware remain unqualified or blocked.

No additional storage-only phase is intended. Phase 1C.2 completed its finite synthetic identity qualification; the next proposal is Phase 1C.3 credential/authentication foundation in [`CREDENTIAL-AUTH-PLAN.md`](CREDENTIAL-AUTH-PLAN.md). Schema v3 has no credential, session, or owner-binding tables; do not extend it until a separately reviewed migration is authorized.
