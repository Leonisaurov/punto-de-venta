# Proposed Phase 1C.3 — credential and authentication foundation

Status: finite proposal only; implementation has not started or been authorized. Requirements: Phase 1 card `01-core.md`, master specification §11 SEC-02, and the 2-GiB-class target-hardware constraint. Phase 1C.2 persists synthetic actor/role state but does not authenticate people or authorize real data.

## Objective and trust boundaries

Design and qualify the smallest local-first credential-verification and authenticated-session foundation that can identify a person as an existing persistent actor. Keep credentials, invitations, and sessions separate from role grants and `OwnerAuthority`. An actor ID is only an internal reference, never a password, token, or login name. No role label, device name, IP/MAC address, preference, or client-supplied permission is proof of identity or authority.

Before any real-data caller exists, trusted local TLS, installation-bound owner enrollment, session security, and the outstanding storage integrity/anti-rollback limits need explicit qualification. No password, PIN, QR invitation, reusable credential verifier, session secret, or real user data may travel over plaintext HTTP. There is no cloud/account dependency for restaurant operation.

## Bounded proposal

1. Define a credential record linked to a persistent actor, with explicit credential-method and version identifiers. Select the permitted password/PIN/passkey methods, account recovery and access policy only after the owner reviews SEC-02's deliberate options; do not silently select a weak shared credential or identity-free mode.
2. Use a maintained password-verifier implementation (Argon2id is a candidate from SEC-02), not homemade cryptography. Store a unique salt and bounded verifier parameters; never store plaintext credentials or accept a reusable password hash as a credential. Parameters remain unset until measured against total process memory/CPU on representative 2-GiB-class hardware. Bound concurrent KDF work and attempts; do not lower the project's existing resource reserves to fit it.
3. If QR enrollment is selected, constrain each invitation to one installation and intended enrollment, give it a short lifetime, make it revocable and single-use, and ensure it is not a universal business token. Bind enrollment to explicit confirmation at the trusted primary computer; then require the person's own identity where SEC-02 expects it. Do not enroll an owner implicitly or create default staff accounts.
4. Define opaque, unpredictable sessions with explicit absolute and inactivity expiry, revocation, permitted simultaneity, and end-of-shift behavior. For browser use, require trusted TLS, protected cookies, CSRF and origin validation, and server-side authorization on every operation. Device enrollment remains a distinct revocable binding; network addresses are not credentials.
5. Keep owner authority installation-bound and distinct from administrator/staff credentials. A credential authenticates an actor; a separate reviewed bootstrap/binding mechanism must establish owner authority. Do not infer it from actor or role names, a default identity, or an ordinary grant.
6. Keep the first implementation synthetic-only and disconnected from business HTTP, `internal/app`, the UI, and persistent restaurant data until the complete local-TLS and security boundary is qualified. Preserve portable offline operation and do not require paid services or cloud access.

## Required design decisions before implementation

- Which SEC-02 credential methods are allowed initially; whether individual staff identity is mandatory; and whether a shared/restricted mode is allowed at all.
- How an installation-bound owner is initially enrolled and recovered without a default owner, implicit login, or reusable invitation.
- Trusted local TLS establishment/rotation and the exact boundary before any authentication request is accepted.
- Session persistence/revocation semantics, device association, simultaneous sessions, and operator-visible recovery/audit behavior.
- Argon2id (or reviewed alternative) time/memory/parallelism parameters from measured whole-process peak resource evidence on representative 2-GiB-class hardware, plus bounded concurrent attempts.

## Acceptance evidence for a later authorized slice

- Negative tests for absent, malformed, expired, reused, revoked, wrong-actor and wrong-installation credentials/invitations; bounded failed attempts; and no accidental identity or owner escalation.
- Tests for correct credential verification, verifier migration/versioning, actor deactivation and permission freshness, session expiry/revocation, CSRF/origin rejection, and no secret leakage in logs or durable records.
- Explicit measurements of total process memory and latency under the admitted KDF concurrency on representative target hardware; hosted CI alone does not qualify 2-GiB-class performance.
- Synthetic-only hosted Linux amd64, Windows amd64 and Windows 386 checks with `CGO_ENABLED=0`; retain frontend/application checks only when those packages are actually changed. No real-data claim from synthetic tests.

## Exclusions and status

This proposal does not authorize role/user administration, owner bootstrap implementation, a public login endpoint, production authentication, live sessions, device enrollment, credential policy defaults, or real data. TLS, physical Windows 10, physical power-loss durability, active-page authentication and cryptographic anti-rollback limits, full source provenance/notices, and public binary distribution remain separate gates. Do not begin implementation until the owner resolves the required decisions and explicitly authorizes the bounded slice.