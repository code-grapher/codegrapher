---
format: https://specscore.org/feature-specification
status: Implementing
---

# Feature: Short answers that say what they left out

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/bounded-answers?op=explore) | [Edit](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/bounded-answers?op=edit) | [Ask question](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/bounded-answers?op=ask) | [Request change](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/bounded-answers?op=request-change) |
**Status:** Implementing
**Source Ideas:** —

## Summary

An agent asks who calls a function. It gets a short answer that starts with production code and says how many results it left out, so it neither runs out of context nor believes that 20 callers are all of them.

## Problem

AI agents are the main readers of `callers`, `callees` and `impact`, and they pay for every byte. Measured on 2026-12-25 on an index of 22 Go repositories, for one widely used function:

| Command | Output today | Problem |
|---|---|---|
| `callers` | 2 KB, headed "(20)" | More than 100 callers exist, and nothing says so. The first result is a test |
| `impact` | 50 KB, 1,267 lines | Fills an agent's context with a flat list of 652 symbols |
| `impact --json` | 123 KB | The same |

A cut list that looks complete is worse than a long one. An agent that trusts it changes a shared function and misses most of its callers.

## Behavior

#### REQ: total-stated

`callers`, `callees` and `impact` MUST state how many results exist and how many they show, in text and in JSON. When results are left out, text output MUST name the flag that shows them. JSON output MUST carry `total`, `tests` and `truncated`. `--limit 0` MUST show all results, and a negative limit MUST be refused. These fields are additions, and no JSON field is removed or renamed. The order of results changes, and so do counts that were too low; [the migration notes](../../../MIGRATION.md#json-output-of-callers-callees-and-impact) list both.

#### REQ: production-first

Results in production code MUST come before results in test code. When both exist, the answer MUST state how many are tests. Each group is ordered by path and line, so the order MUST NOT depend on how the index was built.

#### REQ: impact-summary

The text output of `impact` MUST start with a summary: the total, the number of direct callers, and the packages (directories) with the most affected symbols. It MUST then list the direct callers, up to the limit. `--limit` sets the limit and `--all` lists everything.

#### REQ: compact-text

Text output MUST use one line per result, with the path and line in the form `path:line`. Neighbouring results of one directory MUST share a heading with that directory, and their lines continue its path.

#### REQ: json-complete

`impact --json` MUST stay complete by default, because programs read it. It MUST accept `--limit`.

## Targets

Measured on the same index and function. A test on a fixed fixture guards the shape, not these numbers.

| Command | Today | Target |
|---|---|---|
| `callers`, 20 results | 2.1 KB | at most 1.7 KB, with totals |
| `impact`, default text | 50 KB | at most 4 KB |
| Time for either | 0.3 s | no slower |

## Acceptance Criteria

### AC: cut-list-says-so (verifies REQ:total-stated)

**Given** a function with 105 production callers and 48 test callers
**When** an agent runs `callers` with the default limit
**Then** the answer shows 20 production callers, and says that there are 153 in total, that 48 are tests and which flag shows the rest.

### AC: complete-list-says-so (verifies REQ:total-stated)

**Given** a function with three callers
**When** an agent runs `callers --json`
**Then** `total` is 3 and `truncated` is false.

### AC: tests-last (verifies REQ:production-first)

**Given** a function called from a test file whose path sorts first
**When** `callers` runs twice
**Then** the production callers come first, and both answers are identical.

### AC: impact-fits (verifies REQ:impact-summary, REQ:compact-text)

**Given** a function with more than 600 affected symbols
**When** an agent runs `impact`
**Then** the answer is at most 4 KB and shows the total, the direct callers and the most affected packages.

### AC: impact-all (verifies REQ:impact-summary)

**Given** the same function
**When** an agent runs `impact --all`
**Then** every affected symbol is listed once.

### AC: json-readers (verifies REQ:json-complete)

**Given** a program that reads `impact --json` today
**When** it runs against the new version
**Then** it finds every field and every symbol that it found before.

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/feature-specification*
