# Isolated Multi-Repo A/B Agent Benchmark Report

> **Scope Notice:** Pilot Calibration Run — NOT BLK-06 30-day multi-principal proof

- **Generated (UTC):** `2026-12-11T09:19:26Z`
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
| 1 | `cg-flowedge-unknown-keys` | `code-grapher/codegrapher` | `graph-dependent` | `baseline-grep` |
| 2 | `specscore-sourceref-relation` | `specscore/specscore-cli` | `graph-dependent` | `baseline-grep` |
| 3 | `cg-flowedge-unknown-keys` | `code-grapher/codegrapher` | `graph-dependent` | `codegraph-intel-cold` |
| 4 | `specscore-sourceref-relation` | `specscore/specscore-cli` | `graph-dependent` | `codegraph-intel-cold` |

## 3. Arm Aggregates (Separated Token Accounting)

| Arm | Trials | Passed | Budget Cut-Offs | Pass Rate | Input Tokens | Cache Read Tokens | Cache Creation Tokens | Output Tokens | Total Cost (USD) | Mean Elapsed (ms) | Tool Calls |
|---|---|---|---|---|---|---|---|---|---|---|---|
| `baseline-grep` | 2 | 2 | 0 | 100.0% | 34 | 417524 | 35910 | 6192 | $0.4948 | 51693.5 | 15 |
| `codegraph-intel-cold` | 2 | 2 | 0 | 100.0% | 28 | 370551 | 38233 | 5464 | $0.4894 | 28590.5 | 12 |

## 4. Per-Trial Measurements

| Seq | Task | Arm | Passed | Budget Cut-Off | Failure Reason | Input | Cache Read | Cache Create | Output | Cost (USD) | Elapsed (ms) | Tools | Indexed Files |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | `cg-flowedge-unknown-keys` | `baseline-grep` | true | false | `—` | 20 | 274743 | 24285 | 4966 | $0.3486 | 84878 | 9 | 0 |
| 2 | `specscore-sourceref-relation` | `baseline-grep` | true | false | `—` | 14 | 142781 | 11625 | 1226 | $0.1461 | 18509 | 6 | 0 |
| 3 | `cg-flowedge-unknown-keys` | `codegraph-intel-cold` | true | false | `—` | 20 | 290571 | 25692 | 4504 | $0.3538 | 44329 | 9 | 1487 |
| 4 | `specscore-sourceref-relation` | `codegraph-intel-cold` | true | false | `—` | 8 | 79980 | 12541 | 960 | $0.1356 | 12852 | 3 | 1470 |

## 5. Observed Diagnostics

- **Seq 1 (`cg-flowedge-unknown-keys` / `baseline-grep`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/codegrapher/openflange\t0.274s\n"
- **Seq 2 (`specscore-sourceref-relation` / `baseline-grep`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/specscore-cli/pkg/sourceref\t0.259s\n"
- **Seq 3 (`cg-flowedge-unknown-keys` / `codegraph-intel-cold`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/codegrapher/openflange\t0.274s\n"
- **Seq 4 (`specscore-sourceref-relation` / `codegraph-intel-cold`):** reason=`` api_error=`` detail="ok  \tgithub.com/specscore/specscore-cli/pkg/sourceref\t0.271s\n"

## 6. Isolation & Methodology Guarantees

- Opt-in --use-host-auth preserved host HOME for macOS Keychain OAuth while enforcing --setting-sources "" --strict-mcp-config --no-session-persistence, throwaway benchmarks-excluded WorkDir, and fresh per-trial WB_CCI_DIR / CODEGRAPH_INTELLIGENCE_CACHE_DIR.
- Throwaway git checkouts are pinned to base commits with benchmarks/ removed and excluded prior to indexing; indexed files are verified benchmark-free.
- Hidden test patches/files are applied strictly AFTER the agent completes and are absent from the trial workspace during execution.
- Budget cut-offs (--max-budget-usd) are recorded as passed=false (failure_reason=budget_exceeded) and remain in the pass-rate denominator.
- Token accounting keeps input_tokens, cache_read_input_tokens, cache_creation_input_tokens, and output_tokens strictly separated.
