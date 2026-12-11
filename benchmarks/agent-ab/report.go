package agentab

import (
	"fmt"
	"strings"
)

// FormatReportMarkdown formats a BenchmarkReport as Markdown with explicit pilot scope notice.
func FormatReportMarkdown(rep *BenchmarkReport) string {
	if rep == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Isolated Multi-Repo A/B Agent Benchmark Report\n\n")
	fmt.Fprintf(&b, "> **Scope Notice:** %s\n\n", rep.ScopeNotice)
	fmt.Fprintf(&b, "- **Generated (UTC):** `%s`\n", rep.GeneratedAtUTC)
	if rep.Runner != "" {
		fmt.Fprintf(&b, "- **Runner:** `%s`\n", rep.Runner)
	}
	if rep.Model != "" {
		fmt.Fprintf(&b, "- **Model:** `%s`\n", rep.Model)
	}
	if rep.PrintTimeout != "" {
		fmt.Fprintf(&b, "- **Print Timeout:** `%s`\n", rep.PrintTimeout)
	}
	fmt.Fprintf(&b, "- **Deterministic Seed:** `%d`\n", rep.Seed)
	fmt.Fprintf(&b, "- **Dry Run:** `%t`\n", rep.DryRun)
	fmt.Fprintf(&b, "- **Max Budget Per Trial:** `$%.2f`\n\n", rep.MaxBudgetUSD)

	b.WriteString("## 1. Pinned Repositories\n\n")
	b.WriteString("| Repo | Base Commit |\n|---|---|\n")
	for _, r := range rep.Repos {
		fmt.Fprintf(&b, "| `%s` | `%s` |\n", r.Name, r.BaseCommit)
	}
	b.WriteString("\n")

	b.WriteString("## 2. Interleaved Randomized Trial Schedule\n\n")
	b.WriteString("| Seq | Task ID | Repo | Category | Arm |\n|---|---|---|---|---|\n")
	for _, s := range rep.Schedule {
		fmt.Fprintf(&b, "| %d | `%s` | `%s` | `%s` | `%s` |\n", s.Sequence, s.TaskID, s.Repo, s.Category, s.Arm)
	}
	b.WriteString("\n")

	b.WriteString("## 3. Arm Aggregates (Separated Token Accounting)\n\n")
	b.WriteString("| Arm | Trials | Passed | Budget Cut-Offs | Pass Rate | Input Tokens | Cache Read Tokens | Cache Creation Tokens | Output Tokens | Thinking Tokens | Total Cost (USD) | Mean Elapsed (ms) | Tool Calls | MCP Calls |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, a := range rep.ArmSummaries {
		fmt.Fprintf(&b, "| `%s` | %d | %d | %d | %.1f%% | %d | %d | %d | %d | %d | $%.4f | %.1f | %d | %d |\n",
			a.Arm, a.Trials, a.Passed, a.BudgetCutOffs, a.PassRate*100,
			a.TotalInputTokens, a.TotalCacheReadInputTokens, a.TotalCacheCreationInputTokens, a.TotalOutputTokens, a.TotalThinkingTokens,
			a.TotalCostUSD, a.MeanElapsedMS, a.TotalToolCalls, a.TotalMCPToolCalls)
	}
	b.WriteString("\n")

	b.WriteString("## 4. Per-Trial Measurements\n\n")
	b.WriteString("| Seq | Task | Arm | Passed | Budget Cut-Off | Failure Reason | Input | Cache Read | Cache Create | Output | Thinking | Cost (USD) | Elapsed (ms) | Tools | MCP | Indexed Files |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, t := range rep.Trials {
		reason := t.FailureReason
		if reason == "" {
			reason = "—"
		}
		fmt.Fprintf(&b, "| %d | `%s` | `%s` | %t | %t | `%s` | %d | %d | %d | %d | %d | $%.4f | %d | %d | %d | %d |\n",
			t.Sequence, t.TaskID, t.Arm, t.Passed, t.BudgetCutOff, reason,
			t.InputTokens, t.CacheReadInputTokens, t.CacheCreationInputTokens, t.OutputTokens, t.ThinkingTokens,
			t.TotalCostUSD, t.ElapsedMS, t.ToolCalls, t.MCPToolCalls, t.Isolation.IndexedFileCount)
	}
	b.WriteString("\n")

	if len(rep.Trials) > 0 {
		hasNotes := false
		for _, t := range rep.Trials {
			if t.APIError != "" || t.VerifyOutput != "" {
				if !hasNotes {
					b.WriteString("## 5. Observed Diagnostics\n\n")
					hasNotes = true
				}
				fmt.Fprintf(&b, "- **Seq %d (`%s` / `%s`):** reason=`%s` api_error=`%s` detail=%q\n",
					t.Sequence, t.TaskID, t.Arm, t.FailureReason, t.APIError, firstNonEmptyStr(t.VerifyOutput, "none"))
			}
		}
		if hasNotes {
			b.WriteString("\n")
		}
	}

	b.WriteString("## 6. Isolation & Methodology Guarantees\n\n")
	for _, n := range rep.MethodologyNotes {
		fmt.Fprintf(&b, "- %s\n", n)
	}
	return b.String()
}
