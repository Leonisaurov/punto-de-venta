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

This evaluator owns no database transaction and does not resolve current persisted roles. A future catalog application service must resolve a trusted principal and current policy server-side, then coordinate the command with one `internal/storage.Store.Transaction`. Within that transaction it must perform policy-relevant reads and authorization, validate idempotency (including request fingerprint and prior result), enforce expected entity versions, apply domain writes, and append the required audit and durable outbox records atomically. No UI visibility rule is a security check; no network or other external side effect belongs inside the transaction. Existing `internal/catalog` remains a value/ID package and does not import authorization or storage.

The eventual authenticated principal/policy resolution must be made consistent with transaction-sensitive identity, role, and grant state. The concrete persisted actor/session and role-administration model is outside this slice; no migration or persistent role system is added. Catalog mutation commands, business HTTP endpoints, password/PIN authentication, sessions, device enrollment, TLS, and permission UI remain out of scope.

## Qualification and limitations

Focused synthetic tests cover invalid/missing/disabled principals, unknown permissions, explicit role grants and default denial, inherited/allow/deny precedence, owner-versus-administrator distinction, reserved-permission escalation, role-label non-authority, explanation data, input-map isolation, and device identity independence. Storage Actions run `52269384396` passed dependency/license/parser checks, frontend validation/build, and the full Go suite with `CGO_ENABLED=0`; verbose test output reported the actual processes as `linux/amd64`, `windows/amd64`, and `windows/386`. Application/build/smoke run `52269384315` also passed on the same candidate. Hosted Windows is not physical Windows 10 qualification.

This policy package does not qualify authentication, sessions, TLS, production permission administration, authorization of real data, audit integration, physical Windows 10, or production readiness. It is not wired to live application operations, so no catalog command is yet authorized or implemented.
