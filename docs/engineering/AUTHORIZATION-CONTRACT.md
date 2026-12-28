# Phase 1C.1/1C.2 — server-side authorization and persistent identity contract

Status: Phase 1C.1 policy evaluation and Phase 1C.2 persistent synthetic identity resolution are qualified; Phase 1C.3A/1C.3B add an isolated password verifier, bounded attempt admission, and volatile session lifecycle. The 1C.3B candidate `e44f04163175b9aa4c05c4639b7e9eb3c81ad765` passed storage run `52389045147` and application/build/smoke run `52388998334`. No live authentication caller, production session, or permission administration is qualified.

## Principal and trust boundary

`internal/authorization.Principal` separates `UserID`, `RoleID`, optional `DeviceID`, enabled state, individual overrides, and the explicit `OwnerAuthority` assertion. `internal/identity.Resolve` now builds the principal and current role policy from persistent state inside the caller-owned SQL transaction. Its `identity.ActorID` input is only a trusted internal reference, not a credential or public login; no client-provided roles or grants are accepted. A role label such as `owner` or `administrator` has no special authority. `NewPrincipal` remains a trusted-claims constructor; its caller is responsible for trust. HTTP request fields, headers, IP addresses, device names, preferences, and client-provided role labels must never be used as proof.

`internal/authentication` now issues synthetic-only volatile sessions from the opaque exact-generation proof returned by the qualified credential verifier; actor and credential state are rechecked before issue and in the caller's `*sql.Tx` during validation. A session establishes identity only. Any future business boundary must resolve current assigned role and individual overrides and evaluate permission in that same transaction; only a separately qualified installation-bound owner binding may assert owner authority. Authenticated device identity remains separate. Neither role label nor device identity establishes a principal or permission. No live caller, HTTP endpoint, browser cookie, or production session exists.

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

This evaluator owns no database transaction. The synthetic-only `internal/catalogservice` receives an internal trusted actor reference, resolves current persisted actor/role/grant/override state through `internal/identity` inside one `internal/storage.Store.Transaction`, and evaluates each permission before reading or mutating. Mutations perform idempotency lookup only after authorization, check expected versions, apply domain writes, and append audit/outbox/result records atomically. `internal/catalog` persistence functions receive the caller's `*sql.Tx` and do not authorize on their own. No UI visibility rule is a security check; no network or other external side effect belongs inside the transaction. See `CATALOG-SERVICE-CONTRACT.md` for operation order and errors.

Persistent actor identity, role assignment, role enabled state, grants, and individual overrides are read at each catalog service operation; changes apply without rebuilding the service. Only synthetic tests seed these records. The password verifier and session manager are not wired into `internal/app`, HTTP, or UI; there is no live authentication caller or role administration. Business HTTP endpoints, live password/PIN authentication, browser sessions, device enrollment, TLS, and permission UI remain out of scope.

## Qualification and limitations

Focused policy and resolver tests cover invalid/missing/disabled principals and actors/roles, unknown and malformed permissions, explicit grants/default denial, inherited/allow/deny precedence, owner-reserved escalation, role-label non-authority, explanation data, and input isolation. Service tests prove current permission changes apply to reads, mutations, and idempotent replay without service reconstruction. Exact Phase 1C.2 candidate and hosted run IDs are recorded in `EVIDENCE.md`. Hosted Windows is not physical Windows 10 qualification.

This policy package, catalog service, and isolated synthetic session manager do not qualify trusted TLS, production permission administration, authorization of real data, or production readiness. Persisted actor identity alone is not authenticated user identity; session validation supplies identity only and never establishes owner authority. The service writes synthetic audit/outbox records transactionally, but no live application operation or business endpoint is wired to it. Physical Windows 10 remains unqualified.

## Proposed next slice

Phase 1C.3A/1C.3B credential, admission, and session contracts are in [`CREDENTIAL-CONTRACT.md`](CREDENTIAL-CONTRACT.md) and [`AUTH-ADMISSION-SESSION-PLAN.md`](AUTH-ADMISSION-SESSION-PLAN.md). The next proposal is [`AUTH-HTTPS-OWNER-PLAN.md`](AUTH-HTTPS-OWNER-PLAN.md), for trusted local HTTPS and explicit installation-bound owner enrollment; it is not implementation approval. Trusted transport, owner binding, production session integration, and final 2-GiB-class KDF settings remain open.
