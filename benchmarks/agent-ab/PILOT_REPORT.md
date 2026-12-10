# Isolated Multi-Repo A/B Agent Benchmark Report

> **Scope Notice:** Pilot Calibration Run — NOT BLK-06 30-day multi-principal proof

- **Generated (UTC):** `2026-12-10T21:58:50Z`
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
| `baseline-grep` | 2 | 0 | 0 | 0.0% | 0 | 0 | 0 | 0 | $0.0000 | 175.5 | 0 |
| `codegraph-intel-cold` | 2 | 0 | 0 | 0.0% | 0 | 0 | 0 | 0 | $0.0000 | 39.5 | 0 |

## 4. Per-Trial Measurements

| Seq | Task | Arm | Passed | Budget Cut-Off | Failure Reason | Input | Cache Read | Cache Create | Output | Cost (USD) | Elapsed (ms) | Tools | Indexed Files |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 1 | `cg-flowedge-unknown-keys` | `baseline-grep` | false | false | `auth_unavailable_in_isolated_env` | 0 | 0 | 0 | 0 | $0.0000 | 186 | 0 | 0 |
| 2 | `specscore-sourceref-relation` | `baseline-grep` | false | false | `auth_unavailable_in_isolated_env` | 0 | 0 | 0 | 0 | $0.0000 | 165 | 0 | 0 |
| 3 | `cg-flowedge-unknown-keys` | `codegraph-intel-cold` | false | false | `auth_unavailable_in_isolated_env` | 0 | 0 | 0 | 0 | $0.0000 | 41 | 0 | 1487 |
| 4 | `specscore-sourceref-relation` | `codegraph-intel-cold` | false | false | `auth_unavailable_in_isolated_env` | 0 | 0 | 0 | 0 | $0.0000 | 38 | 0 | 1470 |

## 5. Observed Diagnostics

- **Seq 1 (`cg-flowedge-unknown-keys` / `baseline-grep`):** reason=`auth_unavailable_in_isolated_env` api_error=`no_credential` detail="Not logged in · Please run /login"
- **Seq 2 (`specscore-sourceref-relation` / `baseline-grep`):** reason=`auth_unavailable_in_isolated_env` api_error=`no_credential` detail="Not logged in · Please run /login"
- **Seq 3 (`cg-flowedge-unknown-keys` / `codegraph-intel-cold`):** reason=`auth_unavailable_in_isolated_env` api_error=`no_credential` detail="Not logged in · Please run /login"
- **Seq 4 (`specscore-sourceref-relation` / `codegraph-intel-cold`):** reason=`auth_unavailable_in_isolated_env` api_error=`no_credential` detail="Not logged in · Please run /login"

## 6. Isolation & Methodology Guarantees

- Each trial uses a fresh per-trial HOME and CLAUDE_CONFIG_DIR with only minimal auth files (if present) and --setting-sources "" --strict-mcp-config.
- Throwaway git checkouts are pinned to base commits with benchmarks/ removed and excluded prior to indexing; indexed files are verified benchmark-free.
- Hidden test patches/files are applied strictly AFTER the agent completes and are absent from the trial workspace during execution.
- Budget cut-offs (--max-budget-usd) are recorded as passed=false (failure_reason=budget_exceeded) and remain in the pass-rate denominator.
- Token accounting keeps input_tokens, cache_read_input_tokens, cache_creation_input_tokens, and output_tokens strictly separated.
