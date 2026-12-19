---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: CodeGrapher Intelligence & Progressive Context Compiler

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/codegrapher-intelligence?op=explore) | [Edit](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/codegrapher-intelligence?op=edit) | [Ask question](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/codegrapher-intelligence?op=ask) | [Request change](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/codegrapher-intelligence?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

Compile lazy, dependency-freshness-verified intelligence nodes across three explicit knowledge layers (authoritative spec, deterministic graph, derived intelligence), expose progressive context compiler operations with bounded reuse scopes, and support five-level semantic change intelligence including OpenFlange flow comparisons.

## Problem

AI agents and engineering workflows repeatedly traverse raw source files to orient themselves on symbols, components, architecture, and change impact, consuming substantial context budgets while losing track of provenance and authority boundaries. Simultaneously, static AST diffs miss contractual, behavioral, and domain-meaning impacts, and naive file-hash caches go stale when upstream dependencies change without touching the target file.

SpecsCore defines what software should do; CodeGrapher provides intelligence about what software actually does. CodeGrapher discovers and understands semantic dependencies, while Rehearsal validates runtime semantic compatibility.

## Behavior

### Three knowledge layers with explicit authority and evidence

#### REQ: three-knowledge-layers

Every compiled intelligence node MUST explicitly tag its knowledge layer—`authoritative_spec` (SpecsCore, OpenFlange contracts, ModelSpec/MeaningGraph declarations), `deterministic_graph` (AST symbols, call/import/containment edges, verified file hashes), or `derived_intelligence` (compiled briefs, compaction summaries, heuristic impact rankings)—alongside explicit `Authority`, `Provenance`, `EvidenceRefs` (file path, line span, content hash), and `UncertaintyNotes`. Derived summaries MUST NEVER be presented as authoritative specification truth.

### Lazy intelligence nodes and dependency-aware freshness

#### REQ: lazy-dependency-aware-freshness

Intelligence nodes MUST be compiled lazily on demand and keyed by a dependency-aware `FreshnessDigest` computed over the target node, all direct dependency files/nodes, and the `CompilerVersion`—never solely over a single target file's hash. Cached intelligence artifacts (both in-memory and JSON-serializable local cache) MUST hit when all dependency digests match and MUST automatically invalidate when any upstream dependency digest or compiler version changes.

### Progressive context compiler operations

#### REQ: progressive-context-compiler

The context compiler MUST provide deterministic progressive retrieval operations over a `store.Store` (and multi-scope stores): `GetSymbolBrief`, `GetComponentBrief`, `GetArchitectureBrief`, `GetChangeImpact`, `GetTaskContext`, and `ExpandContextNode`. Initial briefs MUST emit compact summaries and `ExpandableIDs` for progressive drill-down rather than dumping full file contents by default.

These operations MUST also be exposed through:
- **CLI (`codegrapher intel`, alias `intelligence`)**: `symbol`, `component`, `architecture`, `impact` (`--depth`), `task` (`--budget`), `expand`, and `cache stats` / `cache clear`, supporting `--path`, `--cache-dir` (or `CODEGRAPH_INTELLIGENCE_CACHE_DIR`, defaulting to `<project>/.codegraph/intelligence-cache`), `--no-cache`, `--scope`, and `--json`.
- **MCP (`codegrapher serve --mcp`)**: `codegraph_symbol_brief`, `codegraph_component_brief`, `codegraph_architecture_brief`, `codegraph_change_impact`, `codegraph_task_context`, and `codegraph_expand_context`, honoring persistent `FileCache` via `--intelligence-cache-dir` / `CODEGRAPH_INTELLIGENCE_CACHE_DIR` while preserving existing tiny-repo (`<500` files) `tools/list` parity unless `--intelligence`, `CODEGRAPH_MCP_INTELLIGENCE=1`, or `CODEGRAPH_MCP_TOOLS` enables listing them (direct `tools/call` remains available regardless of repository size).

### Private-by-default reuse and sharing scopes

#### REQ: bounded-sharing-scopes

Every intelligence node MUST record a `SharingScope` from `individual | workspace | repository | team | organization | shared_group | public_collective`, defaulting strictly to `repository` (private to the repository). Cross-organization or public collective reuse MUST NOT occur unless explicitly promoted under `shared_group` or `public_collective`.

### Five-level semantic change intelligence and OpenFlange comparison

#### REQ: five-level-change-and-flow-intelligence

`GetChangeImpact` and OpenFlange flow comparison MUST organize impact across five semantic levels: (1) syntactic (symbol/signature diffs), (2) structural (call/import/type blast radius), (3) contractual (OpenFlange ports, guarantees, and consumer expectations via `CompareFlows`), (4) behavioral (linked SpecsCore REQs/ACs and test verification coverage), and (5) meaning (MeaningGraph/ModelSpec concept and binding references). Contract comparison results MUST retain explicit static-analysis limitations and distinguish static discovery from runtime Rehearsal validation.

## Acceptance Criteria

### AC: knowledge-layer-provenance-and-evidence

**Requirements:** codegrapher-intelligence#req:three-knowledge-layers

**Given** an indexed repository containing code symbols, SpecsCore specs, and OpenFlange declarations
**When** the context compiler produces symbol, component, or architecture briefs
**Then** every brief includes explicit `Layer`, `Authority`, `Provenance`, `EvidenceRefs` with file/lines/hashes, and `UncertaintyNotes` whenever static edges or contracts are incomplete.

### AC: upstream-dependency-change-invalidates-cache

**Requirements:** codegrapher-intelligence#req:lazy-dependency-aware-freshness

**Given** a warm cached `SymbolBrief` for symbol `A` in `a.go` whose callee `B` lives in `b.go`
**When** `b.go` changes while `a.go` remains byte-identical
**Then** the cached brief for `A` reports a stale digest and triggers recompilation (`CacheHit == false`), while an unrelated symbol `C` remains a cache hit (`CacheHit == true`).

### AC: progressive-operations-and-default-private-scope

**Requirements:** codegrapher-intelligence#req:progressive-context-compiler, codegrapher-intelligence#req:bounded-sharing-scopes

**Given** an initialized graph store and default compiler options
**When** `GetSymbolBrief`, `GetComponentBrief`, `GetArchitectureBrief`, `GetChangeImpact`, `GetTaskContext`, and `ExpandContextNode` execute
**Then** all six operations return deterministic briefs with `SharingScope == "repository"`, `FreshnessDigest`, and `ExpandableIDs` allowing progressive expansion.

### AC: five-level-impact-and-openflange-diff

**Requirements:** codegrapher-intelligence#req:five-level-change-and-flow-intelligence

**Given** a code symbol or OpenFlange flow with baseline and proposed producer guarantees
**When** `GetChangeImpact` and `CompareFlows` execute
**Then** impacted findings are grouped across syntactic, structural, contractual, behavioral, and meaning levels and report breaking vs benign contract changes with explicit static non-proof caveats.

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/feature-specification*
