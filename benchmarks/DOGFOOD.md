# CodeGrapher DEC-08 Internal Dogfooding Protocol & Ledger Schema

This document defines the append-only JSONL ledger (`benchmarks/dogfood-ledger.jsonl`) and operating protocol for internal dogfooding of the two **DEC-08** commercial hypotheses on `code-grapher/codegrapher` and sibling SpecsCore/OpenFlange repositories:

- **H1 (AI-Context Speedup & Cost Reduction):** Does CodeGrapher progressive intelligence (`codegrapher intel` / MCP `codegraph_*` briefs + CCI cross-worktree reuse) reduce agent wall-clock latency, round-trips, and billed token cost without degrading task correctness?
- **H2 (Risky-Change PR Review Packets):** Does `codegrapher intel review-packet` (and MCP `codegraph_review_packet`) surface breaking contract/cross-repo/rehearsal gaps faster and with higher precision than manual diff review on risky PRs?

> **Integrity Rule:** Every entry appended to `benchmarks/dogfood-ledger.jsonl` must reflect an actual executed session or PR review. Never fabricate, backfill, or synthesize dogfood entries.

---

## 1. JSONL Schema (`benchmarks/dogfood-ledger.jsonl`)

Each line in `benchmarks/dogfood-ledger.jsonl` is a single JSON object (UTF-8, newline-delimited, no trailing commas).

### Common Fields (Required on All Records)

| Field | Type | Description |
|---|---|---|
| `schema_version` | `string` | `"dec08-dogfood/v1"` |
| `recorded_at_utc` | `string` | RFC 3339 UTC timestamp (e.g. `"2026-12-10T22:00:00Z"`) |
| `hypothesis` | `string` | `"H1_ai_context_speedup"` or `"H2_risky_change_review_packet"` |
| `principal_id` | `string` | Acting developer or agent ID (e.g. `"human:alex"`, `"agent:claude"`) |
| `repo` | `string` | Repository identity (`"code-grapher/codegrapher"`, etc.) |
| `base_sha` | `string` | Git base commit SHA |
| `head_sha` | `string` | Git head commit SHA |
| `git_dirty` | `bool` | Whether the working tree had uncommitted changes |
| `outcome` | `string` | `"useful"`, `"neutral"`, `"misleading"`, or `"failed"` |
| `notes` | `string` | Concise human observation (what helped, what missed, false positives/negatives) |

### H1-Specific Fields (`hypothesis == "H1_ai_context_speedup"`)

| Field | Type | Description |
|---|---|---|
| `task_id` | `string` | Issue/PR/task identifier |
| `arm` | `string` | `"baseline-grep"`, `"codegraph-core"`, `"codegraph-intel-cold"`, or `"codegraph-intel-warm"` |
| `elapsed_ms` | `int64` | End-to-end task completion time in milliseconds |
| `input_tokens` | `int64` | Fresh input tokens (excluding cache reads/creations) |
| `cache_read_input_tokens` | `int64` | Cached prompt tokens read |
| `cache_creation_input_tokens` | `int64` | Tokens written to prompt cache |
| `output_tokens` | `int64` | Output tokens generated |
| `total_cost_usd` | `float64` | Actual reported provider cost in USD |
| `cci_cache_hits` | `int` | Count of `CCICache` hits during session |
| `cci_cache_misses` | `int` | Count of `CCICache` misses during session |
| `tests_passed` | `bool` | Whether final verification passed without edits after grading |

### H2-Specific Fields (`hypothesis == "H2_risky_change_review_packet"`)

| Field | Type | Description |
|---|---|---|
| `pr_ref` | `string` | PR number, branch, or `base..head` ref |
| `command` | `string` | Exact command invoked (`codegrapher intel review-packet --base ... --head ... --format=markdown`) |
| `packet_latency_ms` | `int64` | Packet generation latency in milliseconds |
| `rehearse_status` | `string` | Observed Part 3 status (`"fresh"`, `"stale"`, `"missing"`, `"inconclusive"`, `"failing"`) |
| `breaking_contracts_found` | `int` | Count of Part 2 breaking OpenFlange/federation findings |
| `caught_real_risk` | `bool` | Whether the packet surfaced a real risk missed or slower to find manually |
| `false_positives` | `int` | Count of noisy/inaccurate findings reported by the packet |
| `missed_risks` | `int` | Count of known risks in the PR that the packet failed to surface |
| `review_time_saved_min` | `float64` | Reviewer's estimated time saved in minutes (`>= 0`, or `0` if none) |

---

## 2. Dogfooding Protocol

### Protocol for H1 (AI-Context Speedup)
1. For controlled multi-arm comparisons, use the isolated harness in `benchmarks/agent-ab/` (`go run ./benchmarks/agent-ab/cmd/agentab ...`) so `CLAUDE_CONFIG_DIR`, `HOME`, MCP config (`--strict-mcp-config`), and token accounting remain uncontaminated.
2. For real daily engineering tasks, capture `CCICache` ledger entries alongside session cost/latency and append one H1 record per completed task to `benchmarks/dogfood-ledger.jsonl`.
3. Never pool `cache_read_input_tokens` with fresh `input_tokens`; always keep all four token buckets separate.

### Protocol for H2 (Risky-Change PR Review Packets)
1. Before reviewing or merging any non-trivial PR (contract changes, cross-package refactors, federation pin updates, or spec edits), run:
   ```bash
   codegrapher intel review-packet --base origin/main --head HEAD --format=markdown
   ```
   (Add `--repos org/repo=/path/to/checkout` when cross-repo OpenFlange/MeaningGraph/SpecsCore consumers exist.)
2. Verify all 4 packet sections:
   - **Part 1:** 5-level impact + S2 static-analysis coverage boundaries.
   - **Part 2:** OpenFlange `CompareFlows` / SpecsCore / MeaningGraph diffs + federation pin verification.
   - **Part 3:** Rehearse scenario discovery and provenance status (`fresh` / `stale` / `missing` / `inconclusive` / `failing`).
   - **Part 4:** Explicit unknowns, unapproved AI findings, and recommended `specscore rehearse run ...` next steps.
3. Append one H2 JSON line to `benchmarks/dogfood-ledger.jsonl` recording whether the packet caught real risks, introduced false positives, or missed anything discovered during human review.

---

## 3. Validation Check

Verify every non-empty line in `benchmarks/dogfood-ledger.jsonl` is valid JSON:

```bash
jq -c . benchmarks/dogfood-ledger.jsonl >/dev/null
```
