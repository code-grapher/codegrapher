package resolve_test

import (
	"path/filepath"
	"testing"

	"github.com/specscore/codegrapher/internal/extract"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/resolve"
	"github.com/specscore/codegrapher/store"
)

func TestOpenFlangeResolutionAndCodeDirectives(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Initialize(filepath.Join(dir, store.DatabaseFilename))
	if err != nil {
		t.Fatalf("store init: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	pipePath := "pipes/normalize/OPENFLANGE.md"
	pipeContent := `---
spec: openflange.org/pipe/v0.1
id: normalize-amount
version: 0.1.0
inputs:
  raw:
    kind: records
outputs:
  normalized:
    kind: records
    specscore: spec/features/billing/README.md
implementation:
  type: expression
  language: starlark
  expression: record
---
# Normalize Amount
Implements the [OpenFlange](https://openflange.org/) specification.
`
	specPath := "spec/features/billing/README.md"
	specContent := `---
format: https://specscore.md/feature-specification
status: Draft
---
# Feature: Billing

**Status:** Draft
`
	goPath := "billing/calc.go"
	goContent := `package billing

// openflange:produces normalize-amount.outputs.normalized
func EmitNormalized() {}

// openflange:implements normalize-amount
func RunNormalize() {}
`

	for _, item := range []struct {
		path    string
		content string
		lang    model.Language
	}{
		{specPath, specContent, model.LangSpecsCore},
		{pipePath, pipeContent, model.LangOpenFlange},
		{goPath, goContent, model.LangGo},
	} {
		res, err := extract.ExtractFile(item.path, []byte(item.content), item.lang)
		if err != nil {
			t.Fatalf("ExtractFile %s: %v", item.path, err)
		}
		if err := s.InsertNodes(res.Nodes); err != nil {
			t.Fatalf("InsertNodes: %v", err)
		}
		if err := s.InsertEdges(res.Edges); err != nil {
			t.Fatalf("InsertEdges: %v", err)
		}
		if err := s.InsertUnresolvedRefs(res.UnresolvedReferences); err != nil {
			t.Fatalf("InsertUnresolvedRefs: %v", err)
		}
	}

	if _, err := resolve.Resolve(s, dir); err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	emitNode := findNamedNode(t, s, "EmitNormalized")
	runNode := findNamedNode(t, s, "RunNormalize")
	portNode := findNamedNode(t, s, "normalized")
	pipeNode := findNamedNode(t, s, "normalize-amount")
	specNode := findNamedNode(t, s, "billing")

	if !sqliteHasEdge(t, s, emitNode.ID, portNode.ID, model.EdgeProduces) {
		t.Errorf("missing produces edge EmitNormalized -> normalized port")
	}
	if !sqliteHasEdge(t, s, runNode.ID, pipeNode.ID, model.EdgeImplements) {
		t.Errorf("missing implements edge RunNormalize -> normalize-amount pipe")
	}
	if !sqliteHasEdge(t, s, portNode.ID, specNode.ID, model.EdgeReferencesSpec) {
		t.Errorf("missing references_spec edge normalized port -> billing feature")
	}
}

func findNamedNode(t *testing.T, s *store.Store, name string) model.Node {
	t.Helper()
	nodes, err := s.GetNodesByName(name)
	if err != nil || len(nodes) == 0 {
		t.Fatalf("missing node %q (err=%v)", name, err)
	}
	return nodes[0]
}
