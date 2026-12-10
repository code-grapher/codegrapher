# CodeGrapher Intelligence & OpenFlange PoC Benchmark Report

- **Generated (UTC):** `2026-12-10T09:52:06Z`
- **Go Version:** `go1.27.3` (`darwin/arm64`, `18` CPUs)
- **Token Estimation Method:** `chars / 4` (`(bytes + 3) / 4`)

## 1. Context Compaction & Retrieval Benchmark (Real Workspace Codebases)

### Codebase: `codegrapher` (`49bc35b`)

- **Indexed:** 1530 files, 8819 nodes, 27555 edges in 7794.8 ms
- **Total Repo Source:** 6896375 bytes (~1724094 est. tokens)
- **Average Compaction vs Raw Traversal:** **64.21x** (95.8% token reduction)
- **Warm Cache Hit Rate:** 100%
- **Dependency-Aware Invalidation:** target `Resolve` (`resolve/resolve.go`) mutated upstream `indexer/init.go` -> invalidated=true, digestChanged=true, unrelated `capture` remainedHit=true (accuracy: **100%**)

| Task | Operation | Target | Raw Bytes (Tokens) | Graph Query Bytes (ms) | Cold Intel Bytes (ms) | Warm Intel Bytes (ms) | Compaction vs Raw | Reduction |
|---|---|---|---|---|---|---|---|---|
| `symbol_brief_1` | `GetSymbolBrief` | `Resolve` | 1083035 (270759) | 17214 (27.57 ms) | 24782 (7.30 ms) | 24781 (2.45 ms) | 43.70x | 97.7% |
| `symbol_brief_2` | `GetSymbolBrief` | `IndexAll` | 822884 (205721) | 3512 (21.33 ms) | 7210 (5.12 ms) | 7209 (2.11 ms) | 114.13x | 99.1% |
| `component_brief` | `GetComponentBrief` | `internal/extract` | 756824 (189206) | 14056 (4.41 ms) | 16214 (40.35 ms) | 16213 (4.17 ms) | 46.68x | 97.9% |
| `architecture_brief` | `GetArchitectureBrief` | `root` | 6896375 (1724094) | 150613 (2.25 ms) | 43592 (71.48 ms) | 43591 (30.59 ms) | 158.20x | 99.4% |
| `change_impact` | `GetChangeImpact` | `ExtractFile` | 2269228 (567307) | 26617 (11.58 ms) | 159279 (41.12 ms) | 159278 (3.84 ms) | 14.25x | 93.0% |
| `task_context` | `GetTaskContext` | `openflange contract compatibility` | 115397 (28850) | 35677 (11.27 ms) | 13936 (108.85 ms) | 13935 (1.97 ms) | 8.28x | 87.9% |

### Codebase: `specscore-cli` (`d513cff`)

- **Indexed:** 1470 files, 20022 nodes, 62390 edges in 8235.7 ms
- **Total Repo Source:** 25737068 bytes (~6434267 est. tokens)
- **Average Compaction vs Raw Traversal:** **222.83x** (89.5% token reduction)
- **Warm Cache Hit Rate:** 100%
- **Dependency-Aware Invalidation:** target `ParseReference` (`pkg/sourceref/sourceref.go`) mutated upstream `pkg/lint/implements_reference.go` -> invalidated=true, digestChanged=true, unrelated `ScanDirective` remainedHit=true (accuracy: **100%**)

| Task | Operation | Target | Raw Bytes (Tokens) | Graph Query Bytes (ms) | Cold Intel Bytes (ms) | Warm Intel Bytes (ms) | Compaction vs Raw | Reduction |
|---|---|---|---|---|---|---|---|---|
| `symbol_brief_1` | `GetSymbolBrief` | `ParseReference` | 2114882 (528721) | 5301 (11.11 ms) | 11704 (3.07 ms) | 11703 (1.42 ms) | 180.70x | 99.4% |
| `symbol_brief_2` | `GetSymbolBrief` | `ScanDirective` | 2114882 (528721) | 2631 (11.57 ms) | 4403 (2.61 ms) | 4402 (1.55 ms) | 480.33x | 99.8% |
| `component_brief` | `GetComponentBrief` | `pkg/sourceref` | 130648 (32662) | 15640 (6.52 ms) | 14056 (74.45 ms) | 14055 (1.66 ms) | 9.29x | 89.2% |
| `architecture_brief` | `GetArchitectureBrief` | `root` | 25737068 (6434267) | 144183 (1.50 ms) | 42034 (126.40 ms) | 42033 (33.98 ms) | 612.29x | 99.8% |
| `change_impact` | `GetChangeImpact` | `ParseReference` | 2114882 (528721) | 5217 (5.23 ms) | 40413 (71.97 ms) | 40412 (1.78 ms) | 52.33x | 98.1% |
| `task_context` | `GetTaskContext` | `trace discover feature` | 24263 (6066) | 40157 (10.17 ms) | 11958 (41.21 ms) | 11957 (1.29 ms) | 2.03x | 50.7% |

## 2. 9-Class Semantic Impact & False-Positive Benchmark (`openflange.AnalyzeFlowCompatibility`)

- **Corpus Suites:** 13 total (9 semantic-incompatibility classes + 4 benign negative controls)
- **Confusion Matrix:** TP=9, TN=4, FP=0, FN=0
- **Precision:** **100.00%** | **Recall:** **100.00%** | **F1:** **100.00%** | **False Positive Rate:** **0.00%**

| Case | Class | Expected | Critical Breaks | Undeclared Warnings | Detected Dimensions | Proposed Diff Findings (Break) | Verdict |
|---|---|---|---|---|---|---|---|
| `01-missing-zero-value` | `class_1_missing_records_zero_value_events` | `break` | 1 | 0 | `zero_value_handling` | 2 (true) | **TP** |
| `02-changed-units` | `class_2_changed_units` | `break` | 2 | 0 | `units` | 2 (true) | **TP** |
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
