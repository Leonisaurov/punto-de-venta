# Phase 2 — restaurant ordering and kitchen

Read §02 always; §04 (ORD), §05 (CAT), §06 (KIT), §03 (relevant UX), §07 INV-02 for atomic reservation contract; §11 permissions and §13 real-time. Read one module at a time.

- 2A: catalog, categories, original name-first search, variants/modifiers/defaults and unit prices with historical snapshot. Test mandatory choice and distinct modifiers, free items and critical allergy notes.
- 2B: tables, layout/list and account modalities, draft/confirm, moves/splits/joins with identity and history; concurrency tests. The current bounded service implements account confirmation snapshots, explicit account modality selection/snapshot, and atomic reservation of explicitly tracked products. Modalities are independent from tables. Table layout/assignment and the remaining account lifecycle stay open.
- 2C: station assignment, rounds, preparation/acceptance/complete and separate delivery states; no duplicate tasks; policy-controlled changes and explicit audit. Bound filtering/visibility by permission.
- 2D: promotions/discount calculation, anticipated orders and chronological vs consolidated view. Keep payment and fulfillment separate. Define integration for stock reserve/deliver/cancel in one transaction before any real inventoriable operation; Phase 3 completes it.
Gate: two concurrent fictional clients can add independently, kitchen sees permitted committed changes and correct statuses, retries do not duplicate and historical price/options preserved. Confirmation and tracked last-unit reservation are synthetic service coverage; delivery/cancellation, client flow, kitchen integration and all production gates remain separate. Do not infer stock for products without explicit tracking state.
