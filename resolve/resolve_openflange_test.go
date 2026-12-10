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

func TestAmbiguousOpenFlangeReferenceLeftUnresolved(t *testing.T) {
	dir := t.TempDir()
	s, err := store.Initialize(filepath.Join(dir, store.DatabaseFilename))
	if err != nil {
		t.Fatalf("store init: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	pipeA := `---
spec: openflange.org/pipe/v0.1
id: pipe-alpha
version: 0.1.0
outputs:
  events:
    kind: records
implementation:
  type: expression
  language: starlark
  expression: record
---
Implements [OpenFlange](https://openflange.org/).
`
	pipeB := `---
spec: openflange.org/pipe/v0.1
id: pipe-beta
version: 0.1.0
outputs:
  events:
    kind: records
implementation:
  type: expression
  language: starlark
  expression: record
---
Implements [OpenFlange](https://openflange.org/).
`
	goSrc := `package svc

// openflange:produces events
func AmbiguousProducer() {}

// openflange:produces pipe-alpha.outputs.events
func ExactProducer() {}
`
	for _, it := range []struct {
		p, body string
		lang    model.Language
	}{
		{"pipes/alpha/OPENFLANGE.md", pipeA, model.LangOpenFlange},
		{"pipes/beta/OPENFLANGE.md", pipeB, model.LangOpenFlange},
		{"svc/producers.go", goSrc, model.LangGo},
	} {
		res, err := extract.ExtractFile(it.p, []byte(it.body), it.lang)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.InsertNodes(res.Nodes); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertEdges(res.Edges); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertUnresolvedRefs(res.UnresolvedReferences); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := resolve.Resolve(s, dir); err != nil {
		t.Fatal(err)
	}

	ambigNode := findNamedNode(t, s, "AmbiguousProducer")
	exactNode := findNamedNode(t, s, "ExactProducer")
	edgesAmbig, _ := s.GetOutgoingEdges(ambigNode.ID, []model.EdgeKind{model.EdgeProduces}, "")
	if len(edgesAmbig) != 0 {
		t.Fatalf("ambiguous bare ref should stay unresolved, got edges: %+v", edgesAmbig)
	}
	edgesExact, _ := s.GetOutgoingEdges(exactNode.ID, []model.EdgeKind{model.EdgeProduces}, "")
	if len(edgesExact) != 1 {
		t.Fatalf("qualified ref expected 1 produces edge, got %+v", edgesExact)
	}
}
