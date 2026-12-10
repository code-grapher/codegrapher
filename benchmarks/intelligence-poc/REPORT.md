# CodeGrapher Intelligence & OpenFlange Deterministic Benchmark Report

> **Scope Notice:** Deterministic Context Compaction & Synthetic Static-Contract Regression Suite — **NOT** live LLM multi-turn agent trials.

- **Generated (UTC):** `2026-12-10T21:02:59Z`
- **Tool Commit:** `42da442` (dirty=`true`)
- **Command:** `go run ./benchmarks/intelligence-poc/cmd/runbench --seed 20261210 --s1-edits 100`
- **Go Version:** `go1.27.3` (`darwin/arm64`, `18` CPUs)
- **Token Estimation Method:** `chars / 4` (`(bytes + 3) / 4`)

## 1. Deterministic Context Compaction & Retrieval Benchmark (Real Workspace Codebases)

### Codebase: `codegrapher` (commit `42da442`, dirty=`true`)

- **Task Sample Size (`n`):** 6 deterministic tasks (`n = 6` cold + `n = 6` warm lookups)
- **Indexed:** 1538 files, 9150 nodes, 29090 edges in 8550.7 ms
- **Total Repo Source:** 7207443 bytes (~1801861 est. tokens)
- **Pooled Compaction vs Raw Traversal (`n = 6`):** **45.85x** (97.8% pooled byte/token reduction) | **Mean Per-Task Ratio:** 67.88x (97.0%)
- **Warm Cache Hit Rate (`n = 6`):** 100%
- **Dependency-Aware Invalidation (`n = 6` checks, 1 edit scenario per repo):** target `Resolve` (`resolve/resolve.go`) mutated upstream `indexer/init.go` -> invalidated=true, digestChanged=true, unrelated `capture` remainedHit=true; re-indexed new caller -> invalidated=true, unrelatedHit=true; cross-worktree shared `FileCache` reuse -> cacheHit=true (**100%** accuracy, 6/6 checks — 1 edit scenario per repo)

| Task | Operation | Target | Raw Bytes (Tokens) | Graph Query Bytes (ms) | Cold Intel Bytes (ms) | Warm Intel Bytes (ms) | Compaction vs Raw | Reduction |
|---|---|---|---|---|---|---|---|---|
| `symbol_brief_1` | `GetSymbolBrief` | `Resolve` | 1177564 (294391) | 17155 (31.39 ms) | 26402 (12.44 ms) | 26401 (6.69 ms) | 44.60x | 97.8% |
| `symbol_brief_2` | `GetSymbolBrief` | `IndexAll` | 855795 (213949) | 3511 (23.57 ms) | 7294 (9.01 ms) | 7293 (5.29 ms) | 117.33x | 99.1% |
| `component_brief` | `GetComponentBrief` | `internal/extract` | 757926 (189482) | 14056 (5.62 ms) | 16331 (89.51 ms) | 16330 (45.40 ms) | 46.41x | 97.8% |
| `architecture_brief` | `GetArchitectureBrief` | `root` | 7207443 (1801861) | 151270 (2.60 ms) | 43676 (125.34 ms) | 43675 (85.88 ms) | 165.02x | 99.4% |
| `change_impact` | `GetChangeImpact` | `ExtractFile` | 2397770 (599443) | 27800 (12.66 ms) | 168957 (98.26 ms) | 168956 (46.12 ms) | 14.19x | 93.0% |
| `task_context` | `GetTaskContext` | `openflange contract compatibility` | 265708 (66427) | 35470 (13.09 ms) | 13481 (142.21 ms) | 13480 (2.79 ms) | 19.71x | 94.9% |

## 1b. S1 Fixed-Seed Real-Edit + `indexer.Sync` Invalidation Stress Benchmark

- **Seed:** `20261210` | **Edits Executed:** `100` | **Sync Calls:** `100` | **Duration:** `34399.6 ms`
- **Target Slice:** `model, openflange, query, resolve, store` (`50` Go files, `17` tracked briefs)
- **Total Queries:** `1700` | **Cache Hits Verified vs Fresh Compile:** `1321` | **Stale Hits:** **`0`**
- **Affected Brief Invalidation:** `379/379` (100.00%)
- **Unrelated-Brief Cache Retention Rate:** `1321/1321` (**100.00%**)
- **CCI Store & BLK-06 Ledger:** verified=`true` (`1717` ledger entries)

## 2. Synthetic 9-Class Static-Contract Regression Suite (`openflange.AnalyzeFlowCompatibility`)

- **Corpus Suites (`n`):** `n = 13` total (9 positive cases: 8 critical semantic breaks + 1 undeclared-assumption warning; 4 benign negative controls)
- **Confusion Matrix:** TP=9, TN=4, FP=0, FN=0
- **Precision:** **100.00%** | **Recall:** **100.00%** | **F1:** **100.00%** | **False Positive Rate:** **0.00%**

| Case | Class | Expected | Critical Breaks | Undeclared Warnings | Detected Dimensions | Proposed Diff Findings (Break) | Verdict |
|---|---|---|---|---|---|---|---|
| `01-missing-zero-value` | `class_1_missing_records_zero_value_events` | `break` | 1 | 0 | `zero_value_handling` | 1 (true) | **TP** |
| `02-changed-units` | `class_2_changed_units` | `break` | 1 | 0 | `units` | 1 (true) | **TP** |
| `03-changed-rounding` | `class_3_changed_rounding` | `break` | 1 | 0 | `rounding` | 1 (true) | **TP** |
| `04-changed-ordering` | `class_4_changed_ordering` | `break` | 1 | 0 | `ordering` | 1 (true) | **TP** |
| `05-changed-completeness` | `class_5_changed_completeness` | `break` | 1 | 0 | `completeness` | 1 (true) | **TP** |
| `06-changed-interpretation` | `class_6_changed_interpretation` | `break` | 2 | 0 | `interpretation, semantic` | 3 (true) | **TP** |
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
- Fixed-seed S1 100-edit real Go AST mutation + indexer.Sync invalidation stress with per-hit fresh-compile verification (0 stale hits) and unrelated-brief cache retention rate
- Static OpenFlange contract compatibility detection (True Positives, False Positives, False Negatives, Precision, Recall) over 9 semantic-incompatibility classes and 4 negative controls

### What REMAINS Unmeasured

- Live LLM multi-turn agent reasoning loops, tool-selection decisions, and end-to-end task success rates
- Actual provider-side LLM tokenizer counts and billed API token costs (only deterministic chars/4 estimates are reported)
- Dynamic runtime stream execution and value-level behavioral compatibility (explicitly delegated to Rehearsal)

> Static structural compatibility analysis inspects declared, discovered, and proposed metadata only and is NOT proof of runtime or semantic correctness. Dynamic execution (e.g. Rehearsal) is required to validate actual stream behavior.
