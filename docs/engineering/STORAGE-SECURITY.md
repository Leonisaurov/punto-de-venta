# Phase 0C.3 — Storage security and adoption readiness

Review date: 2026-12-27. This is an engineering proposal, not a security certification, legal opinion, or production decision. Production storage remains unimplemented. The only runtime evidence is the isolated synthetic-data experiment at `fd8c13e29da491306132a8446712762c7264694e`, Actions run `52227452292`.

## Threat model

The controlling requirement in master specification §12 is that a person who only obtains stored files cannot read real data. The experiment supports that confidentiality objective for the tested artifacts, with the key unavailable. It does not prove cryptographic strength or establish guarantees beyond the stated threat.

| Threat / event | Adiantum and existing evidence | Additional control or limit |
|---|---|---|
| Theft/copying of database, WAL, rollback journal, temporary file, or encrypted backup while locked | The experiment observed nonempty WAL, journal, and temporary files and found no synthetic sentinel in the tested persistent artifacts on hosted Linux amd64, Windows amd64, and Windows 386. | Confidentiality depends on key secrecy and implementation correctness. File names, sizes, timestamps, and operational metadata may remain visible. Sentinel scans are supporting evidence only. |
| Unauthorized use through the application | At-rest encryption does not authorize or deny application operations once the database is open. | Server-side identity, per-operation permission checks, session controls, trusted local transport, OS accounts/ACLs, and audit history are independent requirements. Preferences cannot grant permissions. |
| Accidental corruption | `PRAGMA integrity_check` returned `ok` for tested databases. | This is SQLite structural validation, not cryptographic authentication and not proof that semantically wrong but structurally valid rows were not changed. Use authenticated backup manifests and restore validation. |
| Interrupted transaction/process | Commit/rollback/reopen tests passed; the Linux child-writer test recovered a hot rollback journal after process termination. | Physical power loss, storage/controller cache behavior, torn writes, and Windows crash recovery remain unqualified. Preserve SQLite durability settings; do not weaken them for performance. |
| Malicious edits to encrypted storage | Adiantum has no page-level authentication guarantee; a ciphertext change may produce altered or unreadable plaintext without an authenticated-integrity signal. | If detection of hostile storage modification is required, Adiantum alone is insufficient: choose a maintained authenticated-encryption storage provider or other independently reviewed design. Do not treat `integrity_check` as a substitute. |
| Replacing the database with an older valid snapshot | An old encrypted database can still have a valid key and readable records. | Authentication of a backup does not prove it is the newest. Restore must preserve the current state and require explicit freshness checks and business reconciliation. Strong anti-rollback requires a trusted freshness anchor outside the replaceable files. |
| Compromise of an already unlocked host/process | Encryption at rest does not protect data the application has decrypted. | Malware or an administrator can use the live process, access plaintext, capture unlock input, or steal in-memory keys. Host hardening, least privilege, timely updates, and trusted local TLS remain necessary. |
| Forgotten/lost unlock or recovery credentials | There is no provider backdoor or hosted account recovery. | With no remaining valid key or recovery material, encrypted data is irrecoverable. The product must say this plainly and verify a separately stored recovery kit before accepting real data. |

### Candidate assessment and recommendation

The candidate appears to satisfy the original confidentiality requirement for a copied-at-rest file when a correct random key is held separately: the VFS performs genuine file encryption, failed wrong-key reads were tested, and sentinel checks covered the main DB, WAL, rollback journal, temporary artifact, online backup, and restored DB. This is experimental support, not a security proof or production qualification.

**Recommendation: A, conditionally, as a proposed production direction only.** Use Adiantum only if the owner explicitly accepts a confidentiality-focused at-rest threat model that does not require detection of malicious page edits or cryptographic anti-rollback. Do not interpret this recommendation as owner acceptance or provider adoption. If the owner requires authenticated storage or robust offline tamper detection, use option C and investigate a maintained authenticated-encryption alternative; do not quietly add an improvised per-page MAC. The previous SQLCipher and SQLite3MultipleCiphers review remains conditional and has not qualified an alternative.

## Portable key-management proposal

This is a key hierarchy, not a byte-level file format. Do not implement a homemade cipher or an unreviewed serialization. Select a maintained, reviewed authenticated key-envelope format/library before coding; if no format satisfies the portability and platform gates, require a separate security review and owner approval for the smallest interoperable envelope.

1. Generate a fresh installation-specific database key and an independent backup-authentication key with the OS CSPRNG. Keep these separate from employee passwords, PINs, browser tokens, TLS keys, and application sessions.
2. The owner supplies a distinct unlock passphrase at startup. Derive a key-encryption key with a maintained Argon2id implementation, using a fresh random salt and versioned, bounded parameters; use that key only to protect the random key bundle with a standardized AEAD mechanism (for example, AES-GCM through a maintained implementation). Authenticate the envelope version, installation identity, and algorithm/KDF identifiers as associated data. Parse and cap KDF parameters before expensive work; on authentication failure, fail closed and never create, truncate, replace, or fall back to plaintext.
3. RFC 9106's lower-memory recommendation—64 MiB, three passes, four lanes—is a starting point for an approximately 2 GB device, not a final setting. Serialize unlock derivations and calibrate latency and memory use on the actual low-end target. The pinned Go `x/crypto/argon2` documentation provides `IDKey`; its current module is present in the experiment dependency inventory, but production must pin and audit its own exact dependency. Never store the derived key or random database key in text configuration, browser storage, logs, command-line arguments, or source.
4. Create an independent recovery envelope for the same key bundle under a separately generated, high-entropy owner recovery credential and a different salt/nonce. Keep the recovery credential offline and separate from the machine and routine backup media; the encrypted recovery envelope may travel with a backup, but the secret used to open it must not. The product should require the owner to verify the recovery kit before enabling real data.
5. On a password change, authenticate and unwrap the existing key bundle, then rewrap it under a new passphrase/salt/nonce; do not derive the database key directly from a mutable password. Keep the independent recovery envelope unchanged unless the owner explicitly rotates recovery material. Rotating the database key is a separate, verified database migration and backup-retention operation.
6. During operation, keep plaintext keys only as long as needed and avoid extra copies. Go-managed memory and garbage collection do not provide a guaranteed secure erase; minimize exposure but do not claim perfect memory cleansing. An already unlocked process remains in the threat model's excluded/accepted compromise case.

Recovery consequences:

- Forgotten owner passphrase: restore access with the separately held recovery credential, then set a new owner passphrase.
- Lost computer: restore only from an independently stored, verified encrypted backup plus its recovery envelope and the offline recovery credential. A backup located only on the failed computer is not recovery.
- Move to another computer: authenticate the recovery envelope, restore into a fresh encrypted destination, verify it, and establish new local unlock state. Do not make a machine-bound key wrapper the only way to migrate.
- Lost recovery material while the current installation still unlocks: rotate and verify a new recovery kit before deleting the old one. If both owner unlock and all recovery material are lost, data is intentionally unrecoverable.
- Employee password/PIN: authenticate an employee, not the encrypted database. Store password verifiers using a password-hashing design; short PINs need server-side throttling/lockout and must never become database keys. Session tokens are separately random, scoped, and expiring.

Windows DPAPI may be offered as an optional convenience wrapper for the local owner account. Microsoft's `CryptProtectData` documentation says data is ordinarily tied to the same user and computer; machine scope permits any user on that computer to decrypt. It also supplies a MAC, but that does not make the database pages authenticated or protect a compromised host. DPAPI must never replace the portable passphrase/recovery envelopes; machine migration and profile-loss recovery must work without it. Any DPAPI implementation still needs Windows amd64/386 qualification.

## Backup authenticity and recovery

Keep the already qualified SQLite online `Backup` mechanism and open the destination through the encrypted VFS with its own destination key. Do not copy an active database file as a backup. A minimal maintainable design is:

- Write to a new staging backup, close it cleanly, and retain the encrypted database plus the encrypted recovery envelope. Do not put key material or the recovery secret in cleartext in the package.
- Create a versioned canonical manifest with installation/database identity, backup ID and sequence, schema/app version, encrypted file length, and SHA-256 digest of the final closed encrypted database and recovery envelope. Authenticate the manifest and digests with HMAC-SHA-256 under the independent backup-authentication key protected in the key bundle. Verify with a constant-time MAC comparison after unlocking. HMAC is a standard keyed message-authentication mechanism (RFC 2104 / Go `crypto/hmac`), not a new cipher.
- Verify the MAC before restore, restore into a fresh encrypted staging destination, open it with the correct key, run SQLite structural checks and application invariants, then require owner confirmation before replacing current data. Preserve the current database as a verified recovery point; never delete the last known-good backup after a failure.
- Test restores periodically and on another authorized computer. Keep at least one valid encrypted copy on separate removable/offline media; protect the recovery secret separately. The existing CI test proves the SQLite online backup/restore path only, not this manifest/key-management design.

Distinctions and limits:

- Encryption without a protected MAC/signature supplies confidentiality, not backup authenticity.
- A plain SHA-256 digest stored next to the backup detects accidental damage only if the expected digest is independently trusted; an attacker can replace both.
- A keyed HMAC detects modification if the attacker lacks the key, but it cannot distinguish the newest valid backup from an older valid backup. A digital signature has the same replay limitation unless trusted state tracks freshness; a signing key on the unlocked host is also forgeable after host compromise.
- SQLite `integrity_check` catches some structural corruption, not cryptographic tampering or valid but stale snapshots. RFC 5116 explicitly treats replay services as outside the AEAD primitive.
- A sequence number or hash chain stored only with the replaceable database/backups can be rolled back with them. Strong automatic anti-rollback needs an external trusted monotonic witness. With no mandatory cloud/account dependency, the initial product must instead block silent rollback, protect current files, display backup age/sequence, and require explicit owner-led reconciliation against newer sales/receipts/audit evidence. If that is not an acceptable residual risk, adoption is blocked pending a different freshness anchor.

This design supports OPS-05's no-automatic-stale-restore requirement; it does not promise that a disconnected workstation can cryptographically prove the newest valid local snapshot.

## Bounded future performance experiment

No benchmark was run for this review. When separately authorized, compare the same exact SQLite/Go build and synthetic workload under its default unencrypted VFS and Adiantum in isolated CI. The plaintext variant is a test baseline only; never use it for production data. Keep SQLite page size, schema, connection count, operating-system image, compiler, filesystem, and durability PRAGMAs identical; retain the product's required synchronous/journal settings and do not tune them down for a favorable result.

| Measure | Bounded workload and report |
|---|---|
| Startup | Process launch to successful open and first real query; report repeated cold/warm runs separately where the runner can control them. |
| Memory | Peak process RSS for idle-open and fixed workload; report platform/tool and do not compare unlike runner families as hardware-equivalent. |
| Executable size | Exact Linux amd64 and Windows amd64/386 artifacts from identical, recorded build flags. |
| Transactions | Sequential insert/update batches and random primary-key reads/writes over a deterministic synthetic corpus (target about 10,000 rows, bounded below 32 MiB); report p50/p95 operation/commit latency and throughput. |
| WAL/journal | Keep the same WAL or rollback-journal profile and durability settings; record commit latency, WAL/journal bytes, and checkpoint/close behavior. Do not disable sync or skip flushes. |
| Backup/restore | Use SQLite online backup into an encrypted destination and restore into a fresh encrypted DB; record bytes, elapsed time, verification result, and throughput. |

Use a small fixed number of warmups and repeated measurements, report raw samples plus median/p95, and keep CI results as hosted-runner comparisons only. CI does not qualify low-end restaurant hardware, physical Windows 10, power-loss durability, or user-perceived startup. Later run a separately authorized bounded test on representative low-end hardware after fresh resource admission. No broad benchmark campaign is part of this slice.

## Adoption-readiness matrix

| Requirement | Evidence now | Limitation / block | Proposed resolution and owner input |
|---|---|---|---|
| Confidentiality of copied files | Phase 0C.2 sentinel and wrong-key tests passed for listed artifacts on hosted Linux amd64, Windows amd64, and Windows 386. | Supporting evidence only; no proof, physical Windows 10, or production integration. | A is acceptable only if the owner accepts the narrow threat model; implement fail-closed key handling and repeat focused production-path tests. |
| Authenticated active database pages | Adiantum source/decision records do not guarantee authenticated page integrity. | Blocks if malicious offline storage edits must be detected. | Owner chooses confidentiality-only A or requires C: investigate maintained authenticated storage, preserving CGO=0/386 requirements. |
| Backup authenticity | Not exercised; HMAC manifest is a design proposal. | Blocks production backup release until implemented and tested. | Add canonical manifest/MAC, tamper tests, key separation, and staged restore verification. |
| Anti-rollback/freshness | OPS-05 says no automatic stale restore; HMAC and signatures alone do not reject old valid artifacts. | Strong automatic offline prevention is unsupported without independent trusted freshness state. | Owner approves explicit reconciliation policy or identifies an acceptable external monotonic witness; no cloud dependency is assumed. |
| Owner unlock and recovery | No production keys/envelopes exist; experiment keys are ephemeral. | Blocks all real-data storage. Loss of all recovery material is irreversible. | Approve credential UX, recovery handling, rotation, movement, and loss policy; select a reviewed envelope before implementation. |
| Transactions/durability | Transaction tests and Linux process-interruption recovery passed in CI. | No power-loss, storage controller, or native Windows 10 evidence. | Preserve SQLite durability defaults; qualify shutdown/recovery on representative hardware before claiming durable release. |
| Windows 10 amd64/386 | Hosted Windows 2025 amd64 and hosted 386 process passed the isolated suite. | Hosted compatibility is not physical Windows 10; required target hardware remains untested. | Verify supported Windows 10 builds and representative physical/runtime targets when authorized. |
| License provenance/notices | Exact tag identifies SQLite 3.55.0 inputs, public-domain SQLite, MIT parser, MIT-0 module material, and MIT/BSD inventory dependencies. | Parser fetches unpinned `master`; final binary package closure/notices and legal review are incomplete. | Pin/account for parser provenance, inspect final linked components, generate full notices, and obtain owner/legal acceptance. |
| Low-resource operation | No Phase 0C.3 benchmark. | No latency/RSS/size evidence for low-end 2 GB restaurant hardware. | Run only the bounded CI comparison, then representative hardware qualification; preserve durability settings. |
| Unlocked-host compromise | Explicitly not protected by database encryption. | Host malware/admin can access plaintext/keys at runtime. | Owner accepts this residual and enforces OS accounts/ACLs, least privilege, updates, permissions, and trusted local TLS. |

### Owner decision gate

1. Confirm or reject the confidentiality-only recommendation A. If authenticated storage/tamper detection is required, choose C for further source investigation; do not treat the current candidate as accepted.
2. Approve an owner-only unlock credential distinct from employee authentication and the requirements for a separate offline recovery credential.
3. Choose the stated restore freshness/reconciliation policy or an independently trusted freshness anchor; HMAC is not anti-rollback.
4. Accept the irreversible outcome of losing every valid unlock/recovery path, and approve whether optional Windows DPAPI convenience is worth its portability tradeoff.
5. Resolve license provenance/notices and the remaining physical Windows/durability/performance gates before production integration or real-data claims.

## Sources

- [Master specification §12 encryption](../spec/sections/12-encryption.md), [§13 architecture](../spec/sections/13-architecture.md), and [§14 OPS-05 backups](../spec/sections/14-operations.md).
- [SQLite/Adiantum experiment evidence](STORAGE-FEASIBILITY.md#phase-0c2--hosted-experiment-result), [exact experiment source](../../experiments/sqlite-encryption/), and [license provenance review](../../experiments/sqlite-encryption/LICENSE_REVIEW.md).
- [`go-sqlite3-wasm` v6.9.35500 tag README](https://github.com/ncruces/go-sqlite3-wasm/blob/v6.9.35500/README.md), [`build/download.sh`](https://github.com/ncruces/go-sqlite3-wasm/blob/v6.9.35500/build/download.sh), [`build/main.c`](https://github.com/ncruces/go-sqlite3-wasm/blob/v6.9.35500/build/main.c), [`build/build.sh`](https://github.com/ncruces/go-sqlite3-wasm/blob/v6.9.35500/build/build.sh), [`fts5/build/download.sh`](https://github.com/ncruces/go-sqlite3-wasm/blob/v6.9.35500/fts5/build/download.sh), and [`parser/build/build.sh`](https://github.com/ncruces/go-sqlite3-wasm/blob/v6.9.35500/parser/build/build.sh).
- [SQLite copyright and public-domain status](https://sqlite.org/copyright.html); [tagged module LICENSE](https://github.com/ncruces/go-sqlite3-wasm/blob/v6.9.35500/LICENSE); [tagged parser LICENSE](https://github.com/ncruces/go-sqlite3-wasm/blob/v6.9.35500/parser/LICENSE); [wasm2go v0.5.0 LICENSE](https://github.com/ncruces/wasm2go/blob/v0.5.0/LICENSE); [`stb_sprintf.h`](https://github.com/ncruces/wasm2go/blob/v0.5.0/libc-gen/c/stb_sprintf.h).
- [RFC 9106 Argon2](https://www.rfc-editor.org/rfc/rfc9106.html), [pinned Go `x/crypto/argon2` v0.62.0 documentation](https://pkg.go.dev/golang.org/x/crypto@v0.62.0/argon2), [RFC 5116 AEAD](https://www.rfc-editor.org/rfc/rfc5116.html), [RFC 2104 HMAC](https://www.rfc-editor.org/rfc/rfc2104.html), [Go `crypto/hmac`](https://pkg.go.dev/crypto/hmac).
- [Microsoft `CryptProtectData`](https://learn.microsoft.com/en-us/windows/win32/api/dpapi/nf-dpapi-cryptprotectdata); [The Update Framework specification](https://theupdateframework.github.io/specification/latest/) (rollback-resistant metadata is a reference point, not a local database solution).