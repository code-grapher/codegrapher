---
format: https://specscore.org/feature-specification
status: Rejected
---

# Feature: History of an element

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/element-history?op=explore) | [Edit](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/element-history?op=edit) | [Ask question](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/element-history?op=ask) | [Request change](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/element-history?op=request-change) |
**Status:** Rejected
**Source Ideas:** —

## Summary

For a function, type or other symbol, CodeGrapher shows when it appeared, changed, moved or disappeared: in the CLI, the API and the browser.

## Parked

**Decision, owner, 2026-12-25:** not built. The text below stays as it was approved.

**Why:** functions that still exist rarely moved, and Git can show where most of the moved ones came from.

**What was found:** we followed 23,700 Go functions through 1,016 steps of the main branches of 12 repositories.

| Functions | Count |
|---|---|
| Moved to another file, not counting files that were renamed as a whole | 40 (0.2%) |
| Of these, edited before the move, which `git log -L` no longer shows | 4 |
| Of the 40, renamed as well, so searching Git for the name does not find the origin | 3 |

`git log -L` follows a file that was renamed as a whole. A move counted if the function had the same name and at least 70% equal tokens, or another name and the same text of 50 tokens or more. For a function, `git log -S 'func Name('` finds where a name appeared. A method needs `git log -S ') Name('`, which can also find other methods with that name.

Only functions that still exist were counted. Another 3,972 disappeared without a match: they were deleted, or changed too much to recognise. Not measured: types and other symbols, other languages, old code bases, and code that moved between repositories.

**It also lost its base:** it relies on [several versions in one index](../versions-in-one-index/README.md#parked), which is parked.

**What would bring it back:** a code base where functions often move between files and people need what happened before. A smaller form would then read the history of one symbol from Git when asked, without stored versions.

There is no code to keep, so no `parked/` branch.

## Problem

`git log -L` follows lines of one file and stops when a function moves to another one. `git log -S` finds where a text was added or removed, but not which symbol it belonged to. Neither covers a name that existed once and is gone.

## Evidence

In the sample of [several versions in one index](../versions-in-one-index/README.md#evidence), 539 functions and types of three lines or more turned up in another file with the same name and body, apart from whitespace. All 539 are from one step and one refactoring that moved whole files to another folder. No function moved alone between files that existed before and after. So exact matching works for moved files, and its use for single functions is a hypothesis. Moves with an edit were not measured.

Short bodies often agree by chance. Of 602,000 functions of three lines or more in over 400 modules of a Go module cache, 1,455 had the same text as a function with *another* name in another module. Of these, 1,297 had fewer than 50 tokens: 0.5% of the functions of that size, against 0.05% of the longer ones.

## Behavior

#### REQ: events

`codegrapher history <symbol>` MUST list, newest first, the kept versions in which the symbol appeared, changed, moved, disappeared or came back. A change MUST say whether the signature, the body or the comment differs. A shifted line MUST NOT be an event. A symbol that is gone from the current state MUST be found by its name.

"Disappeared" MUST be said only if the newer version was extracted completely where the symbol was: its file is no longer in that commit, or was read without a size limit, skipped folder or parse error. Otherwise the event is "unchecked" with the reason, and the same holds for "appeared" and the older version. Neither may be part of an exact move.

#### REQ: between-versions

Events are known between two kept versions, not per commit. Each MUST name both. A symbol in the oldest kept version MUST be reported as "present since the oldest kept version", not as new. The answer MUST name the oldest version, and `git log` with the range for the details.

#### REQ: exact-move

A move is **exact** when a symbol disappears and another appears in the same step, both have the same kind and text, and no other symbol that disappeared or appeared has that text. The text MUST have at least 50 tokens, or 20 if the qualified name is the same too. Texts are compared token by token with the symbol's own name masked, so comments and whitespace outside of string literals do not count, and a renamed symbol can match. Shorter ones are only likely moves. History continues through an exact move.

A whole file moved exactly when it is gone, exactly one new file has the same symbols with the same kinds, names and texts, and no other file that is gone has them too. Then all its symbols are exact, and the answer MUST show one moved file. This needs 50 tokens, counted over all files matched in this way for which the same folder became the same other folder. Each subfolder of a renamed folder is counted on its own, so files of a small one may only be likely moves.

#### REQ: likely-move

A move with an edit is only **likely**. It MUST be labelled so in text, JSON and UI, with its evidence: same name or not, same signature or not, and the share of equal lines. Several candidates MUST all be listed, and none chosen. History MUST NOT continue through a likely move by itself; it offers the earlier symbol as the next question.

Likely moves MUST stay off by default until at least 90% of those shown are right on a labelled sample of 50 or more, taken from at least three public repositories.

#### REQ: same-named-symbols

When several symbols of a file share kind and qualified name, history MUST say that they are told apart by order only and that an event may belong to another one of them.

#### REQ: api-and-ui

The v1 API MUST offer the same events for a symbol, as an addition behind a `history` capability, with the usual limits and authentication. The repository browser shows them on the symbol's page, with likely moves visibly different from exact ones. A server without the capability MUST NOT show an empty history.

## Dependencies

It needs [several versions in one index](../versions-in-one-index/README.md): the stable IDs and the symbols per version, not the links. The browser UI is built in its own repository, from the generated client.

## Acceptance Criteria

### AC: life-of-a-function (verifies REQ:events, REQ:between-versions)

**Given** five kept versions in which a function is absent, appears, only shifts, changes its body, and is gone
**When** I ask for its history by name
**Then** I get three events: appeared, body changed, disappeared, each with its two versions.

### AC: unchecked-not-gone (verifies REQ:events)

**Given** a function whose file grows past 1 MiB in a kept version and shrinks again in the next
**When** I ask for its history
**Then** the first version is unchecked with the reason, and nothing disappeared, moved or came back.

### AC: oldest-version (verifies REQ:between-versions)

**Given** a function that the oldest kept version has
**When** I ask for its history
**Then** it is present since that version, not new.

### AC: moved-unchanged (verifies REQ:exact-move)

**Given** a function of 60 tokens that moved to another file, which existed before, with other indentation
**When** I ask for its history
**Then** one exact move is shown, followed by the events before it.

### AC: whitespace-in-a-string (verifies REQ:exact-move)

**Given** the same function, moved while a string literal in it lost a space
**When** I ask for its history
**Then** the move is not exact.

### AC: short-functions (verifies REQ:exact-move)

**Given** a getter of 15 tokens that disappears while one with another name and the same text appears elsewhere
**When** I ask for its history
**Then** no move is called exact.

### AC: identical-twins (verifies REQ:exact-move)

**Given** two functions of 60 tokens with the same body that disappear while two with that body appear elsewhere
**When** I ask for the history of one
**Then** no move is called exact, and the candidates are listed.

### AC: moved-folder (verifies REQ:exact-move)

**Given** a folder of 20 files, some with short functions only, that was renamed without edits
**When** I ask for the history of one of the files
**Then** I get one moved file, not one event per function, also for a file with one short function.

### AC: ambiguous-file (verifies REQ:exact-move)

**Given** the same folder with two files that have the same symbols and texts, and elsewhere a single moved file of 15 tokens
**When** I ask for the history of each
**Then** none of the three is called an exact move, and the candidates are listed.

### AC: moved-and-edited (verifies REQ:likely-move)

**Given** a function that moved and got one new line
**When** I ask for its history with likely moves on, as text and as JSON
**Then** the move is labelled likely, with name, signature and share of equal lines, and the earlier events are not merged into it.

### AC: likely-is-off (verifies REQ:likely-move)

**Given** the same function and no measured sample
**When** I ask with the defaults
**Then** it has disappeared from one file and appeared in the other, and the option that shows likely moves is named.

### AC: second-init (verifies REQ:same-named-symbols)

**Given** a file with two `init` functions
**When** I ask for the history of one
**Then** the answer says that they are told apart by order only.

### AC: api-matches-cli (verifies REQ:api-and-ui)

**Given** the fixtures above
**When** I ask the API and the CLI
**Then** both give the same events and labels, and a server without kept versions does not list the `history` capability.

## Open Questions

None at this time. The decisions are in one list, in [several versions in one index](../versions-in-one-index/README.md#decisions): 2, 3 and 4.

---
*This document follows the https://specscore.org/feature-specification*
