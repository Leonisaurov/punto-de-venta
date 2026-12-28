# Phase 1C.3A/1C.3B — synthetic credential, admission, and session contract

Status: Phase 1C.3A password verification and Phase 1C.3B bounded admission/session lifecycle passed synthetic hosted qualification on source candidate `e44f04163175b9aa4c05c4639b7e9eb3c81ad765`, storage run `52389045147`, and application/build/smoke run `52388998334`. The implementation is isolated: it is not production authentication, a public login endpoint, credential recovery, or approval to use real people/data.

## Trust boundary

`internal/credential` and `internal/authentication` are isolated from `internal/app`, the HTTP server, frontend, and `internal/keycustody`. `CreatePasswordCredential` remains an internal primitive for an already-existing enabled actor and a trusted synthetic provisioning caller; no application caller is wired. Authentication creates no actors or credentials and grants no business permission.

`VerifyPassword(ctx, credentialID, password)` retains the actor-reference API. `VerifyPasswordProof` returns an opaque `VerifiedCredential` whose unexported fields bind the exact actor, credential ID, and generation verified; callers cannot construct a nonzero proof from an actor ID. `ValidateVerifiedCredential` rechecks that exact binding in a fresh transaction, while `ValidateVerifiedCredentialTx` and `ValidateSessionBindingTx` use a caller-owned transaction. The selector alone is not proof; an actor ID is not a credential. Neither proof nor session carries a `Principal`, role, permission, or `OwnerAuthority`. `internal/identity` and `internal/authorization` remain the separate business authorization boundary.

Credential secrets are independent of the encrypted database key, owner storage-unlock passphrase, backup recovery credential, TLS keys, and session tokens. No credentials are created during application startup or database migration. Passwords, verifiers, and raw tokens are not written to logs, errors, audit/outbox, or command output. Password verification and invalid-session responses are generic; admission overload is bounded and does not reveal account state. This does not promise equal response timing or resistance to timing-based account enumeration.

## Phase 1C.3B in-memory sessions

`internal/authentication.Service.Login` accepts only a credential selector and actual password, reuses `VerifyPasswordProof`, revalidates the exact credential generation before issuance, and returns a 32-byte CSPRNG token encoded as unpadded base64url. The manager stores only the SHA-256 digest of token bytes as the lookup key. Session state is volatile and capacity-bounded; it is not written to schema v4, audit/outbox, or backups. Restarting the process or closing the manager invalidates every session.

`Validate(ctx, tx, token)` requires the caller's existing `*sql.Tx`, checks current enabled actor/credential state and exact credential generation in that transaction, and only then renews activity. It returns authenticated identity only. A future business boundary must resolve current role/grants/overrides through `internal/identity` and evaluate `internal/authorization` in the same transaction. Session validation alone never grants business permission or owner authority.

## Schema v4 persistence

`internal/storage` alone owns the atomic v3→v4 migration. The `actor_password_credentials` table contains:

- Stable lowercase-hex 128-bit `credential_id` primary key and immutable FK to an existing actor (`ON UPDATE/DELETE RESTRICT`).
- Explicit method/version (`password`, method version 1), verifier-format version 1, algorithm (`argon2id`) and Argon2 version.
- Explicit profile ID and KDF time/memory/parallelism values, 16-byte random salt, and 32-byte verifier.
- `enabled`, `disabled`, or terminal `revoked` state, increasing generation, creation timestamp, and matching disabled/revoked timestamps.

Database constraints enforce types, bounded byte lengths/numeric ranges, unique salt values, and at most one enabled password credential per actor. Triggers preserve credential identity, forbid deletion/re-enabling a revoked row, and require generation to increase on update. Runtime validation requires exactly a 16-byte salt and 32-byte verifier and is stricter than the schema's broad numeric bounds: only the two explicit candidate profiles below may reach Argon2id. Malformed or future metadata fails before KDF execution. Migration creates no credentials and preserves existing catalog, actor/role/grant, audit, outbox, and idempotency records. Existing historical actor references remain untouched.

## Initial password policy proposal

The implementation applies a proposed password-only minimum of 15 Unicode code points, after NFC normalization, and a hard input maximum of 512 code points and 1,024 UTF-8 bytes. Inputs must be valid UTF-8; spaces and non-ASCII characters are supported; input is never truncated. A 64-character password is covered. No composition rules are imposed.

This proposal is documented here rather than changing the authoritative specification. The constants are implementation bounds, not a promise that future policy cannot be configured. NIST SP 800-63B-4 requires a minimum of 15 characters for single-factor passwords, supports at least 64 characters, and provides Unicode normalization guidance; the OWASP Password Storage Cheat Sheet recommends Argon2id. The foundation does **not** implement NIST's compromised/common-password blocklist check; any production credential-establishment policy must resolve and implement that requirement before it accepts real credentials.

Sources: [NIST SP 800-63B-4 §3.1.1.2](https://pages.nist.gov/800-63-4/sp800-63b.html), [OWASP Password Storage Cheat Sheet](https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html), and the pinned [`x/crypto/argon2` v0.62.0 API](https://pkg.go.dev/golang.org/x/crypto@v0.62.0/argon2). Dependencies remain pinned at `golang.org/x/crypto v0.62.0` and `golang.org/x/text v0.45.0`; both are BSD-3-Clause in the package license inventory. NFC is part of method version 1.

## KDF, admission, and freshness

Argon2id uses `crypto/rand` salts and `argon2.IDKey`, with constant-time verifier comparison. Hosted CI measured only these explicit comparison profiles (single verification latency; whole test-process maximum RSS):

| Candidate | Parameters | Verification | Process peak RSS |
| --- | --- | ---: | ---: |
| `argon2id-19mib-t2-p1` | 19,456 KiB, t=2, p=1 | 33.871 ms | 49,980 KiB |
| `argon2id-9mib-t4-p1` | 9,216 KiB, t=4, p=1 | 22.902 ms | 29,308 KiB |

The measurement used the hosted Linux amd64 process and `/usr/bin/time -v`; it is comparative evidence, not representative 2-GiB-class hardware qualification. Neither profile is selected as a production default. The profile whitelist and DB validation reject unknown versions, oversized/malformed parameters, and unsupported profile/value combinations before KDF invocation.

The existing verifier-wide, process-local gate remains capped at four active KDFs and twelve admitted calls total. `internal/authentication` applies the stricter synthetic policy of one active authentication KDF process-wide, at most eight queued authentication calls process-wide (nine admitted total), and a per-service queue configured to three by `SyntheticConfig` (maximum eight). The shared slot is reserved before local queueing, so multiple service instances cannot exceed the global admission bound. Saturation returns a bounded busy error. Context cancellation stops admission/waiting and is checked before/after KDF; the synchronous Argon2id call itself cannot be interrupted after it begins, and Go does not guarantee erasure of password/KDF memory.

No SQLite transaction, `Vault` lifecycle mutex, or credential write is held during KDF work. Verification reads the current enabled actor/credential snapshot, runs Argon2id, then reads and compares the actor, credential state, generation, salt, verifier, method, and parameters again before returning. A revocation/deactivation observed during the KDF fails closed. Session issuance performs another fresh check of the exact opaque proof before inserting a volatile session, and each later validation rechecks the exact generation in the caller's transaction. These checks do not combine memory insertion and database state into one atomic storage operation; a change after the issuance check is rejected at the next validation, and the future business boundary must continue to resolve current permissions in its transaction.

## Qualification and limits

Synthetic encrypted temporary databases cover persistence/reopen, NFC/non-ASCII passwords, wrong password, unique random salts, missing/disabled credential and actor, malformed versions/parameters, invalid/excessive inputs, constant-time comparison path, stored-verifier rejection, process-wide active/queue admission across verifier instances, cancellation, credential/actor state change during KDF, lifecycle constraints, and no plaintext in covered encrypted artifacts. `internal/authentication` additionally covers selector cooldown/expiry and capacity, unknown-selector cycling, local/global queue saturation across manager instances, cancellation, token entropy/digest-only retention, issuance proof freshness, session expiry/renewal, credential/actor invalidation, explicit revocations, shift invalidation, shutdown/restart, and clock rollback. Existing catalog, identity, migration, backup, exact-money, rollback, restart, and authorization regressions remain in the hosted suite.

No live caller, endpoint, browser cookie, or real-data authentication is wired. Attempt tracking and session state are process-local only; concurrent independent server processes on one installation are unsupported, and production single-instance enforcement remains a separate gate. The isolated Phase 1C.3C-A TLS foundation has no authentication caller and does not qualify production trusted TLS/client trust. CSRF/origin protection, device enrollment, explicit owner enrollment, credential recovery, and authentication admission across process restarts remain production review requirements. Hosted Windows is not physical Windows 10 qualification. Hosted RSS/latency does not pass the 2-GiB hardware gate; active-page storage authentication, anti-rollback, power-loss durability, real-data security, full source provenance/notices, and public binary distribution remain open.
