package agentab

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/specscore/codegrapher/indexer"
)

// TrialEnv holds the isolated filesystem layout and process settings for one trial.
type TrialEnv struct {
	RootDir                string
	HomeDir                string
	ClaudeConfigDir        string
	WorkDir                string
	PeerRepos              map[string]string
	Runner                 Runner
	Arm                    Arm
	MCPConfigPath          string
	WorkspaceMCPConfigPath string
	MCPServerNames         []string
	CCIDir                 string
	IntelCacheDir          string
	AuthFilesCopied        []string
	HostAuthUsed           bool
	IndexedFiles           []string
	Cleanups               []func()
}

// Cleanup removes the throwaway trial directory.
func (e *TrialEnv) Cleanup() {
	for i := len(e.Cleanups) - 1; i >= 0; i-- {
		e.Cleanups[i]()
	}
	if e.RootDir != "" {
		_ = os.RemoveAll(e.RootDir)
	}
}

// PrepareTrialOptions configures PrepareTrialEnv.
type PrepareTrialOptions struct {
	Sequence          int
	Runner            Runner
	Task              TaskSpec
	Arm               Arm
	Repos             map[string]RepoPin
	CodeGrapherBin    string
	WarmCCIDir        string
	WarmIntelCacheDir string
	RealHomeDir       string // defaults to os.UserHomeDir()
	UseHostAuth       bool   // opt-in: preserve RealHomeDir as HOME for macOS Keychain OAuth
	SkipIndexing      bool   // for fast unit tests that test isolation structure without running indexer
}

// PrepareTrialEnv constructs a strictly isolated throwaway environment for one trial:
// - Fresh per-trial HOME and CLAUDE_CONFIG_DIR (copying ONLY minimal auth files if present)
// - Throwaway git checkout at exact pinned BaseCommit
// - benchmarks/ completely removed from checkout and excluded from .codegraph indexing
// - Arm-specific MCP JSON config for --strict-mcp-config
func PrepareTrialEnv(opts PrepareTrialOptions) (*TrialEnv, error) {
	pin, ok := opts.Repos[opts.Task.Repo]
	if !ok || strings.TrimSpace(pin.SourceDir) == "" {
		return nil, fmt.Errorf("missing repository source mapping for %q", opts.Task.Repo)
	}
	baseCommit := opts.Task.BaseCommit
	if baseCommit == "" {
		baseCommit = pin.BaseCommit
	}
	if baseCommit == "" {
		return nil, fmt.Errorf("missing pinned base commit for task %q", opts.Task.ID)
	}

	rootDir, err := os.MkdirTemp("", fmt.Sprintf("agentab-%03d-%s-%s-", opts.Sequence, sanitizeName(opts.Task.ID), sanitizeName(string(opts.Arm))))
	if err != nil {
		return nil, fmt.Errorf("create trial root: %w", err)
	}
	runner := opts.Runner
	if runner == "" {
		runner = RunnerClaude
	}
	env := &TrialEnv{
		RootDir:         rootDir,
		HomeDir:         filepath.Join(rootDir, "home"),
		ClaudeConfigDir: filepath.Join(rootDir, "claude-config"),
		WorkDir:         filepath.Join(rootDir, "work"),
		PeerRepos:       make(map[string]string),
		Runner:          runner,
		Arm:             opts.Arm,
	}
	cleanupOnErr := true
	defer func() {
		if cleanupOnErr {
			env.Cleanup()
		}
	}()

	if err := os.MkdirAll(env.HomeDir, 0o700); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(env.ClaudeConfigDir, 0o700); err != nil {
		return nil, err
	}

	realHome := opts.RealHomeDir
	if realHome == "" {
		realHome, _ = os.UserHomeDir()
	}
	if opts.UseHostAuth || runner == RunnerAgy {
		env.HostAuthUsed = true
		env.HomeDir = realHome
		if cfgDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); cfgDir != "" {
			env.ClaudeConfigDir = cfgDir
		} else if realHome != "" {
			env.ClaudeConfigDir = filepath.Join(realHome, ".claude")
		}
		if runner == RunnerAgy {
			env.AuthFilesCopied = []string{"agy-host-auth"}
		} else {
			env.AuthFilesCopied = []string{"host-keychain-oauth(--use-host-auth)"}
		}
	} else {
		env.AuthFilesCopied = copyMinimalClaudeAuth(realHome, env.HomeDir, env.ClaudeConfigDir)
	}

	// Checkout pinned base commit into throwaway clone and strip benchmarks/.
	if err := checkoutPinnedRepo(pin.SourceDir, env.WorkDir, baseCommit); err != nil {
		return nil, fmt.Errorf("checkout %s@%s: %w", opts.Task.Repo, baseCommit, err)
	}
	if err := ExcludeBenchmarksFromCheckout(env.WorkDir); err != nil {
		return nil, fmt.Errorf("exclude benchmarks from %s: %w", env.WorkDir, err)
	}

	// Prepare pinned checkouts for peer repos (cross-repo federation support).
	for repoName, peerPin := range opts.Repos {
		if repoName == opts.Task.Repo || strings.TrimSpace(peerPin.SourceDir) == "" {
			continue
		}
		peerDir := filepath.Join(rootDir, "peers", sanitizeName(repoName))
		peerCommit := peerPin.BaseCommit
		if peerCommit == "" {
			peerCommit = "HEAD"
		}
		if err := checkoutPinnedRepo(peerPin.SourceDir, peerDir, peerCommit); err != nil {
			return nil, fmt.Errorf("checkout peer %s@%s: %w", repoName, peerCommit, err)
		}
		if err := ExcludeBenchmarksFromCheckout(peerDir); err != nil {
			return nil, fmt.Errorf("exclude benchmarks from peer %s: %w", peerDir, err)
		}
		env.PeerRepos[repoName] = peerDir
	}

	// Configure arm-specific cache dirs and CodeGrapher index.
	switch opts.Arm {
	case ArmCodeGraphIntelCold:
		env.CCIDir = filepath.Join(rootDir, "cci-cold")
		env.IntelCacheDir = filepath.Join(rootDir, "intel-cold")
		if err := os.MkdirAll(env.CCIDir, 0o700); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(env.IntelCacheDir, 0o700); err != nil {
			return nil, err
		}
	case ArmCodeGraphIntelWarm:
		env.CCIDir = opts.WarmCCIDir
		env.IntelCacheDir = opts.WarmIntelCacheDir
		if env.CCIDir == "" {
			env.CCIDir = filepath.Join(rootDir, "cci-warm")
		}
		if env.IntelCacheDir == "" {
			env.IntelCacheDir = filepath.Join(rootDir, "intel-warm")
		}
		if err := os.MkdirAll(env.CCIDir, 0o700); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(env.IntelCacheDir, 0o700); err != nil {
			return nil, err
		}
	}

	if !opts.SkipIndexing && opts.Arm != ArmBaselineGrep {
		idx, _, err := indexer.Init(env.WorkDir, indexer.Options{})
		if err != nil {
			return nil, fmt.Errorf("indexer.Init in %s: %w", env.WorkDir, err)
		}
		for _, s := range idx.Stores() {
			if fs, ferr := s.GetAllFiles(); ferr == nil {
				for _, f := range fs {
					env.IndexedFiles = append(env.IndexedFiles, f.Path)
				}
			}
		}
		_ = idx.Close()
		if err := VerifyNoBenchmarksIndexed(env.IndexedFiles); err != nil {
			return nil, err
		}
	}

	env.MCPConfigPath = filepath.Join(rootDir, "mcp-config.json")
	servers, err := WriteArmMCPConfig(env.MCPConfigPath, opts.Arm, opts.CodeGrapherBin, env.WorkDir, env.IntelCacheDir, env.CCIDir, env.PeerRepos)
	if err != nil {
		return nil, fmt.Errorf("write mcp config: %w", err)
	}
	env.MCPServerNames = servers

	if runner == RunnerAgy {
		_ = ensureGitInfoExclude(env.WorkDir, ".agents/", ".codegraph/")
		if opts.Arm != ArmBaselineGrep {
			wsMCPPath := filepath.Join(env.WorkDir, ".agents", "mcp_config.json")
			if err := os.MkdirAll(filepath.Dir(wsMCPPath), 0o755); err != nil {
				return nil, fmt.Errorf("mkdir workspace .agents dir: %w", err)
			}
			if _, err := WriteArmMCPConfig(wsMCPPath, opts.Arm, opts.CodeGrapherBin, env.WorkDir, env.IntelCacheDir, env.CCIDir, env.PeerRepos); err != nil {
				return nil, fmt.Errorf("write workspace agy mcp config: %w", err)
			}
			env.WorkspaceMCPConfigPath = wsMCPPath
		}
	}

	cleanupOnErr = false
	return env, nil
}

// copyMinimalClaudeAuth copies ONLY minimal auth metadata files if present.
// It NEVER copies CLAUDE.md, hooks/, plugins/, settings.json, history.jsonl,
// sessions/, projects/, or skills/.
func copyMinimalClaudeAuth(realHome, isoHome, isoClaudeConfig string) []string {
	if strings.TrimSpace(realHome) == "" {
		return nil
	}
	var copied []string

	// Copy ~/.claude/.credentials.json if present.
	credSrc := filepath.Join(realHome, ".claude", ".credentials.json")
	if data, err := os.ReadFile(credSrc); err == nil {
		dst := filepath.Join(isoClaudeConfig, ".credentials.json")
		if werr := os.WriteFile(dst, data, 0o600); werr == nil {
			copied = append(copied, ".credentials.json")
		}
	}

	// Copy ONLY minimal oauthAccount/userID/claudeCodeFirstTokenDate from ~/.claude.json.
	cfgSrc := filepath.Join(realHome, ".claude.json")
	if data, err := os.ReadFile(cfgSrc); err == nil {
		var full map[string]any
		if json.Unmarshal(data, &full) == nil {
			minimal := make(map[string]any)
			for _, k := range []string{"oauthAccount", "userID", "claudeCodeFirstTokenDate"} {
				if v, ok := full[k]; ok {
					minimal[k] = v
				}
			}
			if len(minimal) > 0 {
				if out, merr := json.Marshal(minimal); merr == nil {
					if os.WriteFile(filepath.Join(isoHome, ".claude.json"), out, 0o600) == nil {
						_ = os.WriteFile(filepath.Join(isoClaudeConfig, ".claude.json"), out, 0o600)
						copied = append(copied, ".claude.json(minimal-auth-only)")
					}
				}
			}
		}
	}
	return copied
}

func checkoutPinnedRepo(sourceDir, destDir, commit string) error {
	cloneCmd := exec.Command("git", "clone", "--no-hardlinks", "--quiet", sourceDir, destDir)
	if out, err := cloneCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git clone %s: %w\n%s", sourceDir, err, string(out))
	}
	coCmd := exec.Command("git", "-C", destDir, "checkout", "--quiet", commit)
	if out, err := coCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git checkout %s: %w\n%s", commit, err, string(out))
	}
	return nil
}

// ExcludeBenchmarksFromCheckout ensures benchmarks/ does not exist in the trial
// working tree, is removed from git index tracking, and is ignored via
// .git/info/exclude so CodeGrapher indexing and agent search cannot peek at it.
func ExcludeBenchmarksFromCheckout(workDir string) error {
	_ = exec.Command("git", "-C", workDir, "rm", "-rf", "--ignore-unmatch", "--quiet", "benchmarks").Run()
	_ = os.RemoveAll(filepath.Join(workDir, "benchmarks"))

	if err := ensureGitInfoExclude(workDir, "benchmarks/"); err != nil {
		return err
	}

	// Commit removal in throwaway repo if tracked files changed so git status starts clean.
	statusOut, err := exec.Command("git", "-C", workDir, "status", "--porcelain").Output()
	if err == nil && strings.TrimSpace(string(statusOut)) != "" {
		_ = exec.Command("git", "-C", workDir, "config", "user.email", "agentab@example.com").Run()
		_ = exec.Command("git", "-C", workDir, "config", "user.name", "AgentAB").Run()
		if out, cerr := exec.Command("git", "-C", workDir, "commit", "-q", "-m", "agent-ab: exclude benchmarks from trial checkout").CombinedOutput(); cerr != nil {
			return fmt.Errorf("commit benchmark exclusion: %w\n%s", cerr, string(out))
		}
	}
	return nil
}

// VerifyNoBenchmarksIndexed fails closed if any indexed file path resides under benchmarks/.
func VerifyNoBenchmarksIndexed(indexedFiles []string) error {
	for _, f := range indexedFiles {
		norm := filepath.ToSlash(strings.TrimPrefix(f, "./"))
		if norm == "benchmarks" || strings.HasPrefix(norm, "benchmarks/") || strings.Contains(norm, "/benchmarks/") {
			return fmt.Errorf("isolation violation: benchmarks path %q was indexed into .codegraph", f)
		}
	}
	return nil
}

// WriteArmMCPConfig writes the explicit arm-specific MCP JSON config for --strict-mcp-config.
func WriteArmMCPConfig(
	cfgPath string,
	arm Arm,
	codegrapherBin, workDir, intelCacheDir, cciDir string,
	peerRepos map[string]string,
) ([]string, error) {
	type mcpServerEntry struct {
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env,omitempty"`
	}
	payload := struct {
		MCPServers map[string]mcpServerEntry `json:"mcpServers"`
	}{
		MCPServers: map[string]mcpServerEntry{},
	}

	var names []string
	if arm != ArmBaselineGrep {
		if strings.TrimSpace(codegrapherBin) == "" {
			codegrapherBin = "codegrapher"
		}
		args := []string{"serve", "--mcp", "--path", workDir}
		env := map[string]string{}
		if arm == ArmCodeGraphCore {
			env["CODEGRAPH_MCP_INTELLIGENCE"] = "0"
		} else {
			args = append(args, "--intelligence")
			env["CODEGRAPH_MCP_INTELLIGENCE"] = "1"
			if intelCacheDir != "" {
				args = append(args, "--intelligence-cache-dir", intelCacheDir)
				env["CODEGRAPH_INTELLIGENCE_CACHE_DIR"] = intelCacheDir
			}
			if cciDir != "" {
				env["WB_CCI_DIR"] = cciDir
				env["CODEGRAPH_CCI_DIR"] = cciDir
			}
			if reposEnv := formatCodegraphReposEnv(peerRepos); reposEnv != "" {
				env["CODEGRAPH_REPOS"] = reposEnv
			}
		}
		payload.MCPServers["codegraph"] = mcpServerEntry{
			Command: codegrapherBin,
			Args:    args,
			Env:     env,
		}
		names = append(names, "codegraph")
	}

	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		return nil, err
	}
	return names, nil
}

func formatCodegraphReposEnv(peerRepos map[string]string) string {
	if len(peerRepos) == 0 {
		return ""
	}
	keys := make([]string, 0, len(peerRepos))
	for k := range peerRepos {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+peerRepos[k])
	}
	return strings.Join(parts, ",")
}

func ensureGitInfoExclude(workDir string, patterns ...string) error {
	excludePath := filepath.Join(workDir, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
		return err
	}
	existing, _ := os.ReadFile(excludePath)
	content := string(existing)
	updated := false
	for _, pat := range patterns {
		if pat == "" || strings.Contains(content, pat) {
			continue
		}
		if content != "" && !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		content += pat + "\n"
		updated = true
	}
	if !updated {
		return nil
	}
	return os.WriteFile(excludePath, []byte(content), 0o644)
}

// BuildClaudeCommand constructs the isolated `claude -p` command for a trial.
func BuildClaudeCommand(claudeBin string, env *TrialEnv, prompt string, maxBudgetUSD float64) *exec.Cmd {
	return BuildClaudeCommandWithModel(claudeBin, "", env, prompt, maxBudgetUSD)
}

// BuildClaudeCommandWithModel constructs an isolated `claude -p` command with an optional --model override.
func BuildClaudeCommandWithModel(claudeBin, model string, env *TrialEnv, prompt string, maxBudgetUSD float64) *exec.Cmd {
	if strings.TrimSpace(claudeBin) == "" {
		claudeBin = "claude"
	}
	args := []string{
		"-p", prompt,
		"--strict-mcp-config",
		"--mcp-config", env.MCPConfigPath,
		"--setting-sources", "",
		"--no-session-persistence",
		"--output-format", "stream-json",
		"--verbose",
		"--permission-mode", "bypassPermissions",
	}
	if strings.TrimSpace(model) != "" {
		args = append(args, "--model", strings.TrimSpace(model))
	}
	if maxBudgetUSD > 0 {
		args = append(args, "--max-budget-usd", strconv.FormatFloat(maxBudgetUSD, 'f', 2, 64))
	}

	cmd := exec.Command(claudeBin, args...)
	cmd.Dir = env.WorkDir
	cmd.Env = buildIsolatedProcessEnv(env)
	return cmd
}

// BuildAgyCommand constructs an isolated headless `agy` command for a trial.
func BuildAgyCommand(agyBin, model string, env *TrialEnv, prompt, printTimeout string) *exec.Cmd {
	if strings.TrimSpace(agyBin) == "" {
		agyBin = "agy"
	}
	if strings.TrimSpace(printTimeout) == "" {
		printTimeout = "300s"
	}
	deny := []string{
		"invoke_subagent", "invoke_subagent(*)",
		"manage_subagents", "manage_subagents(*)",
		"browser_subagent",
		"search_web", "read_url_content", "open_browser_url",
		"search_marketplace",
	}
	if env.Arm == ArmBaselineGrep || len(env.MCPServerNames) == 0 {
		deny = append(deny, "call_mcp_tool", "call_mcp_tool(*)", "list_resources", "read_resource")
	}
	settingsRaw, _ := json.Marshal(map[string]any{
		"permissions": map[string]any{"deny": deny},
	})

	var args []string
	if strings.TrimSpace(model) != "" {
		args = append(args, "--model", strings.TrimSpace(model))
	}
	args = append(args,
		"--dangerously-skip-permissions",
		"--disable-slash-commands",
		"--output-format", "stream-json",
		"--print-timeout", strings.TrimSpace(printTimeout),
		"--settings", string(settingsRaw),
		"-p="+prompt,
	)

	cmd := exec.Command(agyBin, args...)
	cmd.Dir = env.WorkDir
	cmd.Env = buildIsolatedProcessEnv(env)
	return cmd
}

func buildIsolatedProcessEnv(env *TrialEnv) []string {
	var out []string
	if env.HostAuthUsed {
		if env.HomeDir != "" {
			out = append(out, "HOME="+env.HomeDir)
		}
		if cfgDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); cfgDir != "" {
			out = append(out, "CLAUDE_CONFIG_DIR="+cfgDir)
		}
		for _, k := range []string{"USER", "LOGNAME"} {
			if v, ok := os.LookupEnv(k); ok && v != "" {
				out = append(out, k+"="+v)
			}
		}
	} else {
		out = append(out,
			"HOME="+env.HomeDir,
			"CLAUDE_CONFIG_DIR="+env.ClaudeConfigDir,
		)
	}
	passthrough := []string{
		"PATH", "TMPDIR", "GOPATH", "GOMODCACHE", "GOCACHE",
		"GOROOT", "GOTOOLCHAIN", "LANG", "LC_ALL",
		"ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN",
	}
	for _, k := range passthrough {
		if v, ok := os.LookupEnv(k); ok && v != "" {
			out = append(out, k+"="+v)
		}
	}
	if repos := formatCodegraphReposEnv(env.PeerRepos); repos != "" {
		out = append(out, "CODEGRAPH_REPOS="+repos)
	}
	return out
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}
