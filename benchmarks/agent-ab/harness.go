package agentab

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
)

// ScheduleTrials returns a deterministically randomized interleaved arm schedule
// across tasks for the given seed.
func ScheduleTrials(tasks []TaskSpec, arms []Arm, seed int64) []ScheduledTrial {
	if len(tasks) == 0 || len(arms) == 0 {
		return nil
	}
	rng := rand.New(rand.NewPCG(uint64(seed), uint64(seed)^0x9e3779b97f4a7c15))

	perTaskArms := make([][]Arm, len(tasks))
	for ti := range tasks {
		cp := append([]Arm(nil), arms...)
		rng.Shuffle(len(cp), func(i, j int) {
			cp[i], cp[j] = cp[j], cp[i]
		})
		perTaskArms[ti] = cp
	}

	// Interleave round-by-round across tasks, shuffling task order per round as well.
	var schedule []ScheduledTrial
	seq := 1
	for round := 0; round < len(arms); round++ {
		taskOrder := make([]int, len(tasks))
		for i := range taskOrder {
			taskOrder[i] = i
		}
		rng.Shuffle(len(taskOrder), func(i, j int) {
			taskOrder[i], taskOrder[j] = taskOrder[j], taskOrder[i]
		})
		for _, ti := range taskOrder {
			t := tasks[ti]
			schedule = append(schedule, ScheduledTrial{
				Sequence: seq,
				TaskID:   t.ID,
				Repo:     t.Repo,
				Category: t.Category,
				Arm:      perTaskArms[ti][round],
			})
			seq++
		}
	}
	return schedule
}

// ParseClaudeOutput parses either `--output-format json` or `--output-format stream-json`
// output from `claude -p`, keeping token buckets strictly separated and counting tool calls.
func ParseClaudeOutput(raw []byte) (ClaudeRunMetrics, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ClaudeRunMetrics{IsError: true}, fmt.Errorf("empty claude output")
	}

	var metrics ClaudeRunMetrics
	var sawResult bool

	scanner := bufio.NewScanner(bytes.NewReader(trimmed))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(line, &obj); err != nil {
			continue
		}
		typ, _ := obj["type"].(string)
		if typ == "assistant" {
			tc, mc := countToolUseBlocks(obj)
			metrics.ToolCalls += tc
			metrics.MCPToolCalls += mc
			continue
		}
		if typ == "result" || (typ == "" && (obj["usage"] != nil || obj["total_cost_usd"] != nil || obj["subtype"] != nil)) {
			sawResult = true
			populateMetricsFromResultMap(obj, &metrics)
		}
	}
	if err := scanner.Err(); err != nil {
		return metrics, err
	}
	if !sawResult {
		return metrics, fmt.Errorf("no result JSON object found in claude output")
	}
	return metrics, nil
}

func countToolUseBlocks(obj map[string]any) (int, int) {
	msg, _ := obj["message"].(map[string]any)
	if msg == nil {
		return 0, 0
	}
	content, _ := msg["content"].([]any)
	count := 0
	mcpCount := 0
	for _, item := range content {
		block, _ := item.(map[string]any)
		if block != nil {
			if bt, _ := block["type"].(string); bt == "tool_use" {
				count++
				if name, _ := block["name"].(string); strings.HasPrefix(name, "mcp__codegraph") {
					mcpCount++
				}
			}
		}
	}
	return count, mcpCount
}

// ParseAgyOutput parses NDJSON output from `agy --output-format stream-json` or `json`,
// preserving separated token buckets and counting completed tool and MCP calls.
func ParseAgyOutput(raw []byte) (ClaudeRunMetrics, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ClaudeRunMetrics{IsError: true}, fmt.Errorf("empty agy output")
	}

	var metrics ClaudeRunMetrics
	var sawResult bool

	scanner := bufio.NewScanner(bytes.NewReader(trimmed))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var obj map[string]any
		if err := json.Unmarshal(line, &obj); err != nil {
			continue
		}
		eventName, _ := obj["event"].(string)
		switch eventName {
		case "step_update":
			su, _ := obj["step_update"].(map[string]any)
			if su == nil {
				continue
			}
			state, _ := su["state"].(string)
			stepType, _ := su["step_type"].(string)
			if state == "DONE" && stepType == "tool" {
				metrics.ToolCalls++
				toolName, _ := su["tool_name"].(string)
				if toolName == "call_mcp_tool" || strings.HasPrefix(toolName, "codegraph_") {
					metrics.MCPToolCalls++
				}
			}
		case "result":
			if res, ok := obj["result"].(map[string]any); ok {
				sawResult = true
				populateMetricsFromAgyResult(res, &metrics)
			}
		default:
			if eventName == "" && obj["status"] != nil && obj["usage"] != nil {
				sawResult = true
				populateMetricsFromAgyResult(obj, &metrics)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return metrics, err
	}
	if !sawResult {
		return metrics, fmt.Errorf("no result JSON object found in agy output")
	}
	return metrics, nil
}

func populateMetricsFromAgyResult(res map[string]any, m *ClaudeRunMetrics) {
	status, _ := res["status"].(string)
	if v, ok := res["response"].(string); ok {
		m.ResultSummary = v
	}
	if v, ok := res["error"].(string); ok && strings.TrimSpace(v) != "" {
		m.APIError = strings.TrimSpace(v)
	}
	if v, ok := res["duration_seconds"].(float64); ok && v > 0 {
		m.ElapsedMS = int64(v * 1000)
	}
	if v, ok := res["num_turns"].(float64); ok {
		m.NumTurns = int(v)
	}
	m.Subtype = status
	m.IsError = status != "" && status != "SUCCESS"
	if status == "TIMEOUT" || strings.Contains(strings.ToLower(m.APIError), "timeout") {
		m.Subtype = "timeout"
	}
	if usage, ok := res["usage"].(map[string]any); ok {
		m.Usage.InputTokens = int64FromMap(usage, "input_tokens")
		m.Usage.CacheReadInputTokens = int64FromMap(usage, "cache_read_tokens")
		m.Usage.CacheCreationInputTokens = int64FromMap(usage, "cache_creation_input_tokens")
		m.Usage.OutputTokens = int64FromMap(usage, "output_tokens")
		m.Usage.ThinkingTokens = int64FromMap(usage, "thinking_tokens")
	}
}

func populateMetricsFromResultMap(obj map[string]any, m *ClaudeRunMetrics) {
	if v, ok := obj["total_cost_usd"].(float64); ok {
		m.TotalCostUSD = v
	}
	if v, ok := obj["duration_ms"].(float64); ok {
		m.ElapsedMS = int64(v)
	}
	if v, ok := obj["num_turns"].(float64); ok {
		m.NumTurns = int(v)
	}
	if v, ok := obj["is_error"].(bool); ok {
		m.IsError = v
	}
	if v, ok := obj["subtype"].(string); ok {
		m.Subtype = v
	}
	if v, ok := obj["api_error"].(string); ok {
		m.APIError = v
	}
	if v, ok := obj["result"].(string); ok {
		m.ResultSummary = v
	}
	termReason, _ := obj["terminal_reason"].(string)
	if m.Subtype == "error_max_budget_usd" || termReason == "max_budget_usd" {
		m.BudgetCutOff = true
	}
	if usage, ok := obj["usage"].(map[string]any); ok {
		m.Usage.InputTokens = int64FromMap(usage, "input_tokens")
		m.Usage.CacheReadInputTokens = int64FromMap(usage, "cache_read_input_tokens")
		m.Usage.CacheCreationInputTokens = int64FromMap(usage, "cache_creation_input_tokens")
		m.Usage.OutputTokens = int64FromMap(usage, "output_tokens")
	}
}

func int64FromMap(m map[string]any, key string) int64 {
	if v, ok := m[key].(float64); ok {
		return int64(v)
	}
	return 0
}

// ApplyHiddenTestsAndGrade applies hidden tests AFTER the agent finishes (never
// present during agent execution) and runs the task's verification command.
func ApplyHiddenTestsAndGrade(workDir string, task TaskSpec) (bool, string) {
	if strings.TrimSpace(task.HiddenTestPatch) != "" {
		cmd := exec.Command("git", "-C", workDir, "apply", "--whitespace=nowarn", "-")
		cmd.Stdin = strings.NewReader(task.HiddenTestPatch)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return false, fmt.Sprintf("apply hidden test patch failed: %v\n%s", err, string(out))
		}
	}
	for _, f := range task.HiddenTestFiles {
		abs := filepath.Join(workDir, filepath.FromSlash(f.RelPath))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			return false, fmt.Sprintf("mkdir hidden test %s: %v", f.RelPath, err)
		}
		if err := os.WriteFile(abs, []byte(f.Content), 0o644); err != nil {
			return false, fmt.Sprintf("write hidden test %s: %v", f.RelPath, err)
		}
	}

	if len(task.VerifyCommand) == 0 {
		return false, "no verifyCommand configured"
	}
	vcmd := exec.Command(task.VerifyCommand[0], task.VerifyCommand[1:]...)
	vcmd.Dir = workDir
	// A go.work above the temporary directory must not decide the grade.
	vcmd.Env = append(os.Environ(), "GOWORK=off")
	out, err := vcmd.CombinedOutput()
	outStr := string(out)
	if len(outStr) > 4000 {
		outStr = outStr[len(outStr)-4000:]
	}
	if err != nil {
		return false, fmt.Sprintf("verify failed (%v):\n%s", err, outStr)
	}
	return true, outStr
}

// AggregateArmMetrics computes per-arm aggregates across trials.
// Budget cut-offs are NEVER dropped from the pass-rate denominator.
func AggregateArmMetrics(trials []TrialResult, arms []Arm) []ArmAggregate {
	byArm := make(map[Arm]*ArmAggregate, len(arms))
	for _, arm := range arms {
		byArm[arm] = &ArmAggregate{Arm: arm}
	}
	elapsedSum := make(map[Arm]int64, len(arms))

	for _, tr := range trials {
		agg, ok := byArm[tr.Arm]
		if !ok {
			agg = &ArmAggregate{Arm: tr.Arm}
			byArm[tr.Arm] = agg
			arms = append(arms, tr.Arm)
		}
		agg.Trials++
		if tr.Passed {
			agg.Passed++
		}
		if tr.BudgetCutOff || tr.FailureReason == "budget_exceeded" {
			agg.BudgetCutOffs++
		}
		agg.TotalInputTokens += tr.InputTokens
		agg.TotalCacheReadInputTokens += tr.CacheReadInputTokens
		agg.TotalCacheCreationInputTokens += tr.CacheCreationInputTokens
		agg.TotalOutputTokens += tr.OutputTokens
		agg.TotalThinkingTokens += tr.ThinkingTokens
		agg.TotalCostUSD += tr.TotalCostUSD
		agg.TotalToolCalls += tr.ToolCalls
		agg.TotalMCPToolCalls += tr.MCPToolCalls
		elapsedSum[tr.Arm] += tr.ElapsedMS
	}

	out := make([]ArmAggregate, 0, len(arms))
	for _, arm := range arms {
		agg := byArm[arm]
		if agg.Trials > 0 {
			agg.PassRate = float64(agg.Passed) / float64(agg.Trials)
			agg.MeanElapsedMS = float64(elapsedSum[arm]) / float64(agg.Trials)
		}
		out = append(out, *agg)
	}
	return out
}

// RunConfig configures RunBenchmark.
type RunConfig struct {
	Seed           int64
	Runner         Runner
	AgyBin         string
	Model          string
	PrintTimeout   string
	Arms           []Arm
	Tasks          []TaskSpec
	Repos          map[string]RepoPin
	CodeGrapherBin string
	ClaudeBin      string
	MaxBudgetUSD   float64
	DryRun         bool
	SkipIndexing   bool
	KeepTrialDirs  bool
	RealHomeDir    string
	UseHostAuth    bool
}

// RunBenchmark executes the full scheduled A/B benchmark (or dry-run verification).
func RunBenchmark(cfg RunConfig) (*BenchmarkReport, error) {
	if cfg.Runner == "" {
		cfg.Runner = RunnerClaude
	}
	if cfg.Runner != RunnerClaude && cfg.Runner != RunnerAgy {
		return nil, fmt.Errorf("unsupported runner %q", cfg.Runner)
	}
	if cfg.Runner == RunnerAgy && strings.TrimSpace(cfg.PrintTimeout) == "" {
		cfg.PrintTimeout = "300s"
	}
	if len(cfg.Arms) == 0 {
		cfg.Arms = AllArms()
	}
	if len(cfg.Tasks) == 0 {
		cfg.Tasks = DefaultTasks()
	}
	if cfg.MaxBudgetUSD <= 0 {
		cfg.MaxBudgetUSD = 1.00
	}

	taskMap := make(map[string]TaskSpec, len(cfg.Tasks))
	for _, t := range cfg.Tasks {
		taskMap[t.ID] = t
	}
	schedule := ScheduleTrials(cfg.Tasks, cfg.Arms, cfg.Seed)

	warmRoot, err := os.MkdirTemp("", "agentab-warm-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(warmRoot) }()
	warmCCIDir := filepath.Join(warmRoot, "cci")
	warmIntelDir := filepath.Join(warmRoot, "intel")

	// Pre-warm shared CCI + FileCache once per base repo when warm arm is included.
	if !cfg.SkipIndexing && containsArm(cfg.Arms, ArmCodeGraphIntelWarm) {
		for _, t := range cfg.Tasks {
			if err := prewarmTaskRepo(t, cfg.Repos, warmCCIDir, warmIntelDir); err != nil {
				return nil, fmt.Errorf("prewarm %s: %w", t.ID, err)
			}
		}
	}

	results := make([]TrialResult, 0, len(schedule))
	for _, item := range schedule {
		task := taskMap[item.TaskID]
		trialEnv, err := PrepareTrialEnv(PrepareTrialOptions{
			Sequence:          item.Sequence,
			Runner:            cfg.Runner,
			Task:              task,
			Arm:               item.Arm,
			Repos:             cfg.Repos,
			CodeGrapherBin:    cfg.CodeGrapherBin,
			WarmCCIDir:        warmCCIDir,
			WarmIntelCacheDir: warmIntelDir,
			RealHomeDir:       cfg.RealHomeDir,
			UseHostAuth:       cfg.UseHostAuth,
			SkipIndexing:      cfg.SkipIndexing,
		})
		if err != nil {
			return nil, fmt.Errorf("prepare trial %d (%s/%s): %w", item.Sequence, item.TaskID, item.Arm, err)
		}

		var cmd *exec.Cmd
		if cfg.Runner == RunnerAgy {
			cmd = BuildAgyCommand(cfg.AgyBin, cfg.Model, trialEnv, task.Prompt, cfg.PrintTimeout)
		} else {
			cmd = BuildClaudeCommandWithModel(cfg.ClaudeBin, cfg.Model, trialEnv, task.Prompt, cfg.MaxBudgetUSD)
		}
		tr := TrialResult{
			Sequence:       item.Sequence,
			TaskID:         task.ID,
			Repo:           task.Repo,
			Category:       task.Category,
			Arm:            item.Arm,
			Runner:         cfg.Runner,
			Model:          cfg.Model,
			Seed:           cfg.Seed,
			DryRun:         cfg.DryRun,
			CommandPreview: append([]string{cmd.Path}, cmd.Args[1:]...),
			Isolation: IsolationAudit{
				HomeDir:            trialEnv.HomeDir,
				ClaudeConfigDir:    trialEnv.ClaudeConfigDir,
				StrictMCPConfig:    true,
				MCPConfigPath:      trialEnv.MCPConfigPath,
				MCPServerNames:     trialEnv.MCPServerNames,
				CCIDir:             trialEnv.CCIDir,
				IntelCacheDir:      trialEnv.IntelCacheDir,
				BenchmarksExcluded: true,
				IndexedFileCount:   len(trialEnv.IndexedFiles),
				AuthFilesCopied:    trialEnv.AuthFilesCopied,
				HostAuthUsed:       trialEnv.HostAuthUsed,
			},
		}

		if cfg.DryRun {
			tr.Passed = false
			tr.FailureReason = "dry_run"
		} else {
			start := time.Now()
			out, runErr := cmd.CombinedOutput()
			elapsed := time.Since(start).Milliseconds()

			var (
				parsed ClaudeRunMetrics
				perr   error
			)
			if cfg.Runner == RunnerAgy {
				parsed, perr = ParseAgyOutput(out)
			} else {
				parsed, perr = ParseClaudeOutput(out)
			}
			tr.InputTokens = parsed.Usage.InputTokens
			tr.CacheReadInputTokens = parsed.Usage.CacheReadInputTokens
			tr.CacheCreationInputTokens = parsed.Usage.CacheCreationInputTokens
			tr.OutputTokens = parsed.Usage.OutputTokens
			tr.ThinkingTokens = parsed.Usage.ThinkingTokens
			tr.TotalCostUSD = parsed.TotalCostUSD
			tr.ElapsedMS = parsed.ElapsedMS
			if tr.ElapsedMS <= 0 {
				tr.ElapsedMS = elapsed
			}
			tr.ToolCalls = parsed.ToolCalls
			tr.MCPToolCalls = parsed.MCPToolCalls
			tr.BudgetCutOff = parsed.BudgetCutOff
			tr.APIError = parsed.APIError

			switch {
			case parsed.BudgetCutOff:
				tr.Passed = false
				tr.FailureReason = "budget_exceeded"
			case parsed.APIError == "no_credential":
				tr.Passed = false
				tr.FailureReason = "auth_unavailable_in_isolated_env"
				tr.VerifyOutput = parsed.ResultSummary
			case perr != nil || (parsed.IsError && parsed.APIError != "") || runErr != nil && parsed.ResultSummary == "":
				tr.Passed = false
				tr.FailureReason = "agent_error"
				if perr != nil {
					tr.VerifyOutput = fmt.Sprintf("parse error (%v): %s", perr, truncateTail(string(out), 1000))
				} else {
					tr.VerifyOutput = firstNonEmptyStr(parsed.ResultSummary, truncateTail(string(out), 1000))
				}
			default:
				passed, verifyOut := ApplyHiddenTestsAndGrade(trialEnv.WorkDir, task)
				tr.Passed = passed
				tr.VerifyOutput = verifyOut
				if !passed {
					tr.FailureReason = "hidden_tests_failed"
				}
			}
		}

		if !cfg.KeepTrialDirs {
			trialEnv.Cleanup()
		}
		results = append(results, tr)
	}

	var repoPins []RepoPin
	for _, pin := range cfg.Repos {
		repoPins = append(repoPins, pin)
	}

	authNote := "Each trial uses a fresh per-trial HOME and CLAUDE_CONFIG_DIR with only minimal auth files (if present) and --setting-sources \"\" --strict-mcp-config."
	if cfg.Runner == RunnerAgy {
		authNote = "agy runner isolates MCP per-trial via .agents/mcp_config.json (git-excluded) and --settings permission deny rules (baseline-grep denies call_mcp_tool/list_resources/read_resource; all arms disable slash commands and subagents/web/browser tools), while preserving host Antigravity credentials."
	} else if cfg.UseHostAuth {
		authNote = "Opt-in --use-host-auth preserved host HOME for macOS Keychain OAuth while enforcing --setting-sources \"\" --strict-mcp-config --no-session-persistence, throwaway benchmarks-excluded WorkDir, and fresh per-trial WB_CCI_DIR / CODEGRAPH_INTELLIGENCE_CACHE_DIR."
	}

	return &BenchmarkReport{
		ScopeNotice:    "Pilot Calibration Run — NOT BLK-06 30-day multi-principal proof",
		GeneratedAtUTC: time.Now().UTC().Format(time.RFC3339),
		Runner:         cfg.Runner,
		Model:          cfg.Model,
		PrintTimeout:   cfg.PrintTimeout,
		Seed:           cfg.Seed,
		DryRun:         cfg.DryRun,
		MaxBudgetUSD:   cfg.MaxBudgetUSD,
		Repos:          repoPins,
		Schedule:       schedule,
		Trials:         results,
		ArmSummaries:   AggregateArmMetrics(results, cfg.Arms),
		MethodologyNotes: []string{
			authNote,
			"Throwaway git checkouts are pinned to base commits with benchmarks/ removed and excluded prior to indexing; indexed files are verified benchmark-free.",
			"Hidden test patches/files are applied strictly AFTER the agent completes and are absent from the trial workspace during execution.",
			"Budget cut-offs (--max-budget-usd) are recorded as passed=false (failure_reason=budget_exceeded) and remain in the pass-rate denominator.",
			"Token accounting keeps input_tokens, cache_read_input_tokens, cache_creation_input_tokens, and output_tokens strictly separated.",
		},
	}, nil
}

func prewarmTaskRepo(task TaskSpec, repos map[string]RepoPin, warmCCIDir, warmIntelDir string) error {
	pin, ok := repos[task.Repo]
	if !ok || pin.SourceDir == "" {
		return nil
	}
	tmpDir, err := os.MkdirTemp("", "agentab-prewarm-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	commit := task.BaseCommit
	if commit == "" {
		commit = pin.BaseCommit
	}
	if err := checkoutPinnedRepo(pin.SourceDir, tmpDir, commit); err != nil {
		return err
	}
	if err := ExcludeBenchmarksFromCheckout(tmpDir); err != nil {
		return err
	}
	idx, _, err := indexer.Init(tmpDir, indexer.Options{})
	if err != nil {
		return err
	}
	defer func() { _ = idx.Close() }()

	fc, err := intelligence.NewFileCache(warmIntelDir)
	if err != nil {
		return err
	}
	cciCache, err := intelligence.NewCCICache(intelligence.CCICacheConfig{
		StoreDir:      warmCCIDir,
		ProjectRoot:   tmpDir,
		LocalFallback: fc,
	})
	if err != nil {
		return err
	}
	comp := intelligence.NewMultiStoreCompiler(
		idx.Stores(),
		intelligence.WithProjectRoot(tmpDir),
		intelligence.WithCache(cciCache),
	)
	_, _ = comp.GetArchitectureBrief()
	_, _ = comp.GetTaskContext(task.Prompt, 2000)
	return nil
}

func containsArm(arms []Arm, target Arm) bool {
	for _, a := range arms {
		if a == target {
			return true
		}
	}
	return false
}

func truncateTail(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[len(s)-maxLen:]
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
