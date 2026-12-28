# Phase 1C.1/1C.2 — server-side authorization and persistent identity contract

Status: Phase 1C.1 policy evaluation and Phase 1C.2 persistent synthetic identity resolution are qualified; Phase 1C.3A adds only an isolated synthetic password verifier. Phase 1C.2 candidate `5ab672eeb20a02b992af94c7ef893a6a0208abc8` passed storage run `52370127012` and application/build/smoke run `52370127069`. Phase 1C.3A does not provide production authentication, sessions, or permission administration.

## Principal and trust boundary

`internal/authorization.Principal` separates `UserID`, `RoleID`, optional `DeviceID`, enabled state, individual overrides, and the explicit `OwnerAuthority` assertion. `internal/identity.Resolve` now builds the principal and current role policy from persistent state inside the caller-owned SQL transaction. Its `identity.ActorID` input is only a trusted internal reference, not a credential or public login; no client-provided roles or grants are accepted. A role label such as `owner` or `administrator` has no special authority. `NewPrincipal` remains a trusted-claims constructor; its caller is responsible for trust. HTTP request fields, headers, IP addresses, device names, preferences, and client-provided role labels must never be used as proof.

Future authentication must validate its credential/session against trusted server-side actor state, load current assigned role and individual overrides, and establish owner authority only by verifying the installation's separately bound owner identity. It must bind any authenticated device identity independently. Neither the role label nor device identity alone establishes a principal or permission. Phase 1C.2 adds persistence/resolution; Phase 1C.3A adds only an isolated password verifier returning an actor reference. No session, live authentication caller, or HTTP endpoint exists.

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

Persistent actor identity, role assignment, role enabled state, grants, and individual overrides are read at each catalog service operation; changes apply without rebuilding the service. Only synthetic tests seed these records. The isolated password verifier is not wired into `internal/app`, HTTP, or UI; there is no session resolver or role administration. Business HTTP endpoints, live password/PIN authentication, sessions, device enrollment, TLS, and permission UI remain out of scope.

## Qualification and limitations

Focused policy and resolver tests cover invalid/missing/disabled principals and actors/roles, unknown and malformed permissions, explicit grants/default denial, inherited/allow/deny precedence, owner-reserved escalation, role-label non-authority, explanation data, and input isolation. Service tests prove current permission changes apply to reads, mutations, and idempotent replay without service reconstruction. Exact Phase 1C.2 candidate and hosted run IDs are recorded in `EVIDENCE.md`. Hosted Windows is not physical Windows 10 qualification.

This policy package and the synthetic catalog service do not qualify authentication, sessions, TLS, production permission administration, authorization of real data, or production readiness. Persisted actor identity is not authenticated user identity and does not establish owner authority. The service writes synthetic audit/outbox records transactionally, but no live application operation or business endpoint is wired to it. Physical Windows 10 remains unqualified.

## Proposed next slice

Phase 1C.3A's isolated verifier contract is in [`CREDENTIAL-CONTRACT.md`](CREDENTIAL-CONTRACT.md). The next proposal, Phase 1C.3B, is [`AUTH-ADMISSION-SESSION-PLAN.md`](AUTH-ADMISSION-SESSION-PLAN.md); it is not implementation approval. Trusted local TLS, installation-bound owner enrollment, attempt admission, session semantics, and final 2-GiB-class KDF settings remain open.
