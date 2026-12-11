// Package agentab implements an isolated multi-repo A/B agent benchmark
// harness comparing baseline grep vs CodeGrapher core vs CodeGrapher
// intelligence (cold & warm CCI) under Opus Q4 isolation controls.
package agentab

// Runner identifies the agent CLI harness executing each trial.
type Runner string

const (
	RunnerClaude Runner = "claude"
	RunnerAgy    Runner = "agy"
)

// Arm identifies a benchmark experimental arm.
type Arm string

const (
	ArmBaselineGrep       Arm = "baseline-grep"
	ArmCodeGraphCore      Arm = "codegraph-core"
	ArmCodeGraphIntelCold Arm = "codegraph-intel-cold"
	ArmCodeGraphIntelWarm Arm = "codegraph-intel-warm"
)

// AllArms returns the four canonical experimental arms in default order.
func AllArms() []Arm {
	return []Arm{
		ArmBaselineGrep,
		ArmCodeGraphCore,
		ArmCodeGraphIntelCold,
		ArmCodeGraphIntelWarm,
	}
}

// RepoPin records a repository identity, local source checkout, and pinned commit.
type RepoPin struct {
	Name       string `json:"name"`
	SourceDir  string `json:"sourceDir"`
	BaseCommit string `json:"baseCommit"`
}

// HiddenTestFile adds or overwrites a test file only during post-run grading.
type HiddenTestFile struct {
	RelPath string `json:"relPath"`
	Content string `json:"content"`
}

// TaskSpec defines one benchmark task with pinned base state and hidden grading tests.
type TaskSpec struct {
	ID              string           `json:"id"`
	Repo            string           `json:"repo"`
	Category        string           `json:"category"` // "graph-dependent" | "graph-neutral" | "unlocalized-cross-package"
	Description     string           `json:"description"`
	Prompt          string           `json:"prompt"`
	BaseCommit      string           `json:"baseCommit"`
	SourceCommit    string           `json:"sourceCommit,omitempty"`
	HiddenTestPatch string           `json:"hiddenTestPatch,omitempty"`
	HiddenTestFiles []HiddenTestFile `json:"hiddenTestFiles,omitempty"`
	VerifyCommand   []string         `json:"verifyCommand"`
}

// ScheduledTrial records one planned (task, arm) execution in randomized order.
type ScheduledTrial struct {
	Sequence int    `json:"sequence"`
	TaskID   string `json:"taskId"`
	Repo     string `json:"repo"`
	Category string `json:"category"`
	Arm      Arm    `json:"arm"`
}

// IsolationAudit proves Opus Q4 isolation properties for a trial.
type IsolationAudit struct {
	HomeDir            string   `json:"homeDir"`
	ClaudeConfigDir    string   `json:"claudeConfigDir"`
	StrictMCPConfig    bool     `json:"strictMcpConfig"`
	MCPConfigPath      string   `json:"mcpConfigPath"`
	MCPServerNames     []string `json:"mcpServerNames"`
	CCIDir             string   `json:"cciDir,omitempty"`
	IntelCacheDir      string   `json:"intelCacheDir,omitempty"`
	BenchmarksExcluded bool     `json:"benchmarksExcluded"`
	IndexedFileCount   int      `json:"indexedFileCount"`
	AuthFilesCopied    []string `json:"authFilesCopied,omitempty"`
	HostAuthUsed       bool     `json:"hostAuthUsed,omitempty"`
}

// TokenUsage keeps each API token bucket strictly separated.
type TokenUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	ThinkingTokens           int64 `json:"thinking_tokens,omitempty"`
}

// ClaudeRunMetrics captures parsed metrics from `claude` or `agy` stream-json output.
type ClaudeRunMetrics struct {
	Usage         TokenUsage `json:"usage"`
	TotalCostUSD  float64    `json:"total_cost_usd"`
	ElapsedMS     int64      `json:"elapsed_ms"`
	ToolCalls     int        `json:"tool_calls"`
	MCPToolCalls  int        `json:"mcp_tool_calls,omitempty"`
	NumTurns      int        `json:"num_turns"`
	IsError       bool       `json:"is_error"`
	Subtype       string     `json:"subtype,omitempty"`
	APIError      string     `json:"api_error,omitempty"`
	BudgetCutOff  bool       `json:"budget_cut_off"`
	ResultSummary string     `json:"result_summary,omitempty"`
}

// TrialResult stores the full observed outcome of a single isolated trial.
type TrialResult struct {
	Sequence                 int            `json:"sequence"`
	TaskID                   string         `json:"taskId"`
	Repo                     string         `json:"repo"`
	Category                 string         `json:"category"`
	Arm                      Arm            `json:"arm"`
	Runner                   Runner         `json:"runner,omitempty"`
	Model                    string         `json:"model,omitempty"`
	Seed                     int64          `json:"seed"`
	DryRun                   bool           `json:"dryRun"`
	Passed                   bool           `json:"passed"`
	BudgetCutOff             bool           `json:"budget_cut_off"`
	FailureReason            string         `json:"failure_reason,omitempty"`
	InputTokens              int64          `json:"input_tokens"`
	CacheReadInputTokens     int64          `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64          `json:"cache_creation_input_tokens"`
	OutputTokens             int64          `json:"output_tokens"`
	ThinkingTokens           int64          `json:"thinking_tokens,omitempty"`
	TotalCostUSD             float64        `json:"total_cost_usd"`
	ElapsedMS                int64          `json:"elapsed_ms"`
	ToolCalls                int            `json:"tool_calls"`
	MCPToolCalls             int            `json:"mcp_tool_calls,omitempty"`
	APIError                 string         `json:"api_error,omitempty"`
	CommandPreview           []string       `json:"commandPreview,omitempty"`
	Isolation                IsolationAudit `json:"isolation"`
	VerifyOutput             string         `json:"verifyOutput,omitempty"`
}

// ArmAggregate summarizes trial results per experimental arm.
// Budget cut-offs remain in Trials (denominator) with Passed=false.
type ArmAggregate struct {
	Arm                           Arm     `json:"arm"`
	Trials                        int     `json:"trials"`
	Passed                        int     `json:"passed"`
	BudgetCutOffs                 int     `json:"budget_cut_offs"`
	PassRate                      float64 `json:"pass_rate"`
	TotalInputTokens              int64   `json:"total_input_tokens"`
	TotalCacheReadInputTokens     int64   `json:"total_cache_read_input_tokens"`
	TotalCacheCreationInputTokens int64   `json:"total_cache_creation_input_tokens"`
	TotalOutputTokens             int64   `json:"total_output_tokens"`
	TotalThinkingTokens           int64   `json:"total_thinking_tokens,omitempty"`
	TotalCostUSD                  float64 `json:"total_cost_usd"`
	MeanElapsedMS                 float64 `json:"mean_elapsed_ms"`
	TotalToolCalls                int     `json:"total_tool_calls"`
	TotalMCPToolCalls             int     `json:"total_mcp_tool_calls,omitempty"`
}

// BenchmarkReport is the top-level JSON and Markdown output artifact.
type BenchmarkReport struct {
	ScopeNotice      string           `json:"scopeNotice"`
	GeneratedAtUTC   string           `json:"generatedAtUtc"`
	Runner           Runner           `json:"runner,omitempty"`
	Model            string           `json:"model,omitempty"`
	PrintTimeout     string           `json:"printTimeout,omitempty"`
	Seed             int64            `json:"seed"`
	DryRun           bool             `json:"dryRun"`
	MaxBudgetUSD     float64          `json:"maxBudgetUsd"`
	Repos            []RepoPin        `json:"repos"`
	Schedule         []ScheduledTrial `json:"schedule"`
	Trials           []TrialResult    `json:"trials"`
	ArmSummaries     []ArmAggregate   `json:"armSummaries"`
	MethodologyNotes []string         `json:"methodologyNotes"`
}
