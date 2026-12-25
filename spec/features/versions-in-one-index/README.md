---
format: https://specscore.org/feature-specification
status: Rejected
---

# Feature: Several versions in one index

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/versions-in-one-index?op=explore) | [Edit](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/versions-in-one-index?op=edit) | [Ask question](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/versions-in-one-index?op=ask) | [Request change](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/versions-in-one-index?op=request-change) |
**Status:** Rejected
**Source Ideas:** —

## Summary

One index answers for the current code and for chosen earlier versions, such as releases. Each stored symbol and link says from which version to which it existed, so what did not change is stored once.

## Parked

**Decision, owner, 2026-12-25:** not built. The text below stays as it was approved.

**Why:** the main purpose was to feed the [upgrade report](../upgrade-report/README.md) and [shared usage](../../ideas/shared-library-usage.md). The first [test](../../ideas/shared-library-usage.md#result-of-test-1) showed no advantage of the report over a build, so neither is developed further. The price stays high: every symbol ID changes, and each kept version costs a full index, again after many upgrades.

**What was found:** storing 13 versions together is cheap, about half again the size of one. Making them is not: adding a version took as long as indexing it anew. See [Evidence](#evidence).

**Where the work is:** the prototype that measured this is on the branch [`parked/multi-version-code-index-prototype`](https://github.com/code-grapher/codegrapher/tree/parked/multi-version-code-index-prototype/prototypes/versions-in-one-index). No product code was written.

**What would bring it back:** people or agents who repeatedly ask for callers in an earlier version, and for whom a checkout of that version is too slow. It then starts as a new Feature from this text.

**Start from two indexes, not one** (the owner's proposal, 2026-12-25). The index of today stays as it is, for the current code. A second, optional one holds the versions, with IDs of its own, and can be deleted at any time. The prototype already works like this: it builds the second file from ordinary indexes. It avoids the largest costs of the text below, namely new IDs for all users and any risk for the speed of current answers. What remains is a full index per added version, and a symbol has different IDs in the two, so they meet by file, kind and name. This replaces decision 2 below.

## Problem

An index knows one state of the code. Asking who called a function in the last release takes a checkout of that release and a second full index. [`compare`](../../../docs/comparing-states.md) shows what changed between two states, but only inside the changed files: it cannot give callers in the rest of the repository.

## Evidence

Measured on 13 versions of one public repository with Go and TypeScript, about 600 files, from June to December 2026 (582 files changed). "Ranges" are rows with a first and last version.

| Stored rows | 13 full copies | Ranges, IDs of today | Ranges, stable IDs | Last version alone |
|---|---|---|---|---|
| Links | 130,127 | 25,439 | 20,842 | 14,231 |
| Symbols | 64,184 | 12,522 | 9,761 | 6,061 |

- **File size:** a prototype held the last version in 2.05 MB and all 13 in 3.15 MB. Its counts per version matched the source data.
- **Consecutive merges** cost less: 40 of them, over two weeks, took 15,035 link rows with stable IDs, 6% more than the last version alone.
- **Unedited files:** in 6 of the 12 steps, links changed in files that nobody edited. In one step, 22 changed files altered 45 links in 17 other files.
- **Adding a version was not faster than indexing it anew:** 4 to 8 seconds by `sync` from one version to the next, 4 to 6 by a new `init`.

Limits: this is one repository. The prototype packs text, and leaves out text search, some indexes, external references and coverage. The real index of the last version takes 23 MB, so only the ratio of the prototype sizes says something, not the sizes. Branches were not measured.

## Behavior

### What is stored

#### REQ: equals-fresh-index

The answer for a kept version MUST equal the answer of a fresh index of that version. Symbols, positions, links, external references and warnings all count; timestamps and internal row numbers do not. This MUST hold for every language, and whatever the order in which versions were added, dropped or synced.

"Fresh index" means one of a clean clone at that commit, with Git's content filters off.

#### REQ: stable-identity

A symbol's ID MUST depend on its file path, kind, qualified name and its place among symbols that share these three, counted in source order. It MUST NOT depend on a line or column; routes follow the same rule. The ID MUST follow from the content of one file alone, never from history; otherwise it would differ from that of a fresh index.

So overloads, several `init` functions and other duplicates are told apart by order, as `compare` does. Inserting one before the others renumbers them, which costs rows and shows as a change. In the sample this concerns 63 of 6,061 symbols. A symbol moved to another file gets a new ID; [history of an element](../element-history/README.md) connects the two.

Not only extraction builds IDs from lines today. The Go resolver (`resolve/go_members.go`, `resolve/go_packages.go`) and `federation/registry.go` build them again, to point at symbols of other files. All MUST use one function, and every language needs a test that no link points at a missing symbol.

#### REQ: positions-apart

The lines and columns of symbols and of links MUST be stored apart from both, with ranges of their own. An edit that only shifts lines MUST NOT add a row for any link, nor for a symbol whose own text is unchanged.

#### REQ: old-ids-end

IDs change once for all users. The first `sync` with the new format MUST carry over ingested coverage to the same symbols. Exports MUST state the ID format, and `import` MUST refuse a snapshot of the other one with the command that makes a new one. The API MUST answer an ID of the old format with "unknown symbol", never with another symbol.

### Which versions

#### REQ: one-line-of-versions

The line of versions is the first-parent history of the default branch. Versions are ordered by their place in it, not by date or tag name. A version MAY be added at any place, also before the oldest one.

#### REQ: branches-as-overlays

A kept commit outside that line, such as the tip of a branch or a release made on one, MUST be stored as what it adds to and removes from its fork point. The fork point MUST be kept as long as an overlay needs it, whatever retention says. The working tree, in the main clone and in linked worktrees, stays what it is today: the current state, with its own complete rows. Worktrees read the versions of the main clone and MUST NOT write them. A bare repository has no index, so it holds no versions: adding one there MUST fail with that reason, and each worktree of a bare repository keeps its own.

#### REQ: rewritten-history

After a rebase, a force-push or a moved tag, the next `sync` MUST keep the versions that are still in the line. It MUST turn the others into overlays if a tag or a kept branch still holds them, and otherwise drop them. It MUST NOT drop or move any version when the local history cannot prove this, as in a shallow clone or without the default branch; it says so instead. A version whose place cannot be told for that reason MUST be refused, with the command that fetches the history. An answer for a dropped version MUST say that it is not indexed. It MUST NOT use a similar one.

#### REQ: retention

The user chooses which versions are kept. The default is the newest patch of each of the last ten minor versions, by commit date. A version tag counts with its folder prefix, as Go uses for several modules in one repository; pre-releases do not count. The ten are counted over the whole repository, so a module with frequent minor releases can crowd out the others; their versions can be added by name. A repository without version tags gets the last commit of the line from each of the last ten finished weeks (UTC) that had one. On request, the last commits of the line are kept too, and the tips of recent branches. These are commits, not merges, so the rule also fits repositories that squash or rebase. Versions outside the rule MUST be pruned, except those added by name and the fork points of kept overlays. Rows that only a pruned version needed MUST go with it: afterwards the index MUST equal one that never held it.

### Reading and writing

#### REQ: ask-for-a-version

`query`, `node`, `callers`, `callees`, `impact` and `path` MUST accept `--at <revision>`. The answer MUST name the commit. `codegrapher versions` MUST list the kept versions, and add or drop one. For a version that is not kept, the answer MUST name the command that adds it.

#### REQ: from-git-objects

A version MUST be read from Git objects alone. Indexing it MUST NOT read or change the working tree, the staging area or any ref. It MUST NOT use the network, nor run hooks, filters or other programs that the repository configures. Objects missing from a shallow or partial clone MUST make it fail with the reason.

#### REQ: all-or-nothing

A version is either complete or absent. After an interruption at any step, answers for the current state and for other versions MUST stay correct.

#### REQ: one-extractor

All versions in an index MUST come from the same extraction version; otherwise an improved extractor would look like a change of the code. After an upgrade that raises it, kept versions are not answered until they are indexed again. The current state MUST NOT wait for that.

This is a recurring cost: 4 of the 26 releases since October 2026 raised it, on two days. To lower it, there MUST be one number per language, and only versions with files of a raised language are indexed again. Two of those four raises concerned Go links only, and two only MeaningGraph and ModelSpec files.

Code that belongs to no language has a shared number: scan limits and skipped folders, language detection, the generic resolver, traces. Raising it MUST make every kept version be indexed again, so such raises cost as much as before. A new language only gets its own number. Whether a version has files of a raised language MUST be decided by the new detection on the files of its commit, not by the stored languages alone: a new language claims files that were stored as unknown. If those files cannot be read, the version counts as affected. A test MUST fail when the output for a fixture changes and neither number does.

#### REQ: current-not-slower

An index with kept versions MUST answer for the current state as fast as one without. Versions are opt-in: without them, size and speed MUST NOT change, apart from the new IDs.

## Targets

Against v0.27.1, on the sample repository and one with at least 1,000 files:

| Case | Target |
|---|---|
| `callers` and `query`, current state | within 5% |
| The same with `--at` | at most twice the time |
| Size with the 13 versions | at most 25% more |
| `sync` of the working tree | within 5% |
| Adding a version | at most 20% slower than `init` of that version |

## Design notes

Choices for the implementer to confirm, not requirements.

- Keep today's tables for the current state, and the ranges in a file of their own. This repeats one version, but leaves current queries untouched and makes a damaged history easy to discard. In the prototype, callers of the last version took 7 microseconds with one version in the file and with 13.
- To add a version, write its files from Git objects to a temporary folder, index them anew, and store only the difference to the neighbouring version. That is exact for every language by construction, needs no change in the resolver, and in the sample `sync` was no faster.
- To index versions again cheaply, extraction could run once per distinct file content, and only linking once per version. Not measured.
- Later, `sync` can derive a version from its neighbour. Its rule for finding unedited files whose links change is tested for Go links only. In the sample, 12 consecutive syncs gave the same symbols and links as 13 fresh indexes, in all languages.
- [Worktree seeding](../../ideas/worktree-index-seeding.md) rejected a shared base with an overlay per worktree. That still holds for the current state.

**Considered:** a full index per version, copied on write. It is simple and exact, but each takes up to 23 MB in the sample, less whatever the file system shares, and no query can span versions. **Considered:** ranges with today's IDs. It avoids the ID change, but takes 22% more link rows, and a shifted line looks like a removed and a new function.

## Acceptance Criteria

### AC: every-version-equals-fresh (verifies REQ:equals-fresh-index, REQ:one-line-of-versions, REQ:retention)

**Given** a history of random edits, renames, moves and `go.mod` changes over several modules
**When** its commits are added in random order, some are pruned, and the working tree is synced in between
**Then** for every kept version, all symbols, positions, links and external references equal those of a fresh index of that commit.

### AC: links-of-unedited-files (verifies REQ:equals-fresh-index)

**Given** two versions between which only the result type of a function changed
**When** I ask with `--at` for the callees of an unedited caller in another file
**Then** each version gives the method of its own type.

### AC: shifted-lines-add-nothing (verifies REQ:stable-identity, REQ:positions-apart)

**Given** a kept version
**When** a version is added in which one file got a comment above its imports, and another one inside a function
**Then** no link row is added, a symbol row only for that function, and both versions give their own line numbers.

### AC: duplicate-names (verifies REQ:stable-identity)

**Given** a file with two `init` functions, and a file with overloads
**When** a third one is inserted before the others
**Then** every symbol has its own ID, and both versions equal their fresh index.

### AC: links-meet-symbols (verifies REQ:stable-identity)

**Given** one fixture per supported language, with duplicate names, routes and links between files
**When** it is indexed before and after blank lines are inserted at the top of every file
**Then** every link ends at an existing symbol, and all IDs are the same.

### AC: coverage-survives-new-ids (verifies REQ:old-ids-end)

**Given** an index of v0.27.1 with ingested coverage and unchanged sources
**When** I run `codegrapher sync`
**Then** every function has the coverage that it had before.

### AC: old-snapshot-and-old-id (verifies REQ:old-ids-end)

**Given** a snapshot and a symbol ID from v0.27.1
**When** I import the one and ask the API for the other
**Then** the import is refused with the command that repairs it, and the API answers "unknown symbol".

### AC: release-on-a-branch (verifies REQ:branches-as-overlays)

**Given** a release tagged on a branch that was never merged
**When** I ask for callers at that tag
**Then** they equal those of a fresh index of the tag.

### AC: worktree-does-not-write (verifies REQ:branches-as-overlays)

**Given** a linked worktree of a clone with kept versions
**When** I ask with `--at` there
**Then** I get the version's answer, and no file of the main clone has changed.

### AC: fork-point-stays (verifies REQ:branches-as-overlays, REQ:retention)

**Given** a kept release on a branch whose fork point is older than every version that retention keeps
**When** the others are pruned
**Then** the release still equals its fresh index, and the fork point goes only together with it.

### AC: bare-repository (verifies REQ:branches-as-overlays)

**Given** a bare repository with two linked worktrees
**When** I add a version in the bare repository and in one worktree
**Then** the first fails with the reason, and the second is answered in that worktree only.

### AC: shallow-history (verifies REQ:rewritten-history)

**Given** kept versions, and a clone that has since become shallow, so that some of their commits are missing
**When** I run `sync`, and add a version whose place in the line is unknown
**Then** nothing is dropped, `sync` says that the history is incomplete, and the new version is refused with the command that fetches the rest.

### AC: squashed-history (verifies REQ:retention)

**Given** a repository without any merge commit, with twelve minor versions of three patches each, some tagged as `sub/v1.2.3`
**When** I turn versions on with the defaults, and then ask for the last three commits as well
**Then** the last patch of the ten newest minor versions is kept, and then also those three commits.

### AC: untagged-repository (verifies REQ:retention)

**Given** a repository without version tags, with several commits in each of twelve weeks and in the current one
**When** I turn versions on with the defaults
**Then** the last commit of each of the ten latest finished weeks is kept.

### AC: force-push (verifies REQ:rewritten-history)

**Given** three kept commits of the line in a full clone, of which a force-push replaced the last two and a tag still holds one of these
**When** I run `sync` and ask for each
**Then** the first and the tagged one equal their fresh index, and the third is reported as not indexed.

### AC: checkout-untouched (verifies REQ:from-git-objects)

**Given** a working tree with staged, unstaged and untracked changes, a configured content filter and a hook
**When** an old version is added
**Then** no file, ref or index entry has changed, neither program ran, and the version equals its fresh index.

### AC: missing-objects (verifies REQ:from-git-objects, REQ:all-or-nothing)

**Given** a partial clone without the files of a version
**When** I add it with the network unavailable or available
**Then** it fails with the reason, makes no request, and the version is absent.

### AC: interrupted-version (verifies REQ:all-or-nothing)

**Given** an index with one kept version
**When** adding a second is interrupted at any step
**Then** answers for the current state and the first version are unchanged, and the second is reported as not indexed.

### AC: unknown-version (verifies REQ:ask-for-a-version)

**Given** a commit that is not kept
**When** I ask `callers` with `--at` for it
**Then** the answer says so and names the command that adds it.

### AC: extractor-upgrade (verifies REQ:one-extractor)

**Given** kept versions made by another extraction version
**When** I ask for the current state and for one of them
**Then** the first is answered, and the second names the command that indexes it again.

### AC: other-language-raised (verifies REQ:one-extractor)

**Given** a kept version without Go files
**When** the extraction version of Go is raised
**Then** the version is answered at once, and equals its fresh index.

### AC: shared-number-raised (verifies REQ:one-extractor)

**Given** kept versions with files of different languages
**When** the scan limit changes and the shared number is raised
**Then** none is answered before it is indexed again, and then each equals its fresh index.

### AC: new-language (verifies REQ:one-extractor)

**Given** two kept versions, of which one has files that were stored as unknown
**When** an upgrade adds the language of those files
**Then** that version is not answered before it is indexed again, and the other is answered at once.

### AC: budgets-hold (verifies REQ:current-not-slower)

**Given** the two repositories of the Targets, indexed by v0.27.1 and by this version with 13 versions and with none
**When** the benchmark runs
**Then** every target is met, or the Feature records which was missed and by how much.

## Decisions

Accepted by the owner on 2026-12-25, for all four documents of this proposal: this Feature, [upgrade report](../upgrade-report/README.md), [history of an element](../element-history/README.md) and the Idea [shared usage](../../ideas/shared-library-usage.md).

1. **Order.** The upgrade report is built first. It needs none of the rest and tests whether anyone wants versions.
2. **New IDs.** Every symbol ID changes once, for exports and API clients too. Today's IDs already change with each shifted line, so nobody can rely on them for longer than one revision. This gives up the ID formula shared with the original project.
3. **Opt-in.** Versions are kept only when asked, until size and time are measured on more repositories.
4. **Retention.** By default, the newest patch of each of the last ten minor versions is kept; without version tags, the last commit of each of ten weeks. In CodeGrapher, which releases often, this reaches back 23 days on 2026-12-25, against 14 for the last ten releases. Whoever wants more asks for it: every kept version is indexed again when its extraction version rises.
5. **Cost of adding.** Each added version may take as long as a full index, again after each raise that concerns its languages or the shared number. In the sample, ten versions take about 50 seconds each time, in the background, and up to twice that if every release sits on a branch of its own, since fork points are indexed too. The time grows with the repository: one that takes a minute to index needs 10 to 20 minutes. Raises came in 4 releases within twelve weeks.
6. **Module cache.** The upgrade report reads libraries from Go's local module cache, read-only, and before clones: a tag in a clone may exist only there.
7. **More recorded uses.** Each index may grow by up to 5% to record uses of constants, variables and types, and which types' fields are used. Otherwise the report must stay silent about them. Each raise of the extraction version costs users one rebuild; this is one.
8. **Asking outsiders.** Eight outside Go projects are asked to try the report, by the owner, after the test on the owner's own repositories passes.
9. **Shared usage.** No cloud part is built until both tests of the Idea have passed.

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/feature-specification*
