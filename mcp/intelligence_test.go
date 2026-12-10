package mcp_test

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/federation"
	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
	"github.com/specscore/codegrapher/mcp"
	"github.com/specscore/specscore-cli/pkg/cci"
)

type rpcClient struct {
	inW     io.WriteCloser
	scanner *bufio.Scanner
	serveCh chan error
	t       *testing.T
}

func startTestMCPServer(t *testing.T, server *mcp.Server) *rpcClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	serveCh := make(chan error, 1)
	ctx := t.Context()
	go func() {
		serveCh <- server.Serve(ctx, inR, outW)
		_ = outW.Close()
	}()
	scanner := bufio.NewScanner(outR)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	c := &rpcClient{inW: inW, scanner: scanner, serveCh: serveCh, t: t}
	t.Cleanup(func() {
		_ = inW.Close()
		if err := <-serveCh; err != nil {
			t.Errorf("server.Serve: %v", err)
		}
	})
	return c
}

func (c *rpcClient) call(id int, method string, params any) map[string]any {
	c.t.Helper()
	reqBytes, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		c.t.Fatalf("marshal request: %v", err)
	}
	if _, err := c.inW.Write(append(reqBytes, '\n')); err != nil {
		c.t.Fatalf("write request: %v", err)
	}
	if !c.scanner.Scan() {
		c.t.Fatalf("no response for id=%d (err=%v)", id, c.scanner.Err())
	}
	var resp map[string]any
	if err := json.Unmarshal(c.scanner.Bytes(), &resp); err != nil {
		c.t.Fatalf("unmarshal response: %v", err)
	}
	return resp
}

func (c *rpcClient) callToolText(id int, name string, args map[string]any) (string, bool) {
	c.t.Helper()
	resp := c.call(id, "tools/call", map[string]any{
		"name":      name,
		"arguments": args,
	})
	res, ok := resp["result"].(map[string]any)
	if !ok {
		c.t.Fatalf("%s: missing result in %v", name, resp)
	}
	isErr, _ := res["isError"].(bool)
	content, _ := res["content"].([]any)
	if len(content) == 0 {
		c.t.Fatalf("%s: empty content in %v", name, res)
	}
	block, _ := content[0].(map[string]any)
	text, _ := block["text"].(string)
	return text, isErr
}

func listedToolNames(t *testing.T, client *rpcClient) []string {
	t.Helper()
	resp := client.call(1, "tools/list", map[string]any{})
	res := resp["result"].(map[string]any)
	tools := res["tools"].([]any)
	names := make([]string, 0, len(tools))
	for _, raw := range tools {
		names = append(names, raw.(map[string]any)["name"].(string))
	}
	return names
}

type largeRepoBackend struct {
	mcp.GraphBackend
	mcp.IntelligenceBackend
	fileCount int
}

func (b largeRepoBackend) GetStats() (mcp.GraphStats, error) {
	s, err := b.GraphBackend.GetStats()
	if err != nil {
		return s, err
	}
	s.FileCount = b.fileCount
	return s, nil
}

func TestMCPIntelligenceToolsListVisibility(t *testing.T) {
	fixtureDir, err := filepath.Abs(filepath.Join(repoRoot, "testdata", "fixtures", "go-small"))
	if err != nil {
		t.Fatal(err)
	}
	stores := buildFixtureStores(t, fixtureDir)
	backend := mcp.NewMultiBackend(stores, fixtureDir)

	intelToolNames := []string{
		"codegraph_symbol_brief",
		"codegraph_component_brief",
		"codegraph_architecture_brief",
		"codegraph_change_impact",
		"codegraph_task_context",
		"codegraph_expand_context",
		"codegraph_review_packet",
	}

	t.Run("tiny repo hides intelligence tools by default", func(t *testing.T) {
		client := startTestMCPServer(t, mcp.NewServer(backend))
		names := listedToolNames(t, client)
		want := []string{"codegraph_search", "codegraph_node", "codegraph_explore"}
		if !slices.Equal(names, want) {
			t.Fatalf("tools/list = %v, want %v", names, want)
		}
	})

	t.Run("WithIntelligenceToolsVisible(true) exposes intelligence tools on tiny repo", func(t *testing.T) {
		client := startTestMCPServer(t, mcp.NewServerWithOptions(backend, mcp.WithIntelligenceToolsVisible(true)))
		names := listedToolNames(t, client)
		for _, want := range append([]string{"codegraph_search", "codegraph_node", "codegraph_explore"}, intelToolNames...) {
			if !slices.Contains(names, want) {
				t.Errorf("tools/list missing %q: %v", want, names)
			}
		}
	})

	t.Run("CODEGRAPH_MCP_INTELLIGENCE=1 exposes intelligence tools on tiny repo", func(t *testing.T) {
		t.Setenv("CODEGRAPH_MCP_INTELLIGENCE", "1")
		client := startTestMCPServer(t, mcp.NewServer(backend))
		names := listedToolNames(t, client)
		for _, want := range intelToolNames {
			if !slices.Contains(names, want) {
				t.Errorf("tools/list missing %q: %v", want, names)
			}
		}
	})

	t.Run("CODEGRAPH_MCP_TOOLS exposes explicitly listed intelligence tool on tiny repo", func(t *testing.T) {
		t.Setenv("CODEGRAPH_MCP_TOOLS", "symbol_brief,explore")
		client := startTestMCPServer(t, mcp.NewServer(backend))
		names := listedToolNames(t, client)
		want := []string{"codegraph_explore", "codegraph_symbol_brief"}
		if !slices.Equal(names, want) {
			t.Fatalf("tools/list = %v, want %v", names, want)
		}
	})

	t.Run("repo with >= 500 files exposes intelligence tools by default", func(t *testing.T) {
		client := startTestMCPServer(t, mcp.NewServer(largeRepoBackend{
			GraphBackend:        backend,
			IntelligenceBackend: backend,
			fileCount:           500,
		}))
		names := listedToolNames(t, client)
		for _, want := range intelToolNames {
			if !slices.Contains(names, want) {
				t.Errorf("tools/list missing %q on >=500 file repo: %v", want, names)
			}
		}
	})
}

func copyTestDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(path string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
	if err != nil {
		t.Fatalf("copy fixture %s: %v", src, err)
	}
}

func TestMCPIntelligenceToolsCallAndCacheReuse(t *testing.T) {
	cciDir := t.TempDir()
	t.Setenv("WB_CCI_DIR", cciDir)
	t.Setenv("WB_CCI_PRINCIPAL", "agent:mcp-test")

	srcDir, err := filepath.Abs(filepath.Join(repoRoot, "testdata", "fixtures", "go-small"))
	if err != nil {
		t.Fatal(err)
	}
	fixtureDir := t.TempDir()
	copyTestDir(t, srcDir, fixtureDir)
	idxInit, _, err := indexer.Init(fixtureDir, indexer.Options{})
	if err != nil {
		t.Fatalf("indexer.Init: %v", err)
	}
	_ = idxInit.Close()

	idx, err := indexer.OpenReadOnly(fixtureDir, indexer.Options{})
	if err != nil {
		t.Fatalf("indexer.OpenReadOnly: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	backend := mcp.NewMultiBackend(idx.Stores(), fixtureDir)

	fc, err := intelligence.NewFileCache(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Default server on tiny repo still allows direct tools/call for all 6 intelligence tools.
	client := startTestMCPServer(t, mcp.NewServerWithOptions(backend, mcp.WithIntelligenceCache(fc)))

	// 1. Symbol brief: cold -> warm cache hit.
	text1, isErr := client.callToolText(1, "codegraph_symbol_brief", map[string]any{"symbol": "Lookup"})
	if isErr {
		t.Fatalf("symbol_brief cold error: %s", text1)
	}
	var sbCold intelligence.SymbolBrief
	if err := json.Unmarshal([]byte(text1), &sbCold); err != nil {
		t.Fatalf("unmarshal symbol_brief: %v\n%s", err, text1)
	}
	if sbCold.Node == nil || sbCold.Node.CacheHit {
		t.Fatalf("expected cold miss, got %+v", sbCold.Node)
	}

	text2, isErr := client.callToolText(2, "codegraph_symbol_brief", map[string]any{"symbol": "Lookup"})
	if isErr {
		t.Fatalf("symbol_brief warm error: %s", text2)
	}
	var sbWarm intelligence.SymbolBrief
	if err := json.Unmarshal([]byte(text2), &sbWarm); err != nil {
		t.Fatalf("unmarshal warm symbol_brief: %v", err)
	}
	if !sbWarm.Node.CacheHit {
		t.Errorf("expected warm CacheHit=true across MCP tools/call")
	}

	// Verify FileCache actually persisted entries for a second server instance.
	client2 := startTestMCPServer(t, mcp.NewServerWithOptions(backend, mcp.WithIntelligenceCache(fc)))
	text2b, isErr := client2.callToolText(10, "codegraph_symbol_brief", map[string]any{"symbol": "Lookup"})
	if isErr {
		t.Fatalf("symbol_brief second server error: %s", text2b)
	}
	var sbSecond intelligence.SymbolBrief
	if err := json.Unmarshal([]byte(text2b), &sbSecond); err != nil {
		t.Fatalf("unmarshal second server symbol_brief: %v", err)
	}
	if !sbSecond.Node.CacheHit {
		t.Errorf("expected shared FileCache hit on second MCP server instance")
	}

	// 2. Component brief.
	compText, isErr := client.callToolText(3, "codegraph_component_brief", map[string]any{"path": "internal/store"})
	if isErr {
		t.Fatalf("component_brief error: %s", compText)
	}
	var cb intelligence.ComponentBrief
	if err := json.Unmarshal([]byte(compText), &cb); err != nil {
		t.Fatalf("unmarshal component_brief: %v", err)
	}
	if cb.FileCount == 0 || cb.SymbolCount == 0 {
		t.Errorf("empty component brief: %+v", cb)
	}

	// 3. Architecture brief.
	archText, isErr := client.callToolText(4, "codegraph_architecture_brief", map[string]any{})
	if isErr {
		t.Fatalf("architecture_brief error: %s", archText)
	}
	var ab intelligence.ArchitectureBrief
	if err := json.Unmarshal([]byte(archText), &ab); err != nil {
		t.Fatalf("unmarshal architecture_brief: %v", err)
	}
	if ab.TotalFiles == 0 || len(ab.Components) == 0 {
		t.Errorf("empty architecture brief: %+v", ab)
	}

	// 4. Change impact.
	impText, isErr := client.callToolText(5, "codegraph_change_impact", map[string]any{"target": "Get", "depth": 2})
	if isErr {
		t.Fatalf("change_impact error: %s", impText)
	}
	var ci intelligence.ChangeImpact
	if err := json.Unmarshal([]byte(impText), &ci); err != nil {
		t.Fatalf("unmarshal change_impact: %v", err)
	}
	if ci.Depth != 2 || ci.Node == nil {
		t.Errorf("unexpected change_impact: %+v", ci)
	}

	// 5. Task context.
	taskText, isErr := client.callToolText(6, "codegraph_task_context", map[string]any{"query": "store get", "budgetTokens": 2000})
	if isErr {
		t.Fatalf("task_context error: %s", taskText)
	}
	var tc intelligence.TaskContext
	if err := json.Unmarshal([]byte(taskText), &tc); err != nil {
		t.Fatalf("unmarshal task_context: %v", err)
	}
	if tc.BudgetTokens != 2000 || len(tc.SelectedSymbols) == 0 {
		t.Errorf("unexpected task_context: %+v", tc)
	}

	// 6. Expand context.
	expandID := sbCold.Symbol.ID
	if len(sbCold.Node.ExpandableIDs) > 0 {
		expandID = sbCold.Node.ExpandableIDs[0]
	}
	expText, isErr := client.callToolText(7, "codegraph_expand_context", map[string]any{"nodeId": expandID})
	if isErr {
		t.Fatalf("expand_context error: %s", expText)
	}
	var exp intelligence.ExpandedNode
	if err := json.Unmarshal([]byte(expText), &exp); err != nil {
		t.Fatalf("unmarshal expand_context: %v", err)
	}
	if exp.Target.ID != expandID {
		t.Errorf("expanded target ID = %q, want %q", exp.Target.ID, expandID)
	}

	// 7. Uninitialized projectPath returns a tool error cleanly.
	errText, isErr := client.callToolText(8, "codegraph_architecture_brief", map[string]any{"projectPath": t.TempDir()})
	if !isErr {
		t.Errorf("expected error for uninitialized projectPath, got: %s", errText)
	}

	// 8. Verify CCI store and BLK-06 ledger recorded MCP tool calls automatically.
	entries, err := cci.ReadLedger(filepath.Join(cciDir, "ledger.jsonl"))
	if err != nil {
		t.Fatalf("ReadLedger: %v", err)
	}
	if len(entries) < 7 {
		t.Fatalf("expected >= 7 CCI ledger entries from MCP calls, got %d", len(entries))
	}
	var hits, misses int
	for _, e := range entries {
		if e.PrincipalID != "agent:mcp-test" {
			t.Errorf("unexpected PrincipalID %q", e.PrincipalID)
		}
		switch e.Outcome {
		case "hit":
			hits++
		case "miss":
			misses++
		}
	}
	if hits < 2 || misses < 5 {
		t.Errorf("expected >=2 hits and >=5 misses in MCP ledger, got hits=%d misses=%d", hits, misses)
	}
}

func TestMCPChangeImpactWithReposFederation(t *testing.T) {
	t.Setenv("CODEGRAPH_MCP_INTELLIGENCE", "1")
	t.Setenv("WB_CCI_DIR", t.TempDir())

	upstreamDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(upstreamDir, "flows"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upstreamDir, "flows", "orders.flow.yaml"), []byte(`spec: openflange.org/flow/v0.1
id: orders-flow
nodes:
  emitter:
    outputs:
      events:
        kind: records
`), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", upstreamDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "initial")
	sha := runGit("rev-parse", "HEAD")

	projDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/billing\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "orders.go"), []byte(`package billing

func HandleOrders() {
	// openflange:consumes openflange://github.com/acme/orders/orders-flow?ref=`+sha+`#port:emitter.outputs.events
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, _, err := indexer.Init(projDir, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()

	backend := mcp.NewMultiBackend(idx.Stores(), projDir)
	server := mcp.NewServer(backend)
	client := startTestMCPServer(t, server)

	outText, isErr := client.callToolText(1, "codegraph_change_impact", map[string]any{
		"target": "HandleOrders",
		"repos":  map[string]any{"github.com/acme/orders": upstreamDir},
	})
	if isErr {
		t.Fatalf("codegraph_change_impact failed: %s", outText)
	}
	var ci intelligence.ChangeImpact
	if err := json.Unmarshal([]byte(outText), &ci); err != nil {
		t.Fatalf("unmarshal ci: %v", err)
	}
	if len(ci.CrossRepoFlows) != 1 || ci.CrossRepoFlows[0].PinStatus.Status != federation.StatusVerified {
		t.Fatalf("expected 1 verified CrossRepoFlow from MCP repos map, got %+v", ci.CrossRepoFlows)
	}
}

func TestMCPReviewPacketTool(t *testing.T) {
	t.Setenv("CODEGRAPH_MCP_INTELLIGENCE", "1")
	t.Setenv("WB_CCI_DIR", t.TempDir())

	projDir := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", projDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/mcprp\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "svc.go"), []byte("package mcprp\nfunc Run() int { return 1 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "base")
	baseSHA := runGit("rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(projDir, "svc.go"), []byte("package mcprp\nfunc Run() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-q", "-m", "head")
	headSHA := runGit("rev-parse", "HEAD")

	idx, _, err := indexer.Init(projDir, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()

	backend := mcp.NewMultiBackend(idx.Stores(), projDir)
	client := startTestMCPServer(t, mcp.NewServer(backend))

	outText, isErr := client.callToolText(1, "codegraph_review_packet", map[string]any{
		"baseRef": baseSHA,
		"headRef": headSHA,
	})
	if isErr {
		t.Fatalf("codegraph_review_packet failed: %s", outText)
	}
	var pkt intelligence.ReviewPacket
	if err := json.Unmarshal([]byte(outText), &pkt); err != nil {
		t.Fatalf("unmarshal review_packet: %v", err)
	}
	if pkt.BaseSHA != baseSHA || pkt.HeadSHA != headSHA || len(pkt.ChangedFiles) != 1 {
		t.Fatalf("unexpected MCP review packet: %+v", pkt)
	}
}
