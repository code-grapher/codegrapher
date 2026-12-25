# codegrapher

A code intelligence tool that builds and queries a SQLite knowledge graph of every
symbol, edge, and file in a codebase. Written in Go; single static binary, no
runtime dependencies.

SpecsCore defines what software should do. CodeGrapher provides intelligence
about what software actually does. CodeGrapher discovers and understands
semantic dependencies. Rehearsal validates semantic compatibility.

CodeGrapher contributes implementation intelligence to **[Meaningful Engineering](https://meaningfulengineering.org)** (*"The ability to change systems must never outgrow our ability to understand and verify them."* — open engineering philosophy founded by Sneat Co.) and the **[Sneat Semantics](https://sneat.co/semantics/)** ecosystem.

Website: https://codegrapher.dev

## Video

<p>
  <a href="https://youtu.be/LQ5ls_C4hOE"><img src="assets/video/codegrapher-en-poster.webp" alt="Play the 1:32 film: CodeGrapher — map of your code" width="640"></a><br>
  ▶ <b><a href="https://youtu.be/LQ5ls_C4hOE">Watch the CodeGrapher film (1:32)</a></b>
</p>

Русская версия: https://youtu.be/UXK8lkRRyZM

## DataTug flagship: code intelligence during development

DataTug is our flagship product. CodeGrapher helps the team inspect DataTug's
code structure and trace relationships while developing it. [Open DataTug](https://datatug.app)
or read [how we build it with our tools](https://datatug.app/en/under-the-hood/tools-we-built/).

<!-- dev-approach:v1 -->
## Our approach to development

We build with our own tooling:

- **[SpecsCore](https://specscore.org)** — specify requirements as `SpecsCore.md` artifacts
- **[SpecStudio](https://specscore.studio)** — author & manage specs across their lifecycle
- **[inGitDB](https://ingitdb.com)** — store structured data in Git where applicable
- **[DALgo](https://dalgo.io)** — data access layer for Go
- **[cover100.dev](https://cover100.dev)** — drive toward 100% test coverage
- **[DataTug](https://datatug.io)** — query & explore data
<!-- /dev-approach -->

## Usage

```
codegrapher init [path]      Initialize .codegraph/ and build the initial index
codegrapher uninit [path]    Remove .codegraph/ from a project (asks first; --force skips that)
codegrapher index [path]     Full re-index
codegrapher sync [path]      Incremental re-index (`--init` initializes when missing)
codegrapher status [path]    Index stats and pending changes     (--json, --no-pending, --refresh)
codegrapher query <search>   Symbol search                       (-l limit, -k kind, --brief, --json)
codegrapher node <symbol>    Symbol metadata/source/relations    (--source[=footer|inline], --relations, --file, --line, --json)
codegrapher path <from> <to> One bounded static call path        (--max-hops, --max-nodes, --max-edges, --source[=footer|inline], --json)
codegrapher stacktrace [file] Map runtime frames to symbols       (--max-bytes, --max-frames, --revision, --source[=footer|inline], --json)
codegrapher files            Indexed file tree                   (--json)
codegrapher callers <symbol> What calls this symbol              (-l limit, --across-repos, --json)
codegrapher callees <symbol> What this symbol calls              (-l limit, --json)
codegrapher impact <symbol>  Blast-radius analysis               (-l limit, --all, --json)
codegrapher upgrade-report <module>@<version> What another version of a Go library
                              changes for this repository        (-l limit, --json)
codegrapher usage [<symbol>] Who uses this Go library's exports  (-l limit, --json)
codegrapher context <symbol...> Bounded test-writing bundle: source, types touched,
                              direct callees, existing tests, test helpers
                              (--coverage, --uncovered, --for test, --budget, --file, --line, --json)
codegrapher coverage <profile...> Ingest and compose Go profiles (--merge, --ref, --out)
codegrapher coverage targets   Rank functions by uncovered statements (--format json)
codegrapher compare          Compare Git refs and worktrees       (--json)
codegrapher affected [files] Test files affected by changed sources (--json)
codegrapher watch [path]     Compatibility foreground watcher  (--verbose)
codegrapher serve [path]     Composable foreground server       (--watch, --api, --mcp)
codegrapher daemon start     Background freshness owner
codegrapher daemon status    Daemon lifecycle/freshness health  (--json)
codegrapher daemon stop      Gracefully stop background owner
codegrapher export [path]    Export index as INGR snapshot files
codegrapher import [path]    Import an INGR snapshot into the local store
codegrapher unlock [path]    Remove a stale lock file
codegrapher version          Print version

Global: --no-worktree-seed   Do not seed a linked worktree's index from the canonical clone
```

[Compare two Git states](docs/comparing-states.md) to see which files, declarations and relationships changed.

### Coverage campaign

Generate focused Go coverprofiles from one unchanged, indexed checkout, then
ingest a coherent batch together:

```sh
go test -coverprofile=/tmp/part-a.out ./pkg/a
go test -coverprofile=/tmp/part-b.out ./pkg/b
codegrapher sync
codegrapher coverage /tmp/part-a.out /tmp/part-b.out --ref "$(git rev-parse HEAD)"
codegrapher coverage targets
codegrapher context MyFunction --coverage --for test
```

`coverage` joins hits for identical Go blocks. `--merge` accumulates a later
focused batch against stored coverage only when source hash, mode, exact block
layout, and ref agree. Without `--merge`, files in the supplied profiles are
replaced. Mixed profile modes and differing block layouts are rejected. The
CLI also refuses a profile older than a matching source file or an index that
differs from the checkout. Profiles must come from the indexed checkout;
coverprofiles do not themselves contain a source hash, so copying an old
profile and changing its timestamp cannot be detected. After production source
changes, regenerate profiles and ingest without `--merge` to reset affected
files. `codegrapher sync` marks earlier coverage stale when its file hash no
longer matches. `codegrapher index` does the same and keeps the coverage of
unchanged files, even if it is interrupted.

The ranked inventory and percentages use Go `NumStmt`, not measured line
counts. `context --coverage` leaves source text copyable and puts the statement
summary, ref, freshness, and `hit`/`miss`/`partial`/`unmeasured` line states
beside it. `coverage targets --json` returns `targets` plus `staleFiles` so a
sync that replaces function nodes cannot silently hide old coverage. JSON
context returns structured `coverage` data. The older
`--uncovered` marker remains available; it includes partial lines and suppresses
stale coverage.

### Index several Go modules together

Run `codegrapher init` in a directory that holds several Go modules, such as a
folder of cloned repositories. An import path resolves to the indexed module
with the longest matching module path, so `callers`, `callees`, `impact` and
`path` follow calls from one module into another. Nested modules and `/vN` paths
work; dependencies outside the index are never fetched or read.

- If two indexed modules declare the same module path, imports of it from other
  modules are not linked, and `init` or `sync` prints a warning.
- A `replace` directive applies to the imports of the module that contains it.
  They link to the replacement if it is indexed, and to nothing if it is not.
  `replace` directives in a `go.work` file are ignored.
- A module whose go.mod has no `go` directive is stored separately and is not
  linked with the others. Separate indexes are linked only
  on request; see [`--across-repos`](#answers-across-cloned-repositories).
- A method call links across modules only when the receiver's type can be
  followed through the indexed source.

### Trace a precise code route

Use `path` when the entry and target symbols are known but the intermediate
calls are not. It returns one deterministic shortest directed `calls` path;
the default is signatures and locations, not source bodies.

```sh
codegrapher path main NewRootCmd --max-hops 8 --max-nodes 1000 --max-edges 5000
codegrapher path "function:exact-start-id" "function:exact-target-id" --source=footer
```

Each hop includes edge kind, call-site line/column, and extraction provenance.
Ambiguous endpoints produce candidates and require an exact ID. `--source` is
Markdown-only: `footer` writes compact JSON metadata followed by deduplicated,
raw language fences; `inline` is also valid with `--format json`.
The traversal is explicitly bounded by hops, visited nodes, and inspected
edges; a truncated result says so rather than silently broadening the search.

### Read a runtime stack without file-chunk hunting

`stacktrace` maps file-and-line runtime frames to the smallest enclosing
indexed callable. It accepts a trace file, `-`, or stdin:

```sh
codegrapher stacktrace panic.txt
pbpaste | codegrapher stacktrace --source=footer
codegrapher stacktrace trace.txt --source=inline --format json
codegrapher stacktrace prod-panic.txt --revision "<deployed-git-sha>"
```

Go, V8 JavaScript/TypeScript, Python, JVM, .NET, Rust, and generic
`file:line[:column]` frames are recognized. Stack order and unmatched/external
frames are preserved. A stack is runtime evidence, so adjacent frames do not
need a static graph edge. Source is deduplicated for recursion and repeated
frames, and only returned after the indexed file hash is verified.
Input bytes and mapped-frame count are bounded. A runtime function name that
contradicts the symbol containing its `file:line` is reported as `mismatch`,
and a shifted line with a matching name in the same file is reported as
`stale`; neither silently returns source.

After refreshing, each command takes the index's short cross-process read lock
while it resolves relationships and verifies source. If indexing is active it
returns a busy/retry error rather than combining an old graph with new code.

### Short answers

`callers`, `callees` and `impact` show 20 results by default, production code
before tests, and always state the total and how many are tests. `--limit N`
changes the number and `--limit 0` shows all. `impact` prints a summary, the most
affected packages and the direct callers; `--all` lists every affected symbol.

```
Impact of changing "OpenDB": 663 affected symbols (itself included), 364 of them in tests, up to 2 calls away
Affected packages: 71; 10 with the most symbols shown
  47 core/spaces/facade
  …
Direct callers: 152, 47 of them in tests; first 20 shown, --limit 0 shows all
contacts/dal/
  contact_entry.go:38 function GetContactSpace
  get_contacts.go:33 function GetContactsByIDs
  …
```

JSON adds `total`, `tests` and `truncated`, and `direct` for `impact`.
`impact --json` stays complete unless `--limit` is given.

### Answers across cloned repositories

`callers`, `callees`, `impact` and `path` accept `--across-repos` for Go. Each
clone keeps its own index; CodeGrapher links them by the module paths in
`go.mod` when you ask, and only reads the others.

```
$ codegrapher callers Greet --across-repos
Callers of "Greet": 105; first 20 shown, --limit 0 shows all
Repositories:
  15 this repository, indexed at 1a2b3c4d5
  90 app (/src/app), indexed at 9f8e7d6c5; it requires example.com/core v1.2.0, not the indexed one (1a2b3c4d5)
Skipped /src/old: its index has another format version; fix: codegrapher sync /src/old
Not asked: /src/app-copy; /src/app is used for example.com/app
```

It looks in the folders listed in `CODEGRAPHER_REPOS` (separated like `PATH`;
repositories or folders of them), then beside this repository and, in a linked
worktree, beside its canonical clone, then in a `<host>/<owner>/<repo>` layout.
Clones are found up to two folders below those places. A link to a clone directly
in such a place is followed; other links, and an index behind a link, are not.
The nearest clone of a module wins, and `replace` directives are followed.
Every clone that may hold more of the answer is named: one that was skipped, not
asked, or asked through an index older than its files. Of the clones not asked,
five are named, with three modules each, and the total; `--limit 0` names all.

Package-qualified names are followed, and methods when the calling file states
the receiver type. Other method calls are not guessed. The answer says "at least
N method calls" for them, because a type declared in another file cannot be
traced. JSON adds `repo` to results, and `repositories`, `skipped`, `notAsked`,
`notAskedTotal` and `unlinkedCallsAtLeast`. An incomplete index of another
repository is `skipped`; one of this repository gives an `indexWarning` (below).

### Before you upgrade a Go library

`upgrade-report` compares the version of a library that this repository uses
with another one, and lists the used names that are gone, changed or deprecated.

```
$ codegrapher upgrade-report example.com/lib@v1.4.0
example.com/lib v1.2.0 to v1.4.0: 1 gone, 1 changed, 0 deprecated, 12 without a change found, at least 3 uses unchecked
  v1.2.0: module cache, commit 1a2b3c4d5
  v1.4.0: module cache, commit 9f8e7d6c5
Gone: 1
lib.Client.Send (method)
  app/mail.go:31 function notify
Changed; uses may break: 1
lib.New (function)
  was: func New(url string) *Client
  now: func New(ctx context.Context, url string) *Client
  app/main.go:12 function main
Unchecked: at least 3 uses
  3, a field that is declared in another way: lib.Client.Timeout (2), lib.Options.Retry (1)

This does not prove that the upgrade works. To prove it: go get example.com/lib@v1.4.0 && go build ./... && go test ./...
```

Methods and fields are resolved with Go's type checker, from the sources in Go's
module cache. If a module is missing there, the answer names the command that
fetches it, and what could not be resolved is counted as unchecked. `--limit 0`
lists every unchecked name. A method is only called gone if its type is still
there, plainly without it, and your code writes down the type of the value; the
methods and fields that a type gets by embedding are always unchecked.

It works for a repository that does not build, and changes nothing. Both versions
are read from Go's module cache, or else from a clone found as above; nothing is
downloaded or run. If a version is missing, the answer names the
`go mod download` command and the exit code is 1. A second process reads the
sources, for at most one minute and with at most 3 GiB of memory; if that does
not do, the answer says so and compares nothing. A new major version is given by
its own path, such as `example.com/lib/v2@v2.0.0`.
If a `replace` directive applies to that version, the report reads the
replacement, and says that the command at its end does not test the published
version.

The report cannot know about changed behaviour, uses through reflection or in
generated files that are not indexed, new methods of an interface that your code
implements, or upgrades that the library's own requirements force. Each name is
listed with one line per using function, also if that uses it more often.

`usage`, run in the library, gives the reverse: its exported names with the number
of functions and repositories that use them among the clones nearby, and the
version that each repository requires. `usage Client.Send` lists the functions.
"No use found in 5 repositories" does not mean unused: others are not known here.

Both need an index built by a version that records every use of a library. For an
older one they name the command and give no answer.

### Read-only reads, `--refresh`, and index upgrades

Read commands (`status`, `query`, `node`, `callers`, `callees`, `impact`, `path`,
`files`, `affected`, `context`, `stacktrace`, `trace`, `coverage targets`,
`upgrade-report`, `usage`) open the index **read-only**: they never migrate, convert, re-index, or create
`-wal`/`-shm` files, and they do not scan the tree for changes, except that `upgrade-report` counts
the Go files that changed since. (The one
exception is a linked Git worktree with no index yet, which gets a seeded one
first; see below.) The index uses
SQLite's default rollback journal (no WAL), so an idle reader holds no lock and
a concurrent `sync` is never blocked by one. `serve` is read-only only without
watch (`serve --mcp` and/or `--api`): the default capability set and `--watch`
make it the read-write owner that keeps the index current, and `--refresh` is
rejected there. Write commands (`init`, `sync`, `index`, `watch`, `daemon`,
`import`, `coverage`, `export`) write without fsync. A killed process does not
corrupt the index, but a power loss can: the index is derived data, so the
recovery is a rebuild (`codegrapher uninit --force`, then `codegrapher init`), which
corrupt-index errors say. `uninit` also deletes ingested coverage; ingest it again
afterwards. A database that holds coverage is written with fsync.

- `--refresh` (on every read command) runs a read-write sync first, then answers.
  Without it a command answers from the index as it is; `node`, `path` and
  `stacktrace` withhold source whose file changed since indexing and report
  `freshness.stale` with a `--refresh` hint (exit 0). `trace --refresh` also
  builds a missing trace projection.
- An index with an old schema, or one still in WAL mode from an earlier release,
  fails read commands with an "index needs upgrade" error (exit code 3) that
  names `codegrapher sync` and `--refresh`; either performs the upgrade.
- While an update runs, or after one was interrupted, answers may be incomplete.
  Every command, MCP tool and API response then says so and names the repair,
  `codegrapher sync`. JSON objects get a first field `indexWarning` (`state`,
  `message`, `command`); JSON arrays (`query`, `files`, `node`) become
  `{"indexWarning": ..., "results": [...]}`. `export` and `coverage` refuse to
  run. If a killed process left a transaction behind, read commands fail with
  the same advice (exit code 3).
- `status` is where staleness is reported: it scans for pending changes unless
  `--no-pending` is given (JSON `pendingChanges` is then `null`, "unknown", not
  zeros), prints what it can for an index needing upgrade plus the notice
  (exit code 3), and warns when `.codegraph/` is not Git-ignored or is tracked.
  `init` and `sync` repair the ignore entries (`.codegraph/.gitignore`,
  `.git/info/exclude`; a tracked `.gitignore` is never edited).
- With Git's `core.trustctime=false` or similar settings, `sync` can miss an edit
  that keeps the file's size and restores its modification time (as `cp -p`
  does); `codegrapher index` finds it.

### Git worktrees: seeded from the canonical clone

In a linked Git worktree that has no index of its own, the first command that
needs one — any read command, `sync`, `index`, `serve`, `daemon`, `watch`, or
`init` — seeds it from the canonical clone (the main working tree, found with
`git rev-parse --git-common-dir`) and catches it up incrementally. No manual
`init` is needed, and answers match a fresh index.

- The copy is consistent: each scope database is opened read-only and cloned
  while a read transaction keeps writers from committing, and the whole set is
  fingerprinted before and after so a canonical sync mid-copy forces a retry
  (a legacy WAL-mode file is byte-copied only when its WAL is empty). It is
  copy-on-write where the file system supports it (APFS `clonefile`,
  btrfs/XFS reflink) and a plain copy otherwise.
- Seeding never writes to the canonical clone, and never refreshes its index
  first: the worktree's own incremental pass is correct whatever the base looks
  like.
- Full builds and refreshes record the commit the index was built from and
  whether that tree was dirty. Seeded from a clean base, the first refresh diffs
  `<base>..HEAD` plus working-tree changes; otherwise it rechecks every file by
  content hash.
- With no canonical index, or when seeding fails, the worktree gets a full
  build. `status` stays read-only and never seeds. Parallel first commands in
  one worktree share a single seed: the others wait for its catch-up.
- Opt out with `--no-worktree-seed` or `CODEGRAPHER_WORKTREE_SEED=0`. With
  seeding off, a worktree nested inside the canonical clone is refused (or, for
  `status`, reported as a mismatch) rather than served the other tree's index.

A canonical index built by an older release (different extraction version)
is copied but then rebuilt in the worktree, so it saves nothing until the
canonical clone is next synced. On sneat-co/sneat-go (1,110 files) with a
same-version base, the first query in a new worktree took 0.3 s (no edits) and
1.2 s (13 edited files), against 5.2 s for a fresh `init`.

## MeaningGraph and ModelSpec

`init`, `index` and `sync` also index MeaningGraph `.meaning.yaml` files and
ModelSpec HCL/JSON declarations. Concepts, modules, entities, components, enums
and members retain their declared relationships, source locations and metadata. HCL/JSON twins share one semantic identity with both
source representations. Concept labels and synonyms are searchable with `query`.

The viewer provides Code, Models and Meaning filters, declaration details,
bidirectional model bindings and source links. Binding roles and mapping evidence
remain visible; parser and unresolved-reference diagnostics are retained.

Link code to a declaration with an explicit comment immediately before (within
three lines) or inside its symbol:

```go
// modelspec: implements shop.Invoice.total
// meaninggraph: references revenue
func Total() {}
```

The ModelSpec target uses `<module>.<entity>[.<property>]`; the MeaningGraph target
uses the concept ID. Ambiguous or missing targets produce diagnostics rather than
an accepted mapping. External pinned concepts remain unresolved without a
verified exact dependency source; indexing does not fetch dependencies implicitly.
Run `sync` after edits, moves or deletions to refresh the semantic relationships.

## Snapshot / viewer

`codegrapher export` writes the index as [INGR](https://ingr.io) snapshot files
that can be committed to the repo. `codegrapher import` seeds the store from a
committed snapshot, turning cold-start indexing into seconds. Committed snapshots
also power the codegrapher.dev browser viewer for symbol search and callers/callees
navigation without a local index.

## Language support

Go and TypeScript/JavaScript. Go files are parsed by the standard library
`go/parser`; TypeScript/JavaScript are parsed via
[gotreesitter](https://github.com/odvcencio/gotreesitter) (pure Go, no CGO).
`go.mod` files are also indexed, producing module and dependency nodes with
require/replace/exclude relationships. `package.json` files are likewise
indexed, producing module and dependency nodes across `dependencies`,
`devDependencies`, `peerDependencies`, and `optionalDependencies`, stored in a
dedicated node scope merged into JS/TS queries.

## Installing and upgrading

`codegrapher install` lists and installs the other fleet CLIs (`specscore`, `wb`, `cover100`) relevant to codegrapher, the same way `self-update` installs codegrapher itself:

```bash
codegrapher install                # list fleet CLIs relevant to codegrapher, with live status
codegrapher install specscore wb   # install named ones, after one confirmation
```

`codegrapher upgrade` is the fleet-wide counterpart to `self-update`: it reports and upgrades every *installed* catalog CLI, including codegrapher itself.

```bash
codegrapher upgrade                # report every installed catalog CLI plus codegrapher; changes nothing
codegrapher upgrade --all          # upgrade every installed catalog CLI plus codegrapher
codegrapher upgrade --all --check  # report upgrade availability only; changes nothing
```

`codegrapher self-update` (alias `update`) is exactly `codegrapher upgrade codegrapher`: both build from the same release identity and after-update skills-sync hook, so they never disagree. Full contract: [`spec/features/install/`](spec/features/install/).

## Build

```sh
CGO_ENABLED=0 go build ./cmd/codegrapher
```

No CGO, no runtime dependencies. Cross-compiles to any Go target.

## License

Apache-2.0. See LICENSE and NOTICE for attribution to the original
[codegraph](https://github.com/colbymchenry/codegraph) (MIT, Colby McHenry) and
the [gotreesitter](https://github.com/odvcencio/gotreesitter) fork (MIT, Oscar
Villavicencio) used for TypeScript/JavaScript parsing.
