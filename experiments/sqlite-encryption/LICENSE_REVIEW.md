# Experimental dependency license review

Scope: actual Go package imports of this isolated experiment, as reported by `go-licenses` in Actions run `52226048379`, plus manual review of the upstream license files for entries classified as unknown. Versions and module checksums are recorded in `module-versions.txt`, `go.mod`, and `go.sum`. This review is not a legal opinion or a production adoption decision.

| Module / package | Examined version | License finding | Source |
|---|---:|---|---|
| `github.com/ncruces/go-sqlite3` | `v0.39.1` | MIT | [Upstream LICENSE](https://github.com/ncruces/go-sqlite3/blob/v0.39.1/LICENSE) |
| `github.com/ncruces/go-sqlite3-wasm/v6` | `v6.9.35500` | Upstream `LICENSE` is MIT No Attribution (MIT-0) for material other than translations; its tagged README says translated upstream code retains its original authors' licenses. SQLite is public domain. The inventory tool labels this mixed-provenance module `Unknown`, so it is preserved as an explicit, manually reviewed exception rather than relabeled as uniformly MIT-0. | [Tagged LICENSE](https://github.com/ncruces/go-sqlite3-wasm/blob/v6.9.35500/LICENSE), [tagged README](https://github.com/ncruces/go-sqlite3-wasm/blob/v6.9.35500/README.md), [SQLite copyright](https://sqlite.org/copyright.html) |
| `github.com/ncruces/julianday` | `v1.0.0` | MIT | [Upstream LICENSE](https://github.com/ncruces/julianday/blob/v1.0.0/LICENSE) |
| `golang.org/x/crypto` | `v0.62.0` | BSD-3-Clause | [Upstream LICENSE](https://cs.opensource.google/go/x/crypto/+/v0.62.0:LICENSE) |
| `golang.org/x/sys` | `v0.51.0` | BSD-3-Clause | [Upstream LICENSE](https://cs.opensource.google/go/x/sys/+/v0.51.0:LICENSE) |
| `lukechampine.com/adiantum` and `internal/xchacha` | `v1.1.1` | MIT | [Upstream LICENSE](https://github.com/lukechampine/adiantum/blob/v1.1.1/LICENSE), [internal package LICENSE](https://github.com/lukechampine/adiantum/blob/v1.1.1/internal/xchacha/LICENSE) |

The report also contains the experiment's own module as `Unknown`; that is project code covered by the repository-root `AGPL-3.0-only` license, not a third-party dependency. CI permits only this local-module row and the exact `go-sqlite3-wasm/v6` row as `Unknown`; any other unknown license fails the inventory check.

The upstream README describes generated SQLite and supporting-library translations whose original licenses remain in effect. SQLite's public-domain status is confirmed by its own copyright page. This small experiment did not perform a file-by-file provenance audit of every generated supporting-library source; keep the mixed-provenance note and do not treat this report as a complete legal or supply-chain audit for a production distribution.