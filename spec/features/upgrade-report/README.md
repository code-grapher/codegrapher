---
format: https://specscore.org/feature-specification
status: Implementing
---

# Feature: Upgrade report for a library

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/upgrade-report?op=explore) | [Edit](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/upgrade-report?op=edit) | [Ask question](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/upgrade-report?op=ask) | [Request change](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/upgrade-report?op=request-change) |
**Status:** Implementing
**Source Ideas:** —

## Summary

Before I upgrade a library, CodeGrapher lists which of its functions I use are gone, changed or deprecated in the other version. A library author gets the reverse: who uses a function, in which version.

## Problem

To learn what an upgrade breaks, people upgrade, compile, run a linter for deprecated names, and read the change log. For one repository that builds, this is quick, and the compiler is more certain than any index. It works poorly in three cases: many repositories at once, a repository that does not build here, and the author who wonders what a removal would break elsewhere. Tools that compare two versions of an API list every change, not the ones that matter to me.

**Hypothesis:** the answer for several repositories at once, before anything is edited, is worth asking for. The [Idea on shared usage](../../ideas/shared-library-usage.md) says how to test it cheaply.

## Does it need several versions in one index?

No. It needs what the consumer uses, which its index already records for [answers across repositories](../across-repos/README.md), and the declarations of the library in two versions. Declarations come from single files, so they can be extracted on demand, as `compare` does, without links and without storing anything. Not even a second index is needed; the consumer's own must be rebuilt once, to record [more uses](#req-record-all-package-uses).

**Recommendation:** ship this first. [Several versions in one index](../versions-in-one-index/README.md) would only make repeated reports faster.

## Behavior

#### REQ: report-command

`codegrapher upgrade-report <module>@<version>`, run in a Go repository, MUST compare the version in use with the one named. The version in use is the one that `go.mod` requires, with the `replace` directives of it and of a `go.work` applied. If the repository has several `go.mod` files that require the library, the report MUST cover each with its own version in use, under its module path. A new major version with its own module path MUST be accepted as the same library. The report MUST name both versions and their commits, if known.

#### REQ: four-groups

Each used name of the library that can be checked MUST be in exactly one group:

- **gone:** declared in the version in use, and proven absent from the other one. These uses break.
- **changed:** its declaration differs, comments and function bodies aside: the signature of a function, the fields of a struct, the methods of an interface, the type or value of the rest. The report shows both and says that uses *may* break; it MUST NOT claim that they do. It says so when only unexported fields differ.
- **deprecated:** its comment has a paragraph that starts with `Deprecated:`, Go's convention. The report shows that paragraph and says whether it is new.
- **no change found.**

A name that is both changed and deprecated is under changed, with the deprecation. Text output lists the first three groups with the using functions, and only counts the last. Order, totals and limits follow [short answers](../bounded-answers/README.md).

#### REQ: prove-absence

A missing name is **gone** only if every Go file of its package in the other version was read completely: no size limit, skipped folder such as `build/`, or parse error in between. A missing method also needs its type to be declared there without an embedded type, and not through another one, as in `type T = other.T` or `type T other.T`; if the type itself is gone, so are its methods. A package that is missing altogether is never gone, because a module of its own may provide it now. Everything else that is missing is *unchecked*, with the reason.

Declarations in `_test.go` files do not count in either version, since no other package can use them. Folders with a `go.mod` of their own belong to another module.

#### REQ: say-what-is-unknown

The report MUST count the uses that it could not check: method calls whose receiver type the file does not state, uses of fields, names from an import with a dot, names not found in the version in use, and those above. It MUST state that count as a lower bound. It MUST NOT say that an upgrade is safe, and it MUST end with the command that proves it: a build and the tests.

It cannot know about changed behaviour, uses through reflection or generated files that are not indexed, new methods in an interface that I implement, or upgrades that the library's own requirements force. The documentation MUST say so. When the other version requires a newer Go than mine, the report MUST say that.

#### REQ: record-all-package-uses

An index MUST record every use of an exported name through its package: functions, types, constants and variables. Today it records calls, composite literals, and types in function signatures only. It MUST also record, once per using function, which types of a library it uses fields of, and which files import a library with a dot. Existing indexes MUST be rebuilt once for this; until then the report MUST name the command and give no answer.

#### REQ: local-sources

A library version MUST be read from Go's module cache, or else from a clone that [across-repos](../across-repos/README.md#req-find-clones) finds, through its tag or commit. The report MUST name the source, and say of a clone that its tag may not be published. A `replace` with a folder is read from that folder. CodeGrapher MUST NOT download, check out, build or run anything. When a version is in neither, the report MUST name the command that fetches it. Both sources are untrusted input, as neighbours are.

#### REQ: author-view

`codegrapher usage [<symbol>]`, run in a library, MUST list its exported names, except those in `_test.go` files, with the number of using functions and repositories among the clones found, and the version that each repository requires. For one symbol it lists the using functions. A name without uses MUST be reported as "no use found in N repositories", never as unused. Clones that were skipped, not asked or indexed before their last edit MUST be named, as in `across-repos`.

#### REQ: json-output

Both commands MUST accept `--json`, with the groups, the unknown uses and the skipped clones as separate fields.

## Targets

| Case | Target |
|---|---|
| Report for a library of 500 Go files, on 4 cores | under 3 seconds |
| `usage` over 6 indexed repositories | under 1 second |
| Extra index size for the added uses | at most 5% |

Measured on 2026-12-25, against v0.27.1 on 4 cores. All targets are met:

| Case | Result |
|---|---|
| Report for a library of 500 files (284,000 lines) in one package, of which 3,600 names are used | 0.7 s from the module cache, 0.8 s from a clone |
| `usage` for all names of a library, over 8 indexed repositories | 0.1 s |
| Size of the index of seven Go repositories, compacted | 0.3% to 1.5% more; the table of uses holds 26% to 80% more entries |
| Time to index them | within 3% of v0.27.1 at the best of three runs, which is noise |

On 2026-12-25, five Go repositories held 3,907 recorded uses of one shared library, counted once per using function and name. In 518 of them (13%) the receiver type was not stated. So a report leaves a part unchecked. The added uses would give five Go repositories about half as many entries again, and such entries take 8% of a Go index in one of them: about 4% more.

## Design notes

- `external_refs` keeps one line per using function, name and kind of use, so the report points to one use in each function: a call or composite literal, if there is one.
- Names of parameters and results do not count as a difference, nor does `any` for `interface{}` or the order of an interface's methods: no use can depend on them. Field tags and the place in an `iota` group do count.
- A package that became a program (`package main`) cannot be imported, so its names are gone.
- A name declared in several files with build constraints counts as changed if any of them changed.
- Go only at first, as `across-repos`.

**Considered:** checking argument types to decide which changed calls break. It takes type checking of the consumer against the new version, which is what the compiler does.

## Real upgrades

Checked on 2026-12-25 with Go's type checker on the upgraded consumer, tests included ([test](../../../internal/cli/upgrade_report_real_test.go); it needs the network, so it runs only with `CODEGRAPH_EXTERNAL_CORPUS=1`).

| Consumer | Upgrade | Gone | of them compile | Changed | Lines with errors |
|---|---|---|---|---|---|
| glow v1.5.1 | glamour v0.6.0 to v1.0.0 | 1 | 0 | 0 | 1 |
| lazydocker v0.23.1 | docker v20.10.27 (a commit after it) to v28.5.2 | 10 | 0 | 14 | 23 |
| git-chglog v0.15.4 | urfave/cli v2.24.3 to v3.6.0 | 8 | 0 | 7 | 10 |

Twelve of these lines are not in the report:

- **Eleven concern a name that it lists**, at another line of the same function: six repeat a type that is gone, five set the field `EnvVars` of the flag types that it lists as changed.
- **One is a real gap:** `c.Client.VolumeList(…)` has a new parameter type. `c` is a type of the consumer that another file declares, so the calling file does not tell that `Client` belongs to the library. Such a call is not even counted as unchecked, which is why the count is a lower bound.

Five more upgrades, checked once by hand (charm, golang-jwt twice, docker and urfave/cli in other consumers), had no wrong "gone" either. They showed three more causes of errors that the report does not announce:

- A type of the library no longer implements an interface that the consumer declares.
- The consumer calls a method that its own type gets by embedding a type of the library.
- The result of a changed function, or a field of a changed type, no longer fits where the consumer passes it on.

## Acceptance Criteria

### AC: groups (verifies REQ:report-command, REQ:four-groups)

**Given** a consumer that uses five functions of a library, of which the next version removes one, adds a parameter to one, deprecates one, moves one to other lines and leaves one alone
**When** I run the report for that version
**Then** the first is gone, the second changed with both signatures, the third deprecated with its text, and two are counted as without a change found.

### AC: gone-is-true (verifies REQ:four-groups)

**Given** three real upgrades of a public library, each with a consumer that uses it
**When** the consumer is also compiled against the new version
**Then** every name under gone gives a compile error. Compile errors that the report did not announce are listed in this Feature with their cause.

### AC: unknown-uses (verifies REQ:say-what-is-unknown)

**Given** a consumer with one call on a receiver whose type its file does not state
**When** the report finds no other change
**Then** it counts at least one unchecked use, does not say that the upgrade is safe, and names the build command.

### AC: promoted-method (verifies REQ:four-groups, REQ:say-what-is-unknown)

**Given** a library that replaces a method by one of an embedded type, and moves a second type to another package, leaving `type T = other.T`
**When** I run the report for a consumer that calls a method of each
**Then** both calls are unchecked, not gone.

### AC: incomplete-library (verifies REQ:prove-absence)

**Given** a used function whose file grows past 1 MiB in the next version, one in a package below `build/`, one next to a file that does not parse, and one that moves to a `_test.go` file
**When** I run the report
**Then** neither of the first two is gone: each is compared, or unchecked with the reason. The third, if missing, is unchecked. The fourth is gone.

### AC: package-split-off (verifies REQ:prove-absence)

**Given** a library that moves a package into a module of its own with the same import path
**When** I run the report, once with the library in the module cache and once with a clone
**Then** uses of that package are unchecked in both, with that reason.

### AC: changed-types (verifies REQ:four-groups, REQ:say-what-is-unknown)

**Given** a consumer that reads a field of a library struct, and a second file that imports the library with a dot
**When** the next version removes the field and adds a method to a used interface
**Then** both types are changed, with both declarations, and the field use and the dot import are counted as unchecked.

### AC: newer-go (verifies REQ:say-what-is-unknown)

**Given** a library version whose `go.mod` requires a newer Go than the consumer's
**When** I run the report
**Then** it says so.

### AC: constants-and-variables (verifies REQ:record-all-package-uses)

**Given** a consumer that uses a constant, a variable and a type of the library outside of any call or signature
**When** the next version removes them
**Then** all three are gone, with the using functions or declarations.

### AC: old-consumer-index (verifies REQ:record-all-package-uses)

**Given** a consumer indexed by v0.27.1
**When** I run the report before and after rebuilding its index
**Then** the first run gives no groups and names the command, and the second gives the report.

### AC: several-go-mod (verifies REQ:report-command, REQ:prove-absence)

**Given** a consumer with two modules that require different versions of a library, whose repository holds a second module in a subfolder
**When** I run the report at the root
**Then** each module has its own groups and version in use, and no declaration of the library's second module counts.

### AC: new-major-version (verifies REQ:report-command)

**Given** a consumer of `example.com/lib`
**When** I run the report for `example.com/lib/v2@v2.0.0`
**Then** its uses are compared with the packages of the same name in `v2`.

### AC: no-clone (verifies REQ:local-sources)

**Given** a library in the module cache only, in both versions, and one of which the new version is missing
**When** I run the report for each with the network unavailable
**Then** the first gets its report, and the second names the command that fetches the version. No file outside a temporary folder has changed.

### AC: local-tag (verifies REQ:local-sources)

**Given** a clone whose tag `v1.2.0` was moved locally, and the published `v1.2.0` in the module cache
**When** I run the report for it, and again without the cached version
**Then** the first uses the cached files, and the second those of the clone and says that the tag may not be published.

### AC: hostile-library (verifies REQ:local-sources)

**Given** a library clone with links out of its folder, a content filter and a hook
**When** I run the report
**Then** no file outside the clone is read as part of it, and no program of the clone runs.

### AC: author-sees-versions (verifies REQ:author-view)

**Given** a library and three indexed clones that require two different versions, of which two call a function, and a fourth clone without an index
**When** I run `usage` for that function
**Then** I get both users with their required version, and the fourth is named as skipped.

### AC: no-use-found (verifies REQ:author-view)

**Given** an exported function that no clone uses
**When** I run `usage`
**Then** it says in how many repositories no use was found.

### AC: json-fields (verifies REQ:json-output)

**Given** the fixtures above
**When** I add `--json`
**Then** groups, unknown uses and skipped clones are in separate fields, with the same totals as in the text.

## Open Questions

None at this time. The decisions are in one list, in [several versions in one index](../versions-in-one-index/README.md#decisions): 1, 6, 7 and 8.

---
*This document follows the https://specscore.org/feature-specification*
