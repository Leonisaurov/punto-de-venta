# Phase 2 synthetic draft account service

Status: bounded synthetic domain/service slice. This is not a Phase 2 completion or production authorization.

## Scope

Schema v7 adds an open-account aggregate and retained draft-line rows. An account starts without a table or modality; this slice has no table or modality field and does not infer one. Internal `orderservice.Service` supports authenticated account opening, read, draft-line addition, and quantity edit. It is not wired into HTTP or the UI.

Each line captures the authorized live catalog product ID, name, product version, integer unit price, currency/scale, integer quantity, exact checked line total, line version, actor IDs, and timestamps. Product and active-category state are read in the same encrypted lease transaction. A line quantity edit keeps the original product and unit-price snapshot. Account totals are computed from stored integer line totals and checked for overflow; there is no floating-point arithmetic. A configured account currency is supplied explicitly when constructing the service.

## Authorization and commit

`orders.read` protects account snapshots. `orders.draft.edit` protects open, add, and quantity-edit operations. No role or permission defaults are seeded. Every call validates the current session and resolves current identity/permissions under the same installation lease and transaction. Account and line expected versions are checked before writes; concurrent stale commands return an explicit conflict.

Commands use the existing `idempotency_records` table with installation-local scope `orders/v1/actor/<server-resolved actor id>`. The request fingerprint includes operation, key, normalized command and expected versions. Current authorization is checked before replay. A matching replay returns its stored result without another domain/audit/outbox write; changed intent on the same actor/key is rejected.

Account/line state, append-only audit record, durable outbox event and idempotency result commit together in one SQLite transaction. Trigger-injected failures at each write boundary are verified to roll back account version and every partial effect. The outbox is storage only: this slice has no publisher or kitchen consumer.

## Confirmation gate

`ConfirmDraft` returns `ErrConfirmationBlocked` and performs no transaction or write. The current catalog has no model for required variants, modifiers, or defaults, so the service cannot prove that a required choice was made or capture its historical rule/price. The installation also has no inventory tracking/reservation contract; ORD-03 / INV-02 require confirmation and inventory effects to be coherent and atomic before work can be executable. No incomplete line is confirmed, no kitchen task is emitted, and no stock is reserved or changed.

Next dependencies: Phase 2A catalog choice/default definitions and exact applied-price snapshots, followed by the Phase 2B confirmation/account-history operation that integrates the reviewed INV-02 reservation policy transactionally. Client pending-intent preservation and explicit reconciliation after reconnect remain a separate gate before disconnected commercial mutations. Device binding/revocation and production sessions remain separate security gates.

## Coverage and limits

Synthetic encrypted Vault/SQLite tests cover two fictional operators, concurrent add/edit with explicit stale conflict and refreshed retry, exact concurrent replay, changed-intent key conflict, $0 line, catalog price changes with earlier snapshots preserved, quantity and total overflow, permission denial before replay, other-actor and other-installation key scope, encrypted-vault reopen/relogin, retained audit before/after line history, and rollback injected at domain, audit, outbox and idempotency writes. Exact code SHA `96398fb1f26c8a3fa95baf3de5e8719a3d4a20b7` passed app/race/Firefox run [52933486445](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52933486445) 3/3 and platform run [52933491710](https://github.com/Leonisaurov/punto-de-venta/actions/runs/52933491710) 5/5. Firefox is cumulative regression coverage only; no account UI exists. Artifact ID `18316188224` uploaded, but its download returned HTTP 403 and the images were not inspected here.

Not implemented: public route/UI, table or modality assignment, variants/modifiers/defaults, confirmation, kitchen, inventory/reservations, stock, service rounds, moves/splits/joins, payments, cash, fiscal behavior, client-side pending-command storage/reconciliation, real data, production auth, LAN/device enrollment or device revocation.
