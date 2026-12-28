# Phase 1B.2/1B.3 — synthetic catalog service contract

Status: Phase 1B.2 candidate `43c3bbd684e543a8368c526d3a2c5863fc5c711f` and Phase 1B.3 candidate `a14037271e975e4b8a51b397263cdbcda2ee18bb` passed their exact-SHA hosted qualification. This contract covers synthetic data only. It does not authorize real data, production readiness, HTTP business endpoints, or binary distribution.

## Responsibilities and public operations

`internal/catalogservice` is the application-service boundary for category and product reads and mutations. It coordinates the immutable authorization policy/principal inputs, a single `storage.Store.Transaction`, `internal/catalog` persistence functions, exact money validation, idempotency, audit, and outbox writes. It does not own or close the `Store`, retain a transaction, open a Vault, or perform external effects.

`internal/catalog` owns opaque IDs, name/base-price validation, row mapping, and transaction-scoped SQL operations. Those persistence functions do not authorize callers; mutations must be invoked through the service. `internal/authorization` owns policy evaluation and remains independent of SQL. `internal/money` owns integer minor-unit values and explicit currency/scale.

| Operation | Permission | Contract |
| --- | --- | --- |
| Create category | `catalog.create` | Trim and validate the name; start active at version 1. |
| Get/list categories | `catalog.read` | Deterministic order; archived rows require `IncludeArchived`. |
| Update category | `catalog.edit` | Change name with the expected version; increment once. |
| Archive category | `catalog.archive` | Mark inactive; preserve row and related products. |
| Create product | `catalog.create` | Validate active category and configured exact price; initial price is included in create permission. |
| Get/list products | `catalog.read` | Normal selectors hide archived products and products in archived categories; explicit historical reads include them. |
| Update product | `catalog.edit` | Change name/category only; price is preserved. An active product cannot be reassigned to an archived category. |
| Modify product price | `catalog.price.modify` | Change exact amount/code/scale independently of ordinary edit permission. |
| Archive product | `catalog.archive` | Mark inactive without deletion. |

Name uniqueness follows schema v2: active categories globally and active products within a category, using SQLite `NOCASE` (ASCII case folding); archived names can be reused. No SKU or barcode is required. IDs are immutable 128-bit random values encoded as 32 lowercase hexadecimal characters. Versions are positive signed 64-bit integers; a successful mutation increments atomically, stale input returns `ErrVersionConflict`, and `MaxInt64` cannot be incremented.

The service requires an explicitly configured valid currency and scale. Product creation and price modification require the supplied `money.Money` to match both exactly; negative/invalid prices are rejected and zero is allowed. Values remain integer minor units with their stored currency and scale; there is no float conversion, rounding, or currency reinterpretation.

## Trust and authorization boundary

Each call receives a `*authorization.Principal`; the service evaluates the required permission inside the same transaction before reading an idempotency result or executing the operation. Missing, invalid, disabled, or denied principals and an invalid policy fail closed. The service requires the trusted actor's user ID to be the canonical 32-character catalog ID before storing an audit record.

This slice has no credential/session resolver, persistent actor or role tables, role administration, or live application caller. Synthetic principals and policies are constructed only in isolated tests. `NewPrincipal` remains a trusted-claims constructor, not authentication. Future application composition must resolve current trusted identity and policy server-side; it must not derive them from request fields, role labels, device preferences, or a synthetic login.

## One-transaction mutation protocol

Every mutation is performed by one caller-owned `Store.Transaction` in this order:

1. Evaluate the requested permission for the supplied trusted principal; validate the canonical actor ID.
2. Derive the installation-local idempotency scope from the actor ID and read the supplied key. Authorization occurs before replay lookup.
3. If an identical fingerprint exists, return its stored original result without rechecking the now-advanced entity version or writing another row. A different fingerprint for the same actor/key returns `ErrIdempotencyConflict`.
4. For a new request, read current entity/category state, validate command inputs and the expected version, then apply the domain write with a conditional version predicate.
5. Append the audit record, durable outbox event, and serialized command result/idempotency record in that same transaction.
6. Commit all writes together. Any returned error rolls back domain, audit, event, and idempotency changes together.

The scope is `catalog/v1/actor/<user-id>` within the current encrypted installation database; installation context is therefore the database boundary, not a caller-supplied scope. The SHA-256 request fingerprint covers the operation identity and normalized command fields, including target ID, expected version, destination category, and exact integer price plus currency/scale where applicable. Keys must be nonempty and have no surrounding whitespace. Idempotency retention/cleanup is not implemented.

## Audit, outbox, and errors

Each successful command uses stable names such as `catalog.category.created`, `catalog.product.updated`, `catalog.product.price_modified`, and `catalog.product.archived`. Audit and outbox entries receive distinct random stable IDs and the same UTC operation timestamp. Both preserve actor, action/event, entity identity, resulting version, and previous/result snapshots where applicable. Product snapshots persist exact previous and resulting amount, currency, and scale. Outbox events are durable only; no broker or external publication runs before or after commit in this slice.

Callers can distinguish authorization denial (`ErrForbidden`), invalid audit actor (`ErrInvalidActor`), missing entity (`ErrNotFound`), invalid archived/category state (`ErrInvalidState`), stale version (`ErrVersionConflict`), version exhaustion (`ErrVersionExhausted`), duplicate active name (`ErrDuplicateName`), invalid price/currency (`ErrInvalidPrice`, `ErrCurrencyMismatch`), and conflicting key reuse (`ErrIdempotencyConflict`). Non-context storage failures are sanitized as `ErrPersistence`; context cancellation and deadline sentinels propagate unchanged from `Store.Transaction`. Credentials, keys, and raw SQL connection material are not included.

## Isolation and remaining gates

The service is not referenced by `internal/app`, the HTTP server, demo endpoints, or the frontend. It does not initialize/unlock storage, create actors, authenticate users, connect to real data, or invoke backups. Tests use synthetic principals, runtime-generated keys, and temporary encrypted SQLite installations.

This work does not change schema version 2 or the existing storage/key-custody/backup lifecycle. Adiantum still lacks authenticated active-page integrity and cryptographic anti-rollback. Production authentication and persistent actor resolution, TLS, physical Windows 10, physical power-loss durability, representative low-resource hardware, source-provenance/notices, and binary-distribution gates remain open. Hosted Windows is not physical Windows 10 qualification.

## Phase 1B.3 coverage gaps and qualification

The Phase 1B.2 suite already covered sequential idempotent retries and actor scopes, authorization before replay, expected-version conflicts, audit/outbox snapshots, outbox-insertion rollback, and encrypted-store close/reopen. Phase 1B.3 added only missing guarantees: deterministic concurrent same-key and same-version outcomes; a retry after reopening storage and reconstructing the service; rollback on audit, idempotency, and selected-entity update failures; and a full catalog/audit/outbox/idempotency snapshot through authenticated backup and portable restore. Existing outbox rollback and storage/key-custody backup suites remain intact.

The cancellation test exposed that `Store.Transaction` wrapped canceled/deadline connection acquisition as `ErrTransaction`. It now propagates `context.Canceled` and `context.DeadlineExceeded` at transaction infrastructure boundaries while continuing to sanitize other storage failures. Exact hosted results and the red baseline are recorded in `EVIDENCE.md`.

Phase 1B.3 candidate `a14037271e975e4b8a51b397263cdbcda2ee18bb` passed storage run `52362822085` and application/build/smoke run `52362822210`. The encrypted-store restart test closes and reopens the store and constructs a new service in the same process; it does not claim subprocess, process-termination, or power-loss qualification.

Next checkpoint: Phase 1C.2 — persistent actor identity and permission resolution, proposed in [`ACTOR-IDENTITY-PLAN.md`](ACTOR-IDENTITY-PLAN.md). No credentials, sessions, role-administration commands, live caller, or real-data path is implemented by this proposal.
