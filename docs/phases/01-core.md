# Phase 1 — durable core

Read §02, §11 SEC-01/02/03, §12, §13, §14 OPS-01/02/03/04/05, §15–18 selectively for each slice. Use Phase 0 decision records before selecting dependencies. No real data until production security gates are met.

- 1A: application lifecycle, portable data paths and typed validated configuration; owner setup, demo isolation and versioned migrations. Avoid implicit owner login.
- 1B: chosen qualified storage adapter; transaction boundaries, exact money primitives, stable IDs, migrations, audit/outbox, idempotency and optimistic conflict semantics. Prove restart, failure/rollback and tests of actual chosen driver.
- 1C: identity/credentials, role and user permissions, device enrollment/session lifecycle; authorization must live in core + API, not only client. Server-side preferences/versioning base.
- 1D: event transport and bounded replay/snapshot with permission filters; single process, no background daemon. Initial UI shell and setup/diagnostics. Minimal recoverability and backup API, real data fail closed until end-to-end encryption/restore/TLS validated.
Gate: reproducible Linux and Windows cross-build status, durable fixture transactions and isolated demo, auth/invalid-key/restart evidence; explicitly record all unresolved security/platform gates. Stop here before commercial feature scope if required foundations fail.
