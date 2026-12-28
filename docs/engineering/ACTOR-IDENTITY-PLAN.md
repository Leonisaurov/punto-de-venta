# Proposed Phase 1C.2 — persistent actor identity and permission resolution

Status: finite proposal only; not implemented or authorized for real data. Requirements: Phase 1 card `01-core.md`, invariant 3, and master specification §11 SEC-01/02. Phase 1C.1's in-memory policy evaluator and Phase 1B.2/1B.3 synthetic catalog service remain qualified as recorded in `EVIDENCE.md`.

## Objective

Replace the catalog service's caller-supplied synthetic principal/policy snapshot with a narrowly scoped, persisted actor and permission resolver. The resolver must read the actor's current enabled state, assigned configurable role, role grants, and individual overrides from the same `Store.Transaction` that authorizes a catalog command. This is a persistence/resolution slice only; it does not authenticate a person or create a live application caller.

## Bounded implementation

1. Add one central transactional schema migration from v2 to v3 in `internal/storage`. Preserve every existing catalog, audit, outbox, idempotency, key-custody, and backup record. Add only the minimal persistent actor, configurable role, role-grant, and individual-override rows needed by catalog permission resolution. Keep migration ownership and `PRAGMA user_version` in `internal/storage`.
2. Store stable opaque actor and role IDs, an enabled/disabled actor state, role assignment, and configurable grants for the existing stable catalog permission IDs. Store individual `allow`/`deny` overrides; an absent override means `inherit`. Unknown permission strings must be denied by the existing evaluator even if malformed/persisted data contains them. Do not encode owner authority as a role name or ordinary user/role grant.
3. Add a small read-only `internal/identity` resolver that operates on the caller's `*sql.Tx` and converts persisted state into the established authorization inputs/explainable decision. It must not open the database, create actors, own transactions, accept client-provided roles/grants, or run outside the catalog service's transaction.
4. Adapt the synthetic catalog service boundary to resolve current persisted actor and permission state inside its existing transaction, before idempotency replay. Permission changes, disabled actors, and current overrides must therefore apply to retries as well as new commands. Keep service construction and use disconnected from `internal/app`, HTTP, and the UI.
5. Seed actors/roles/grants only through isolated synthetic test fixtures in this slice. No production role/user creation commands, default grant policy, privileged bootstrap, owner identity enrollment, or real credential is introduced.

## Acceptance tests and qualification

- Migrate encrypted v2 fixtures to v3 without changing existing catalog/history records; prove atomic rollback, repeated open, and unsupported-future-version rejection.
- Resolve missing, disabled, and valid actors; test configurable role grants, inherit/allow/deny precedence, unknown permissions, explanatory decisions, and owner-reserved escalation rejection. A role called `owner` alone must remain non-authoritative.
- Exercise catalog authorization through the transaction-scoped resolver: authorization precedes idempotency replay; a disabled actor or revoked grant cannot replay a previously successful command; current role and user override changes apply without stale in-memory policy.
- Preserve existing concurrency, failure rollback, exact-money, audit/outbox, encrypted backup/restore, and restart regression suites. Use temporary encrypted databases and fictitious data only.
- Run existing bounded workflows with `CGO_ENABLED=0` on Linux amd64, hosted Windows amd64, and hosted Windows 386; preserve frontend and application smoke checks. Do not run local builds/tests unless fresh resource admission allows them.

## Explicit exclusions and follow-on order

This slice does not implement passwords, PINs, patterns, QR invitations, credential throttling, session cookies/tokens, device enrollment, permission-administration commands/UI, trusted TLS, business HTTP endpoints, or real-data access. SEC-02 authentication and session lifecycle should follow only after a separate bounded credential/session design consistent with 2-GiB-class resource constraints. Role/user administration and owner bootstrap must follow only after trusted authentication and explicit policy defaults exist; never invent owner grants or default staff grants to make tests pass.

Owner/policy decisions still required before any real-data authorization include approved initial role/grant defaults, the installation-bound owner identity/bootstrap path, and the selected authentication/session method. These are not blockers to synthetic 1C.2 resolver tests, but they prevent production authorization claims.
