# Current engineering checkpoint

Status: READY TO PUBLISH — targeted review classified the flagged references as public documentation, not confidential installation data. The public repository has not yet been created and nothing has been pushed.
Canonical repository: <https://github.com/Leonisaurov/punto-de-venta> (not yet created).
Active phase: 0 — Foundation.
Next slice: create the canonical public repository, publish only the clean `develop` root commit, then qualify that exact published SHA in GitHub Actions.
Git branch / HEAD: local `develop`, one clean root commit ready for publication, no remote configured. Author identity is repository-local and uses GitHub’s ID-based `noreply` format; the commit includes Junie as co-author. No prior history is included; record the final amended SHA after publication.
Implemented: the demo CLI/server, explicit demo mode, loopback-only binding, `/healthz`, `/version`, bounded HTTP settings, graceful shutdown, and focused tests are present. Tests and compilation have not run.
Specification: revision 0.4 and UX-06 are retained; `python3 tools/split-spec.py` and `--check` passed, generating and verifying 20 exact sections (SHA-256 `8d1fa82ae975708314ff6425b386768a0a3dfe78104a1a34453b81de14de07a7`). The canonical license is GNU AGPL v3, SPDX `AGPL-3.0-only`.
Evidence and gates: see `docs/engineering/EVIDENCE.md`. Source completeness, owner confirmation, commit-metadata review, tracked-tree audit (57 files; no sensitive-pattern matches or binaries), specification consistency, and scoped whitespace checks passed. The previously flagged §19 material is public SAT/WhatsApp documentation with a public document identifier; related router/modem mentions are generic qualification requirements, not installation-specific configuration. The workspace-wide layout checker timed out; remote CI and product qualification remain pending.
Resource limits: local RAM admission is below the unchanged reserve. Source-only work is permitted; do not run local Go builds/tests, dependency installation, server execution, TCR runtime probes, or graphical workloads until fresh admission passes. Do not lower thresholds.
Public record policy: machine-specific measurements, personal filesystem paths, account-administrative data, and prior private history are intentionally excluded. The original working directory and its confidential evidence remain untouched.
Exact next action: create `Leonisaurov/punto-de-venta` as public, publish only `develop`, and record the exact published SHA and Actions results. Preserve both older private repositories.
