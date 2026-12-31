# Phase 1B.2/1B.3/1C.2/1C.3A/1C.4 — synthetic catalog service contract

Status: The Phase 1B.2/1B.3/1C.2/1C.3A foundations remain qualified as recorded below. Phase 1C.4 passed its loopback synthetic `SessionReader` and setup-only catalog seed on source candidate `3443e8cd019b6764e26a67a3718d346642f99f30` (storage run `52444181612`, application/browser run `52444181611`). This contract covers synthetic data only, not production readiness or real-data access.

## Responsibilities and public operations

`internal/catalogservice.Service` remains the application-service boundary for category/product commands. It resolves a trusted internal actor reference through `internal/identity` inside a single `storage.Store.Transaction`, then coordinates `internal/catalog` persistence, exact money validation, idempotency, audit, and outbox writes. It does not retain a construction-time grant snapshot, own/close the Store, retain a transaction, or perform external effects. `SessionReader` is a separate read-only boundary that owns one active `StoreLease.Transaction` for browser session/identity/permission validation and current catalog reads; it never invokes the Store-owning Service inside that transaction.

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

Each Store-based command receives an `identity.ActorID` reference supplied by its internal caller; a future production caller must derive it from a trusted server-side authentication boundary. `SessionReader` instead accepts only a session token and derives the actor from the verified server-side session. Both resolve current actor/role/grant/override state before evaluating permissions. An actor reference is not a credential, and no public login or production caller exists. Missing, disabled, invalid, or denied identity state fails closed. Commands require the actor ID to be canonical before storing an audit record.

Schema v3 persists stable actor/role IDs, enabled states, role assignment, role permission grants, and per-actor allow/deny overrides; schema v4 separately persists password credential records. Only isolated encrypted synthetic fixtures seed these rows. The Store-based CRUD `Service` does not authenticate users; the Phase 1C.4 `SessionReader` consumes the authenticated identity supplied by `internal/authentication.Validate` in its lease transaction. `identity.ActorID` is a reference, `NewPrincipal` is a trusted-claims constructor, and neither authenticates a person. There is no production caller or role administration; future callers must not derive authority from request fields, role labels, device preferences, or an unauthenticated synthetic login.

## Session-bound read and synthetic setup seed

`SessionReader.Read(ctx, token)` accepts only the opaque in-memory session token obtained by the HTTPS handler from `__Host-pvd_session`; it does not accept a client actor ID, role, grant, or owner flag. In one caller-owned lease transaction it validates current actor/credential/generation, calls `identity.ResolveForInstallation` with the same lease and transaction, evaluates only the explicit current `catalog.read`, then lists active categories and products with archived records excluded. A denied/disabled/stale session returns no catalog rows. Monetary fields are serialized as exact decimal strings from integer minor units and stored currency/scale; no floating-point conversion occurs.

`SeedSyntheticCatalog` is an internal fixed setup operation, not a business mutation API or HTTP route. It requires the current installation-bound owner and a persisted direct `catalog.read` role grant, and refuses to seed an installation whose catalog is already populated. Its categories/products plus an `installation.synthetic.catalog_seeded` audit and outbox event with `attended_local_setup` provenance commit in the same lease transaction. The seed does not grant `catalog.create`, fabricate a remote session, or enter the ordinary create/edit/archive command path.

## One-transaction mutation protocol

Every mutation is performed by one caller-owned `Store.Transaction` in this order:

1. Resolve the current trusted actor and policy from the caller-owned transaction; evaluate the requested permission and validate the canonical actor ID.
2. Derive the installation-local idempotency scope from the actor ID and read the supplied key. Authorization occurs before replay lookup.
3. If an identical fingerprint exists, return its stored original result without rechecking the now-advanced entity version or writing another row. A different fingerprint for the same actor/key returns `ErrIdempotencyConflict`.
4. For a new request, read current entity/category state, validate command inputs and the expected version, then apply the domain write with a conditional version predicate.
5. Append the audit record, durable outbox event, and serialized command result/idempotency record in that same transaction.
6. Commit all writes together. Any returned error rolls back domain, audit, event, and idempotency changes together.

The scope is `catalog/v1/actor/<user-id>` within the current encrypted installation database; installation context is therefore the database boundary, not a caller-supplied scope. The SHA-256 request fingerprint covers the operation identity and normalized command fields, including target ID, expected version, destination category, and exact integer price plus currency/scale where applicable. Keys must be nonempty and have no surrounding whitespace. Idempotency retention/cleanup is not implemented.

## Audit, outbox, and errors

Each successful command uses stable names such as `catalog.category.created`, `catalog.product.updated`, `catalog.product.price_modified`, and `catalog.product.archived`. Audit and outbox entries receive distinct random stable IDs and the same UTC operation timestamp. Both preserve actor, action/event, entity identity, resulting version, and previous/result snapshots where applicable. Product snapshots persist exact previous and resulting amount, currency, and scale. Outbox events are durable only; no broker or external publication runs before or after commit in this slice.

The synthetic installation seed uses `installation.synthetic.catalog_seeded`; the event snapshot names its attended-local origin and fictitious categories/products without recording passwords, verifier material, session tokens, or keys.

Callers can distinguish authorization denial (`ErrForbidden`), invalid audit actor (`ErrInvalidActor`), missing entity (`ErrNotFound`), invalid archived/category state (`ErrInvalidState`), stale version (`ErrVersionConflict`), version exhaustion (`ErrVersionExhausted`), duplicate active name (`ErrDuplicateName`), invalid price/currency (`ErrInvalidPrice`, `ErrCurrencyMismatch`), and conflicting key reuse (`ErrIdempotencyConflict`). Non-context storage failures are sanitized as `ErrPersistence`; context cancellation and deadline sentinels propagate unchanged from `Store.Transaction`. Credentials, keys, and raw SQL connection material are not included.

## Isolation and remaining gates

Regular category/product CRUD methods remain unwired to HTTP. The Phase 1C.4 synthetic application calls only `SessionReader.Read` for `GET /api/catalog`; the separate demo HTTP handler has no login/session/catalog routes and does not serve the synthetic entry page. Attended CLI setup creates only a new temporary encrypted installation; no existing restaurant database path can be supplied. The session/credential backend and current identity/permission resolver remain synthetic-only. Tests use fictitious actors/credentials, runtime-generated keys, and temporary encrypted SQLite installations.

Schema v3 adds the persistent identity structures; v4 adds only password credential records. Key custody and the authenticated backup/restore lifecycle are unchanged. Adiantum still lacks authenticated active-page integrity and cryptographic anti-rollback. Production authentication/session security, trusted TLS, physical Windows 10, physical power-loss durability, representative low-resource hardware, source-provenance/notices, and binary-distribution gates remain open. Hosted Windows is not physical Windows 10 qualification.

## Phase 1B.3/1C.2 coverage and qualification

Phase 1B.2/1B.3 coverage retains sequential and concurrent idempotent retries, actor scopes, authorization before replay, expected-version conflicts, audit/outbox snapshots and rollback, close/reopen, and authenticated backup/restore. Phase 1C.2 adds focused coverage for current persistent identity/grant resolution, role reassignment and grant/override changes without service reconstruction, actor/role disablement, denied reads and replays, historical actor identity, and preservation of identity/grant rows in the backup snapshot. Existing concurrency, exact-money, failure rollback, restart, and storage/key-custody backup suites remain intact.

The cancellation test exposed that `Store.Transaction` wrapped canceled/deadline connection acquisition as `ErrTransaction`. It now propagates `context.Canceled` and `context.DeadlineExceeded` at transaction infrastructure boundaries while continuing to sanitize other storage failures. Exact hosted results and the red baseline are recorded in `EVIDENCE.md`.

Phase 1B.3 candidate `a14037271e975e4b8a51b397263cdbcda2ee18bb` passed storage run `52362822085` and application/build/smoke run `52362822210`. Phase 1C.2 candidate `5ab672eeb20a02b992af94c7ef893a6a0208abc8` passed storage run `52370127012` and application/build/smoke run `52370127069`; the storage matrix reported actual Linux amd64, hosted Windows amd64 and Windows 386 test processes with `CGO_ENABLED=0`. The encrypted-store restart test closes and reopens the store and constructs a new service in the same process; it does not claim subprocess, process-termination, or power-loss qualification.

Next proposal: Phase 1C.5 authorized interactive category/product create, non-price edit, and archive, using current session/permission checks, optimistic versions, idempotency, and atomic audit/outbox. Price modification and sales remain separate decisions; this is proposal-only and does not authorize implementation.

## 1C.6 synthetic HTTPS addition

POST `/api/catalog/mutations` accepts `product.price.modify` with a fresh `idempotency_key` per intent, product `id`, positive decimal-string `expected_version`, decimal-string `price_minor` (nonnegative int64), `currency_code` MXN and numeric `currency_scale` 2. Name and category edits remain separate. An authorized retry uses the same key and command. A changed intent with the same key or a stale version on a new key returns 409. Current session and permission checks precede replay. The exact previous and new product snapshots are stored under `catalog.product.price_modified`. The consumer refreshes the catalog after success.

## Phase 1C.12 — internal uncertain-result reconciliation

`SessionReader.Reconcile(ctx, token, command)` validates the live session/current credential, resolves the current installation-bound actor and permission, and derives the actor idempotency scope inside the caller-owned Vault lease transaction. The complete `SessionCommand` is fingerprinted with the same JSON + SHA-256 rule used by `Mutate`, so operation, key, target, expected version, name/category, and integer price/currency intent must match exactly. It reads the existing `idempotency_records` row only; it never calls `applySessionCommand` or writes domain, audit, outbox, or idempotency state.

An exact row returns the already stored result. Missing rows and hash mismatch both return `ReconciliationInconclusive` with an empty result, avoiding an existence oracle for a guessed key. This state includes unknown/in-flight work and cannot authorize a new key or blind retry. Invalid or expired/revoked sessions and removed current permissions fail before row lookup. Actor and installation are derived from the current token/session and lease, not request fields. No public route or client intent persistence is introduced here; reconnect/relogin client recovery remains a later gate.


## Synthetic authenticated catalog currency boundary

The synthetic setup passes the same explicitly validated currency configuration to `SessionReader` and the orders service (MXN, scale 2 in this fixture; not a new production configuration facility). For a new product create or price modification, browser-supplied currency and scale must match that configuration exactly, after live permission and exact historical idempotency replay checks and before any catalog/audit/outbox/idempotency writes. A rejected mismatch is definitive; an old exactly committed response remains replayable without another mutation. Existing historical rows are not reinterpreted or rewritten. An incompatible older product can still be archived under its normal permission; it is not silently converted into account currency.


A new product create must supply an explicit decimal-string initial price at the synthetic HTTPS boundary: `"0"` is a valid intentional free product; omission, JSON null and empty string must not create a free product or write audit/outbox/idempotency state. The authenticated service records missing input separately from monetary value for new-command validation, without changing the historical canonical fingerprint. A matching already-committed zero result remains replayable/reconcilable under the old normalized rule; that lookup cannot authorize another write with a fresh key. Unauthorized callers still fail before replay or mutation.
