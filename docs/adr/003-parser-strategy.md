# ADR-003: Parser strategy — native parsers in production, ported walk as test oracle

Status: DONE (2026-06-11) — Go flip complete; go/parser is primary for Go files.
TS adoption pending upstream API availability.

## Go: stdlib go/parser in production; tree-sitter walk kept for comparison

Decision: promote the `go/parser`+`go/ast` walk (today's D-2/D-3 fallback) to
the PRIMARY production scanner for Go files. The gotreesitter-based Go walk is
retained in the codebase as a **test oracle**: a differential test runs both
walks over the fixtures and a real corpus and asserts identical emission
(nodes, contains edges, unresolved refs). Parity with the original stays
enforced by the golden harness as before.

Why:
- go/parser parses all valid Go correctly and fast — the file that costs
  gotreesitter 330 s / 7.7 GB parses in milliseconds. Removes the parse
  timeout, the RSS spike, and the fork dependency from the Go path entirely.
- Feasibility proven: the fallback walk already achieves exact node parity
  (292/292 on the pathological file; 0/0 per-file across specscore-cli).
- Upstream quirks (UB-1 …) are reproduced deliberately in the walk — the
  golden harness keeps that honest.

Precondition to flip: the edge-parity work must first make both walks'
reference emission identical; flip lands only with the differential test
green plus the full golden suite.

## TypeScript: gotreesitter now; microsoft/typescript-go when its API opens

Decision: stay on gotreesitter for TS/JS in v1 (both pathological cases seen
so far were Go-grammar-specific). Adopt **microsoft/typescript-go** (the
official TS compiler natively in Go — Apache-2.0, the TS 7 / tsgo line) as
the TS scanner once Microsoft exposes a public Go API; today the entire
implementation sits under `internal/` and is deliberately unimportable.

Owner positioning: this is a **future competitive advantage** — when TS 7
codebases arrive, codegrapher parses them with the official, much faster
native parser while the Node-based original cannot. Same parity discipline
applies: the new walk must reproduce the spec'd shapes (incl. UB-2/UB-3)
until a deliberate divergence.

## Resolution: go/types as post-v1 opt-in accuracy mode

gopls is rejected as a vehicle (editor daemon, unsupported as a library,
breaks the single-binary story). `go/packages`+`go/types` is recorded as a
post-v1 OPT-IN resolver mode (e.g. `--resolver=types`): type-checked call
binding that is deliberately MORE accurate than the original's heuristics —
a documented divergence, never the default while drop-in parity is the goal.
Cost note: requires package loading (module downloads, much higher memory/
time) — another reason it stays opt-in.

### Amendment 2026-12-25 (owner-approved): built-in inference is on by default

The decision above kept type-based resolution opt-in for two reasons: the cost
of package loading, and parity with the original tool, which resolves by name.
The built-in inference has no such cost, but its links do differ from the
original's. This amendment departs from parity on purpose, for indexes that
cover several Go modules, because correct links matter more there:

- **On by default:** the built-in inference in `resolve/`. In an index that
  covers several Go modules it follows types through the parsed source of the
  indexed files. It loads no packages, downloads no modules and never reads the
  module cache, so the cost note above does not apply to it. An index that is a
  single module at its root keeps the name heuristics.
- **Still opt-in:** a resolver built on `go/types` with package loading.
- **Still rejected:** gopls.

Measured on 22 repositories indexed together, against `go/types` as the
reference. Both builds follow imports between modules and fall back to name
heuristics within one; neither column describes the release before this feature.

- **Explicit types only:** commit `512ba2c` with a local patch, not committed,
  that lets a receiver's type come only from a written type. Results of calls,
  `x := T{}` and types reached through a field are not followed.
- **Built-in inference:** commit `512ba2c` as it is.

| | Explicit types only | Built-in inference |
|---|---|---|
| Correct links between modules | 29,464 | 38,012 |
| Wrong links within a module | 20,163 | 3,050 |
| Index time | 161 s | 138 s |

Limits: each figure comes from a single run, so the difference in index time is
probably noise. Files that the type checker could not process are left out of
the counts. The inference takes about 300 lines more than linking only
explicitly written types; `resolve/go_*.go` is about 2,300 lines in total,
without tests.

Untested option: `go/types` with a stub importer, which would check the indexed
source without loading anything else and might replace the hand-written
inference.
