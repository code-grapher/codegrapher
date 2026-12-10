# CodeGrapher Intelligence & OpenFlange Deterministic Benchmark Report

> **Scope Notice:** Deterministic Context Compaction & Synthetic Static-Contract Regression Suite — **NOT** live LLM multi-turn agent trials.

- **Generated (UTC):** `2026-12-10T16:23:09Z`
- **Tool Commit:** `eddde35` (dirty=`false`)
- **Command:** `go run ./benchmarks/intelligence-poc/cmd/runbench`
- **Go Version:** `go1.27.3` (`darwin/arm64`, `18` CPUs)
- **Token Estimation Method:** `chars / 4` (`(bytes + 3) / 4`)

## 1. Deterministic Context Compaction & Retrieval Benchmark (Real Workspace Codebases)

### Codebase: `codegrapher` (commit `eddde35`, dirty=`false`)

- **Task Sample Size (`n`):** 6 deterministic tasks (`n = 6` cold + `n = 6` warm lookups)
- **Indexed:** 1531 files, 8911 nodes, 28182 edges in 8022.6 ms
- **Total Repo Source:** 7090059 bytes (~1772515 est. tokens)
- **Pooled Compaction vs Raw Traversal (`n = 6`):** **45.27x** (97.8% pooled byte/token reduction) | **Mean Per-Task Ratio:** 66.33x (97.0%)
- **Warm Cache Hit Rate (`n = 6`):** 100%
- **Dependency-Aware Invalidation (`n = 6` checks, 1 edit scenario per repo):** target `Resolve` (`resolve/resolve.go`) mutated upstream `indexer/init.go` -> invalidated=true, digestChanged=true, unrelated `capture` remainedHit=true; re-indexed new caller -> invalidated=true, unrelatedHit=true; cross-worktree shared `FileCache` reuse -> cacheHit=true (**100%** accuracy, 6/6 checks — 1 edit scenario per repo)

| Task | Operation | Target | Raw Bytes (Tokens) | Graph Query Bytes (ms) | Cold Intel Bytes (ms) | Warm Intel Bytes (ms) | Compaction vs Raw | Reduction |
|---|---|---|---|---|---|---|---|---|
| `symbol_brief_1` | `GetSymbolBrief` | `Resolve` | 1112863 (278216) | 17255 (28.29 ms) | 26023 (11.53 ms) | 26022 (6.81 ms) | 42.76x | 97.7% |
| `symbol_brief_2` | `GetSymbolBrief` | `IndexAll` | 822884 (205721) | 3512 (21.85 ms) | 7294 (7.86 ms) | 7293 (5.27 ms) | 112.82x | 99.1% |
| `component_brief` | `GetComponentBrief` | `internal/extract` | 757926 (189482) | 14056 (4.90 ms) | 16298 (84.20 ms) | 16297 (41.94 ms) | 46.50x | 97.8% |
| `architecture_brief` | `GetArchitectureBrief` | `root` | 7090059 (1772515) | 150700 (2.08 ms) | 43676 (110.84 ms) | 43675 (62.70 ms) | 162.33x | 99.4% |
| `change_impact` | `GetChangeImpact` | `ExtractFile` | 2300158 (575040) | 27290 (11.70 ms) | 166050 (86.00 ms) | 166049 (39.19 ms) | 13.85x | 92.8% |
| `task_context` | `GetTaskContext` | `openflange contract compatibility` | 265708 (66427) | 35473 (11.84 ms) | 13481 (124.31 ms) | 13480 (2.31 ms) | 19.71x | 94.9% |

### Codebase: `specscore-cli` (commit `dfade8a`, dirty=`false`)

- **Task Sample Size (`n`):** 6 deterministic tasks (`n = 6` cold + `n = 6` warm lookups)
- **Indexed:** 1470 files, 20023 nodes, 62395 edges in 8333.8 ms
- **Total Repo Source:** 25739412 bytes (~6434853 est. tokens)
- **Pooled Compaction vs Raw Traversal (`n = 6`):** **252.10x** (99.6% pooled byte/token reduction) | **Mean Per-Task Ratio:** 220.71x (88.3%)
- **Warm Cache Hit Rate (`n = 6`):** 100%
- **Dependency-Aware Invalidation (`n = 6` checks, 1 edit scenario per repo):** target `ParseReference` (`pkg/sourceref/sourceref.go`) mutated upstream `pkg/lint/implements_reference.go` -> invalidated=true, digestChanged=true, unrelated `ScanDirective` remainedHit=true; re-indexed new caller -> invalidated=true, unrelatedHit=true; cross-worktree shared `FileCache` reuse -> cacheHit=true (**100%** accuracy, 6/6 checks — 1 edit scenario per repo)

| Task | Operation | Target | Raw Bytes (Tokens) | Graph Query Bytes (ms) | Cold Intel Bytes (ms) | Warm Intel Bytes (ms) | Compaction vs Raw | Reduction |
|---|---|---|---|---|---|---|---|---|
| `symbol_brief_1` | `GetSymbolBrief` | `ParseReference` | 2116229 (529058) | 5300 (11.67 ms) | 11788 (4.87 ms) | 11787 (3.02 ms) | 179.52x | 99.4% |
| `symbol_brief_2` | `GetSymbolBrief` | `ScanDirective` | 2116229 (529058) | 2630 (12.45 ms) | 4487 (3.51 ms) | 4486 (2.57 ms) | 471.64x | 99.8% |
| `component_brief` | `GetComponentBrief` | `pkg/sourceref` | 131995 (32999) | 15676 (7.03 ms) | 14139 (145.39 ms) | 14138 (70.46 ms) | 9.34x | 89.3% |
| `architecture_brief` | `GetArchitectureBrief` | `root` | 25739412 (6434853) | 144183 (1.49 ms) | 42118 (179.34 ms) | 42117 (94.77 ms) | 611.13x | 99.8% |
| `change_impact` | `GetChangeImpact` | `ParseReference` | 2116229 (529058) | 5217 (6.03 ms) | 41588 (150.75 ms) | 41587 (71.11 ms) | 50.89x | 98.0% |
| `task_context` | `GetTaskContext` | `trace discover feature` | 24263 (6066) | 40160 (12.09 ms) | 13783 (67.25 ms) | 13782 (1.85 ms) | 1.76x | 43.2% |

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
- Static OpenFlange contract compatibility detection (True Positives, False Positives, False Negatives, Precision, Recall) over 9 semantic-incompatibility classes and 4 negative controls

### What REMAINS Unmeasured

- Live LLM multi-turn agent reasoning loops, tool-selection decisions, and end-to-end task success rates
- Actual provider-side LLM tokenizer counts and billed API token costs (only deterministic chars/4 estimates are reported)
- Dynamic runtime stream execution and value-level behavioral compatibility (explicitly delegated to Rehearsal)

> Static structural compatibility analysis inspects declared, discovered, and proposed metadata only and is NOT proof of runtime or semantic correctness. Dynamic execution (e.g. Rehearsal) is required to validate actual stream behavior.
