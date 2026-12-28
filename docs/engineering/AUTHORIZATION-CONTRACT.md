# Phase 1C.1 — server-side authorization contract

Status: Phase 1C.1 synthetic policy boundary qualified on candidate `ffc36d6e7fa196afa2948d790c6125947f92a6e9`. This is not authentication, session security, production authorization integration, or permission administration.

## Principal and trust boundary

`internal/authorization.Principal` separates `UserID`, `RoleID`, optional `DeviceID`, enabled state, individual overrides, and the explicit `OwnerAuthority` assertion. A role label such as `owner` or `administrator` has no special authority. `NewPrincipal` accepts server-resolved claims; its caller is responsible for trust. HTTP request fields, headers, IP addresses, device names, preferences, and client-provided role labels must never be used as proof. This slice contains no authentication resolver, credential/session path, or production-facing synthetic login; current principals are constructed only by isolated tests.

Later authentication must validate its credential/session against trusted server-side identity state, load the current assigned role and individual overrides, and establish owner authority only by verifying the installation's separately bound owner identity. It must bind any authenticated device identity independently. Neither the role label nor device identity alone establishes a principal or permission. Until that resolver exists, this package does not authenticate anyone and is not connected to live commands or HTTP business endpoints.

## Stable permission identifiers and policy

The initial catalog vocabulary is deliberately limited to:

| Identifier | Intended operation |
| --- | --- |
| `catalog.read` | Read categories and products |
| `catalog.create` | Create categories or products |
| `catalog.edit` | Edit category or product information other than price |
| `catalog.price.modify` | Change product base price |
| `catalog.archive` | Archive a category or product |

Roles are caller-defined `RoleID` values. No immutable restaurant role list or default responsibility grants are embedded in the evaluator. `Policy` copies role-grant and owner-reserved maps when built; `Principal` similarly copies user overrides. Unknown permission identifiers cannot enter a policy/principal grant set and are denied at evaluation. The zero-value policy and invalid/disabled/missing principals fail closed.

For a known permission and valid active principal, evaluation is deterministic:

1. An individual `Deny` rejects, including when a role grant or owner authority otherwise applies.
2. An owner-reserved permission is granted only by the separately supplied trusted `OwnerAuthority` assertion; role grants and individual `Allow` cannot escalate into it.
3. An individual `Allow` grants an ordinary permission.
4. An explicit role grant grants the permission.
5. Otherwise the result is denied.

`Inherit` (including an omitted override) falls through to the role grant. No current catalog permission is declared owner-reserved by default; the policy can mark a known permission reserved when an explicit product policy requires it. This does not establish a default owner permission set. The decision includes the requested permission, user/role identity when valid, allow/deny state, and a stable reason code; callers control whether identity-bearing results are appropriate to log or display.

## Application-service and transaction integration

This evaluator owns no database transaction and does not resolve current persisted roles. The synthetic-only `internal/catalogservice` receives a trusted principal/policy snapshot and evaluates each permission inside one `internal/storage.Store.Transaction`; it performs idempotency lookup only after authorization, checks expected versions, applies domain writes, and appends audit/outbox/result records atomically. `internal/catalog` persistence functions receive the caller's `*sql.Tx` and do not authorize on their own. No UI visibility rule is a security check; no network or other external side effect belongs inside the transaction. See `CATALOG-SERVICE-CONTRACT.md` for operation order and errors.

The eventual authenticated principal/policy resolution must be made consistent with transaction-sensitive identity, role, and grant state. Phase 1B.2 implements category/product commands only through an isolated service; no caller in `internal/app`, HTTP server, or UI constructs principals or invokes it. Synthetic test fixtures are the only current principal source. The concrete persisted actor/session and role-administration model is outside this slice; no migration or persistent role system is added. Business HTTP endpoints, password/PIN authentication, sessions, device enrollment, TLS, and permission UI remain out of scope.

## Qualification and limitations

Focused policy tests cover invalid/missing/disabled principals, unknown permissions, explicit role grants and default denial, inherited/allow/deny precedence, owner-versus-administrator distinction, reserved-permission escalation, role-label non-authority, explanation data, input-map isolation, and device identity independence. Phase 1B.2 additionally checks permission enforcement at service commands, including authorization on idempotent replay. Its exact hosted candidate and run IDs are recorded in `EVIDENCE.md`. Hosted Windows is not physical Windows 10 qualification.

This policy package and the synthetic catalog service do not qualify authentication, sessions, TLS, production permission administration, persisted actor resolution, authorization of real data, or production readiness. The service writes synthetic audit/outbox records transactionally, but no live application operation or business endpoint is wired to it. Physical Windows 10 remains unqualified.

## Proposed next slice

Phase 1C.2 will add a central schema migration for persistent actor/role/grant state and a transaction-scoped resolver, using only synthetic fixtures. It must not interpret a role label as authentication or owner authority, and it will not add credentials, sessions, role-administration endpoints, or a live caller. The finite scope and acceptance checks are in [`ACTOR-IDENTITY-PLAN.md`](ACTOR-IDENTITY-PLAN.md); the proposal is not an implementation approval or a real-data authorization.
