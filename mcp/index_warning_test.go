package mcp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/indexer"
	json "github.com/specscore/codegrapher/internal/jsoncompat"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

// indexedProject indexes a small module.
func indexedProject(t *testing.T) (string, *indexer.Indexer) {
	t.Helper()
	root := t.TempDir()
	for name, content := range map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.26\n",
		"main.go": "package main\n\nfunc main() { Run() }\n\nfunc Run() {}\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	idx, result, err := indexer.Init(root, indexer.Options{})
	if err != nil || !result.Success {
		t.Fatalf("Init: %v %+v", err, result)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return root, idx
}

func setUpdateMark(t *testing.T, idx *indexer.Indexer, value string) {
	t.Helper()
	for _, s := range idx.Stores() {
		if err := s.SetMetadata("update_incomplete", value); err != nil {
			t.Fatal(err)
		}
	}
}

func handlersFor(idx *indexer.Indexer) *toolHandlers {
	return NewServer(NewMultiBackend(idx.Stores(), idx.ProjectRoot())).handlers
}

// Every tool needs arguments here, so that a new one cannot forget the warning.
func TestEveryToolWarnsAboutIncompleteIndex(t *testing.T) {
	t.Setenv("CODEGRAPH_NO_CCI", "1")
	args := map[string]map[string]any{
		"codegraph_search":             {"query": "Run"},
		"codegraph_callers":            {"symbol": "main"},
		"codegraph_callees":            {"symbol": "Run"},
		"codegraph_impact":             {"symbol": "Run"},
		"codegraph_explore":            {"query": "Run"},
		"codegraph_node":               {"symbol": "Run"},
		"codegraph_status":             {},
		"codegraph_files":              {},
		"codegraph_symbol_brief":       {"symbol": "Run"},
		"codegraph_component_brief":    {"path": "."},
		"codegraph_architecture_brief": {},
		"codegraph_change_impact":      {"target": "Run"},
		"codegraph_task_context":       {"query": "Run"},
		"codegraph_expand_context":     {"nodeId": "none"},
		"codegraph_review_packet":      {"target": "Run"},
	}
	_, idx := indexedProject(t)
	h := handlersFor(idx)
	for _, tool := range toolDefs {
		arguments, ok := args[tool.Name]
		if !ok {
			t.Errorf("no arguments for %s", tool.Name)
			continue
		}
		setUpdateMark(t, idx, "")
		if text := h.execute(tool.Name, arguments).Content[0].Text; strings.Contains(text, "incomplete;") || strings.Contains(text, "indexWarning") {
			t.Errorf("%s warns about a complete index:\n%s", tool.Name, text)
		}
		setUpdateMark(t, idx, "1")
		text := h.execute(tool.Name, arguments).Content[0].Text
		if !strings.Contains(text, "was interrupted") || !strings.Contains(text, "codegrapher sync") {
			t.Errorf("%s does not warn:\n%s", tool.Name, text)
		}
		if strings.HasPrefix(text, "{") {
			var got struct {
				IndexWarning indexer.ReadWarning `json:"indexWarning"`
			}
			if err := json.Unmarshal([]byte(text), &got); err != nil || got.IndexWarning.State != indexer.ReadInterrupted {
				t.Errorf("%s: %v %+v", tool.Name, err, got)
			}
		}
	}
}

// updatedDuringSearch is a backend whose index is updated by another process
// while it answers a search.
type updatedDuringSearch struct {
	*MultiBackend
	update func()
}

func (b updatedDuringSearch) SearchNodes(query string, kinds []model.NodeKind, limit int) ([]model.SearchResult, error) {
	b.update()
	return b.MultiBackend.SearchNodes(query, kinds, limit)
}

func TestToolNoticesUpdateDuringRead(t *testing.T) {
	root, idx := indexedProject(t)
	other, err := indexer.Open(root, indexer.Options{Clock: func() int64 { return 1 }})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	for want, update := range map[string]func(){
		"was interrupted": func() { setUpdateMark(t, other, "1") },
		"was updated while this answer was being read": func() {
			setUpdateMark(t, other, "1")
			setUpdateMark(t, other, "")
		},
	} {
		setUpdateMark(t, idx, "")
		h := NewServer(updatedDuringSearch{NewMultiBackend(idx.Stores(), root), update}).handlers
		if text := h.execute("codegraph_search", map[string]any{"query": "Nothing"}).Content[0].Text; !strings.Contains(text, want) || !strings.Contains(text, "No results") {
			t.Errorf("want %q:\n%s", want, text)
		}
	}
}

// The warning is about the project that was asked, and a brief of an incomplete
// index does not outlive its repair.
func TestBriefOfIncompleteIndex(t *testing.T) {
	t.Setenv("CODEGRAPH_NO_CCI", "1")
	_, served := indexedProject(t)
	root, other := indexedProject(t)
	h := handlersFor(served)
	brief := func(arguments map[string]any) string {
		arguments["symbol"] = "Run"
		return h.execute("codegraph_symbol_brief", arguments).Content[0].Text
	}
	there := map[string]any{"projectPath": root}
	const cached = `"cacheHit": true`

	setUpdateMark(t, other, "1")
	for range 2 {
		if text := brief(there); !strings.Contains(text, "indexWarning") || strings.Contains(text, cached) {
			t.Errorf("incomplete other project:\n%s", text)
		}
	}
	if text := brief(map[string]any{}); strings.Contains(text, "indexWarning") {
		t.Errorf("complete served project:\n%s", text)
	}
	setUpdateMark(t, served, "1")
	setUpdateMark(t, other, "")
	if text := brief(there); strings.Contains(text, "indexWarning") || strings.Contains(text, cached) {
		t.Errorf("repaired other project:\n%s", text)
	}
	if text := brief(there); !strings.Contains(text, cached) {
		t.Errorf("a brief of a complete index is not cached:\n%s", text)
	}
}

func TestToolOnCorruptIndexGetsRebuildAdvice(t *testing.T) {
	if text := failedResult(errors.New("database disk image is malformed (11)")).Content[0].Text; !strings.Contains(text, store.RebuildAdvice) {
		t.Errorf("no advice: %s", text)
	}
}
