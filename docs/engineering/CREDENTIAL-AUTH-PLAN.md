# Phase 1C.3 — credential and authentication roadmap

Status: Phase 1C.3A is synthetically implemented and hosted-qualified on source candidate `8afeafe359d5342e978f8777b342620e82d23fb6` in storage run `52381078433` and application/build/smoke run `52381078561`. This narrow approval does not authorize the broader authentication/session design, real-data authentication, or production login. Requirements remain Phase 1 card `01-core.md`, master specification §11 SEC-02, and the 2-GiB-class target-hardware constraint.

## Objective and trust boundaries

The longer roadmap is a local-first authentication boundary for identifying a person as an existing persistent actor. The only implemented portion is the isolated password verifier contract in [`CREDENTIAL-CONTRACT.md`](CREDENTIAL-CONTRACT.md); it returns an actor reference, not a session or authorization. Keep credentials, invitations, and sessions separate from role grants and `OwnerAuthority`. An actor ID is only an internal reference, never a password, token, or login name. No role label, device name, IP/MAC address, preference, or client-supplied permission is proof of identity or authority.

Before any real-data caller exists, trusted local TLS, installation-bound owner enrollment, session security, and the outstanding storage integrity/anti-rollback limits need explicit qualification. No password, PIN, QR invitation, reusable credential verifier, session secret, or real user data may travel over plaintext HTTP. There is no cloud/account dependency for restaurant operation.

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
- Session persistence/revocation semantics, device association, simultaneous sessions, and operator-visible recovery/audit behavior.
- Final Argon2id time/memory/parallelism parameters from whole-process peak resource evidence on representative 2-GiB-class hardware; failed-attempt admission that does not create an unbounded tracker or premature persistent account-lockout policy.

## Acceptance evidence for a later authorized slice

- Negative tests for absent, malformed, expired, reused, revoked, wrong-actor and wrong-installation credentials/invitations; bounded failed attempts; and no accidental identity or owner escalation.
- Tests for correct credential verification, verifier migration/versioning, actor deactivation and permission freshness, session expiry/revocation, CSRF/origin rejection, and no secret leakage in logs or durable records.
- Explicit measurements of total process memory and latency under the admitted KDF concurrency on representative target hardware; hosted CI alone does not qualify 2-GiB-class performance.
- Synthetic-only hosted Linux amd64, Windows amd64 and Windows 386 checks with `CGO_ENABLED=0`; retain frontend/application checks only when those packages are actually changed. No real-data claim from synthetic tests.

## Exclusions and status

Phase 1C.3A does not add PIN, pattern, passkey/WebAuthn, shared access, QR invitations, device enrollment, session issuance, owner bootstrap, role/user administration, public login, production credential recovery, or real-data access. It does not configure a production password policy or assert that hosted KDF results qualify 2-GiB hardware. The next proposal is [`AUTH-ADMISSION-SESSION-PLAN.md`](AUTH-ADMISSION-SESSION-PLAN.md); do not implement it automatically. Trusted TLS, physical Windows 10, physical power-loss durability, active-page authentication and cryptographic anti-rollback limits, full source provenance/notices, and public binary distribution remain separate gates.