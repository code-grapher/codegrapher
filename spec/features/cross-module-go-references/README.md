---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Cross-module Go references

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/cross-module-go-references?op=explore) | [Edit](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/cross-module-go-references?op=edit) | [Ask question](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/cross-module-go-references?op=ask) | [Request change](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/cross-module-go-references?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

Link Go references between the modules of one index, and keep those links equal
to a fresh index after every sync.

## Problem

An index of a folder of repositories resolved import paths against the go.mod at
its root only. Calls into another module were dropped, and name heuristics
guessed across module boundaries, so `callers` and `impact` missed real users of
a symbol and listed unrelated ones.

## Behavior

### REQ: links-follow-imports

In an index that covers several Go modules, a reference MUST link to another
module only when an import makes it possible. An import path denotes the indexed
module with the longest matching module path. Receivers are typed from the
parsed source of indexed files, without loading packages, downloading modules or
reading the module cache ([ADR-003](../../../docs/adr/003-parser-strategy.md)).
Name heuristics MUST stay inside one module.

### REQ: replace-and-ambiguity

A `replace` directive applies to the imports of the module that contains it. A
module path that several indexed modules declare MUST NOT be linked from other
modules, and `init` and `sync` MUST warn about it.

### REQ: implements-needs-full-signatures

A struct implements an interface of another module only if its method set,
embedded types included, has every method with an identical signature, and one of
the two packages imports the other, directly or through indexed packages.

### REQ: sync-equals-fresh-index

After a sync, whether of the whole tree or of reported paths, and after
`codegrapher index`, the edges MUST equal those of a fresh index of the same
tree. This holds too when an earlier update was interrupted at any step: the
next one then rebuilds the index.

### REQ: incomplete-index-is-announced

Every answer read from an index while an update is running, after one was
interrupted, or across one MUST say that it may be incomplete and, unless asking
again is enough, name the command that repairs the index. This holds for text and
JSON output of every command, for every MCP tool, and for the browser API and
daemon health.

### REQ: sync-requeues-only-affected-files

A sync MUST NOT re-resolve other files after an edit confined to function
bodies, comments and layout. Files that are re-resolved only because of another
file's change MUST NOT be reported as changed.

## Acceptance Criteria

### AC: call-links-to-imported-module

**Requirements:** cross-module-go-references#req:links-follow-imports

**Given** two modules in one index, one of which imports the other
**When** the index is built
**Then** calls, method calls and type references link to the imported module, and equal names in unrelated modules stay unlinked.

Tests: `TestInitLinksGoModules`, `TestGoWorkspaceReferences`, `TestGoModulesImportDir`.

### AC: replace-redirects-imports

**Requirements:** cross-module-go-references#req:replace-and-ambiguity

**Given** a module whose go.mod replaces an imported module with an indexed directory
**When** the index is built
**Then** its imports link to the replacement.

Tests: `TestGoWorkspaceReplace`.

### AC: ambiguous-module-path-warns

**Requirements:** cross-module-go-references#req:replace-and-ambiguity

**Given** two indexed modules that declare the same module path
**When** the index is built
**Then** imports of that path from other modules are not linked, and an `ambiguous_go_module` warning names the go.mod files.

Tests: `TestInitReportsAmbiguousGoModule`, `TestGoWorkspaceDuplicateModulePath`.

### AC: implements-only-with-identical-signatures

**Requirements:** cross-module-go-references#req:implements-needs-full-signatures

**Given** structs whose methods match an interface of an imported module by name, with equal or with different parameter types
**When** the index is built
**Then** only a struct with identical signatures implements the interface.

Tests: `TestGoWorkspaceReferences` (its "implements" cases).

### AC: random-edits-match-fresh-index

**Requirements:** cross-module-go-references#req:sync-equals-fresh-index

**Given** several modules with several packages each
**When** files, go.mod files and `replace` directives are edited and files, packages and modules renamed at random, with a sync after each step
**Then** every edge equals that of a fresh index.

Tests: `TestSyncMatchesFreshIndexAfterRandomEdits`, `TestSyncGoModules`, `TestSyncRequeuesTransitiveImporters`.

### AC: removed-module-directory-relinks

**Requirements:** cross-module-go-references#req:sync-equals-fresh-index

**Given** an index with two copies of a module
**When** one copy is deleted and only its directory is reported
**Then** the links to the remaining copy appear.

Tests: `TestSyncFilesRemovedModuleDirectory`.

### AC: index-resolves-unchanged-files

**Requirements:** cross-module-go-references#req:sync-equals-fresh-index

**Given** an index whose stores include one for another language
**When** the result type of a function changes and `codegrapher index` runs, with or without `--force`
**Then** an unchanged caller in another module links to the method of the new type.

Tests: `TestIndexRebuildsEveryStore`, `TestIndexAllResolvesUnchangedFiles`.

### AC: interrupted-update-loses-no-links

**Requirements:** cross-module-go-references#req:sync-equals-fresh-index

**Given** a sync or index that was interrupted at any of its steps
**When** a sync reports an edit of another file
**Then** every edge equals that of a fresh index.

Tests: `TestUpdateAfterInterruption`, `TestSyncMatchesFreshIndexAfterRandomEdits`.

### AC: no-silently-partial-answer

**Requirements:** cross-module-go-references#req:incomplete-index-is-announced

**Given** an index that an update has emptied but not yet filled again
**When** any command or tool reads it, or the update starts between its first and last read
**Then** the answer carries a warning that names `codegrapher sync`, and `export` and `coverage` refuse to save anything.

Tests: `TestEveryCommandWarnsAboutIncompleteIndex`, `TestEveryToolWarnsAboutIncompleteIndex`, `TestToolNoticesUpdateDuringRead`, `TestResponsesWarnAboutIncompleteIndex`, `TestStatusNoticesUpdateByAnotherProcess`, `TestKilledWriterIsReportedAndRepaired`.

### AC: body-edit-requeues-nothing

**Requirements:** cross-module-go-references#req:sync-requeues-only-affected-files

**Given** a package that another module imports
**When** only a function body, a comment or the layout changes
**Then** no other file is re-resolved, while a changed declaration re-resolves the importers and the files that mention it.

Tests: `TestSyncRequeuesOnlyAffectedGoFiles`, `TestGoDeclarationsHash`, `TestSyncGoDependentsAreNotCountedAsChanges`.

## Open Questions

- A changed declaration in a widely imported package still re-resolves every
  importer. Is that worth a finer dependency record?

---
*This document follows the https://specscore.org/feature-specification*
