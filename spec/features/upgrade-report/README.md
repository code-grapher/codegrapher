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

**Recommendation:** ship this first. [Several versions in one index](../versions-in-one-index/README.md) would only make repeated reports faster; it is [parked](../versions-in-one-index/README.md#parked).

## Behavior

#### REQ: report-command

`codegrapher upgrade-report <module>@<version>`, run in a Go repository, MUST compare the version in use with the one named. The version in use is the one that `go.mod` requires, with the `replace` directives of it and of a `go.work` applied. They apply to the version asked for, too, as in Go: if one does, the report MUST compare the replacement, which may be the one in use already, and say so. A directive for a module that `go.mod` does not require changes nothing, as in Go: uses of a package below the library's path MUST count for the library, also if a module nested there is replaced. If the repository has several `go.mod` files that require the library, the report MUST cover each with its own version in use, under its module path. A new major version with its own module path MUST be accepted as the same library. If a `go.mod` requires several major versions, each older one that the code uses MUST be compared with the version asked about too, in a report of its own; a newer one MUST be named with its number of uses. A module path without a domain, such as `mylib`, is refused, because the index takes it for the standard library. The report MUST name both versions and their commits, if known.

#### REQ: four-groups

Each used name of the library that can be checked MUST be in exactly one group. Only a missing method can be under gone with some uses, and among the unchecked ones with [the others](#req-prove-absence).

- **gone:** declared in the version in use, and proven absent from the other one. These uses break.
- **changed:** its declaration differs, comments and function bodies aside: the signature of a function, the fields of a struct, the methods of an interface, the type or value of the rest. The report shows both and says that uses *may* break; it MUST NOT claim that they do. It says so when only unexported fields differ.
- **deprecated:** its comment has a paragraph that starts with `Deprecated:`, Go's convention. The report shows that paragraph and says whether it is new.
- **no change found.**

A name that is both changed and deprecated is under changed, with the deprecation. A package whose files give it another name in the other version is changed itself, with the imports that rely on the old name. Text output lists the first three groups with the using functions, and only counts the last. Order, totals and limits follow [short answers](../bounded-answers/README.md).

#### REQ: prove-absence

A missing name of a package is **gone** only if every Go file of its package in the other version was read completely, with no size limit, skipped folder such as `build/`, or parse error in between, and none declares it, whatever its build constraints.

A missing method is **gone** only if all of this holds, too:

- The other version declares its type under the same name, in the same package and in exactly one place.
- That is a defined type which is written out there: not another name for one (`type T = other.T`), not made from another one (`type T other.T`), without embedded types, and in a file without build constraints.
- No method of that name is declared there on a receiver that is not plainly another defined type, as in `type hidden = T`, `func (hidden) M()`.
- My code writes down the type of the value: as a parameter, a result, a field, a variable, a literal, a type assertion or the result of a function of its own. The result of a library's function can have another type after the upgrade.

Everything else that is missing is *unchecked*, with the reason, and so are the methods and fields that a type gets from an embedded one: nothing is followed to find out. If a type is gone, its methods are unchecked, because the values may have another type now. A package that is missing altogether is never gone, because a module of its own may provide it now.

A declaration counts only where a normal build uses its file. One that is left in files which need a build tag, such as `ignore`, or that no longer exists on a platform for which my code is built, is unchecked, with that reason.

Declarations in `_test.go` files do not count in either version, since no other package can use them. Folders with a `go.mod` of their own belong to another module.

#### REQ: say-what-is-unknown

The report MUST count the uses that it could not check, by reason: names from an import with a dot, fields that are missing or declared in another way, the fields of a changed type that is written without field names, names not found in the version in use, members of values [whose type is not known](#req-resolve-types), and those above. It MUST state that count as a lower bound, and say what can be missing from it: modules that are not on this machine, and files that a build on this machine leaves out. If Go files were added, changed or removed since the index was built, it MUST say how many, and name the command that updates the index. Missing names come first. Text output shows, for each reason, the total and the names with most uses; `--limit 0` and JSON show all. It MUST NOT say that an upgrade is safe, and it MUST end with the command that proves it: a build and the tests. The command MUST build what was compared: it leaves `replace` directives in place, and sets a `go.work` aside if another module in it requires a higher version of the library, or is the library. If a directive makes it build something else than the published version, the report MUST say so next to the command. It MUST also name imports of an older major version, which have to change first.

It cannot know about changed behaviour, uses through reflection or generated files that are not indexed, new methods in an interface that I implement, or upgrades that the library's own requirements force. The documentation MUST say so. When the other version requires a newer Go than mine, the report MUST say that.

#### REQ: resolve-types

Which method or field a use means MUST be resolved with Go's type checker over the sources on this machine: the consumer, the library in the version in use, the other modules in the versions that `go.mod` selects, and Go itself. So a method called on a value whose type another file declares counts as a use of that type, and one that a library type gets from an embedded type counts for the library type, as unchecked. Errors in the sources MUST NOT stop it.

What stays without a type is unchecked, never dropped, if the library declares a method or field of that name in a package that the module uses. Test data and other files that the go command ignores do not count.

#### REQ: record-all-package-uses

An index MUST record every use of an exported name through its package: functions, types, constants and variables. Today it records calls, composite literals, and types in function signatures only. It MUST also record, once per using function, which types of a library it uses fields of, and which files import a library with a dot. Existing indexes MUST be rebuilt once for this; until then the report MUST name the command and give no answer.

#### REQ: local-sources

A library version MUST be read from Go's module cache, or else from a clone that [across-repos](../across-repos/README.md#req-find-clones) finds, through its tag or commit. The report MUST name the source, and say of a clone that its tag may not be published. A `replace` with a folder is read from that folder. CodeGrapher MUST NOT download, check out, build or run anything. When a version is in neither, the report MUST name the command that fetches it, contain no groups, not even empty ones, and exit with code 1. Both sources are untrusted input, as neighbours are: a process of its own MUST read them, with a limit on its memory and one on the time for the whole report. If it goes over one or dies, the report MUST say so and give every use as unchecked. No process may be left behind, even if the one that asked is killed.

#### REQ: author-view

`codegrapher usage [<symbol>]`, run in a library, MUST list its exported names, except those in `_test.go` files, with the number of using functions and repositories among the clones found, and the version that each repository requires. A use MUST count for the same module as in the [upgrade report](#req-report-command), also if a module nested below the library is replaced. For one symbol it lists the using functions. A name without uses MUST be reported as "no use found in N repositories", never as unused. Clones that were skipped, not asked or indexed before their last edit MUST be named, as in `across-repos`.

#### REQ: json-output

Both commands MUST accept `--json`, with the groups, the unknown uses and the skipped clones as separate fields. The report also has the command that proves the upgrade as a field.

## Targets

| Case | Target |
|---|---|
| Report for a library of 500 Go files, on 4 cores | under 3 seconds |
| `usage` over 6 indexed repositories | under 1 second |
| Extra index size for the added uses | at most 5% |
| Slow cases: a program that imports most of Kubernetes, compared with another version of `k8s.io/client-go` or `k8s.io/api` | under 10 seconds |
| Any report, hostile libraries included | at most 1 minute and 3 GiB for the process that reads |

Measured on 2026-12-25, against v0.27.1 on 4 cores. All targets are met:

| Case | Result |
|---|---|
| Report for a library of 500 files (284,000 lines) in one package, of which 3,600 names are used | 0.9 s from the module cache |
| Report for real consumers, from a small tool to rclone (2.0 s), k9s (2.5 s) and kubevela (4.1 s) | 1 s to 4 s; most of it resolves types |
| k9s and kubevela, with another version of `k8s.io/client-go` or `k8s.io/api` | 5.1 s to 6.1 s, and at most 1.8 GB |
| A library of 2 KB with a type whose name takes 2^39 bytes | ends at the memory limit, after 19 s and with 2.6 GB in use |
| `usage` for all names of a library, over 8 indexed repositories | 0.1 s |
| Size of the index of seven Go repositories, compacted | 0.3% to 1.5% more; the table of uses holds 26% to 80% more entries |
| Time to index them | within 3% of v0.27.1 at the best of three runs, which is noise |

Without resolved types, the index left the receiver open in 13% of the uses of one shared library in five Go repositories, and did not record 10% to 46% of the method uses at all in four public ones (lazydocker, gum, go-containerregistry, filebrowser): the file that calls a method often does not state the type. Resolving finds exactly the methods and fields that Go's own tools report, checked in this repository and in four others ([test](../../../internal/upgrade/members_test.go)).

## Design notes

- `external_refs` keeps one line per using function, name and kind of use, so the report points to one use in each function: a call or composite literal, if there is one.
- Names of parameters and results do not count as a difference, nor does `any` for `interface{}` or the order of an interface's methods: no use can depend on them. Field tags and the place in an `iota` group do count.
- A package that became a program (`package main`) cannot be imported, so its names are gone.
- A name declared in several files with build constraints counts as changed if any of them changed.
- Types are resolved when the report is asked for, not when the index is built: they depend on what `go.mod` selects, and on modules that may arrive later. Bodies of functions are checked only in the consumer.
- Before Go 1.17, `go.mod` does not list all dependencies. Their versions then follow from the `go.mod` files in the module cache, as for the go command.
- Go's parser and type checker cannot be stopped from outside, and a tiny file can make them take all memory or overflow the stack. So a second process of the same program reads the sources: at most 32 MiB a file and 64 MiB a package. The first one ends it after a minute. The second one ends itself when Go's runtime holds more than 3 GiB, which it checks every 5 ms, or when a stack grows beyond an eighth of that. It also ends when its input closes, and so with the first one. All of this is the same on Linux, macOS and Windows, because macOS cannot limit the memory of a process from outside. It is not a limit of the kernel: a single large allocation can go over it for a few milliseconds.
- If the second process fails, nothing is compared, not even names that a simple look at the declarations would settle: that would need the same parser.
- Following embedded types and other names to prove absence was tried three times, and each time a method was called gone that compiles after the upgrade: through another module, a newer Go, or a name that depends on the platform. So nothing is followed. The price is that promoted methods and fields are unchecked even if nothing changed, such as those of `ObjectMeta` in `k8s.io/api`.
- Go only at first, as `across-repos`.

**Considered:** checking the consumer against the new version, to decide which changed calls break. That is what the compiler does, after the upgrade.

## Real upgrades

Checked on 2026-12-25 with Go's type checker on the upgraded consumer, tests included ([test](../../../internal/cli/upgrade_report_real_test.go); it needs the network, so it runs only with `CODEGRAPH_EXTERNAL_CORPUS=1`). All but the first three were chosen for methods that were removed, moved or declared in another way.

| Consumer | Upgrade | Gone | of them compile | Changed | Unchecked uses | Lines with errors |
|---|---|---|---|---|---|---|
| glow v1.5.1 | glamour v0.6.0 to v1.0.0 | 1 | 0 | 0 | 0 | 1 |
| lazydocker v0.23.1 | docker v20.10.27 (a commit after it) to v28.5.2 | 10 | 0 | 23 | 102 | 23 |
| git-chglog v0.15.4 | urfave/cli v2.24.3 to v3.6.0 | 4 | 0 | 7 | 24 | 10 |
| a small program | cue v0.3.2 to v0.4.0 | 0 | 0 | 2 | 5 | 0 |
| conftest v0.25.0 | OPA v0.28.0 to v0.44.0 | 0 | 0 | 5 | 2 | 0 |
| umoci v0.4.7 | urfave/cli v1.22.4 to v2.25.7 | 0 | 0 | 6 | 24 | 53 |
| glow v1.4.0 | bubbles v0.7.6 to v0.18.0 | 3 | 0 | 11 | 12 | 23 |
| caddy v2.3.0 | certmagic v0.12.1 (a commit after it) to v0.17.0 | 3 | 0 | 10 | 25 | 26 |
| k9s v0.24.0 | tview v0.4.7 to v0.8.5 (a fork) | 0 | 0 | 41 | 145 | 225 |
| scany v1.2.1 | pgx v4.10.1 to v5.5.0 | 1 | 0 | 6 | 0 | 9 |
| viper v1.8.1 | go-toml v1.9.3 to v2.0.6 | 2 | 0 | 0 | 2 | 2 |

Of the 145 unchecked uses in k9s, 122 are of methods that a type of tview gets from another one. In the upgrades of urfave/cli, certmagic and go-toml, methods of types that are gone, or that embed others now, are unchecked.

Every function, type, method or field that the compiler does not find after an upgrade is in the report: gone, changed or unchecked. The lines with errors that the report does not name have these causes:

- They repeat a name that the report lists at another line of the same function.
- A type no longer implements an interface: one of the library's in the consumer, or the other way round.
- The result of a changed function, or a field of a changed type, no longer fits where the consumer passes it on. In k9s, most of the lines pass on types of a module that the library replaced by another one.

## Acceptance Criteria

### AC: groups (verifies REQ:report-command, REQ:four-groups)

**Given** a consumer that uses five functions of a library, of which the next version removes one, adds a parameter to one, deprecates one, moves one to other lines and leaves one alone
**When** I run the report for that version
**Then** the first is gone, the second changed with both signatures, the third deprecated with its text, and two are counted as without a change found.

### AC: gone-is-true (verifies REQ:four-groups)

**Given** real upgrades of public libraries, of which at least five remove or move methods, each with a consumer
**When** the consumer is also compiled against the new version
**Then** every name under gone gives a compile error, and every name that the compiler does not find is gone, changed or unchecked. Compile errors that the report did not announce are listed in this Feature with their cause.

### AC: unknown-uses (verifies REQ:say-what-is-unknown)

**Given** a consumer with one call on a value whose type comes from a module that is not on this machine
**When** the report finds no other change
**Then** it counts at least one unchecked use, names that module, does not say that the upgrade is safe, and names the build command.

### AC: old-index (verifies REQ:say-what-is-unknown)

**Given** a consumer with a new file that calls a removed method, and a changed one, neither indexed yet
**When** I run the report
**Then** it says that the index is older than two files, and names `codegrapher sync`.

### AC: promoted-method (verifies REQ:four-groups, REQ:say-what-is-unknown)

**Given** a library that replaces a method by one of an embedded type, and moves a second type to another package, leaving `type T = other.T`
**When** I run the report for a consumer that calls a method of each
**Then** both calls are unchecked, not gone.

### AC: types-across-files (verifies REQ:resolve-types)

**Given** a consumer with a type that has a field of a library type in `a.go`, and calls of two methods on that field in `b.go`, a test and a file for another platform
**When** the next version removes one of the methods
**Then** it is gone, with the uses in `b.go` and the test; the other has no change found; and the report says that one file was left out.

### AC: unstated-types (verifies REQ:resolve-types, REQ:say-what-is-unknown)

**Given** a consumer whose dependency is not on this machine, and code that calls a method through one of its types
**When** I run the report for a library that declares a method of that name
**Then** the call is counted as unchecked, also next to a call of a function with the same name in the library, and one with a name that the library does not declare is not.

### AC: checked-members (verifies REQ:resolve-types, REQ:say-what-is-unknown)

**Given** a consumer that uses fields of a type that did not change, one of which is promoted, and fields of one that changed
**When** I run the report
**Then** the first have no change found, except the promoted one, which is unchecked, and of the second only those that differ are unchecked, by name.

### AC: moved-type (verifies REQ:resolve-types)

**Given** a library type that becomes another name for one of a second package
**When** I run the report for a consumer that uses its fields
**Then** they are unchecked, and the type is changed.

### AC: promoted-from-other-module (verifies REQ:resolve-types)

**Given** a library type that embeds one of another module, and a next version that drops the type's own method. The other module has it after the upgrade: through a third module in a newer version, in a version that a `replace` no longer covers, in a large file, or in a linked one.
**When** I run the report for a consumer that calls the method
**Then** the call is unchecked, not gone, with the embedded type as the reason.

### AC: old-go-mod (verifies REQ:resolve-types, REQ:report-command)

**Given** a consumer whose `go.mod` is from before Go 1.17 and leaves out what only its dependencies require
**When** I run the report
**Then** the version in use is the one that Go selects, and types of modules that `go.mod` does not list are resolved.

### AC: hidden-receiver (verifies REQ:prove-absence, REQ:four-groups)

**Given** a next version that declares a method on another name for its type, and one that changes only the constraint of a type parameter
**When** I run the report
**Then** the method is unchecked, not gone, and the function is changed, with both constraints.

### AC: still-compiles (verifies REQ:prove-absence)

**Given** next versions after which a call of a missing method still compiles: the type embeds one of Go's own, which has the method in a newer Go; the method is declared on a name that stands for another type on each platform; the type was another name for one of a second package, or is renamed; a function of the library returns another type now, while the old one stays; or my own type gets the method from another type that it embeds
**When** I run the report
**Then** no such method is gone; each is unchecked, or has no change found under the type that declares it. If my code writes down the type of the value, and the type stays without the method, it is gone.

### AC: renamed-package (verifies REQ:four-groups)

**Given** a next version whose package clause has another name
**When** I run the report for a consumer with one import that relies on the old name and one with a name of its own
**Then** the package is changed, with the first import.

### AC: build-constraints (verifies REQ:prove-absence)

**Given** a next version that keeps one used function only behind `//go:build ignore`, and one only for another platform
**When** I run the report
**Then** both are unchecked, with these reasons, and not counted as without a change found.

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

### AC: two-majors (verifies REQ:report-command)

**Given** a consumer that requires both `example.com/lib` and `example.com/lib/v2`, with code that uses only the first
**When** I run the report for a version of `v2`, and then for one of the first
**Then** the first report shows what is gone for the code on the old path, and the second names `v2` if code uses it.

### AC: proof-command (verifies REQ:say-what-is-unknown, REQ:json-output)

**Given** a consumer whose `go.work` has another module that requires a higher version of the library
**When** I run the report, as text and as JSON
**Then** the command sets the `go.work` aside, and does not ask me to change imports. Without that module, the command needs no `GOWORK=off`.

### AC: replaced-version (verifies REQ:report-command, REQ:say-what-is-unknown)

**Given** a `replace` directive that applies once the version asked for is required: for that version or for all, in `go.mod`, `go.work` or another module of the `go.work`, to a folder or a module
**When** I run the report, and the replacement has a method that the published version lacks, or the other way round
**Then** the method is gone only if the replacement lacks it, the report names the file with the directive and what it read, and the command keeps the directive. Next to the command, the text and the JSON say that it does not test the published version.

### AC: nested-replace (verifies REQ:report-command, REQ:prove-absence, REQ:author-view)

**Given** a package of the library, and a `replace` for a module of the package's path that `go.mod` does not require
**When** I run the report for a version without that package, and for one where the package lacks a used name
**Then** the uses are unchecked with the reason in the first, and the name is gone in the second. If `go.mod` requires the nested module, its uses do not count for the library. If only another module of a `go.work` requires it, they are unchecked. Run in the library, `usage` lists the uses, unless `go.mod` requires the nested module.

### AC: workspace-version (verifies REQ:report-command)

**Given** a `go.work` with two modules that require different versions of the library
**When** I run the report
**Then** the higher version is in use in both.

### AC: import-names (verifies REQ:four-groups)

**Given** a file with two imports whose package names cannot be told from their paths
**When** I run the report for one of them
**Then** uses count only for the import whose package has the name.

### AC: no-clone (verifies REQ:local-sources)

**Given** a library in the module cache only, in both versions, and one of which the new version is missing
**When** I run the report for each with the network unavailable
**Then** the first gets its report, and the second names the command that fetches the version, with no groups in its JSON. No file outside a temporary folder has changed.

### AC: local-tag (verifies REQ:local-sources)

**Given** a clone whose tag `v1.2.0` was moved locally, and the published `v1.2.0` in the module cache
**When** I run the report for it, and again without the cached version
**Then** the first uses the cached files, and the second those of the clone and says that the tag may not be published.

### AC: hostile-library (verifies REQ:local-sources)

**Given** a library clone with links out of its folder, a content filter and a hook, and libraries made to exhaust memory, the stack or the time
**When** I run the report
**Then** no file outside the clone is read as part of it, no program of the clone runs, memory and time stay bounded, what was not read is unchecked with the reason, and no process is left, even if the one that asked is killed.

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
