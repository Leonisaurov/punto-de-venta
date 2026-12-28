# Phase 7 — release qualification, not new features

Read §16–18 as checklist; pull only requirement sections for failing or unverified cases. Read resource policy and evidence ledger.

- 7A: CI exact SHA native Linux/Windows and cross-architecture builds, unit/integration/concurrency/negative tests, browser qualification, deterministic fixture and protected-main policy. Heavy benchmark CI. Wine targeted optional smoke, separate from native Windows evidence.
- 7B: actual restaurant hardware/Windows 10 architecture, iPad/phones, USB printer, router and local connectivity/Internet outage; owner-approved non-production setup. Measure performance (core vs client), memory, CPU, startup, storage, latency, reconnects and power-loss recovery. CI hardware is not target hardware.
- 7C: portable release, docs/first-run/recovery and signed-update or clearly unresolved update scope. Confirm no credential, keys, fixture personal data or local paths in shipped assets. No production data before all mandatory gates verified; report exact target gaps.
Gate: evidence-linked requirement traceability, exact version/CI SHA and release reproducibility; failing/pending checks must remain visible. Do not claim production readiness based on generic tests.
