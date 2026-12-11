# Isolated Multi-Repo A/B Agent Benchmark Report

> **Scope Notice:** Pilot Calibration Run — NOT BLK-06 30-day multi-principal proof

- **Generated (UTC):** `2026-12-11T10:05:18Z`
- **Deterministic Seed:** `20261210`
- **Dry Run:** `false`
- **Max Budget Per Trial:** `$0.50`

## 1. Pinned Repositories

| Repo | Base Commit |
|---|---|
| `code-grapher/codegrapher` | `908114b` |
| `specscore/specscore-cli` | `3b9a319` |

## 2. Interleaved Randomized Trial Schedule

| Seq | Task ID | Repo | Category | Arm |
|---|---|---|---|---|
| 1 | `specscore-sourceref-relation` | `specscore/specscore-cli` | `graph-dependent` | `codegraph-intel-cold` |
| 2 | `cg-graph-neutral-scope-label` | `code-grapher/codegrapher` | `graph-neutral` | `codegraph-intel-warm` |
| 3 | `cg-flowedge-unknown-keys` | `code-grapher/codegrapher` | `graph-dependent` | `baseline-grep` |
| 4 | `specscore-sourceref-relation` | `specscore/specscore-cli` | `graph-dependent` | `baseline-grep` |
| 5 | `cg-flowedge-unknown-keys` | `code-grapher/codegrapher` | `graph-dependent` | `codegraph-core` |
| 6 | `cg-graph-neutral-scope-label` | `code-grapher/codegrapher` | `graph-neutral` | `baseline-grep` |
| 7 | `specscore-sourceref-relation` | `specscore/specscore-cli` | `graph-dependent` | `codegraph-core` |
| 8 | `cg-flowedge-unknown-keys` | `code-grapher/codegrapher` | `graph-dependent` | `codegraph-intel-cold` |
| 9 | `cg-graph-neutral-scope-label` | `code-grapher/codegrapher` | `graph-neutral` | `codegraph-intel-cold` |
| 10 | `cg-graph-neutral-scope-label` | `code-grapher/codegrapher` | `graph-neutral` | `codegraph-core` |
| 11 | `specscore-sourceref-relation` | `specscore/specscore-cli` | `graph-dependent` | `codegraph-intel-warm` |
| 12 | `cg-flowedge-unknown-keys` | `code-grapher/codegrapher` | `graph-dependent` | `codegraph-intel-warm` |

## 3. Arm Aggregates (Separated Token Accounting)

| Arm | Trials | Passed | Budget Cut-Offs | Pass Rate | Input Tokens | Cache Read Tokens | Cache Creation Tokens | Output Tokens | Total Cost (USD) | Mean Elapsed (ms) | Tool Calls |
|---|---|---|---|---|---|---|---|---|---|---|---|
| `baseline-grep` | 3 | 3 | 0 | 100.0% | 34 | 383112 | 42946 | 6165 | $0.5436 | 44718.3 | 14 |
| `codegraph-core` | 3 | 3 | 0 | 100.0% | 44 | 553457 | 49081 | 7734 | $0.6582 | 49780.0 | 19 |
| `codegraph-intel-cold` | 3 | 3 | 0 | 100.0% | 46 | 619774 | 54944 | 7364 | $0.7110 | 47258.7 | 21 |
| `codegraph-intel-warm` | 3 | 3 | 0 | 100.0% | 38 | 465026 | 49929 | 7945 | $0.6515 | 60309.3 | 17 |

## 4. Per-Trial Measurements

| Seq | Task | Arm | Passed | Budget Cut-Off | Failure Reason | Input | Cache Read | Cache Create | Output | Cost (USD) | Elapsed (ms) | Tools | Indexed Files |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | `specscore-sourceref-relation` | `codegraph-intel-cold` | true | false | `—` | 8 | 81451 | 13437 | 1252 | $0.1489 | 15461 | 3 | 1470 |
| 2 | `cg-graph-neutral-scope-label` | `codegraph-intel-warm` | true | false | `—` | 10 | 100990 | 11628 | 1182 | $0.1369 | 78408 | 4 | 1495 |
| 3 | `cg-flowedge-unknown-keys` | `baseline-grep` | true | false | `—` | 18 | 235280 | 22720 | 4510 | $0.3191 | 77809 | 8 | 0 |
| 4 | `specscore-sourceref-relation` | `baseline-grep` | true | false | `—` | 8 | 75864 | 11395 | 986 | $0.1261 | 12689 | 3 | 0 |
| 5 | `cg-flowedge-unknown-keys` | `codegraph-core` | true | false | `—` | 24 | 348266 | 23911 | 4910 | $0.3592 | 50341 | 11 | 1487 |
| 6 | `cg-graph-neutral-scope-label` | `baseline-grep` | true | false | `—` | 8 | 71968 | 8831 | 669 | $0.0985 | 43657 | 3 | 0 |
| 7 | `specscore-sourceref-relation` | `codegraph-core` | true | false | `—` | 8 | 80006 | 12804 | 1307 | $0.1446 | 15322 | 3 | 1470 |
| 8 | `cg-flowedge-unknown-keys` | `codegraph-intel-cold` | true | false | `—` | 26 | 414373 | 29452 | 4583 | $0.4103 | 48325 | 12 | 1487 |
| 9 | `cg-graph-neutral-scope-label` | `codegraph-intel-cold` | true | false | `—` | 12 | 123950 | 12055 | 1529 | $0.1519 | 77990 | 6 | 1495 |
| 10 | `cg-graph-neutral-scope-label` | `codegraph-core` | true | false | `—` | 12 | 125185 | 12366 | 1517 | $0.1544 | 83677 | 5 | 1495 |
| 11 | `specscore-sourceref-relation` | `codegraph-intel-warm` | true | false | `—` | 8 | 81349 | 13231 | 1150 | $0.1451 | 16528 | 3 | 1470 |
| 12 | `cg-flowedge-unknown-keys` | `codegraph-intel-warm` | true | false | `—` | 20 | 282687 | 25070 | 5613 | $0.3694 | 85992 | 10 | 1487 |

## 5. Observed Diagnostics

- **Seq 1 (`specscore-sourceref-relation` / `codegraph-intel-cold`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/specscore-cli/pkg/sourceref\t0.253s\n"
- **Seq 2 (`cg-graph-neutral-scope-label` / `codegraph-intel-warm`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/codegrapher/internal/cli\t0.587s\n"
- **Seq 3 (`cg-flowedge-unknown-keys` / `baseline-grep`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/codegrapher/openflange\t0.300s\n"
- **Seq 4 (`specscore-sourceref-relation` / `baseline-grep`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/specscore-cli/pkg/sourceref\t0.249s\n"
- **Seq 5 (`cg-flowedge-unknown-keys` / `codegraph-core`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/codegrapher/openflange\t0.254s\n"
- **Seq 6 (`cg-graph-neutral-scope-label` / `baseline-grep`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/codegrapher/internal/cli\t0.553s\n"
- **Seq 7 (`specscore-sourceref-relation` / `codegraph-core`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/specscore-cli/pkg/sourceref\t0.271s\n"
- **Seq 8 (`cg-flowedge-unknown-keys` / `codegraph-intel-cold`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/codegrapher/openflange\t0.257s\n"
- **Seq 9 (`cg-graph-neutral-scope-label` / `codegraph-intel-cold`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/codegrapher/internal/cli\t0.539s\n"
- **Seq 10 (`cg-graph-neutral-scope-label` / `codegraph-core`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/codegrapher/internal/cli\t0.553s\n"
- **Seq 11 (`specscore-sourceref-relation` / `codegraph-intel-warm`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/specscore-cli/pkg/sourceref\t0.246s\n"
- **Seq 12 (`cg-flowedge-unknown-keys` / `codegraph-intel-warm`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/codegrapher/openflange\t0.275s\n"

## 6. Isolation & Methodology Guarantees

- Opt-in --use-host-auth preserved host HOME for macOS Keychain OAuth while enforcing --setting-sources "" --strict-mcp-config --no-session-persistence, throwaway benchmarks-excluded WorkDir, and fresh per-trial WB_CCI_DIR / CODEGRAPH_INTELLIGENCE_CACHE_DIR.
- Throwaway git checkouts are pinned to base commits with benchmarks/ removed and excluded prior to indexing; indexed files are verified benchmark-free.
- Hidden test patches/files are applied strictly AFTER the agent completes and are absent from the trial workspace during execution.
- Budget cut-offs (--max-budget-usd) are recorded as passed=false (failure_reason=budget_exceeded) and remain in the pass-rate denominator.
- Token accounting keeps input_tokens, cache_read_input_tokens, cache_creation_input_tokens, and output_tokens strictly separated.
