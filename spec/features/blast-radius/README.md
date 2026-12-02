---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: Blast Radius

> [SpecScore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/blast-radius?op=explore) | [Edit](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/blast-radius?op=edit) | [Ask question](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/blast-radius?op=ask) | [Request change](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/blast-radius?op=request-change) |

**Status:** Draft
**Source Ideas:** blast-radius

## Summary

Identify known downstream adopters, inspect revision-bound evidence of use, and optionally verify whether upgrading breaks a selected consumer.

Cockpit will consume the proposed CodeGrapher report when a developer reviews a branch. [Cockpit product page](https://sneat.dev/cockpit/) · [Cockpit maintainer specification, access required](https://github.com/sneat-co/desk/blob/main/spec/features/blast-radius/README.md).

## Problem

Suppose a Go library adds `Flush() error` to its exported `Sink` interface. A consumer assigning its existing `Buffer` to `Sink` may stop compiling on upgrade even if no consumer calls `Flush`. Another consumer might import the same library to use a different type. A third might define an unrelated `Sink`. Each requires a different conclusion. The provider change alone says nothing about whether an adopter's currently pinned release is failing.

## Behavior

### REQ: discover-known-adopters

Bind each report to the provider repository, immutable base and candidate revisions, and the changed qualified declaration or contract. In the first Go use case, read existing module dependency evidence in a named, bounded inventory. Record each observed consumer repository, revision, module path, pinned version or replacement where known, and evidence source. A manifest entry establishes known adoption only. Deduplicate repositories across manifests for counts while preserving individual evidence. Discovery MUST run without cloning, indexing or testing every adopter.

### REQ: qualify-use-and-coverage

For each candidate, identify the indexed consumer revision and the relevant package, qualified declaration, relationship kind and source location. Evidence may include importing a package, calling a symbol, referencing its type, or requiring interface conformance at an assignment or compile-time assertion. Package adoption and name-only matches MUST be distinguishable from qualified use. Record missing, stale or partial index coverage explicitly, including the recorded SHA or omitted scope when known. A complete index with no matching use may report “no matching evidence in this index”. Missing evidence MUST NOT imply compatibility or a complete census.

### REQ: verify-upgrade-selectively

Verification is an optional, bounded operation for selected adopters in an authorized runner. Hold the consumer commit, check, toolchain and environment constant. Record the consumer's declared provider pin and the exact provider revisions actually tested. Use isolated inputs to run the control with the provider base and the candidate with the proposed change; preserve the consumer's checkout and lockfile. A verified upgrade break requires a successful control and a candidate failure attributable to the changed contract. Record the command, outcome and diagnostic locations or receipt for both runs. Two successful runs mean the tested check passed. A missing run, failing control, timeout, infrastructure error or unrelated candidate failure remains inconclusive. The default discovery and evidence path runs no downstream commands.

### REQ: share-revision-bound-reports

Expose the same machine-readable evidence to Cockpit and optionally to a provider PR check. Include report scope and freshness, provider revisions, per-consumer evidence and trial outcomes, coverage gaps and distinct public repository counts for each evidence level. Public summaries MUST omit private identities, private evidence and any contribution from private consumers to counts. A PR integration is opt-in. It publishes only for the corresponding reviewed head, labels unverified findings as such, and keeps missing evidence distinguishable from a failed verification. Existing local `codegrapher impact <symbol>` commands, flags and output remain compatible.

## Acceptance Criteria

### AC: discovery-is-cheap-and-counts-public-adopters-once

**Requirements:** blast-radius#req:discover-known-adopters, blast-radius#req:share-revision-bound-reports

**Given** two public consumers and one private consumer declared for a provider, with the first public repository declaring the module twice,
**When** a maintainer requests discovery without verification,
**Then** the public report identifies two distinct known adopters, gives public dependency evidence and scope, discloses nothing about the private consumer, and records zero build, checkout or test jobs.

### AC: interface-extension-finds-implementers-without-a-call

**Requirements:** blast-radius#req:qualify-use-and-coverage

**Given** a provider adding `Flush` to `example.org/log.Sink`, a consumer with `var _ log.Sink = (*Buffer)(nil)`, and a second consumer declaring its own package's `Sink`,
**When** CodeGrapher inspects up-to-date indexes pinned to those consumer commits,
**Then** it identifies the first consumer's conformance requirement and source line even with zero calls to `Flush`; the spelling in the second consumer cannot establish use of the provider interface. Neither receives a verified failure from indexing alone.

### AC: coverage-gaps-travel-with-results

**Requirements:** blast-radius#req:qualify-use-and-coverage, blast-radius#req:share-revision-bound-reports

**Given** adopters with a missing index, an index at a different SHA, a partially indexed package, and a complete matching-revision index without a matching use,
**When** the report is consumed in Cockpit or a PR,
**Then** it distinguishes all four outcomes and identifies the bounded corpus. An unavailable or stale index cannot silently reduce the known-adopter total or yield a “compatible” verdict.

### AC: paired-check-establishes-upgrade-breakage

**Requirements:** blast-radius#req:verify-upgrade-selectively

**Given** the same Go consumer and check run with the pinned provider baseline and proposed interface,
**When** the baseline succeeds and the candidate compiler reports the missing `Flush` method on `Buffer`,
**Then** the report says “verified break on upgrade” for that consumer revision, links both check receipts, and leaves its existing pin untouched.
**And** a consumer implementing both versions records a passing candidate check with a successful control. A failing control, skipped or timed-out run, or unrelated failure remains inconclusive.

### AC: publication-is-optional-and-head-specific

**Requirements:** blast-radius#req:share-revision-bound-reports

**Given** an opted-out provider and an opted-in provider whose PR advances from revision A to B,
**When** an analysis of A finishes,
**Then** the opted-out provider posts no check, and the opted-in provider cannot publish A's verdict as evidence about B. A public result containing only discovery or static usage evidence remains explicitly unverified.

## Open Questions

Which inventory source and paired check should a maintainer choose by default for the first Go provider trial?

---
*This document follows the https://specscore.md/feature-specification*
