# Phase 1C.1/1C.2/1C.3C-B/1C.4 — authorization, identity, and owner boundary

Status: The Phase 1C.1/1C.2/1C.3 credential, admission, TLS, and owner-boundary foundations remain synthetically hosted-qualified. Phase 1C.4 passed on candidate `3443e8cd019b6764e26a67a3718d346642f99f30`: storage run `52444181612` and application/browser run `52444181611`. This does not qualify real-data authentication, production identity, or staff/role administration.

## Principal and trust boundary

`internal/authorization.Principal` separates `UserID`, `RoleID`, optional `DeviceID`, enabled state, individual overrides, and the explicit `OwnerAuthority` assertion. `internal/identity.Resolve` now builds the principal and current role policy from persistent state inside the caller-owned SQL transaction. Its `identity.ActorID` input is only a trusted internal reference, not a credential or public login; no client-provided roles or grants are accepted. A role label such as `owner` or `administrator` has no special authority. `NewPrincipal` remains a trusted-claims constructor; its caller is responsible for trust. HTTP request fields, headers, IP addresses, device names, preferences, and client-provided role labels must never be used as proof.

`internal/identity.Resolve` always returns owner-false. `ResolveForInstallation(ctx, tx, actorID, lease, ownerReserved)` can assert owner authority only through the live callback-scoped `keycustody.StoreLease` that supplies the actual unlocked installation ID and owns the active transaction. It rejects a foreign transaction, malformed/multiple binding rows, a different installation ID, inconsistent enrollment credential evidence, disabled actor/role, or absence of a structurally eligible enabled password credential. An ordinary role named `owner`/`administrator`, a grant, individual allow, device identity, or arbitrary request field cannot create the assertion. Credential generation stored in the binding is historical enrollment evidence; current credentials/sessions must still be valid, and password rotation does not erase the owner relationship.

`internal/authentication` issues volatile sessions from the opaque exact-generation proof returned by the qualified credential verifier; actor and credential state are rechecked before issue and in the caller's `*sql.Tx` during validation. A session establishes identity only. The Phase 1C.4 synthetic HTTPS boundary stores the bearer only in an HttpOnly `__Host-` cookie and never returns it in JSON; its session-bound CSRF token is separate and not a permission snapshot. Every catalog read resolves current assigned role and individual overrides and evaluates permission in the same lease transaction; only the separately qualified installation-bound owner binding may assert owner authority. No production session or real-data caller exists.

## Stable permission identifiers and policy

The initial catalog vocabulary is deliberately limited to:

| Identifier | Intended operation |
| --- | --- |
| `catalog.read` | Read categories and products |
| `catalog.create` | Create categories or products |
| `catalog.edit` | Edit category or product information other than price |
| `catalog.price.modify` | Change product base price |
| `catalog.archive` | Archive a category or product |
| `orders.read` | Read account and table summaries |
| `orders.draft.edit` | Open/edit account drafts and set modality |
| `orders.confirm` | Confirm a draft under the inventory contract |
| `orders.table.manage` | Create, rename, and archive tables |
| `orders.table.assign` | Assign or unassign an open account from a table |

Roles are caller-defined `RoleID` values. No immutable restaurant role list or default responsibility grants are embedded in the evaluator. `Policy` copies role-grant and owner-reserved maps when built; `Principal` similarly copies user overrides. Unknown permission identifiers cannot enter a policy/principal grant set and are denied at evaluation. The zero-value policy and invalid/disabled/missing principals fail closed.

For a known permission and valid active principal, evaluation is deterministic:

1. An individual `Deny` rejects, including when a role grant or owner authority otherwise applies.
2. An owner-reserved permission is granted only by the separately supplied trusted `OwnerAuthority` assertion; role grants and individual `Allow` cannot escalate into it.
3. An individual `Allow` grants an ordinary permission.
4. An explicit role grant grants the permission.
5. Otherwise the result is denied.

`Inherit` (including an omitted override) falls through to the role grant. No current catalog permission is declared owner-reserved by default; the policy can mark a known permission reserved when an explicit product policy requires it. This does not establish a default owner permission set. The decision includes the requested permission, user/role identity when valid, allow/deny state, and a stable reason code; callers control whether identity-bearing results are appropriate to log or display.

## Application-service and transaction integration

This evaluator owns no database transaction. Store-based synthetic catalog mutations remain owned by `internal/catalogservice.Service` and use one `internal/storage.Store.Transaction`; permission is checked before idempotency, domain writes, audit/outbox, and result records. Phase 1C.4 adds `catalogservice.SessionReader` for one read-only HTTPS operation: it opens one `StoreLease.Transaction`, validates the cookie-backed session/current actor/credential, resolves installation-bound identity and current permission, then reads active categories/products in that same transaction. It never nests the Store-based service. `internal/catalog` persistence functions receive the caller's `*sql.Tx` and do not authorize on their own. No UI visibility rule is a security check; no network or other external side effect belongs inside a transaction. See `CATALOG-SERVICE-CONTRACT.md` for operation order and errors.

Persistent actor identity, role assignment, role enabled state, grants, and individual overrides are read for each network catalog read; changes apply without reconstructing the session service. Owner enrollment is still an attended local CLI step, not an HTTP endpoint. The only business route is `GET /api/catalog`; there is no catalog mutation endpoint, live production login, PIN/QR/device enrollment, or staff/role administration. The separate plaintext demo serves no login/session API.

## Qualification and limitations

Focused policy, identity, owner, and Phase 1C.4 tests cover invalid/missing/disabled principals and actors/roles, unknown/malformed permissions, explicit grants/default denial, deny/allow precedence, owner non-escalation, lease/transaction provenance, installation mismatch, session/cookie/Origin/CSRF failures, current permission changes without service reconstruction, unauthorized setup seed, and audit/outbox rollback. Exact final candidate and Actions IDs/outcomes must be updated in `EVIDENCE.md` after the pending run statuses are verified. Hosted Windows is not physical Windows 10 qualification.

These foundations and the Phase 1C.4 synthetic caller do not qualify production trusted TLS, client-platform trust, permission administration, authorization of real data, or production readiness. Persisted actor identity alone is not authenticated user identity; session validation supplies identity only and never establishes owner authority. Trusted in-process SQL writers remain inside the trust boundary; an unlocked-process compromise is not prevented. Session state is volatile and active pages can retain already-loaded synthetic data until a subsequent server request observes expiry/revocation. Physical Windows 10 remains unqualified.

## Proposed next slice

The next proposal is Phase 1C.5 authorized interactive category/product create, non-price edit, and archive, using current session/permission checks, optimistic versions, idempotency, and atomic audit/outbox writes. It must remain synthetic-only and must not add sales, price modification, real-data mode, owner recovery, staff administration, or LAN serving. Do not begin it automatically; production TLS/client trust, active-page authentication limitations, and 2-GiB-class KDF settings remain open.
