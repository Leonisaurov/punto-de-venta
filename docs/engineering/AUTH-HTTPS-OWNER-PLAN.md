# Phase 1C.3C-A completed / Phase 1C.3C-B proposal — local HTTPS and owner authority

Status: Phase 1C.3C-A is implemented and synthetically hosted-qualified on candidate `cff878fcefc91344fb5a321798161a81ff5223d9` (storage run `52402245249`; application/build/smoke run `52402245133`). The following Phase 1C.3C-B initial-owner binding remains a proposal only; this document does not authorize its implementation. It follows master specification §11 SEC-02 and NET-02, the accepted local-first/portable product constraints, and the synthetic Phase 1C.3B session foundation. No owner binding, bootstrap identity, public login, or real-data caller exists.

## Objective

Establish a trusted, installation-local transport before any sensitive credential request can be sent, then provide an attended, explicit way to bind the first persistent actor to actual installation owner authority. Keep owner authority distinct from an ordinary role or role name. Preserve one Go process per installation, offline operation, and operation without a purchased public domain, cloud service, or separate daemon.

## Normative requirements

- **SEC-02:** credentials are not plaintext or reusable verifier hashes; password KDF work is bounded for the 2-GiB-class target; administrator maximum session durations are not exceeded by a user's shorter choice; support explicit expiry/revocation and future end-of-shift policy. Password/PIN/QR/other methods remain independent policy decisions.
- **NET-02:** each installation has one private trust authority and protected key material; server certificates validate for the exact hostname/IP used; support rotation and explicit enrollment of a trusted root/fingerprint on each device. iPadOS manual trust must be documented. No public domain or Let's Encrypt dependency is required. Untrusted-certificate mode is diagnosis/demo only; it is never an HTTP fallback or real-data mode.
- **Owner boundary:** an ordinary role named `owner` or `administrator` cannot establish owner authority. No default owner, implicit login, role-name inference, or automatic administrative grants.

## Proposed finite sequence

### Slice A — completed installation-bound TLS foundation

1. Schema v5 is centrally owned by `internal/storage` and adds only an empty `installation_tls_authorities` table. It stores one row per 16-byte installation ID (lowercase hex), format version 1, CA and leaf DER certificates, and PKCS#8 private keys within the existing encrypted SQLite database. Migration and ordinary startup do not generate identities. `Vault.InstallationID()` exposes only the non-secret installation identifier while unlocked; the CA subject also binds that ID.
2. The current bounded candidate profile uses independent ECDSA P-256 keys and ECDSA/SHA-256. The CA is self-signed with CA constraints, path length 0, and certificate/CRL-signing usage; it has a five-year validity candidate. Server leaves have no Common Name, use digital-signature key usage and `serverAuth`, and have a 90-day validity candidate bounded by the CA. These periods are implementation candidates, not a final production lifetime policy.
3. Explicit SANs accept lowercase ASCII DNS LDH labels and canonical IP addresses, with no wildcard, zone, mapped, unspecified, multicast, broadcast, or link-local values; at most 32 names and 2,048 combined value bytes are admitted. No IDNA conversion, mDNS discovery, or address auto-discovery is implemented. A configured address change requires an explicit leaf rotation; renewal preserves SANs and the CA.
4. The v5 record binding and root certificate subject must match the current installation ID. CA material and installation bindings cannot be updated/deleted; leaf certificate/key replacement is transactional and optimistic. A restored installation receives a new ID, preserves the source TLS row as inactive, returns `ErrInstallationMismatch`, and requires explicit initialization of a fresh CA. Old authority rows remain in encrypted backups; no automatic cleanup/rekey occurs.
5. Public export returns only the root PEM, SHA-256 DER fingerprint (`SHA256:` plus uppercase colon-separated bytes), and non-secret certificate/installation metadata. No Windows, Linux, Android, or Apple trust store is modified. Leaf rotation does not revoke earlier leaves; there is no CRL/OCSP publishing or automatic client revocation check. CA replacement is a distinct attended operation and is not implemented.
6. `internal/localtls.Serve` accepts only a concrete TCP listener bound to loopback; `internal/server.ServeTLS` validates a static leaf/key pair and allows TLS 1.2–1.3 with Go’s default cipher/curve configuration. It retains existing HTTP server bounds and graceful shutdown. No live LAN, `internal/app`, demo route, frontend, login/session, business, or authentication integration exists.
7. CA signing material is loaded only for identity operations and cleared best-effort before listening. The HTTPS listener retains the leaf signer in memory until shutdown; callers must stop it before Vault lock or certificate rotation and restart it to serve the new leaf. The current API does not enforce that application lifecycle ordering, and memory erasure is not guaranteed.

### Slice B — Phase 1C.3C-B proposal: explicit initial owner binding

1. Perform first-owner enrollment only as an attended local operation on the primary installation computer after the encrypted installation has been opened/unlocked. No remote, HTTP, role name, device identity, or default application session may bootstrap owner authority.
2. Require an explicit confirmation that the selected persistent actor is the installation owner and capture that person's own password credential. Keep the owner storage-unlock passphrase and offline recovery credential separate from the actor password. The enrollment flow must not accept a stored verifier as a password or disclose either secret in logs/errors/audit.
3. Persist one installation-bound actor reference separately from role grants. If a new central schema migration is necessary, propose the minimum `internal/storage`-owned transactional migration (likely schema v6 with a unique owner-binding row and actor FK); preserve all v5 data, including encrypted TLS authority rows, and do not seed an owner during migration/startup. Do not add a separate migration framework.
4. Update identity resolution so only the explicit valid owner binding can supply `OwnerAuthority`; it must still fail closed for missing/disabled actors and remain subject to individual deny semantics. A role called `owner` or `administrator` and ordinary permission grants must never create that assertion.
5. Define single-use completion, duplicate enrollment rejection, owner disablement, password change/revocation, process restart, and recovery/rebinding behavior before accepting production data. Until separately reviewed recovery exists, do not silently transfer owner binding or create a replacement owner.

## Attended root trust ceremony (requirements; not yet implemented)

1. Transfer the public root certificate through a trusted local/manual channel, never by trusting a root fetched from the same untrusted HTTPS connection.
2. Compare its SHA-256 DER fingerprint with the value shown on the primary installation's trusted local display. This slice exposes root metadata through an internal API but does not implement that operator display; therefore the end-to-end ceremony is not yet available.
3. Install and explicitly trust the certificate using the client platform's supported manual mechanism. Do not automatically modify Windows, Linux, Android, or Apple trust stores. On iOS/iPadOS, a manually installed certificate profile is not automatically trusted for SSL/TLS; Apple documents Settings → General → About → Certificate Trust Settings → Enable Full Trust for Root Certificates. A profile-export/install flow and physical iPad qualification are not included.
4. Verify the actual HTTPS certificate chain and the exact configured DNS name or IP address in the client. A fresh-install restore produces a new root fingerprint and requires repeating explicit trust on every device.

## Explicit non-goals

No staff administration UI/API, public browser login, cookie/CSRF/origin integration, QR invitations, device enrollment, PIN/pattern/passkeys/biometrics/shared access, password recovery, automatic session issuance, cloud service, remote administration, real-data use, or binary distribution clearance. These remain future product directions as required by SEC-02; this proposal narrows implementation ordering and does not reject them. Do not connect `internal/authentication` to `internal/app`, the catalog service, or HTTP as part of this proposal without a further explicit bounded authorization.

## Required design decisions before implementation

- Credential proof boundary: rely on the opaque exact-generation verification proof, revalidate the enabled actor/credential in the owner-binding transaction, and never accept an arbitrary actor ID or stored verifier as authentication.
- Exact local-only owner-enrollment UX and trusted code boundary; the role/grant model available to the first owner; the minimal persistent binding schema and owner-authority resolver contract.
- Single-owner invariant, disablement and revocation semantics, and a reviewed recovery/rebinding path that cannot be invoked by an ordinary administrator or role grant.
- Whether owner binding requires schema v6; if so, define the single-row invariant, transaction, constraints, actor deactivation and recovery consequences while preserving all v5/TLS records.
- Trust display/profile packaging, production validity periods, stable-hostname/mDNS direction, attended CA replacement, previous-leaf revocation strategy, and listener/Vault lifecycle enforcement remain future decisions; do not infer them from the synthetic profile.
- Owner-enrollment tests for Linux amd64 and hosted Windows amd64/386 with `CGO_ENABLED=0`, duplicate/race/rollback/reopen, deactivation and credential generation change. Hosted runners do not qualify physical Windows 10, client platform trust, or 2-GiB-class performance.

## Phase 1C.3C-A acceptance evidence

- Hosted storage run `52402245249` and application/build/smoke run `52402245133` passed on exact source SHA `cff878fcefc91344fb5a321798161a81ff5223d9`. The storage workflow ran `CGO_ENABLED=0` tests on Linux amd64, Windows amd64, and Windows 386 and preserved dependency/checksum/license/parser and frontend validation; the application workflow preserved frontend checks/build, Go tests, Linux build/smoke, and Windows cross-builds.
- Synthetic tests cover v4→v5 migration atomicity/rollback/reopen/no implicit authority/future-version rejection and preservation of catalog, actors, roles, grants, overrides, credentials, audit, outbox, and idempotency; installation identity, independent P-256 keys, certificate constraints/chain, exact DNS/IP SANs, unknown root/wrong hostname-IP, expired/malformed/mismatched material, restart/move/backup/restore mismatch, root export, leaf renewal/rotation, plaintext private-key absence, TLS 1.2/1.3 loopback success, untrusted/wrong-host rejection, plaintext HTTP rejection, and graceful shutdown.
- The expected-red base `61a4d414997dc068be4cc33daddec5073d123f79` failed runs `52397729635`/`52397729636` before implementation. First implementation run `52401466628` and storage run `52401466694` exposed the plaintext HTTP status and stale-migration assertions; both were corrected without weakening the intended rejection behavior. No local Go workloads, dependency additions, or broad KDF benchmarks were run.
- Qualification is synthetic only. CI never trusts an unknown root or uses `InsecureSkipVerify`; Apple trust guidance is documentation only, not physical iPad testing. No user-facing fingerprint display, profile packaging, client trust-store modification, live app/LAN caller, owner authority, production authentication, or real data was introduced.

## Acceptance evidence for a separately authorized Phase 1C.3C-B

- No default/migration/startup owner; attended local enrollment binds exactly one existing, enabled actor and that actor's current verified password-credential generation to the current installation ID.
- Duplicate/racing enrollment, role-name non-escalation, ordinary grants/overrides, individual deny, actor disablement, credential revocation/generation change, transaction rollback/reopen, process restart, and explicit recovery/rebinding decisions fail closed and remain auditable.
- No public login route or owner-enrollment endpoint is introduced unless a further bounded transport authorization explicitly includes it; no sensitive secret may travel over plaintext HTTP.
- Preserve the existing Phase 1C.3A/B/C-A, storage, backup, and catalog regressions. Hosted results do not qualify physical Windows 10, client trust behavior, 2-GiB-class performance, power-loss durability, or production readiness.
- Keep AGPL-3.0-only, official free distribution, commercial transparency, source/license provenance review, local-first operation, and all existing production gates. Do not claim production readiness from hosted tests alone.

## Official documentation reviewed

- Go 1.27.5 [`crypto/x509`](https://pkg.go.dev/crypto/x509@go1.27.5) documents certificate creation/parsing, PKCS#8 private-key parsing, chain verification, and that verification does not check revocation.
- Go 1.27.5 [`crypto/tls.Config`](https://pkg.go.dev/crypto/tls@go1.27.5#Config) documents protocol version controls; the implementation explicitly uses TLS 1.2–1.3 and leaves cipher/curve defaults to Go.
- Apple, [Trust manually installed certificate profiles in iOS, iPadOS, and visionOS](https://support.apple.com/en-us/102390): manually installed profiles are not automatically trusted for SSL/TLS; the user enables full trust in Settings → General → About → Certificate Trust Settings. Apple recommends Configurator or MDM for managed deployment. No such deployment or physical device test is part of this phase.

## Decision gate

Phase 1C.3C-A is complete for the bounded synthetic foundation. Phase 1C.3C-B is finite and ready for owner review, not implementation. The next agent must verify the live branch/checkpoint and applicable specifications and obtain explicit authorization for the owner-binding slice before changing code, schema, or caller integration.
