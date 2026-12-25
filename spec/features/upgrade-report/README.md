---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Upgrade report for a library

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/upgrade-report?op=explore) | [Edit](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/upgrade-report?op=edit) | [Ask question](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/upgrade-report?op=ask) | [Request change](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/upgrade-report?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

Before I upgrade a library, CodeGrapher lists which of its functions I use are gone, changed or deprecated in the other version. A library author gets the reverse: who uses a function, in which version.

## Problem

To learn what an upgrade breaks, people upgrade, compile, run a linter for deprecated names, and read the change log. For one repository that builds, this is quick, and the compiler is more certain than any index. It works poorly in three cases: many repositories at once, a repository that does not build here, and the author who wonders what a removal would break elsewhere. Tools that compare two versions of an API list every change, not the ones that matter to me.

**Hypothesis:** the answer for several repositories at once, before anything is edited, is worth asking for. The [Idea on shared usage](../../ideas/shared-library-usage.md) says how to test it cheaply.

## Does it need several versions in one index?

No. It needs what the consumer uses, which its index already records for [answers across repositories](../across-repos/README.md), and the declarations of the library in two versions. Declarations come from single files, so they can be extracted on demand, as `compare` does, without links and without storing anything. Not even a second index is needed.

**Recommendation:** ship this first. [Several versions in one index](../versions-in-one-index/README.md) would only make repeated reports faster.

## Behavior

#### REQ: report-command

`codegrapher upgrade-report <module>@<version>`, run in a Go repository, MUST compare the version in use with the one named. The version in use is the one that `go.mod` requires, with its `replace` directives applied. A new major version with its own module path MUST be accepted as the same library. The report MUST name both versions and their commits, if known.

#### REQ: four-groups

Each used name of the library that can be checked MUST be in exactly one group:

- **gone:** declared in the version in use, and not in the other one. These uses break. A missing method is only *unchecked* when its type embeds another type in the other version, which may provide it.
- **changed:** its kind or signature differs. The report shows both and says that uses *may* break; it MUST NOT claim that they do.
- **deprecated:** its comment has a paragraph that starts with `Deprecated:`, Go's convention. The report shows that paragraph and says whether it is new.
- **no change found.**

A name that is both changed and deprecated is under changed, with the deprecation. Text output lists the first three groups with the using functions, and only counts the last. Order, totals and limits follow [short answers](../bounded-answers/README.md).

#### REQ: say-what-is-unknown

The report MUST count the uses that it could not check: method calls whose receiver type the file does not state, names found in neither version, and the missing methods above. It MUST state that count as a lower bound. It MUST NOT say that an upgrade is safe, and it MUST end with the command that proves it: a build and the tests.

It cannot know about changed behaviour, uses through reflection or generated files that are not indexed, new methods in an interface that I implement, or upgrades that the library's own requirements force. The documentation MUST say so. When the other version requires a newer Go than mine, the report MUST say that.

#### REQ: record-all-package-uses

An index MUST record every use of an exported name through its package: functions, types, constants and variables. Today it records calls, composite literals, and types in function signatures only.

#### REQ: local-sources

A library version MUST be read, in this order, from a clone that [across-repos](../across-repos/README.md#req-find-clones) finds, through its tag or commit, or from Go's module cache. CodeGrapher MUST NOT download, check out, build or run anything. When a version is in neither, the report MUST name the command that fetches it. Both sources are untrusted input, as neighbours are.

#### REQ: author-view

`codegrapher usage [<symbol>]`, run in a library, MUST list its exported names with the number of using functions and repositories among the clones found, and the version that each repository requires. For one symbol it lists the using functions. A name without uses MUST be reported as "no use found in N repositories", never as unused. Clones that were skipped, not asked or indexed before their last edit MUST be named, as in `across-repos`.

#### REQ: json-output

Both commands MUST accept `--json`, with the groups, the unknown uses and the skipped clones as separate fields.

## Targets

| Case | Target |
|---|---|
| Report for a library of 500 Go files, on 4 cores | under 3 seconds |
| `usage` over 6 indexed repositories | under 1 second |
| Extra index size for all package uses | at most 3% |

On 2026-12-25, five Go repositories held 3,907 recorded uses of one shared library, counted once per using function and name. In 518 of them (13%) the receiver type was not stated. So a report leaves a part unchecked.

## Design notes

- `external_refs` keeps one line per using function and name, so the report can point to the first use only.
- A name declared in several files with build constraints counts as changed if any of them changed.
- Go only at first, as `across-repos`.

**Considered:** checking argument types to decide which changed calls break. It takes type checking of the consumer against the new version, which is what the compiler does.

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

**Given** a library that replaces a method by one of an embedded type
**When** I run the report for a consumer that calls it
**Then** the call is unchecked, not gone.

### AC: newer-go (verifies REQ:say-what-is-unknown)

**Given** a library version whose `go.mod` requires a newer Go than the consumer's
**When** I run the report
**Then** it says so.

### AC: constants-and-variables (verifies REQ:record-all-package-uses)

**Given** a consumer that uses a constant, a variable and a type of the library outside of any call or signature
**When** the next version removes them
**Then** all three are gone, with the using functions or declarations.

### AC: new-major-version (verifies REQ:report-command)

**Given** a consumer of `example.com/lib`
**When** I run the report for `example.com/lib/v2@v2.0.0`
**Then** its uses are compared with the packages of the same name in `v2`.

### AC: no-clone (verifies REQ:local-sources)

**Given** a library in the module cache only, in both versions, and one of which the new version is missing
**When** I run the report for each with the network unavailable
**Then** the first gets its report, and the second names the command that fetches the version. No file outside a temporary folder has changed.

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

They are in one list, in [several versions in one index](../versions-in-one-index/README.md#open-questions): 1, 6, 7 and 8.

---
*This document follows the https://specscore.org/feature-specification*
