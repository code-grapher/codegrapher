---
name: codegrapher
description: Use CodeGrapher to index a repository and trace symbol relationships before changing code.
---

# CodeGrapher

Use CodeGrapher when you need evidence about code relationships in the current
repository: symbol definitions, callers, callees, or the impact of a change.

Start by checking whether the repository is indexed:

```sh
codegrapher status --format json
```

If it is not initialized, index it once from the repository root:

```sh
codegrapher init
```

Refresh a previously initialized index after source changes:

```sh
codegrapher sync
```

Read commands (`status`, `query`, `node`, `callers`, `callees`, `impact`,
`path`, `files`, `affected`, `context`, `stacktrace`, `trace`,
`coverage targets`) open the index read-only and never modify it or scan for
changes; they answer from the index as it is. Add `--refresh` to run `sync`
first. (`serve` is read-only only as `serve --mcp` / `--api` without watch; the
default `serve`, which includes watch, owns a read-write handle and rejects
`--refresh`.) `codegrapher status` reports pending changes (use `--no-pending` for a
cheap stats-only call; `pendingChanges` is then `null`). An index from an older
release fails with an "index needs upgrade" error (exit code 3); run
`codegrapher sync` or add `--refresh`.

An answer that warns that the index is being updated or that an update was
interrupted may be incomplete: never take it as proof that something does not
exist. Ask again after the update, or run `codegrapher sync`. In JSON the warning
is the field `indexWarning`; an answer that is normally an array is then its
`results`.

For continuous freshness, compose the foreground server or start the durable
background owner:

```sh
codegrapher serve --watch
codegrapher daemon start
codegrapher daemon status --format json
codegrapher daemon stop
```

`serve` without capability flags enables every capability available in that
release; explicit flags select only those capabilities. `codegrapher watch`
remains a compatibility entry point for foreground watching.

Discover symbols with compact machine-readable metadata before loading source:

```sh
codegrapher query "<symbol>" --brief --format json
```

Then retrieve the selected semantic unit rather than a surrounding file chunk:

```sh
codegrapher node "<qualified-symbol>" --source --relations
codegrapher node "<symbol>" --file path/to/file.go --source
codegrapher node "<id-from-query-brief>" --source=footer
```

`node` writes Markdown by default. With `--source`, it first writes compact
JSON-shaped metadata in a fenced `json` block, then raw unescaped language
fences for the source; this is easier for an agent to read than code escaped
inside JSON. `--format json` is available for automation and always returns an
array (also for one requested symbol). Source ranges are line-bounded from the
index, not universal AST byte ranges.

For a batch, `--source=footer` prints all metadata and relationships first,
then a `## Sources` section. `--source` is shorthand for `--source=footer`.
Use `--source=inline` when each source should follow its symbol header.
Footer mode is text-only; JSON may use only inline source.

If a bare name has multiple definitions, `node` returns compact candidates and
never guesses a body. It exits non-zero as a disambiguation response; retry it
with `node "<exact id>" --source` (or `--file` / `--line`) using a candidate
from `query --brief`. Do not fall back to grep or a surrounding-file read.

`node` reads the index as it is and does not refresh it. When `--source` is
requested it verifies the current file bytes against the indexed hash: if the
file changed since indexing it withholds the source, marks the result
`"stale": true`, and tells you to rerun with `--refresh`, which syncs the index
first and then returns current source. It never slices a stale range. `path
--source` and `stacktrace --source` behave the same way (source withheld,
`freshness.stale`, exit 0); `context` still fails and names `--refresh`.

In a fresh linked Git worktree you do not need `init`: the first command that
needs an index (any query, `sync`, `index`, `serve`, `daemon`, `watch`, or
`init` itself) seeds the worktree's own index from the canonical clone's index
— a copy-on-write clone where the file system supports it — and catches it up
incrementally, typically in about a second. It never writes to the canonical
clone; with no canonical index it builds a fresh one. `status` is read-only and
never seeds. Opt out with `--no-worktree-seed` or `CODEGRAPHER_WORKTREE_SEED=0`.
With seeding off, commands refuse an index owned by another checkout (a
worktree nested inside the canonical clone would otherwise borrow it); run
`codegrapher init` from the worktree for a local index. Explicit initialization
paths are exact and do not walk up to an initialized ancestor.

When an agent knows an entry point and a target but not the intermediate
implementation route, ask CodeGrapher for one bounded static path before
loading bodies:

```sh
codegrapher path "main" "NewRootCmd" --max-hops 8
codegrapher path "<start-id>" "<target-id>" --source=footer
```

`path` follows only directed `calls` edges and returns a deterministic shortest
route with call-site locations and provenance. It does not guess ambiguous
endpoint names; use the exact IDs in its compact candidates. Default output is
metadata/signatures. `--source=footer` emits that metadata before deduplicated
raw Markdown code blocks; `--source=inline --format json` is available when
automation needs code in JSON. It is bounded by `--max-hops`, `--max-nodes`,
and `--max-edges`; respect a truncated result before requesting a wider search.

When debugging a runtime failure, map the supplied trace directly instead of
searching each `file:line` frame by hand:

```sh
codegrapher stacktrace panic.txt
pbpaste | codegrapher stacktrace --source=footer
```

`stacktrace` recognizes Go, V8 JS/TS, Python, JVM, .NET, Rust, and generic
location frames. It preserves runtime frame order and labels unmatched or
ambiguous frames instead of guessing. It selects the smallest enclosing
callable for a unique file+line match and deduplicates recursive/repeated
source bodies. Runtime stack adjacency is not claimed to be a static graph
edge. Use `--revision <deployed-git-sha>` when the trace must match a known
checkout. A `mismatch` or `stale` frame is evidence to investigate, not a
source-read instruction; CodeGrapher withholds source in those cases.
Both commands take a short consistent read lock after freshness checking. If
an index writer is active, retry rather than trusting a graph/source
combination from a partial update.

Use relationship verbs when you need a wider or transitive answer:

```sh
codegrapher callers "<symbol>"
codegrapher callees "<symbol>"
codegrapher impact "<symbol>"
```

Text is the cheapest form to read. Answers show 20 results, production code
first, and state the total: when it says more exist, `--limit 0` shows all.
`impact` lists direct callers; `--all` adds the indirect ones. A path indented
under a directory continues that directory. JSON has `total` and `truncated`;
`impact --format json` is complete, so give it `--limit` for shared symbols.

In Go, `callers`, `callees`, `impact` and `path` accept `--across-repos` to
include other repositories cloned nearby, each through its own index. Use it
before changing an exported symbol, instead of searching each clone. Run it in
the repository that declares the symbol. The answer may lack callers when it has a
`Skipped`, `Not asked` or `Not listed` line, or calls an index older than its
files; the first names the command that fixes it. `--limit 0` names all clones.

Before upgrading a Go library, run
`codegrapher upgrade-report <module>@<version>` in the repository that uses it:
it lists the used names that are gone, changed or deprecated there, without
editing or building anything. In a library, `codegrapher usage [<symbol>]` says
which repositories nearby use an exported name; run it before you remove one.
Neither proves that a change is safe, and "no use found" does not mean unused:
run the command that the report ends with.

Treat the graph as investigation evidence. `node --source` is the preferred
source read for indexed symbols; use ordinary file reads for docs, configs, or
when CodeGrapher reports a freshness error.

Writing or extending tests, or covering uncovered lines from a coverage
profile? Use the `codegrapher-test-context` skill's `context` command instead
of repeating `node`/`callees` per symbol — see that skill for the workflow.
