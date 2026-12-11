package agentab_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	agentab "github.com/specscore/codegrapher/benchmarks/agent-ab"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func createFixtureRepos(t *testing.T) (map[string]agentab.RepoPin, []agentab.TaskSpec) {
	t.Helper()

	repoA := t.TempDir()
	runGit(t, repoA, "init", "-q")
	runGit(t, repoA, "config", "user.email", "test@example.com")
	runGit(t, repoA, "config", "user.name", "Test")
	writeFile(t, repoA, "go.mod", "module example.com/repoa\n\ngo 1.24\n")
	writeFile(t, repoA, "calc.go", "package repoa\n\nfunc Double(x int) int { return x }\n")
	writeFile(t, repoA, "benchmarks/secret.go", "package benchmarks\n// secret ground truth\n")
	runGit(t, repoA, "add", ".")
	runGit(t, repoA, "commit", "-q", "-m", "base repoA")
	shaA := runGit(t, repoA, "rev-parse", "HEAD")

	repoB := t.TempDir()
	runGit(t, repoB, "init", "-q")
	runGit(t, repoB, "config", "user.email", "test@example.com")
	runGit(t, repoB, "config", "user.name", "Test")
	writeFile(t, repoB, "go.mod", "module example.com/repob\n\ngo 1.24\n")
	writeFile(t, repoB, "label.go", "package repob\n\nfunc Normalize(s string) string { return s }\n")
	writeFile(t, repoB, "benchmarks/answer.md", "# secret\n")
	runGit(t, repoB, "add", ".")
	runGit(t, repoB, "commit", "-q", "-m", "base repoB")
	shaB := runGit(t, repoB, "rev-parse", "HEAD")

	repos := map[string]agentab.RepoPin{
		"org/repo-a": {Name: "org/repo-a", SourceDir: repoA, BaseCommit: shaA},
		"org/repo-b": {Name: "org/repo-b", SourceDir: repoB, BaseCommit: shaB},
	}

	tasks := []agentab.TaskSpec{
		{
			ID:         "task-a-graph",
			Repo:       "org/repo-a",
			Category:   "graph-dependent",
			BaseCommit: shaA,
			Prompt:     "Fix Double in calc.go so it returns x*2.",
			HiddenTestFiles: []agentab.HiddenTestFile{
				{
					RelPath: "calc_hidden_test.go",
					Content: "package repoa\nimport \"testing\"\nfunc TestHiddenDouble(t *testing.T) { if Double(3) != 6 { t.Fatal(\"bad\") } }\n",
				},
			},
			VerifyCommand: []string{"go", "test", "-count=1", "./..."},
		},
		{
			ID:         "task-b-neutral",
			Repo:       "org/repo-b",
			Category:   "graph-neutral",
			BaseCommit: shaB,
			Prompt:     "Lowercase and trim Normalize in label.go.",
			HiddenTestFiles: []agentab.HiddenTestFile{
				{
					RelPath: "label_hidden_test.go",
					Content: "package repob\nimport \"testing\"\nfunc TestHiddenNormalize(t *testing.T) { if Normalize(\" Hi \") != \"hi\" { t.Fatal(\"bad\") } }\n",
				},
			},
			VerifyCommand: []string{"go", "test", "-count=1", "./..."},
		},
	}
	return repos, tasks
}

func TestScheduleTrialsDeterministicAndInterleaved(t *testing.T) {
	_, tasks := createFixtureRepos(t)
	arms := agentab.AllArms()

	s1 := agentab.ScheduleTrials(tasks, arms, 20261210)
	s2 := agentab.ScheduleTrials(tasks, arms, 20261210)
	s3 := agentab.ScheduleTrials(tasks, arms, 99999)

	if len(s1) != len(tasks)*len(arms) {
		t.Fatalf("schedule len = %d, want %d", len(s1), len(tasks)*len(arms))
	}
	if !slices.Equal(s1, s2) {
		t.Fatalf("same seed produced non-deterministic schedule")
	}
	if slices.Equal(s1, s3) {
		t.Fatalf("different seeds produced identical schedule")
	}
	// Verify interleaved round structure: each round of len(tasks) contains each task once.
	for round := 0; round < len(arms); round++ {
		seenTasks := map[string]bool{}
		for j := 0; j < len(tasks); j++ {
			item := s1[round*len(tasks)+j]
			seenTasks[item.TaskID] = true
		}
		if len(seenTasks) != len(tasks) {
			t.Fatalf("round %d did not interleave all tasks: %+v", round, seenTasks)
		}
	}
}

func TestIsolatedHomeClaudeConfigStrictMCPAndBenchmarksExcluded(t *testing.T) {
	repos, tasks := createFixtureRepos(t)

	// Fake realHome containing ambient CLAUDE.md, hooks/, history.jsonl, AND minimal auth.
	realHome := t.TempDir()
	writeFile(t, realHome, ".claude/CLAUDE.md", "# ambient instructions MUST NOT LEAK\n")
	writeFile(t, realHome, ".claude/hooks/pre-tool.sh", "#!/bin/sh\nexit 1\n")
	writeFile(t, realHome, ".claude/history.jsonl", "{\"secret\":true}\n")
	writeFile(t, realHome, ".claude/settings.json", "{\"hooks\":{}}\n")
	writeFile(t, realHome, ".claude/.credentials.json", "{\"token\":\"dummy-auth\"}\n")
	writeFile(t, realHome, ".claude.json", `{"oauthAccount":{"emailAddress":"u@example.com"},"userID":"u1","projects":{"/secret":{}},"mcpServers":{"ambient":{}}}`)

	warmCCI := filepath.Join(t.TempDir(), "warm-cci")
	warmIntel := filepath.Join(t.TempDir(), "warm-intel")

	// Test all 4 arms.
	var coldCCIs []string
	for seq, arm := range agentab.AllArms() {
		env, err := agentab.PrepareTrialEnv(agentab.PrepareTrialOptions{
			Sequence:          seq + 1,
			Task:              tasks[0],
			Arm:               arm,
			Repos:             repos,
			CodeGrapherBin:    "/usr/local/bin/codegrapher",
			WarmCCIDir:        warmCCI,
			WarmIntelCacheDir: warmIntel,
			RealHomeDir:       realHome,
		})
		if err != nil {
			t.Fatalf("PrepareTrialEnv(%s): %v", arm, err)
		}
		defer env.Cleanup()

		// 1. Minimal auth only: ambient files must NOT exist in isolated HomeDir or ClaudeConfigDir.
		for _, forbidden := range []string{
			filepath.Join(env.ClaudeConfigDir, "CLAUDE.md"),
			filepath.Join(env.ClaudeConfigDir, "hooks"),
			filepath.Join(env.ClaudeConfigDir, "history.jsonl"),
			filepath.Join(env.ClaudeConfigDir, "settings.json"),
			filepath.Join(env.HomeDir, ".claude", "CLAUDE.md"),
		} {
			if _, err := os.Stat(forbidden); !os.IsNotExist(err) {
				t.Fatalf("ambient file leaked into isolated env: %s", forbidden)
			}
		}
		if _, err := os.Stat(filepath.Join(env.ClaudeConfigDir, ".credentials.json")); err != nil {
			t.Fatalf("minimal .credentials.json was not copied: %v", err)
		}
		rawCfg, err := os.ReadFile(filepath.Join(env.HomeDir, ".claude.json"))
		if err != nil {
			t.Fatalf("minimal .claude.json missing: %v", err)
		}
		if strings.Contains(string(rawCfg), "ambient") || strings.Contains(string(rawCfg), "/secret") {
			t.Fatalf("non-auth keys leaked into minimal .claude.json: %s", string(rawCfg))
		}

		// 2. benchmarks/ must be stripped from trial checkout and absent from indexed files.
		if _, err := os.Stat(filepath.Join(env.WorkDir, "benchmarks")); !os.IsNotExist(err) {
			t.Fatalf("benchmarks/ still exists in trial WorkDir for arm %s", arm)
		}
		if err := agentab.VerifyNoBenchmarksIndexed(env.IndexedFiles); err != nil {
			t.Fatalf("benchmarks indexed in arm %s: %v", arm, err)
		}
		if arm != agentab.ArmBaselineGrep && len(env.IndexedFiles) == 0 {
			t.Fatalf("expected non-empty indexed files for arm %s", arm)
		}

		// 3. Arm-specific strict MCP config verification.
		mcpRaw, err := os.ReadFile(env.MCPConfigPath)
		if err != nil {
			t.Fatalf("read mcp config: %v", err)
		}
		var mcpObj struct {
			MCPServers map[string]struct {
				Command string            `json:"command"`
				Args    []string          `json:"args"`
				Env     map[string]string `json:"env"`
			} `json:"mcpServers"`
		}
		if err := json.Unmarshal(mcpRaw, &mcpObj); err != nil {
			t.Fatalf("unmarshal mcp config: %v", err)
		}
		switch arm {
		case agentab.ArmBaselineGrep:
			if len(mcpObj.MCPServers) != 0 {
				t.Fatalf("baseline-grep must have 0 MCP servers, got %+v", mcpObj.MCPServers)
			}
		case agentab.ArmCodeGraphCore:
			srv, ok := mcpObj.MCPServers["codegraph"]
			if !ok || srv.Env["CODEGRAPH_MCP_INTELLIGENCE"] != "0" {
				t.Fatalf("codegraph-core MCP config invalid: %+v", mcpObj.MCPServers)
			}
		case agentab.ArmCodeGraphIntelCold:
			srv := mcpObj.MCPServers["codegraph"]
			if srv.Env["CODEGRAPH_MCP_INTELLIGENCE"] != "1" || srv.Env["WB_CCI_DIR"] == warmCCI {
				t.Fatalf("codegraph-intel-cold must use fresh per-trial CCI dir, got %+v", srv)
			}
			coldCCIs = append(coldCCIs, srv.Env["WB_CCI_DIR"])
		case agentab.ArmCodeGraphIntelWarm:
			srv := mcpObj.MCPServers["codegraph"]
			if srv.Env["CODEGRAPH_MCP_INTELLIGENCE"] != "1" || srv.Env["WB_CCI_DIR"] != warmCCI {
				t.Fatalf("codegraph-intel-warm must use shared warm CCI dir %q, got %+v", warmCCI, srv)
			}
		}

		// 4. Command construction enforces HOME, CLAUDE_CONFIG_DIR, --strict-mcp-config, --max-budget-usd.
		cmd := agentab.BuildClaudeCommand("claude", env, tasks[0].Prompt, 0.50)
		if !slices.Contains(cmd.Args, "--strict-mcp-config") || !slices.Contains(cmd.Args, "--max-budget-usd") {
			t.Fatalf("claude command missing strict isolation flags: %v", cmd.Args)
		}
		if !slices.Contains(cmd.Env, "HOME="+env.HomeDir) || !slices.Contains(cmd.Env, "CLAUDE_CONFIG_DIR="+env.ClaudeConfigDir) {
			t.Fatalf("claude command missing isolated HOME/CLAUDE_CONFIG_DIR: %v", cmd.Env)
		}
	}
	_ = coldCCIs

	// Verify VerifyNoBenchmarksIndexed rejects leaked benchmarks paths.
	if err := agentab.VerifyNoBenchmarksIndexed([]string{"go.mod", "benchmarks/agent-ab/tasks.go"}); err == nil {
		t.Fatalf("expected VerifyNoBenchmarksIndexed to reject benchmarks/ path")
	}
}

func TestParseClaudeOutputTokenSeparationAndBudgetCutoffAggregation(t *testing.T) {
	streamOutput := strings.Join([]string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Grep"},{"type":"tool_use","name":"Read"}]}}`,
		`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Edit"}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"duration_ms":1250,"num_turns":3,"total_cost_usd":0.1234,"usage":{"input_tokens":100,"cache_read_input_tokens":5000,"cache_creation_input_tokens":800,"output_tokens":250}}`,
	}, "\n")

	m, err := agentab.ParseClaudeOutput([]byte(streamOutput))
	if err != nil {
		t.Fatalf("ParseClaudeOutput: %v", err)
	}
	if m.ToolCalls != 3 {
		t.Errorf("ToolCalls = %d, want 3", m.ToolCalls)
	}
	if m.Usage.InputTokens != 100 || m.Usage.CacheReadInputTokens != 5000 || m.Usage.CacheCreationInputTokens != 800 || m.Usage.OutputTokens != 250 {
		t.Errorf("token buckets merged or incorrect: %+v", m.Usage)
	}
	if m.BudgetCutOff {
		t.Errorf("unexpected BudgetCutOff=true")
	}

	budgetOutput := `{"type":"result","subtype":"error_max_budget_usd","is_error":true,"duration_ms":4000,"total_cost_usd":0.51,"usage":{"input_tokens":200,"cache_read_input_tokens":1000,"cache_creation_input_tokens":100,"output_tokens":50}}`
	bm, err := agentab.ParseClaudeOutput([]byte(budgetOutput))
	if err != nil {
		t.Fatalf("ParseClaudeOutput budget: %v", err)
	}
	if !bm.BudgetCutOff {
		t.Fatalf("expected BudgetCutOff=true for error_max_budget_usd")
	}

	// Verify budget cut-off stays in pass-rate denominator and counts as Passed=false.
	trials := []agentab.TrialResult{
		{
			TaskID: "t1", Arm: agentab.ArmBaselineGrep, Passed: true,
			InputTokens: 100, CacheReadInputTokens: 5000, CacheCreationInputTokens: 800, OutputTokens: 250,
			TotalCostUSD: 0.12, ElapsedMS: 1000, ToolCalls: 3,
		},
		{
			TaskID: "t2", Arm: agentab.ArmBaselineGrep, Passed: false, BudgetCutOff: true, FailureReason: "budget_exceeded",
			InputTokens: 200, CacheReadInputTokens: 1000, CacheCreationInputTokens: 100, OutputTokens: 50,
			TotalCostUSD: 0.51, ElapsedMS: 4000, ToolCalls: 5,
		},
	}
	aggs := agentab.AggregateArmMetrics(trials, []agentab.Arm{agentab.ArmBaselineGrep})
	if len(aggs) != 1 {
		t.Fatalf("expected 1 agg, got %d", len(aggs))
	}
	a := aggs[0]
	if a.Trials != 2 || a.Passed != 1 || a.BudgetCutOffs != 1 || a.PassRate != 0.5 {
		t.Fatalf("budget cut-off dropped from denominator or miscounted: %+v", a)
	}
	if a.TotalInputTokens != 300 || a.TotalCacheReadInputTokens != 6000 || a.TotalCacheCreationInputTokens != 900 || a.TotalOutputTokens != 300 {
		t.Fatalf("aggregated token sums incorrect: %+v", a)
	}
}

func TestHiddenTestEvaluatorAndDryRunEndToEnd(t *testing.T) {
	repos, tasks := createFixtureRepos(t)

	// Verify hidden test fails before fix and passes after fix.
	env, err := agentab.PrepareTrialEnv(agentab.PrepareTrialOptions{
		Sequence:     1,
		Task:         tasks[0],
		Arm:          agentab.ArmBaselineGrep,
		Repos:        repos,
		SkipIndexing: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer env.Cleanup()

	if _, err := os.Stat(filepath.Join(env.WorkDir, "calc_hidden_test.go")); !os.IsNotExist(err) {
		t.Fatalf("hidden test file must not exist before evaluation")
	}
	if passed, _ := agentab.ApplyHiddenTestsAndGrade(env.WorkDir, tasks[0]); passed {
		t.Fatalf("expected hidden test to fail on unfixed base commit")
	}
	writeFile(t, env.WorkDir, "calc.go", "package repoa\n\nfunc Double(x int) int { return x * 2 }\n")
	if passed, out := agentab.ApplyHiddenTestsAndGrade(env.WorkDir, tasks[0]); !passed {
		t.Fatalf("expected hidden test to pass after fix, got:\n%s", out)
	}

	// End-to-end dry run across 2 repos (with 1 graph-neutral task) and 4 arms.
	rep, err := agentab.RunBenchmark(agentab.RunConfig{
		Seed:           20261210,
		Arms:           agentab.AllArms(),
		Tasks:          tasks,
		Repos:          repos,
		CodeGrapherBin: "/usr/local/bin/codegrapher",
		MaxBudgetUSD:   0.50,
		DryRun:         true,
	})
	if err != nil {
		t.Fatalf("RunBenchmark dry-run: %v", err)
	}
	if len(rep.Trials) != 8 {
		t.Fatalf("expected 8 dry-run trials (2 tasks x 4 arms), got %d", len(rep.Trials))
	}
	md := agentab.FormatReportMarkdown(rep)
	if !strings.Contains(md, "Pilot Calibration Run — NOT BLK-06 30-day multi-principal proof") {
		t.Fatalf("report missing explicit scope notice:\n%s", md)
	}
}

func TestUseHostAuthPreservesHomeAndIsolationFlags(t *testing.T) {
	repos, tasks := createFixtureRepos(t)
	hostHome := t.TempDir()
	env, err := agentab.PrepareTrialEnv(agentab.PrepareTrialOptions{
		Sequence:     1,
		Task:         tasks[0],
		Arm:          agentab.ArmCodeGraphIntelCold,
		Repos:        repos,
		RealHomeDir:  hostHome,
		UseHostAuth:  true,
		SkipIndexing: true,
	})
	if err != nil {
		t.Fatalf("PrepareTrialEnv: %v", err)
	}
	defer env.Cleanup()

	if !env.HostAuthUsed {
		t.Fatal("expected HostAuthUsed=true")
	}
	cmd := agentab.BuildClaudeCommand("claude", env, tasks[0].Prompt, 0.50)
	if !slices.Contains(cmd.Env, "HOME="+hostHome) {
		t.Fatalf("expected HOME=%s in env, got %v", hostHome, cmd.Env)
	}
	for _, wantArg := range []string{"--strict-mcp-config", "--setting-sources", "--no-session-persistence"} {
		if !slices.Contains(cmd.Args, wantArg) {
			t.Fatalf("missing isolation arg %q in %v", wantArg, cmd.Args)
		}
	}
}

func TestDefaultTasksUnlocalizedCrossPackageHygiene(t *testing.T) {
	tasks := agentab.DefaultTasks()
	unlocalized := 0
	reposSeen := map[string]bool{}
	forbiddenPromptFragments := []string{
		".go", ".md", ".yaml", ".json", ".py",
		"pkg/", "internal/", "intelligence/", "mcp/", "openflange/", "federation/", "cmd/",
	}
	for _, task := range tasks {
		if task.BaseCommit == "" {
			t.Errorf("task %s missing BaseCommit", task.ID)
		}
		if len(task.HiddenTestFiles) == 0 {
			t.Errorf("task %s missing HiddenTestFiles", task.ID)
		}
		if len(task.VerifyCommand) == 0 {
			t.Errorf("task %s missing VerifyCommand", task.ID)
		}
		if task.Category != "unlocalized-cross-package" {
			continue
		}
		unlocalized++
		reposSeen[task.Repo] = true
		for _, frag := range forbiddenPromptFragments {
			if strings.Contains(task.Prompt, frag) {
				t.Errorf("unlocalized task %s leaked file/package path fragment %q in prompt:\n%s", task.ID, frag, task.Prompt)
			}
		}
	}
	if unlocalized < 3 {
		t.Fatalf("expected >= 3 unlocalized-cross-package tasks, got %d", unlocalized)
	}
	if !reposSeen[agentab.RepoCodeGrapher] || !reposSeen[agentab.RepoSpecScoreCLI] {
		t.Fatalf("expected unlocalized tasks across both repos, got %+v", reposSeen)
	}
}

func TestParseAgyOutputAndRunnerAgyIsolation(t *testing.T) {
	stream := strings.Join([]string{
		`{"event":"init","conversation_id":"c1","init":{"model":"gemini-4-neon-high"}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"call_mcp_tool"}}`,
		`{"event":"step_update","step_update":{"step_index":2,"state":"DONE","step_type":"tool","tool_name":"call_mcp_tool"}}`,
		`{"event":"step_update","step_update":{"step_index":3,"state":"DONE","step_type":"tool","tool_name":"run_command"}}`,
		`{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"done","duration_seconds":12.34,"num_turns":2,"usage":{"input_tokens":1500,"cache_read_tokens":900,"output_tokens":200,"thinking_tokens":80}}}`,
	}, "\n")

	m, err := agentab.ParseAgyOutput([]byte(stream))
	if err != nil {
		t.Fatalf("ParseAgyOutput: %v", err)
	}
	if m.ToolCalls != 2 || m.MCPToolCalls != 1 || m.ElapsedMS != 12340 || m.NumTurns != 2 || m.IsError {
		t.Fatalf("unexpected ParseAgyOutput metrics: %+v", m)
	}
	if m.Usage.InputTokens != 1500 || m.Usage.CacheReadInputTokens != 900 || m.Usage.OutputTokens != 200 || m.Usage.ThinkingTokens != 80 {
		t.Fatalf("unexpected token buckets: %+v", m.Usage)
	}

	errStream := `{"event":"result","result":{"status":"ERROR","error":"print timeout exceeded","duration_seconds":300.0,"usage":{"input_tokens":10,"cache_read_tokens":0,"output_tokens":0}}}`
	em, err := agentab.ParseAgyOutput([]byte(errStream))
	if err != nil {
		t.Fatalf("ParseAgyOutput error stream: %v", err)
	}
	if !em.IsError || em.Subtype != "timeout" || em.APIError != "print timeout exceeded" {
		t.Fatalf("unexpected timeout metrics: %+v", em)
	}

	repos, tasks := createFixtureRepos(t)
	hostHome := t.TempDir()

	// baseline-grep under agy: omits .agents/mcp_config.json and denies call_mcp_tool.
	baseEnv, err := agentab.PrepareTrialEnv(agentab.PrepareTrialOptions{
		Sequence:     1,
		Runner:       agentab.RunnerAgy,
		Task:         tasks[0],
		Arm:          agentab.ArmBaselineGrep,
		Repos:        repos,
		RealHomeDir:  hostHome,
		SkipIndexing: true,
	})
	if err != nil {
		t.Fatalf("PrepareTrialEnv agy baseline: %v", err)
	}
	defer baseEnv.Cleanup()
	if baseEnv.WorkspaceMCPConfigPath != "" {
		t.Fatalf("baseline-grep must not write .agents/mcp_config.json, got %q", baseEnv.WorkspaceMCPConfigPath)
	}
	if _, err := os.Stat(filepath.Join(baseEnv.WorkDir, ".agents", "mcp_config.json")); !os.IsNotExist(err) {
		t.Fatalf("baseline-grep must not create .agents/mcp_config.json")
	}
	baseCmd := agentab.BuildAgyCommand("agy", "gemini-4-neon-high", baseEnv, tasks[0].Prompt, "180s")
	if !slices.Contains(baseCmd.Args, "--model") || !slices.Contains(baseCmd.Args, "gemini-4-neon-high") || !slices.Contains(baseCmd.Args, "-p="+tasks[0].Prompt) {
		t.Fatalf("unexpected BuildAgyCommand args: %v", baseCmd.Args)
	}
	cmdStr := strings.Join(baseCmd.Args, " ")
	if !strings.Contains(cmdStr, "call_mcp_tool") {
		t.Fatalf("baseline-grep agy settings must deny call_mcp_tool: %s", cmdStr)
	}

	// codegraph-intel-cold under agy: writes .agents/mcp_config.json, excludes .agents/ in git, allows MCP.
	intelEnv, err := agentab.PrepareTrialEnv(agentab.PrepareTrialOptions{
		Sequence:     2,
		Runner:       agentab.RunnerAgy,
		Task:         tasks[0],
		Arm:          agentab.ArmCodeGraphIntelCold,
		Repos:        repos,
		RealHomeDir:  hostHome,
		SkipIndexing: true,
	})
	if err != nil {
		t.Fatalf("PrepareTrialEnv agy intel: %v", err)
	}
	defer intelEnv.Cleanup()
	if intelEnv.WorkspaceMCPConfigPath == "" {
		t.Fatal("codegraph-intel-cold must write .agents/mcp_config.json")
	}
	rawExclude, err := os.ReadFile(filepath.Join(intelEnv.WorkDir, ".git", "info", "exclude"))
	if err != nil || !strings.Contains(string(rawExclude), ".agents/") {
		t.Fatalf(".git/info/exclude missing .agents/: %v %q", err, string(rawExclude))
	}
	intelCmd := agentab.BuildAgyCommand("agy", "claude-sonnet-5-5-high", intelEnv, tasks[0].Prompt, "")
	if strings.Contains(strings.Join(intelCmd.Args, " "), "call_mcp_tool") {
		t.Fatalf("intel arm must not deny call_mcp_tool: %v", intelCmd.Args)
	}

	// Verify BuildClaudeCommandWithModel appends --model.
	claudeCmd := agentab.BuildClaudeCommandWithModel("claude", "sonnet", baseEnv, tasks[0].Prompt, 1.00)
	if !slices.Contains(claudeCmd.Args, "--model") || !slices.Contains(claudeCmd.Args, "sonnet") {
		t.Fatalf("BuildClaudeCommandWithModel missing --model: %v", claudeCmd.Args)
	}

	// Verify dry-run RunBenchmark under RunnerAgy + model records runner/model and formats markdown cleanly.
	rep, err := agentab.RunBenchmark(agentab.RunConfig{
		Seed:           20261210,
		Runner:         agentab.RunnerAgy,
		Model:          "gemini-4-neon-high",
		PrintTimeout:   "300s",
		Arms:           []agentab.Arm{agentab.ArmBaselineGrep, agentab.ArmCodeGraphIntelCold},
		Tasks:          tasks[:1],
		Repos:          repos,
		CodeGrapherBin: "/usr/local/bin/codegrapher",
		DryRun:         true,
		SkipIndexing:   true,
	})
	if err != nil {
		t.Fatalf("RunBenchmark agy dry-run: %v", err)
	}
	if rep.Runner != agentab.RunnerAgy || rep.Model != "gemini-4-neon-high" || rep.MaxBudgetUSD != 1.00 {
		t.Fatalf("unexpected report header: %+v", rep)
	}
	md := agentab.FormatReportMarkdown(rep)
	if !strings.Contains(md, "- **Runner:** `agy`") || !strings.Contains(md, "- **Model:** `gemini-4-neon-high`") || !strings.Contains(md, "Thinking Tokens") {
		t.Fatalf("markdown report missing agy metadata:\n%s", md)
	}
}
