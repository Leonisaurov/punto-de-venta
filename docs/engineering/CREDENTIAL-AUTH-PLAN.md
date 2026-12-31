# Phase 1C.3 — credential and authentication roadmap

Status: Phase 1C.3A password verification and the explicitly bounded synthetic Phase 1C.3B admission/session lifecycle are hosted-qualified on source candidate `e44f04163175b9aa4c05c4639b7e9eb3c81ad765` in storage run `52389045147` and application/build/smoke run `52388998334`. This does not authorize production authentication, real-data use, public login, or trusted transport. Requirements remain Phase 1 card `01-core.md`, master specification §11 SEC-02, and the 2-GiB-class target-hardware constraint.

## Objective and trust boundaries

The longer roadmap is a local-first authentication boundary for identifying a person as an existing persistent actor. The synthetic password verifier and isolated in-memory session manager are documented in [`CREDENTIAL-CONTRACT.md`](CREDENTIAL-CONTRACT.md) and [`AUTH-ADMISSION-SESSION-PLAN.md`](AUTH-ADMISSION-SESSION-PLAN.md); they return authenticated identity only, not business permission or owner authority. Keep credentials, invitations, and sessions separate from role grants and `OwnerAuthority`. An actor ID is only an internal reference, never a password, token, or login name. No role label, device name, IP/MAC address, preference, or client-supplied permission is proof of identity or authority.

Before any real-data caller exists, trusted local TLS and installation-bound owner enrollment need separate qualification; current session mechanics are synthetic, memory-only, and have no browser or business caller. No password, PIN, QR invitation, reusable credential verifier, session secret, or real user data may travel over plaintext HTTP. There is no cloud/account dependency for restaurant operation.

## Bounded proposal

1. Password is the first method for this foundation; the v4 record uses explicit method/format versions and a persistent actor FK. Any additional credential methods, account recovery, and access policy remain subject to a separate review of SEC-02; do not silently select a weak shared credential or identity-free mode.
2. Use the maintained Go `x/crypto` Argon2id implementation, not homemade cryptography. The 19 MiB/t=2/p=1 and 9 MiB/t=4/p=1 sets are explicit hosted comparison candidates only; production parameters remain unset until total process memory/CPU is measured on representative 2-GiB-class hardware. The verifier bounds concurrent/queued KDF work and rejects other persisted parameters. Hosted measurements do not qualify physical target hardware.
3. If QR enrollment is selected, constrain each invitation to one installation and intended enrollment, give it a short lifetime, make it revocable and single-use, and ensure it is not a universal business token. Bind enrollment to explicit confirmation at the trusted primary computer; then require the person's own identity where SEC-02 expects it. Do not enroll an owner implicitly or create default staff accounts.
4. Define opaque, unpredictable sessions with explicit absolute and inactivity expiry, revocation, permitted simultaneity, and end-of-shift behavior. For browser use, require trusted TLS, protected cookies, CSRF and origin validation, and server-side authorization on every operation. Device enrollment remains a distinct revocable binding; network addresses are not credentials.
5. Keep owner authority installation-bound and distinct from administrator/staff credentials. A credential authenticates an actor; a separate reviewed bootstrap/binding mechanism must establish owner authority. Do not infer it from actor or role names, a default identity, or an ordinary grant.
6. Keep the first implementation synthetic-only and disconnected from business HTTP, `internal/app`, the UI, and persistent restaurant data until the complete local-TLS and security boundary is qualified. Preserve portable offline operation and do not require paid services or cloud access.

## Open design decisions for a later authorized slice

- Whether/when optional methods such as PIN, pattern, shared/restricted access, or passkeys may be permitted under administrator policy; preserve them as future product requirements, not default access modes. Password remains the first method.
- How an installation-bound owner is initially enrolled and recovered without a default owner, implicit login, or reusable invitation.
- Trusted local TLS establishment/rotation and the exact boundary before any authentication request is accepted.
- Production session persistence/revocation, device association, simultaneous-session policy, and operator-visible recovery/audit behavior. The C3B in-memory lifecycle is a synthetic-only contract, not the final browser/session policy.
- Final Argon2id time/memory/parallelism parameters from whole-process peak resource evidence on representative 2-GiB-class hardware; restart-resistant production attempt admission. The bounded C3B process-local cooldown is not durable or distributed and must not be treated as a production rate-control policy.

## Acceptance evidence for a later authorized slice

- Negative tests for absent, malformed, expired, reused, revoked, wrong-actor and wrong-installation credentials/invitations; bounded failed attempts; and no accidental identity or owner escalation.
- Tests for correct credential verification, verifier migration/versioning, actor deactivation and permission freshness, session expiry/revocation, CSRF/origin rejection, and no secret leakage in logs or durable records.
- Explicit measurements of total process memory and latency under the admitted KDF concurrency on representative target hardware; hosted CI alone does not qualify 2-GiB-class performance.
- Synthetic-only hosted Linux amd64, Windows amd64 and Windows 386 checks with `CGO_ENABLED=0`; retain frontend/application checks only when those packages are actually changed. No real-data claim from synthetic tests.

## Exclusions and status

Phase 1C.3A/1C.3B do not add PIN, pattern, passkey/WebAuthn, shared access, QR invitations, device enrollment, owner bootstrap, role/user administration, public login, production credential recovery, or real-data access. The synthetic C3B session manager is not production session security. No production password/KDF policy is selected and hosted results do not qualify 2-GiB hardware. The next proposal is [`AUTH-HTTPS-OWNER-PLAN.md`](AUTH-HTTPS-OWNER-PLAN.md); do not implement it automatically. Trusted TLS, physical Windows 10, physical power-loss durability, active-page authentication and cryptographic anti-rollback limits, full source provenance/notices, and public binary distribution remain separate gates.

## Phase 1C.11A candidate — isolated invitation lifecycle

Source `4109e52dc8bac006c9dd2c93305f05cfc47739db`: `internal/enrollment` is a synthetic, memory-only library without any application, HTTP, database, credential, or UI caller. A trusted caller selects a single installation and a canonical nonzero opaque intended-enrollment ID; neither ID proves identity, permission, device authentication or physical confirmation. A successful Consume only establishes single use of the invitation, not enrollment or authorization.

- Uses standard Go crypto/rand, 256 random bits, canonical unpadded URL-safe base64 and SHA-256 digest-only records. The issued bearer is returned once, not stored in the lifecycle; ordinary formatted representation is redacted, but callers must not serialize, log or persist the raw value.
- Synthetic limits: at most 128 live records per instance and at most 15 minutes (strictly positive). These are bounded candidates, not a final administrator policy. One live invitation per intended enrollment; no live eviction. Expiration is exclusive at the deadline. Explicit trusted revocation targets exact binding and does not require retention of the secret.
- A single mutex linearizes issue, expiry, consume and revoke. Wrong scope, malformed, expired, revoked or replayed secret is rejected. Restart and close invalidate all invitations; an observed backwards or invalid clock permanently invalidates that instance.
- No public route, QR display, issuance permission, confirmation UI, device binding, durable enrollment, actor, credential, role, session, or owner authority. Future integration must derive installation and intended enrollment from trusted server state (not arbitrary client fields), explicitly confirm at the trusted primary computer, separately authenticate the person, qualify TLS/CSRF and rate limiting, and define transactional device binding, revocation/audit and restart behavior. No claim that a checkable invitation alone is sufficient.
- Seven package tests and five focused packages passed in isolated Linux; hosted native and browser regression qualification remain pending. No UI change.


### 1C.11A hardening follow-up

Source `f1b12a4bfa5f8623c029af3aec8785be5b9e81a8` supersedes the initial source. A regression test proved the earlier string alias was directly serializable as JSON, despite ordinary formatted redaction. There are no transport/application callers. Replace the string alias with an opaque type, with no public wire conversion yet. Reject generic JSON/text/gob encoding and decoding, including JSON map keys; XML encoding exercises the text marshaler. Ordinary format and structured slog representations redact the bearer. This is defense in depth, not a guarantee against reflection, arbitrary memory inspection or a deliberately written unsafe serializer.

Future approved QR flow: use a trusted server-side installation and intended-enrollment reference, require explicit attended confirmation independently of the invitation, and separately authenticate identity and establish a revocable device binding. A GET/HEAD or repeated preview/refresh/prefetch must never consume or enroll (RFC 9110 §9.2.1); only deliberate, protected confirmation can change state, then replay is denied. Do not put raw values into screenshots or diagnostics. No route, QR display, device credential, user, role, or owner authority is implemented here. Proceed with cumulative hosted qualification before integrating the candidate; keep runtime policy limitations explicit.
