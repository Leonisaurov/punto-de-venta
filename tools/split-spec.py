#!/usr/bin/env python3
"""Generate byte-identical sections and line index from the single canonical spec."""
from pathlib import Path
import argparse
import hashlib
import re

root = Path(__file__).resolve().parents[1] / "docs" / "spec"
master = root / "punto-de-venta-especificacion-maestra.md"
source = master.read_bytes()
matches = list(re.finditer(rb"(?m)^## (\d+)\. ([^\r\n]+)", source))
assert matches and [int(m[1]) for m in matches] == list(range(len(matches))), "Unexpected section numbering"
names = [
    "interpretation", "vision", "invariants", "ux", "orders", "catalog",
    "kitchen", "inventory", "payments", "cash-reports", "print-invoicing",
    "security-network", "encryption", "architecture", "operations",
    "contingency", "roadmap", "qualification", "open-decisions", "references",
]
chunks = [(root / "sections" / "_frontmatter.md", 0, matches[0].start(), "Front matter")]
for i, m in enumerate(matches):
    n = int(m[1])
    name = names[n] if n < len(names) else "section"
    end = matches[i+1].start() if i+1 < len(matches) else len(source)
    chunks.append((root / "sections" / f"{n:02d}-{name}.md", m.start(), end, m[2].decode()))
assert b"".join(source[a:b] for _, a, b, _ in chunks) == source
rows = [
    "# Specification reading index",
    "",
    "The full master is authoritative. The generated extracts below are exact bytes, not summaries.",
    "Use the active phase card to choose specific files; never read all chapters as a context dump.",
    "",
    f"Canonical SHA-256: `{hashlib.sha256(source).hexdigest()}`",
    "",
    "| File | Original section | Master lines | Bytes |",
    "|---|---|---:|---:|",
]
outputs = {}
for path, a, b, title in chunks:
    outputs[path] = source[a:b]
    first = source[:a].count(b"\n") + 1
    last = source[:b].count(b"\n") + (0 if source[:b].endswith(b"\n") else 1)
    rel = path.relative_to(root).as_posix()
    rows.append(f"| [{path.name}]({rel}) | {title.replace('|', chr(92)+'|')} | {first}–{last} | {b-a} |")
outputs[root / "INDEX.md"] = ("\n".join(rows)+"\n").encode()
arg = argparse.ArgumentParser()
arg.add_argument("--check", action="store_true")
opts = arg.parse_args()
if opts.check:
    mismatches = [str(p.relative_to(root)) for p, expected in outputs.items()
                  if not p.exists() or p.read_bytes()!=expected]
    extra = set((root/"sections").glob("*.md"))-set(outputs)
    assert not mismatches and not extra, f"Outdated extracts: {mismatches}; extras: {sorted(map(str,extra))}"
    assert b"".join(p.read_bytes() for p, _, _, _ in chunks) == source
    print(f"Verified {len(matches)} exact sections and front matter; SHA-256 {hashlib.sha256(source).hexdigest()}")
else:
    (root/"sections").mkdir(exist_ok=True)
    for p, expected in outputs.items():
        p.write_bytes(expected)
    print(f"Generated {len(matches)} exact sections and front matter.")
