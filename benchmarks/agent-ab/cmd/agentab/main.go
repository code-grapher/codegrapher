package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	agentab "github.com/specscore/codegrapher/benchmarks/agent-ab"
)

func main() {
	var (
		seed            int64
		runnerFlag      string
		modelFlag       string
		printTimeout    string
		armsFlag        string
		categoryFlag    string
		tasksFlag       string
		maxTasks        int
		maxBudgetUSD    float64
		dryRun          bool
		codegrapherRepo string
		specscoreRepo   string
		codegrapherBin  string
		claudeBin       string
		agyBin          string
		outDir          string
		useHostAuth     bool
	)

	flag.Int64Var(&seed, "seed", 20261210, "Deterministic RNG seed for interleaved arm schedule")
	flag.StringVar(&runnerFlag, "runner", string(agentab.RunnerClaude), "Agent CLI runner: claude or agy")
	flag.StringVar(&modelFlag, "model", "", "Optional model override for the chosen runner (e.g. gemini-4-neon-high or claude-sonnet-5-5-high)")
	flag.StringVar(&printTimeout, "print-timeout", "300s", "Per-trial print timeout when using --runner agy")
	flag.StringVar(&armsFlag, "arms", "baseline-grep,codegraph-core,codegraph-intel-cold,codegraph-intel-warm", "Comma-separated experimental arms")
	flag.StringVar(&categoryFlag, "category", "", "Optional comma-separated task categories to include (e.g. unlocalized-cross-package)")
	flag.StringVar(&tasksFlag, "tasks", "", "Optional comma-separated task IDs to include")
	flag.IntVar(&maxTasks, "max-tasks", 0, "Maximum number of curated tasks to run (0 = all)")
	flag.Float64Var(&maxBudgetUSD, "max-budget-usd", 1.00, "Maximum USD budget per trial (claude runner)")
	flag.BoolVar(&dryRun, "dry-run", true, "If true, validate isolation/schedule/configs without calling live agent CLI")
	flag.BoolVar(&useHostAuth, "use-host-auth", false, "Preserve host HOME for macOS Keychain OAuth while keeping --setting-sources \"\", --strict-mcp-config, and --no-session-persistence")
	flag.StringVar(&codegrapherRepo, "codegrapher-repo", "", "Path to local code-grapher/codegrapher git repo (default: current repo root)")
	flag.StringVar(&specscoreRepo, "specscore-repo", "/Users/alex/projects/specscore/specscore-cli", "Path to local specscore/specscore-cli git repo")
	flag.StringVar(&codegrapherBin, "codegrapher-bin", "", "Path to compiled codegrapher binary (built automatically if empty)")
	flag.StringVar(&claudeBin, "claude-bin", "claude", "Path to claude CLI binary")
	flag.StringVar(&agyBin, "agy-bin", "agy", "Path to agy CLI binary")
	flag.StringVar(&outDir, "out-dir", "benchmarks/agent-ab", "Directory to write pilot_report.json and PILOT_REPORT.md")
	flag.Parse()

	runner := agentab.Runner(strings.ToLower(strings.TrimSpace(runnerFlag)))
	if runner != agentab.RunnerClaude && runner != agentab.RunnerAgy {
		fmt.Fprintf(os.Stderr, "agentab: unsupported --runner %q (expected claude or agy)\n", runnerFlag)
		os.Exit(1)
	}

	if codegrapherRepo == "" {
		if cwd, err := os.Getwd(); err == nil {
			codegrapherRepo = cwd
		}
	}

	var arms []agentab.Arm
	for part := range strings.SplitSeq(armsFlag, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			arms = append(arms, agentab.Arm(trimmed))
		}
	}

	tasks := agentab.DefaultTasks()
	if strings.TrimSpace(categoryFlag) != "" {
		wantCats := make(map[string]bool)
		for part := range strings.SplitSeq(categoryFlag, ",") {
			if t := strings.TrimSpace(part); t != "" {
				wantCats[t] = true
			}
		}
		var filtered []agentab.TaskSpec
		for _, t := range tasks {
			if wantCats[t.Category] {
				filtered = append(filtered, t)
			}
		}
		tasks = filtered
	}
	if strings.TrimSpace(tasksFlag) != "" {
		wantIDs := make(map[string]bool)
		for part := range strings.SplitSeq(tasksFlag, ",") {
			if t := strings.TrimSpace(part); t != "" {
				wantIDs[t] = true
			}
		}
		var filtered []agentab.TaskSpec
		for _, t := range tasks {
			if wantIDs[t.ID] {
				filtered = append(filtered, t)
			}
		}
		tasks = filtered
	}
	if maxTasks > 0 && maxTasks < len(tasks) {
		tasks = tasks[:maxTasks]
	}

	repos := map[string]agentab.RepoPin{
		agentab.RepoCodeGrapher: {
			Name:       agentab.RepoCodeGrapher,
			SourceDir:  codegrapherRepo,
			BaseCommit: "908114b",
		},
		agentab.RepoSpecScoreCLI: {
			Name:       agentab.RepoSpecScoreCLI,
			SourceDir:  specscoreRepo,
			BaseCommit: "3b9a319",
		},
	}

	// Filter tasks to repos present on disk when running outside full multi-repo setup.
	var runnable []agentab.TaskSpec
	for _, t := range tasks {
		pin := repos[t.Repo]
		if _, err := os.Stat(pin.SourceDir); err == nil {
			runnable = append(runnable, t)
		}
	}
	if len(runnable) == 0 {
		fmt.Fprintf(os.Stderr, "agentab: no task repositories found on disk\n")
		os.Exit(1)
	}

	if codegrapherBin == "" {
		tmpBinDir, err := os.MkdirTemp("", "agentab-bin-*")
		if err != nil {
			fmt.Fprintf(os.Stderr, "agentab: mkdir temp bin: %v\n", err)
			os.Exit(1)
		}
		defer func() { _ = os.RemoveAll(tmpBinDir) }()
		binPath := filepath.Join(tmpBinDir, "codegrapher")
		buildCmd := exec.Command("go", "build", "-o", binPath, "./cmd/codegrapher")
		buildCmd.Dir = codegrapherRepo
		buildCmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := buildCmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "agentab: build codegrapher: %v\n%s\n", err, string(out))
			os.Exit(1)
		}
		codegrapherBin = binPath
	}

	rep, err := agentab.RunBenchmark(agentab.RunConfig{
		Seed:           seed,
		Runner:         runner,
		Model:          strings.TrimSpace(modelFlag),
		PrintTimeout:   strings.TrimSpace(printTimeout),
		Arms:           arms,
		Tasks:          runnable,
		Repos:          repos,
		CodeGrapherBin: codegrapherBin,
		ClaudeBin:      claudeBin,
		AgyBin:         agyBin,
		MaxBudgetUSD:   maxBudgetUSD,
		DryRun:         dryRun,
		UseHostAuth:    useHostAuth,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "agentab: %v\n", err)
		os.Exit(1)
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "agentab: mkdir %s: %v\n", outDir, err)
		os.Exit(1)
	}
	jsonBytes, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "agentab: marshal report: %v\n", err)
		os.Exit(1)
	}
	jsonPath := filepath.Join(outDir, "pilot_report.json")
	if err := os.WriteFile(jsonPath, append(jsonBytes, '\n'), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "agentab: write %s: %v\n", jsonPath, err)
		os.Exit(1)
	}
	mdPath := filepath.Join(outDir, "PILOT_REPORT.md")
	if err := os.WriteFile(mdPath, []byte(agentab.FormatReportMarkdown(rep)), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "agentab: write %s: %v\n", mdPath, err)
		os.Exit(1)
	}
	fmt.Printf("Wrote %s and %s (%d trials, dryRun=%t)\n", jsonPath, mdPath, len(rep.Trials), rep.DryRun)
}
