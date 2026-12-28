# Proposed Phase 1C.3B — authentication admission and session lifecycle

Status: bounded proposal only; implementation has **not** been authorized or started. It follows the synthetic password verifier foundation in [`CREDENTIAL-CONTRACT.md`](CREDENTIAL-CONTRACT.md) and must preserve master specification §11 SEC-02, cross-domain invariant 3, portable local-first operation, and the 2-GiB-class target constraint.

## Objective and exclusions

Design the smallest follow-up boundary that admits password-verification attempts safely and turns a verified existing actor into a revocable, opaque local session. A successful password check still grants no permission by itself; every business operation must use current actor/role/grant/override state and `internal/authorization`.

This proposal does not authorize implementation. It does not add public login/business endpoints, real-data authentication, PIN/pattern/shared access, passkeys/WebAuthn, biometric authentication, QR invitations, device enrollment, owner bootstrap, staff administration, password recovery, or trusted TLS. These are deferred requirements, not rejected product features. Sensitive authentication requests must not be accepted over plaintext HTTP.

## Bounded work proposal

1. **Admission and failure handling:** specify a process-wide KDF/admission budget compatible with the measured 1C.3A ceiling, a bounded queue and overload result, and bounded failure throttling that avoids account-state disclosure. Decide explicitly between bounded process-local ephemeral buckets and a narrowly scoped persisted attempt record; do not introduce an unbounded map, permanent account lockout, or a broad rate-limit framework. Define restart behavior, expiry, capacity exhaustion, and whether multiple processes may ever access one installation.
2. **Session record/token:** choose an opaque CSPRNG session token and a safe at-rest representation; define persistence, actor/credential binding, issuance/revocation, and invalidation on actor deactivation or credential generation change. A session must not contain client-provided permissions and must never establish `OwnerAuthority`.
3. **Lifecycle policy:** select configurable absolute and inactivity expiry, permitted simultaneous sessions, explicit revocation behavior, and end-of-shift restrictions. Define clock assumptions and fail-closed behavior for malformed/expired session records.
4. **Transport/browser boundary:** before any sensitive credential reaches a server, separately qualify trusted local HTTPS and certificate trust. If browser sessions are later selected, specify protected cookies, CSRF/origin validation, and server-side authorization on every request. No cloud account, paid service, or purchased public domain is required for restaurant operation.
5. **Compatibility and storage:** decide whether the session/attempt state requires a central schema v5 migration. If so, preserve all v4 records and migrate atomically in `internal/storage`; do not add a separate migration framework or default session/owner rows.

## Required owner decisions before a bounded implementation

- Admission limits, queue behavior, overload response, failure throttling scope/capacity/expiry, and restart semantics.
- Whether a single installation may be opened by multiple processes; the current KDF gate is process-local only.
- Session token length/at-rest verifier, actor and credential-generation binding, expiry defaults, simultaneous-session policy, and end-of-shift semantics.
- Trusted local TLS and authenticated transport boundary before credentials can be submitted by a real client.
- Whether a browser caller is in the next slice, and its cookie, CSRF, origin, and UI trust boundaries.
- How an installation-bound owner is explicitly enrolled and recovered without a default owner, implicit login, role-name inference, or universal invitation.
- Which optional SEC-02 methods may later be enabled by administrator policy; password remains first, while PIN, pattern, shared/restricted, passkeys, biometrics, and invitations remain separate proposals.

## Acceptance evidence for a later authorized slice

- Negative tests for queue saturation, malformed/unknown credentials, bounded failure state, restart/expiry behavior, actor/credential revocation, session replay and token disclosure; no account or owner enumeration path.
- Session expiry, inactivity, simultaneous session, revocation, actor disablement, credential-generation change, current permission resolution, and end-of-shift tests.
- Verify no passwords/tokens/session secrets appear in durable audit/outbox, errors, logs, or plaintext HTTP; no synthetic bypass or implicit owner authority.
- Add schema migration/rollback/reopen tests only if a session/attempt schema is authorized; preserve current catalog, actor, credential, audit, outbox, idempotency, and backup records.
- Reuse bounded hosted CGO-free qualification for Linux amd64, hosted Windows amd64 and Windows 386, plus frontend/application checks only when affected. Hosted measurements are not physical 2-GiB hardware qualification.

## Preserved product direction and remaining gates

Preserve password as the first method; optional methods under administrator policy; explicit installation-bound owner enrollment; daily or otherwise configured QR device invitations independent from personal identity; revocable opaque sessions; configurable absolute/inactivity expiry; simultaneous-session handling; end-of-shift restrictions; and trusted local HTTPS without required cloud services or a purchased public domain.

Production credentials, TLS, physical Windows 10, power-loss durability, representative hardware, active-page authentication/anti-rollback, full source provenance/notices, real-data readiness, and official binary distribution remain separate gates. Do not begin this proposal until the owner explicitly authorizes a finite implementation slice.