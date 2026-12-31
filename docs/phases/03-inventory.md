# Phase 3 — inventory and providers

Read §02, §07 (INV), §04/06 targeted transitions, §05 optional product inventory, §11 permissions. Work in slices.

- 3A: optional stock per product, availability vs physical vs reserved and delivered-unpaid, transactional reservation on confirmation. The service foundation now stores explicit tracked/on-hand/reserved integer state and atomically reserves on synthetic order confirmation. Still implement delivery, cancellation/release, returns/restocking, negative policies and movement audit before real inventoriable operations. No decrement again on payment.
- 3B: receipts, providers optional / create on fly, cost, notes, date, merma/adjustments and other specified movements. No invented stock movement. Restocking only if actually returned.
- 3C: blind count, first count durable before expected/difference, explicit revisions, assisted/open modes, authorization and concurrency at reconciliation cut. Do not treat revisions as proof of fraud.
Gate: last-unit concurrent order, cancel reservation, delivery and prepay, negative policy, blind count permission and movements while counting, restart and rollback. Assert exact quantities and no stock leak/double decrement.
