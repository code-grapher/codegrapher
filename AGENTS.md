# CLAUDE.md — project policies (codegrapher)

codegrapher is a behavior-parity Go port of codegraph
(github.com/colbymchenry/codegraph, MIT; local checkout at `../codegraph`).
See AGENT-BRIEF.md for the original mandate, KNOWN-BUGS.md for the parity
policy and bug ledger.

## Quiet-experiment policy (LIFTED, 2026-12-10; originally 2026-06-11)

The initial quiet-experiment hold is **lifted** by owner decision (2026-12-10).
CodeGrapher is positioned openly on its own terms as **CodeGrapher Intelligence**,
while preserving full and honest attribution:

- Attribution stays everywhere it belongs: `LICENSE`, `NOTICE`, `README`, and
  public documentation keep the MIT attribution to `github.com/colbymchenry/codegraph`.
- Bug fixes, benchmarks, and public OpenFlange/Meaningful Engineering
  architecture work may now be discussed and published openly.
- Upstream outreach or PRs to `github.com/colbymchenry/codegraph` are permitted
  where helpful and clearly attributed.

## Mandate change (owner decision, 2026-06-11, supersedes bug-for-bug parity)

**Backward compatibility with codegraph is no longer a goal. Speed and
correct behavior win.** The original-derived goldens proved the port
faithful (verified baseline achieved); from here:

- Reproduced upstream bugs (KNOWN-BUGS §A) are TO BE FIXED, not preserved.
- Where our behavior is more correct than codegraph's, keep ours and
  document it.
- Goldens get re-baselined against OUR OWN output (deterministic
  self-goldens = regression net). The original-capture scripts remain for
  informational comparison only.
- CLI verbs and JSON shapes stay stable unless there's a concrete reason
  to change them (don't break consumers gratuitously — but bug-shaped
  output is a concrete reason).

## Current focus (owner, 2026-06-11): Go first

Go language support is the priority; TypeScript effort is PARKED for now
(budget). Park list: TS-side bug fixes (UB-2/UB-3), TS edge-cluster work
beyond what the Go repo needs, typescript-go adoption (task #15). Don't
spend tokens/agents on TS until the owner unparks it.

## New-language work un-parked (owner decision, 2026-06-14)

The owner un-parked new-language support for **Python, then C# and Java**
(Python first as the template). This is additive language coverage, not the
parked TS bug-fix work above — TS-side bug fixes (UB-2/UB-3) remain parked.
Each new language gets full intelligence (symbols + cross-file resolution),
its own deterministic self-goldens, and its own spec → plan → implementation
cycle. See docs/superpowers/specs/2026-06-14-python-extraction-design.md.

## Standing rules

- **Goldens are immutable by hand.** Never hand-edit testdata/golden/**.
  Changes happen via re-baseline scripts; after the mandate change above,
  the spec source is our own deterministic output (original captures, when
  needed for comparison, must use Node 22 — never Node 26, see KNOWN-BUGS
  B-2).
- Bugs that crash, corrupt, or hang are fixed immediately, always.
- **License:** codegrapher is Apache-2.0 (owner decision); the original's MIT
  notice must be preserved in attribution (NOTICE).
- **CGO_ENABLED=0** is a launch requirement (single static binary,
  cross-compilation). Parser is gotreesitter via a patched fork
  (go.mod `replace` → github.com/trakhimenok/gotreesitter) until upstream
  PR odvcencio/gotreesitter#113 merges; remove the replace before advertising
  library consumption (replace doesn't propagate to importers).
- Gates for any change: gofmt, go vet ./..., CGO_ENABLED=0 go build ./...,
  CGO_ENABLED=0 go test -count=1 ./... — all green, fixture goldens and the
  46-golden binary parity test included.
