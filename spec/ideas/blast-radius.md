---
format: https://specscore.md/idea-specification
status: Specifying
---

# Idea: Blast Radius

**Status:** Specifying
**Date:** 2026-12-02
**Owner:** CodeGrapher
**Promotes To:** blast-radius
**Supersedes:** —
**Related Ideas:** —

## Problem Statement

Before merging a library change, a maintainer wants to know which downstream repositories might need edits to upgrade, where to look, and what has actually been checked. Counting imports alone misses an important Go case. Adding a method to an exported interface can prevent an existing implementation from satisfying it even when nobody calls the new method.

## Context

Today, `codegrapher impact <symbol>` traverses an existing repository index. Its CLI help already describes blast-radius analysis within that graph. A two-state comparison can identify the changed provider declaration. The proposed **Blast Radius** feature asks a further question across known consumers. A consumer running the version in its lockfile may keep working indefinitely while a source change breaks its next upgrade.

## Recommended Direction

Start cheaply. Use existing dependency metadata to identify known adopters of the changed module, preserving each consumer revision, declared version and source of discovery. For a selected change, look for a qualified use or an implementation at that consumer revision. Give the maintainer a file and line to inspect. A matching name on its own remains uncertain.

Offer a verification step for selected consumers. Run the same check at one consumer revision first with the provider baseline, then with the proposed provider. A passing control and a candidate failure attributable to the changed contract can establish breakage **on upgrade**. A candidate pass establishes the scope of the successful check. Missing evidence and inconclusive runs stay visible.

## Alternatives Considered

- A manifest-only count is cheap but cannot distinguish use of the changed interface from an unrelated import.
- Rebuilding every known consumer on every commit spends CI capacity before the maintainer knows which relationships matter. A bounded check on selected consumers answers a narrower question reproducibly.

## MVP Scope

For a Go provider, a pinned pair of revisions and a configured corpus of public consumers, produce a reusable report of adopting repositories, evidence of use, index coverage and optional paired check results. Cockpit can render the same report. An optional provider PR check can link to the report for the reviewed head.

## Not Doing (and Why)

- An ecosystem-wide adoption census has no defensible denominator. Public totals cover only the deduplicated public repositories in the stated corpus.
- Public reports exclude private consumer names, evidence and counts.
- Automatic verification of every downstream project exceeds the MVP. Paired checks require an authorized execution environment.

## Key Assumptions to Validate

| Tier | Assumption | How to validate |
|------|------------|-----------------|
| Must-be-true | Dependency discovery can operate without building downstream code. | Supply two Go modules and a pinned provider diff. Confirm discovery invokes no build or test. |
| Must-be-true | Interface implementation evidence adds information beyond calls. | Add a required method and inspect a consumer compile-time assertion for the old interface. |
| Should-be-true | Maintainers can separate exposure from breakage. | Show an unindexed adopter, an evidenced adopter and a paired check with a passing control. Ask which one has a verified upgrade failure. |

## SpecScore Integration

- **New Features this would create:** [CodeGrapher Blast Radius](../features/blast-radius/README.md) and an evidence view in Sneat Cockpit. [Cockpit product page](https://sneat.dev/cockpit/) · [Cockpit maintainer idea, access required](https://github.com/sneat-co/desk/blob/main/spec/ideas/blast-radius.md).
- **Existing Features affected:** [WB Fleet Integration](../features/wb-fleet-integration/README.md) supplies useful revision and freshness conventions. The existing `impact` command keeps its current behavior.
- **Dependencies:** provider change evidence, a bounded consumer inventory, revisioned consumer indexes and an optional authorized runner for paired checks.

## Open Questions

Which public dependency inventories give maintainers the most valuable first set of adopters?

## Original Prompt

> I think we can call the feature Blast Radius - worth recording as a standalone idea and feature for CodeGrapher and cockpit

---
*This document follows the https://specscore.md/idea-specification*
