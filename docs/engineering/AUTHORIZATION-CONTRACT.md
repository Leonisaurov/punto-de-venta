# Phase 1C.1/1C.2/1C.3C-B — authorization, persistent identity, and owner boundary

Status: Phase 1C.1 policy evaluation, Phase 1C.2 persistent identity, Phase 1C.3A/1C.3B credential/admission/session foundations, Phase 1C.3C-A TLS, and Phase 1C.3C-B owner binding are synthetically hosted-qualified. Final C-B candidate `668468e3f52a0f6eaf1886ccac231d57f4ef6666` passed storage run `52414349923` and application/build/smoke run `52414349889`. No live authentication caller, production session, owner UX/recovery, or permission administration is qualified.

## Principal and trust boundary

`internal/authorization.Principal` separates `UserID`, `RoleID`, optional `DeviceID`, enabled state, individual overrides, and the explicit `OwnerAuthority` assertion. `internal/identity.Resolve` now builds the principal and current role policy from persistent state inside the caller-owned SQL transaction. Its `identity.ActorID` input is only a trusted internal reference, not a credential or public login; no client-provided roles or grants are accepted. A role label such as `owner` or `administrator` has no special authority. `NewPrincipal` remains a trusted-claims constructor; its caller is responsible for trust. HTTP request fields, headers, IP addresses, device names, preferences, and client-provided role labels must never be used as proof.

`internal/identity.Resolve` always returns owner-false. `ResolveForInstallation(ctx, tx, actorID, lease, ownerReserved)` can assert owner authority only through the live callback-scoped `keycustody.StoreLease` that supplies the actual unlocked installation ID and owns the active transaction. It rejects a foreign transaction, malformed/multiple binding rows, a different installation ID, inconsistent enrollment credential evidence, disabled actor/role, or absence of a structurally eligible enabled password credential. An ordinary role named `owner`/`administrator`, a grant, individual allow, device identity, or arbitrary request field cannot create the assertion. Credential generation stored in the binding is historical enrollment evidence; current credentials/sessions must still be valid, and password rotation does not erase the owner relationship.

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

Persistent actor identity, role assignment, role enabled state, grants, and individual overrides are read at each catalog service operation; changes apply without rebuilding the service. Owner enrollment and resolution exist only as an internal synthetic foundation; no setup UI, app/login caller, session/business transaction composition, or HTTP route consumes it. The TLS listener remains disconnected from `internal/app`. Business HTTP endpoints, live password/PIN authentication, browser sessions, device enrollment, application TLS lifecycle, and permission UI remain out of scope.

## Qualification and limitations

Focused policy, identity, and owner tests cover invalid/missing/disabled principals and actors/roles, unknown and malformed permissions, explicit grants/default denial, inherited/allow/deny precedence, owner-reserved escalation, role-label non-authority, lease/transaction provenance, installation mismatch, active-credential lifecycle, owner generation stability, audit rollback, and restore mismatch. Service tests prove current permission changes apply to reads, mutations, and idempotent replay without service reconstruction. Exact candidate and hosted run IDs are in `EVIDENCE.md`. Hosted Windows is not physical Windows 10 qualification.

This policy package, catalog service, isolated synthetic session manager, owner binding, and loopback TLS foundation do not qualify production trusted TLS, client-platform trust, production permission administration, authorization of real data, or production readiness. Persisted actor identity alone is not authenticated user identity; session validation supplies identity only and never establishes owner authority. Trusted in-process SQL writers remain inside the trust boundary; an unlocked-process compromise is not prevented. The service writes synthetic audit/outbox records transactionally, but no live application operation or business endpoint is wired to it. Physical Windows 10 remains unqualified.

## Proposed next slice

Phase 1C.3A/1C.3B credential, admission, and session contracts are in [`CREDENTIAL-CONTRACT.md`](CREDENTIAL-CONTRACT.md) and [`AUTH-ADMISSION-SESSION-PLAN.md`](AUTH-ADMISSION-SESSION-PLAN.md). TLS and owner-binding contracts are in [`AUTH-HTTPS-OWNER-PLAN.md`](AUTH-HTTPS-OWNER-PLAN.md); the next proposal is Phase 1C.4 synthetic setup/login/authorized catalog read with browser security boundaries, not implementation approval. Production TLS/client trust, business session integration, and final 2-GiB-class KDF settings remain open.
