---
format: https://specscore.org/idea-specification
status: Rejected
---

# Idea: Shared usage of libraries

**Status:** Rejected
**Date:** 2026-12-25
**Owner:** alex
**Promotes To:** —
**Supersedes:** —
**Related Ideas:** —

## Problem Statement

How might we show the author of a library which functions its users call, and in which version, without anybody giving away their code?

## Context

A repository can already see its own uses of a library, and the [upgrade report](../features/upgrade-report/README.md) would show an author the uses in the author's own clones. This Idea is about repositories that the author cannot see.

What people do today:

- **Authors** search public code, look at lists of dependent repositories or importing packages, or deprecate something and wait for complaints. This shows who depends on a library. It rarely shows which functions they use, or in which version.
- **Users** upgrade, compile, and read the change log. Many get upgrade proposals from a bot, with their CI as the judge.

## Recommended Direction

Repository owners opt in. On each release, their CI sends to the CodeGrapher cloud, for each library that they listed: the library, its version, each function used, and a count.

- **Never sent:** code, names of the submitter's own files or functions, and uses of libraries that are not on the list. The list starts empty.
- **Only published names and versions.** Authors register a library, and the cloud publishes one catalogue of them: each published version with its checksum and exported names. Everybody downloads the whole catalogue, so no request names a library. It is updated once a day. The exported names of 450 module versions took 4.8 MB compressed, about 11 KB each, so 50 MB hold some 4,700 versions; a larger catalogue needs another format first. A use is sent only if library, version and name are in it, and the checksum in the submitter's `go.sum` is the published one. Libraries under a `replace` or in a `go.work` are not sent, so a private fork gives away nothing.
- **Preview:** a local command prints the exact bytes that would be sent, and the claims of the CI identity token. It also lists what is skipped because the catalogue does not have it, such as a version from today; that list stays on the machine. CI sends nothing else.
- **Proof:** the token shows which repository submits. No key is needed, and pull requests from forks cannot submit. But the token says more than that: also the branch, the commit, the workflow, and the person who started the run. The cloud keeps the repository's ID, its owner and whether it is public, and discards the rest.
- **What authors see:** totals per function and version. A repository is named only if its owner agrees. There is no minimum number of repositories: an author with a few fake ones would get below any. So the preview says that the author may guess who submitted, and a private repository submits only if its owner accepts that.
- **Who is the author:** whoever can run CI on the default branch of the repository from which Go's public proxy serves the module. The same signed identity proves it, by repository ID, at each visit. Forks, mirrors and past maintainers do not qualify.
- **What the cloud knows:** which repository submitted what. It needs that to replace an older submission, so opting out must delete it. The preview has to say so.

## Stress test

- **Who does the work, and what do they get?** The user of a library does the work, and its author gets the data. That is how such exchanges fail. The immediate benefit for the user is meant to be the upgrade report. *Hypothesis:* it is good enough to be run for its own sake. Against it: for one repository that builds, upgrading and compiling answers in minutes and with more certainty.
- **The report works without submitting.** So it can bring people in, but it gives them no reason to submit. Goodwill towards an author, or being heard before a removal, would have to be that reason. *Hypothesis,* and the weakest part of the Idea.
- **Burden:** a CI step, a list of libraries, a review of the preview, and often a permission from an employer.
- **Skewed numbers:** those who opt in are not typical. "Nobody uses it" would be wrong, so the author's view must say how many repositories it rests on.
- **Cold start:** an author sees nothing useful until many users of the same library submit. One popular library with a willing community may work where many small ones do not.
- **Trust:** one leak of a private name ends it.

## Alternatives Considered

- **Index public repositories ourselves.** Needs nobody's consent or work, and may answer most of the question for open source. It costs computing time and misses private users. To be compared before any cloud part is built.
- **Send the whole index.** More useful, but it gives away file and function names.
- **Ask in the terminal, as telemetry does.** Fewer steps, but consent would be unclear, and it counts machines instead of releases.

## MVP Scope

Approved on 2026-12-25 for the two tests below only. Any cloud part needs both to pass and a new decision.

No cloud, no CI step. Two tests, after the upgrade report exists:

1. **Own repositories.** Make the report for one public Go library of the owner, over the owner's public repositories that use it, for its last three upgrades. Compare it with what a build and a linter for deprecated names say, and with the time that they take.
2. **Outside projects.** Ask eight outside Go projects, half of them libraries, to run the report on their own code. As there is no cloud, the preview uses a catalogue made by hand and shipped as a file: 50 widely used public Go libraries with ten versions each, about 5 MB. Show them a preview of what would be sent, with the token's claims and the warning that the author may guess who they are, and ask whether they would send it. Note how many of their libraries were skipped.

**Stop** if any of these happens:

- Test 1 finds nothing that the build and the linter did not say as early, across all repositories and upgrades. Then the upgrade report itself has no advantage.
- Fewer than three of the eight run the report a second time within a month without being reminded.
- Fewer than three of the eight agree to send the preview as it is.

The numbers are judgement, not statistics. They are fixed here so that they cannot be moved afterwards.

## Result of test 1

**Stopped on 2026-12-25 by the first stop rule.** The report found nothing useful that a build did not. No cloud part is built, and test 2 is not run.

The library was `sneat-go-core`, the version of CodeGrapher v0.28.0. The six repositories were contactus, calendarius, listus, assetus, trackus and togethered: 70 upgrades, namely the last ones and every earlier one whose commit also changed Go code. One is left out, as its code failed `go vet` before the upgrade.

| | Upgrades | What the report said |
|---|---|---|
| `go vet` failed afterwards | 11 | It named the cause in 3. Another 7 failed because the upgrade raised other libraries, which the report does not read. In 1, `sneat-go-core` had dropped a field that only another library used, which the report does not show either. |
| `go vet` passed | 58 | It listed a change in 8. None needed action. One was not visible to a build: a capital letter in an error text. |

- **Time, median:** 2.1 seconds for the report and 2.0 for the first index, against 2.3 for `go get` and `go vet` with the libraries already downloaded.
- **Not tested:** deprecated names, as these upgrades had none, and `codegrapher usage`.
- **Limits:** one library, one owner, and versions before v1.0.0, whose repositories are updated together.
- **Few causes:** the 11 failures have four. One raised library accounts for 6 of them, in six repositories. Four of the 11, among them the three named ones, failed only in tests.
- **Learned:** an upgrade can also break through a library that nobody named. A report about one library cannot show that.

The scripts and all results are on the branch [`parked/multi-version-code-index-prototype`](https://github.com/code-grapher/codegrapher/tree/parked/multi-version-code-index-prototype/prototypes/upgrade-report-test).

**What would reopen it:** a library whose upgrades often break its users, where the report names the cause before they build, or an author who decides differently after seeing `codegrapher usage`.

## Not Doing (and Why)

- Any cloud part before both tests pass — it is the expensive part, and the tests need none of it
- Collecting anything without an explicit opt-in per repository — trust is the product
- Naming repositories by default — authors need totals first
- Promising anonymity — a threshold cannot keep that promise
- Languages other than Go — recorded uses exist for Go only

## Key Assumptions to Validate

| Tier | Assumption | How to validate |
|------|------------|-----------------|
| Must-be-true | The upgrade report tells its user something sooner than compiling does. | Test 1 |
| Must-be-true | Repository owners submit although the report works without it. | Test 2, the third stop rule |
| Must-be-true | A submission holds no private names. | A test that puts private names everywhere in a repository, forks a library privately with new functions and versions, and searches the preview for them |
| Must-be-true | Owners of private repositories accept that an author may guess who they are. | Test 2, asked separately. If not, only public repositories remain, and indexing those ourselves is the better way |
| Should-be-true | Authors decide differently once they see usage per function. | Ask the authors in test 2 which decision it would have changed |
| Might-be-true | Submissions show more than an index of public repositories would. | Compare both for one library of test 2 |

## SpecsCore Integration

- **New Features this would create:** none before the tests pass
- **Existing Features affected:** none
- **Dependencies:** [upgrade report](../features/upgrade-report/README.md)

## Open Questions

None at this time. The decisions are in one list, in [several versions in one index](../features/versions-in-one-index/README.md#decisions): 8 and 9.

---
*This document follows the https://specscore.org/idea-specification*
