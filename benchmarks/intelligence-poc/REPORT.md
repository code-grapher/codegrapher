# CodeGrapher Intelligence & OpenFlange Deterministic Benchmark Report

> **Scope Notice:** Deterministic Context Compaction & Synthetic Static-Contract Regression Suite — **NOT** live LLM multi-turn agent trials.

- **Generated (UTC):** `2026-12-10T12:07:09Z`
- **Go Version:** `go1.27.3` (`darwin/arm64`, `18` CPUs)
- **Token Estimation Method:** `chars / 4` (`(bytes + 3) / 4`)

## 1. Deterministic Context Compaction & Retrieval Benchmark (Real Workspace Codebases)

### Codebase: `codegrapher` (commit `4ba9c57`)

- **Indexed:** 1530 files, 8860 nodes, 27792 edges in 8172.3 ms
- **Total Repo Source:** 6958743 bytes (~1739686 est. tokens)
- **Pooled Compaction vs Raw Traversal:** **45.08x** (97.8% pooled byte/token reduction) | **Mean Per-Task Ratio:** 64.54x (96.4%)
- **Warm Cache Hit Rate:** 100%
- **Dependency-Aware Invalidation:** target `Resolve` (`resolve/resolve.go`) mutated upstream `indexer/init.go` -> invalidated=true, digestChanged=true, unrelated `capture` remainedHit=true (accuracy: **100%**)

| Task | Operation | Target | Raw Bytes (Tokens) | Graph Query Bytes (ms) | Cold Intel Bytes (ms) | Warm Intel Bytes (ms) | Compaction vs Raw | Reduction |
|---|---|---|---|---|---|---|---|---|
| `symbol_brief_1` | `GetSymbolBrief` | `Resolve` | 1096187 (274047) | 17261 (29.45 ms) | 25645 (14.81 ms) | 25644 (10.84 ms) | 42.74x | 97.7% |
| `symbol_brief_2` | `GetSymbolBrief` | `IndexAll` | 822884 (205721) | 3512 (23.20 ms) | 7294 (12.85 ms) | 7293 (9.82 ms) | 112.82x | 99.1% |
| `component_brief` | `GetComponentBrief` | `internal/extract` | 758020 (189505) | 14056 (4.63 ms) | 16298 (51.14 ms) | 16297 (9.66 ms) | 46.51x | 97.8% |
| `architecture_brief` | `GetArchitectureBrief` | `root` | 6958743 (1739686) | 150618 (2.23 ms) | 43676 (79.45 ms) | 43675 (33.27 ms) | 159.33x | 99.4% |
| `change_impact` | `GetChangeImpact` | `ExtractFile` | 2283576 (570894) | 27046 (12.23 ms) | 161494 (49.00 ms) | 161493 (10.05 ms) | 14.14x | 92.9% |
| `task_context` | `GetTaskContext` | `openflange contract compatibility` | 158344 (39586) | 35693 (12.53 ms) | 13510 (224.21 ms) | 13509 (8.19 ms) | 11.72x | 91.5% |

### Codebase: `specscore-cli` (commit `9a36765`)

- **Indexed:** 1470 files, 20022 nodes, 62392 edges in 8475.0 ms
- **Total Repo Source:** 25737384 bytes (~6434346 est. tokens)
- **Pooled Compaction vs Raw Traversal:** **254.22x** (99.6% pooled byte/token reduction) | **Mean Per-Task Ratio:** 220.86x (88.3%)
- **Warm Cache Hit Rate:** 100%
- **Dependency-Aware Invalidation:** target `ParseReference` (`pkg/sourceref/sourceref.go`) mutated upstream `pkg/lint/implements_reference.go` -> invalidated=true, digestChanged=true, unrelated `ScanDirective` remainedHit=true (accuracy: **100%**)

| Task | Operation | Target | Raw Bytes (Tokens) | Graph Query Bytes (ms) | Cold Intel Bytes (ms) | Warm Intel Bytes (ms) | Compaction vs Raw | Reduction |
|---|---|---|---|---|---|---|---|---|
| `symbol_brief_1` | `GetSymbolBrief` | `ParseReference` | 2115198 (528800) | 5301 (12.77 ms) | 11788 (10.60 ms) | 11787 (8.96 ms) | 179.44x | 99.4% |
| `symbol_brief_2` | `GetSymbolBrief` | `ScanDirective` | 2115198 (528800) | 2631 (11.68 ms) | 4487 (9.81 ms) | 4486 (8.89 ms) | 471.41x | 99.8% |
| `component_brief` | `GetComponentBrief` | `pkg/sourceref` | 130964 (32741) | 15676 (7.70 ms) | 14140 (101.97 ms) | 14139 (8.91 ms) | 9.26x | 89.2% |
| `architecture_brief` | `GetArchitectureBrief` | `root` | 25737384 (6434346) | 144183 (1.60 ms) | 42118 (130.62 ms) | 42117 (42.72 ms) | 611.08x | 99.8% |
| `change_impact` | `GetChangeImpact` | `ParseReference` | 2115198 (528800) | 5217 (6.03 ms) | 40497 (86.61 ms) | 40496 (8.54 ms) | 52.23x | 98.1% |
| `task_context` | `GetTaskContext` | `trace discover feature` | 24263 (6066) | 40160 (11.34 ms) | 13783 (181.19 ms) | 13782 (8.16 ms) | 1.76x | 43.2% |

## 2. Synthetic 9-Class Static-Contract Regression Suite (`openflange.AnalyzeFlowCompatibility`)

- **Corpus Suites:** 13 total (9 positive cases: 8 critical semantic breaks + 1 undeclared-assumption warning; 4 benign negative controls)
- **Confusion Matrix:** TP=9, TN=4, FP=0, FN=0
- **Precision:** **100.00%** | **Recall:** **100.00%** | **F1:** **100.00%** | **False Positive Rate:** **0.00%**

| Case | Class | Expected | Critical Breaks | Undeclared Warnings | Detected Dimensions | Proposed Diff Findings (Break) | Verdict |
|---|---|---|---|---|---|---|---|
| `01-missing-zero-value` | `class_1_missing_records_zero_value_events` | `break` | 1 | 0 | `zero_value_handling` | 1 (true) | **TP** |
| `02-changed-units` | `class_2_changed_units` | `break` | 1 | 0 | `units` | 1 (true) | **TP** |
| `03-changed-rounding` | `class_3_changed_rounding` | `break` | 1 | 0 | `rounding` | 1 (true) | **TP** |
| `04-changed-ordering` | `class_4_changed_ordering` | `break` | 1 | 0 | `ordering` | 1 (true) | **TP** |
| `05-changed-completeness` | `class_5_changed_completeness` | `break` | 1 | 0 | `completeness` | 1 (true) | **TP** |
| `06-changed-interpretation` | `class_6_changed_interpretation` | `break` | 2 | 0 | `interpretation` | 2 (true) | **TP** |
| `07-changed-defaults` | `class_7_changed_defaults` | `break` | 1 | 0 | `defaults` | 1 (true) | **TP** |
| `08-changed-timing` | `class_8_changed_timing` | `break` | 1 | 0 | `timing` | 1 (true) | **TP** |
| `09-undocumented-assumption` | `class_9_undocumented_consumer_assumption` | `warning` | 0 | 1 | `uniqueness` | 1 (false) | **TP** |
| `10-neg-strengthen-cardinality` | `negative_control_strengthen_cardinality` | `benign` | 0 | 0 | `—` | 0 (false) | **TN** |
| `11-neg-fresher-lag` | `negative_control_fresher_lag` | `benign` | 0 | 0 | `—` | 0 (false) | **TN** |
| `12-neg-ordered-for-unordered` | `negative_control_ordered_for_unordered` | `benign` | 0 | 0 | `—` | 0 (false) | **TN** |
| `13-neg-metadata-only` | `negative_control_metadata_only` | `benign` | 0 | 0 | `—` | 0 (false) | **TN** |

## 3. Methodology & Measurement Boundary

### What IS Measured Here

- Deterministic raw-source file traversal bytes and chars/4 estimated tokens across real workspace repositories
- Deterministic CodeGrapher SQLite graph query JSON payload bytes and query latency (ms)
- Cold vs warm progressive intelligence brief compilation latency (ms), JSON bytes, chars/4 estimated tokens, compaction ratio, and cache hit rate
- Dependency-aware cache invalidation accuracy when an upstream dependency file changes while target file stays untouched
- Static OpenFlange contract compatibility detection (True Positives, False Positives, False Negatives, Precision, Recall) over 9 semantic-incompatibility classes and 4 negative controls

### What REMAINS Unmeasured

- Live LLM multi-turn agent reasoning loops, tool-selection decisions, and end-to-end task success rates
- Actual provider-side LLM tokenizer counts and billed API token costs (only deterministic chars/4 estimates are reported)
- Dynamic runtime stream execution and value-level behavioral compatibility (explicitly delegated to Rehearsal)

> Static structural compatibility analysis inspects declared, discovered, and proposed metadata only and is NOT proof of runtime or semantic correctness. Dynamic execution (e.g. Rehearsal) is required to validate actual stream behavior.
