---
format: https://specscore.org/feature-specification
status: Implementing
---

# Feature: Answers across cloned repositories

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/across-repos?op=explore) | [Edit](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/across-repos?op=edit) | [Ask question](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/across-repos?op=ask) | [Request change](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/across-repos?op=request-change) |
**Status:** Implementing
**Source Ideas:** —

## Summary

I work in one repository. I ask who calls a shared function, and CodeGrapher also looks in the other repositories that I have cloned. Each keeps its own index, so I build nothing extra.

## Problem

A call that crosses a repository is invisible today unless every repository sits in one folder with one shared index. On 2026-12-25 such an index of 22 Go repositories took about three minutes to build and used 435 MB, beside the indexes that each clone already has. Any edit makes it stale.

An agent that cannot see the other repositories either misses callers or falls back to text search in every clone.

## Behavior

#### REQ: opt-in-flag

`callers`, `callees`, `impact` and `path` MUST accept `--across-repos`. Without it, results and speed MUST NOT change. When the flag is absent and another module can import the symbol (it is exported, and its package is neither `main` nor `internal`), text output MUST end with one line that names the flag.

#### REQ: find-clones

CodeGrapher MUST find other clones without a network call and without searching the whole disk. It looks in this order:

1. folders listed in `CODEGRAPHER_REPOS`;
2. folders beside this repository;
3. the `<host>/<owner>/<repo>` layout, when this repository is in one.

A clone is a folder with a CodeGrapher index or a `.git`, or with a `go.mod` outside of any clone. It lies in one of these places or up to two folders below, and counts only if it holds a `go.mod`, at its root or up to two folders below. A symbolic link to a clone is followed directly in one of these places, not deeper. An index behind a link is refused. A clone with a CodeGrapher index goes before one without; one without is only named, as [skipped](#req-read-only-neighbor), when it could hold a part of the answer. A linked worktree MUST look beside its canonical clone as well. Two clones of one module MUST NOT both be used: the nearest one wins, and the answer names it. Within one folder, a clone named after its module goes before other copies, and a clone before its linked worktrees.

#### REQ: match-by-module

Repositories MUST be linked by the module path in `go.mod`, not by folder or symbol name. The longest path that the importing `go.mod` requires wins, if the clone of that module has the package: as in Go, a longer one that is only replaced, or only cloned, does not take the import away. Otherwise the longest path wins, as inside one index, since a `go.work` can add modules that `go.mod` does not list. A repository without a matching module path is ignored. An import follows the `replace` directives of its `go.mod`, by the same code as inside one index, to nothing when no clone holds the replacement. A replacement folder of this repository that no clone holds MUST be named.

#### REQ: read-only-neighbor

CodeGrapher MUST open another repository's index read-only. It MUST NOT build, sync, upgrade or lock it, or write any file there. An index that is missing, locked, damaged, incomplete after an interrupted update, updated during the read or of another format version MUST be skipped, and the answer MUST name it and what fixes it. The rest of the answer MUST still be given. When the index of this repository is incomplete, the answer MUST carry the [same warning](../cross-module-go-references/README.md#req-incomplete-index-is-announced) as without other repositories.

#### REQ: state-the-version

`go.mod` may require a different version than the clone has. For each repository used, the answer MUST give the commit that was indexed and say whether it is the required version, a different one or unknown, such as when the clone lacks the tag. It MUST also say when that index is older than the files. An answer MUST NOT look complete when it may not be: a neighbour that was asked through an old index, and a clone left out for another one of the same module, MUST be named even when they give no results. A long list of clones left out MAY be shortened, in text and in JSON, if the answer gives the total and `--limit 0` names all.

#### REQ: only-proven-links

A link between repositories MUST come from an import path and a declared name, including methods whose receiver type is declared in the source. It MUST NOT come from matching names alone. A call whose receiver type needs inference across repositories MUST NOT be guessed. The built-in inference that [ADR-003](../../../docs/adr/003-parser-strategy.md) turns on by default follows types through the source of one index, so it does not reach a separate one, and a shared index can list more method calls. The answer MUST count such calls when the calling file shows which module the receiver comes from, and also calls of methods promoted from an embedded type. It MUST present the count as a lower bound, and say that such calls are left out even when it is 0, since a field or variable of another file cannot be traced.

#### REQ: bounded-cost

The order, totals and limits of [short answers](../bounded-answers/README.md) MUST apply to the combined result. Production code comes before tests, and within each of them results from this repository come first. Only the indexes that can hold an answer are opened.

## Design notes

These are choices for the implementer to confirm in code, not requirements.

- `callees` needs the target's declaration in the other index. `callers` needs the reverse: each index must record which names it uses from modules outside it. Store the import path, receiver type, name, calling symbol and line when indexing. This raised `ExtractionVersion` to 19. Versions 17 and 18 were never released, but indexes that development builds stamped with them lack some or all of the records and must rebuild.
- A repository then answers for itself, and nothing has to be copied or merged between indexes.
- Go comes first. The stored record should not assume Go, so that other languages can follow.

**Considered:** one shared index for all repositories. It exists already and stays supported, but it repeats what each clone has and becomes stale with every edit. **Considered:** following versions into the Go module cache. It gives the exact required version, but would index dependencies that nobody here edits. It can be added later. The [upgrade report](../upgrade-report/README.md) proposes to read it on demand, without an index.

## Targets

| Case | Today | Target |
|---|---|---|
| First answer across 22 repositories that are already indexed | About 3 minutes to build the shared index | under 1 second |
| Extra disk space | 435 MB | at most 5% more per index |
| Indexing one repository | baseline | at most 5% slower |

Measured on 2026-12-25, on six Go repositories with 4 shared cores:

- **Answer:** 0.1 seconds across the six. 22 repositories were not measured.
- **Disk space:** 2.5 to 4.7% more per index, within the target.
- **Indexing:** 2 to 7% slower. **The target is missed** for some repositories.

## Acceptance Criteria

### AC: caller-in-other-repo (verifies REQ:find-clones, REQ:match-by-module)

**Given** two clones side by side, each with its own index, where one calls an exported function of the other
**When** I run `callers <function> --across-repos` in the repository that declares it
**Then** the caller is listed with its repository, path and line.

### AC: callee-in-other-repo (verifies REQ:match-by-module)

**Given** the same clones
**When** I run `callees` with the flag in the calling repository
**Then** the function is listed with its declaration in the other repository.

### AC: same-as-shared-index (verifies REQ:only-proven-links)

**Given** a fixture with several modules, indexed once together and once separately
**When** I ask for the callers of each exported function both ways
**Then** no separate answer has a link that the shared index lacks, and every package-qualified call in the shared index is present.

### AC: same-name-elsewhere (verifies REQ:only-proven-links)

**Given** another repository with its own function of the same name
**When** I ask for callers across repositories
**Then** calls to that other function are not listed.

### AC: neighbor-untouched (verifies REQ:read-only-neighbor)

**Given** a neighbor whose index is damaged, one with an older format, one whose update was interrupted and one that is being written
**When** I run any of the four commands with the flag
**Then** I get the remaining results and a line for each skipped repository, and no file in any neighbor has changed.

### AC: version-differs (verifies REQ:state-the-version)

**Given** a clone that is newer than the version in `go.mod`
**When** an answer uses it
**Then** the answer names the required version and the indexed commit, and says that they differ.

### AC: two-clones (verifies REQ:find-clones)

**Given** two clones of the same module within reach
**When** an answer needs it
**Then** the nearest one is used and named.

### AC: from-a-worktree (verifies REQ:find-clones)

**Given** a linked worktree in another folder than its canonical clone
**When** I use the flag there
**Then** the repositories beside the canonical clone are found.

### AC: without-the-flag (verifies REQ:opt-in-flag)

**Given** the same clones
**When** I run the commands without the flag
**Then** the results are the same as before, no other index is opened, and one line names the flag.

### AC: combined-limit (verifies REQ:bounded-cost)

**Given** 15 callers here and 90 in other repositories
**When** I run `callers` with the flag and the default limit
**Then** 20 are shown, the 15 from here come first, and the answer gives the total and the number per repository.

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/feature-specification*
