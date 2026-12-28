# Proposed Phase 1C.3C — trusted local HTTPS and explicit owner enrollment

Status: PROPOSAL ONLY. This document does not authorize implementation. It follows master specification §11 SEC-02 and NET-02, the accepted local-first/portable product constraints, and the synthetic Phase 1C.3B session foundation. No TLS listener, owner binding, bootstrap identity, or schema v5 is implemented.

## Objective

Establish a trusted, installation-local transport before any sensitive credential request can be sent, then provide an attended, explicit way to bind the first persistent actor to actual installation owner authority. Keep owner authority distinct from an ordinary role or role name. Preserve one Go process per installation, offline operation, and operation without a purchased public domain, cloud service, or separate daemon.

## Normative requirements

- **SEC-02:** credentials are not plaintext or reusable verifier hashes; password KDF work is bounded for the 2-GiB-class target; administrator maximum session durations are not exceeded by a user's shorter choice; support explicit expiry/revocation and future end-of-shift policy. Password/PIN/QR/other methods remain independent policy decisions.
- **NET-02:** each installation has one private trust authority and protected key material; server certificates validate for the exact hostname/IP used; support rotation and explicit enrollment of a trusted root/fingerprint on each device. iPadOS manual trust must be documented. No public domain or Let's Encrypt dependency is required. Untrusted-certificate mode is diagnosis/demo only; it is never an HTTP fallback or real-data mode.
- **Owner boundary:** an ordinary role named `owner` or `administrator` cannot establish owner authority. No default owner, implicit login, role-name inference, or automatic administrative grants.

## Proposed finite sequence

### Slice A — installation-bound TLS foundation

1. Use the existing Go process and standard `crypto/rand`, `crypto/x509`, and `crypto/tls` facilities; do not implement cryptographic primitives or add a background daemon. Select and review a supported certificate profile before coding.
2. Create and persist one installation-specific private CA and server key/certificate under the existing protected installation/key-custody boundary. Do not reuse the database encryption key, owner-unlock passphrase, backup recovery credential, password verifier, or session token as TLS key material. Specify rotation, backup/restore, key-loss, and permission behavior without claiming protection from a compromised unlocked process.
3. Issue a certificate with SANs matching the actual configured local hostname/IP. The exact address-discovery path remains separate; do not treat mDNS, IP/MAC, or a displayed fingerprint as identity proof.
4. Serve the production listener with TLS only. A plaintext listener may exist solely for a non-sensitive health/diagnostic flow if separately authorized; it must never accept or redirect credentials, owner enrollment secrets, session tokens, or real data. Certificate mismatch/untrusted roots fail closed for operation.
5. Provide an attended trust ceremony: show the CA fingerprint on the primary installation host and require explicit comparison/approval on each client before accepting that CA. Test host/IP changes and certificate rotation. Do not auto-trust a root fetched over the same untrusted connection.

### Slice B — explicit initial owner binding

1. Perform first-owner enrollment only as an attended local operation on the primary installation computer after the encrypted installation has been opened/unlocked. No remote, HTTP, role name, device identity, or default application session may bootstrap owner authority.
2. Require an explicit confirmation that the selected persistent actor is the installation owner and capture that person's own password credential. Keep the owner storage-unlock passphrase and offline recovery credential separate from the actor password. The enrollment flow must not accept a stored verifier as a password or disclose either secret in logs/errors/audit.
3. Persist one installation-bound actor reference separately from role grants. If a new central schema migration is necessary, propose the minimum `internal/storage`-owned transactional migration (likely a unique owner-binding row with an actor FK); preserve all v4 data and do not seed an owner during migration/startup. Do not add a separate migration framework.
4. Update identity resolution so only the explicit valid owner binding can supply `OwnerAuthority`; it must still fail closed for missing/disabled actors and remain subject to individual deny semantics. A role called `owner` or `administrator` and ordinary permission grants must never create that assertion.
5. Define single-use completion, duplicate enrollment rejection, owner disablement, password change/revocation, process restart, and recovery/rebinding behavior before accepting production data. Until separately reviewed recovery exists, do not silently transfer owner binding or create a replacement owner.

## Explicit non-goals

No staff administration UI/API, public browser login, cookie/CSRF/origin integration, QR invitations, device enrollment, PIN/pattern/passkeys/biometrics/shared access, password recovery, automatic session issuance, cloud service, remote administration, real-data use, or binary distribution clearance. These remain future product directions as required by SEC-02; this proposal narrows implementation ordering and does not reject them. Do not connect `internal/authentication` to `internal/app`, the catalog service, or HTTP as part of this proposal without a further explicit bounded authorization.

## Required design decisions before implementation

- Exact local trust ceremony, certificate profile, hostname/IP source, CA/server-key protection and rotation, portable backup/restore behavior, and client enrollment/removal behavior.
- Exact local-only owner-enrollment UX and trusted code boundary; the role/grant model available to the first owner; the minimal persistent binding schema and owner-authority resolver contract.
- Single-owner invariant, disablement and revocation semantics, and a reviewed recovery/rebinding path that cannot be invoked by an ordinary administrator or role grant.
- Whether any plaintext diagnostics listener is necessary; if so, its non-sensitive routes and rejection of all sensitive methods/data. No plaintext fallback is acceptable for authentication or real data.
- Resource budget and test matrix for Linux amd64, hosted Windows amd64/386 with `CGO_ENABLED=0`, certificate rotation, local trust rejection, restart/restore, and the 2-GiB-class target. Hosted runners do not qualify physical Windows 10 or target-hardware performance.

## Acceptance evidence for a later authorized slice

- Valid CA chain and SAN checks for configured hostname/IP; reject unknown, expired, wrong-name, rotated-old, and tampered certificates. Explicit root/fingerprint enrollment is required; untrusted diagnostic mode cannot access sensitive operations or real data.
- Confirm no credential/session/owner secret is accepted over plaintext HTTP; no automatic HTTP redirect/fallback can silently retry a sensitive request.
- Owner-binding tests: no migration/startup default, one explicit owner, duplicate enrollment rejection, role-name non-escalation, disabled-owner fail-closed behavior, ordinary grants cannot set `OwnerAuthority`, and all changes are transactional with rollback/reopen coverage.
- Synthetic tests only until the entire TLS, owner, session, and authorization boundary is separately reviewed. Preserve the existing C3A/C3B, storage, backup, and catalog regression suites; add schema migration tests only if a concrete owner-binding persistence requirement is approved.
- Keep AGPL-3.0-only, official free distribution, commercial transparency, source/license provenance review, local-first operation, and all existing production gates. Do not claim production readiness from hosted tests alone.

## Decision gate

This proposal is finite and ready for owner review, not implementation. The next agent must verify the live branch/checkpoint and applicable specifications, obtain explicit authorization for one selected slice, then update the contracts/tests before any TLS listener, owner binding, migration, or caller integration is written.