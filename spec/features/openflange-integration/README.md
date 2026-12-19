---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: OpenFlange Integration

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/openflange-integration?op=explore) | [Edit](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/openflange-integration?op=edit) | [Ask question](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/openflange-integration?op=ask) | [Request change](https://specscore.studio/app/github.com/code-grapher/codegrapher/spec/features/openflange-integration?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

Index OpenFlange pipe manifests (`OPENFLANGE.md`), pipelines (`pipeline.yaml`), descriptive flows (`flow.yaml`), and source-code `openflange:` directives into the CodeGrapher knowledge graph, and perform deterministic static contract compatibility analysis across producer guarantees and consumer expectations.

## Problem

Modern services and data pipelines exchange streams whose breaking changes often occur in semantic contracts—units, rounding rules, zero-value handling, ordering, completeness, timing, interpretation, defaults, and implicit consumer assumptions—rather than in type syntax alone. Generic `.yaml` indexing emits zero symbol nodes, leaving OpenFlange topologies, `meaning://` concept links, `specscore:` links, and producer/consumer contracts invisible to code intelligence and blast-radius queries.

CodeGrapher discovers and understands semantic dependencies; dynamic behavioral execution tools (such as Rehearsal) validate runtime semantic compatibility. Static contract analysis surfaces declared, discovered, and proposed mismatches early without claiming runtime proof.

## Behavior

### Content-gated OpenFlange detection

#### REQ: openflange-content-detection-guard

CodeGrapher MUST classify a file as `openflange` (`LangOpenFlange`) ONLY when its basename is exactly `OPENFLANGE.md`, or when its extension is `.yaml`/`.yml` AND its content declares `spec: openflange.org/`. Generic `.yaml` and `.yml` files MUST remain `LangYAML` with zero symbol nodes so existing golden parity guarantees stay intact.

### Safe YAML parsing and graph extraction

#### REQ: safe-openflange-graph-extraction

The OpenFlange parser MUST apply OpenFlange safe-YAML checks (maximum 1 MiB payload, single YAML document with mapping root, string keys, no anchors/aliases/merge keys, no custom tags, and duplicate-key rejection) before extracting `openflange_pipe`, `openflange_port`, `openflange_flow`, and `openflange_contract` nodes along with `produces`, `consumes`, `flows_to`, `guarantees`, `expects`, `references_meaning`, and `references_spec` edges carrying `provenance: "openflange"`.

### Source-code OpenFlange directives

#### REQ: source-openflange-directives

During extraction of supported code files, CodeGrapher MUST scan source comments for `openflange:(produces|consumes|transforms|implements) <target>` directives, attach each directive to its enclosing or nearest following code symbol (falling back to the file node), and record references that resolve to indexed `openflange_pipe` or `openflange_port` nodes without colliding with language-native `implements` AST edges.

### Deterministic contract compatibility analysis

#### REQ: deterministic-contract-compatibility-analyzer

CodeGrapher MUST provide a deterministic compatibility analyzer (`AnalyzeFlowCompatibility`) and proposed-change comparator (`CompareFlows`) evaluating producer `guarantees` (including `cardinality`, `completeness`, `zero_value_handling`, `ordering`, `units`, `rounding`, `timing`, `freshness`, `uniqueness`, `error_semantics`, `interpretation`, and `defaults`) against consumer `expectations`. Direct mismatches MUST be reported as `critical_semantic_break`, consumer expectations lacking a matching producer guarantee MUST be reported as `warning_undeclared_assumption`, every finding MUST carry explicit provenance (`declared`, `discovered`, or `proposed`), and reports MUST state that static structural detection is not proof of runtime correctness.

## Acceptance Criteria

### AC: generic-yaml-stays-file-level-only

**Requirements:** openflange-integration#req:openflange-content-detection-guard

**Given** a generic `.yaml` or `.yml` file without a `spec: openflange.org/` declaration
**When** `DetectLanguageContent` and `ExtractFile` run
**Then** the file is classified as `yaml` and emits zero nodes.

### AC: openflange-artifacts-emit-typed-graph

**Requirements:** openflange-integration#req:safe-openflange-graph-extraction

**Given** valid `OPENFLANGE.md`, `pipeline.yaml`, and `flow.yaml` (`spec: openflange.org/flow/v0.1`) files with ports, guarantees, expectations, `meaning://` refs, and `specscore:` refs
**When** OpenFlange extraction runs
**Then** deterministic `openflange_flow`, `openflange_pipe`, `openflange_port`, and `openflange_contract` nodes and typed edges with `provenance: "openflange"` are emitted, while unsafe YAML inputs (aliases, duplicate keys, custom tags) are rejected.

### AC: source-comment-directives-link-to-pipes

**Requirements:** openflange-integration#req:source-openflange-directives

**Given** source code comments containing `openflange:produces`, `openflange:consumes`, `openflange:transforms`, and `openflange:implements` above or inside symbols
**When** extraction and resolution run against matching `openflange_pipe` or `openflange_port` nodes
**Then** resolved edges link the code symbols to their OpenFlange targets with `provenance: "openflange"` without altering language-native `implements` resolution.

### AC: compatibility-analyzer-detects-breaks-and-assumptions

**Requirements:** openflange-integration#req:deterministic-contract-compatibility-analyzer

**Given** flows exhibiting guarantee-vs-expectation conflicts, undeclared consumer assumptions, proposed flow diffs, and benign negative controls
**When** `AnalyzeFlowCompatibility` and `CompareFlows` run
**Then** conflicts classify as `critical_semantic_break`, missing producer guarantees classify as `warning_undeclared_assumption`, benign changes report zero breaks, provenance is preserved, and the static non-proof disclaimer is included.

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/feature-specification*
