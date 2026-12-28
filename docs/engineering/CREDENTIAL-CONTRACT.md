# Phase 1C.3A — synthetic password credential contract

Status: hosted synthetic qualification passed on source candidate `8afeafe359d5342e978f8777b342620e82d23fb6`, storage run `52381078433`, and application/build/smoke run `52381078561`. This contract records verifier behavior only; it is not production authentication, credential recovery, a login endpoint, or approval to use real people/data.

## Trust boundary

`internal/credential` is isolated from `internal/app`, the HTTP server, frontend, and `internal/keycustody`. `CreatePasswordCredential` is an internal primitive for an already-existing enabled actor and a trusted synthetic provisioning caller; no such application caller is wired. It creates neither actors nor sessions and grants no business permission.

`VerifyPassword(ctx, credentialID, password)` accepts an opaque persisted credential selector and the actual password. The selector alone is not proof; an actor ID is not a credential. Only after password verification and fresh actor/credential reads does it return the associated `identity.ActorID`. It returns no `Principal`, role, permission, session token, or `OwnerAuthority`. `internal/identity` and `internal/authorization` remain the separate business authorization boundary.

Credential secrets are independent of the encrypted database key, owner storage-unlock passphrase, backup recovery credential, TLS keys, and any future session secret. No credentials are created during application startup or database migration. Passwords and verifiers are not written to logs, errors, audit/outbox, or command output; verifier failures for absent, disabled, malformed, or wrong credentials are generic. This does not promise equal response timing and there is no public caller to qualify against enumeration.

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

The package-wide, process-local admission gate permits at most four active KDFs and twelve admitted calls total (four active plus at most eight queued). Each `Verifier` may impose stricter finite active/queue limits. Saturation returns a bounded busy error; there is no unbounded credential-attempt map or persistent account lockout. Context cancellation stops admission/waiting and is checked before/after KDF. The synchronous Argon2id call itself cannot be interrupted after it begins, and its password/KDF memory cannot be promised securely erased by Go.

No SQLite transaction, `Vault` lifecycle mutex, or credential write is held during KDF work. Verification reads the current enabled actor/credential snapshot, runs Argon2id, then reads and compares the actor, credential state, generation, salt, verifier, method, and parameters again before returning the actor reference. A revocation/deactivation observed during the KDF fails closed. This is a before-return freshness check, not an atomic authenticated-session issuance or guarantee against a state change immediately after that check. A future caller must bind the result to fresh server-side identity and revalidate current authorization.

## Qualification and limits

Synthetic encrypted temporary databases cover persistence/reopen, NFC/non-ASCII passwords, wrong password, unique random salts, missing/disabled credential and actor, malformed versions/parameters, invalid/excessive inputs, constant-time comparison path, stored-verifier rejection, process-wide active/queue admission across verifier instances, cancellation, credential/actor state change during KDF, lifecycle constraints, and no plaintext in covered encrypted artifacts. Existing catalog, identity, migration, backup, exact-money, rollback, restart, and authorization regressions remain in the hosted suite.

The gate is process-local, not coordinated across multiple independent OS processes. Attempt-rate controls, credential blocklists, production provisioning/recovery, TLS, sessions, CSRF/origin protection, device enrollment, owner bootstrap, and any public authentication endpoint are out of scope. The verifier is not wired into the live app or HTTP. Hosted Windows is not physical Windows 10 qualification. Hosted RSS/latency does not pass the 2-GiB hardware gate; active-page storage authentication, anti-rollback, power-loss durability, real-data security, full source provenance/notices, and public binary distribution remain open.