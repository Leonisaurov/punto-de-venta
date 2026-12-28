# Phase 4 — caja, payment and historical sale

Read §02, §08 PAY, §09 CASH-01/02, §11 permissions and device restrictions; §07 for stock integration and §10 for documents. Only one subset per slice.

- 4A: opening cash fund, actual payment methods/subtypes, partial/mixed and change, explicit requests vs authorized finalization, close immutable commercial sale; exact centavos/idempotent retry. Confirm debit/credit only when actually known.
- 4B: optional planning per group/amount/products/percentage, remainder and cent rounding; discounts and tip calculator vs registered tips/repartition. Plan is not a payment.
- 4C: post-close corrections, refunds/replacements, original/history/consolidated projections, pending differences; independent fine permissions. Deferred/debt accounts and later payment, no ordinary pending closing.
- 4D: cash movements and blind first count, revisions, optional card/transfer reconciliation, day-close. Sensitive expected balances must not leak via API/events.
Gate: authoritative exact settlement, no duplicated charge/stock, historic original intact after corrections, cash/tips/debt reconciliation, denial of unauthorized payment. Payment requests offline are never confirmed cash.
