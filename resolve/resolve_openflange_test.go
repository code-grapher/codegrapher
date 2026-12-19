package resolve_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/specscore/codegrapher/federation"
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
format: https://specscore.org/feature-specification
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

func initGitFixtureRepo(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	for rel, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
		return string(out)
	}
	runGit("init", "-q")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	runGit("add", ".")
	runGit("commit", "-q", "-m", "initial")
	sha := runGit("rev-parse", "HEAD")
	return filepath.ToSlash(sha[:len(sha)-1])
}

func TestOpenFlangeFiveFragmentsAndFederationPinVerification(t *testing.T) {
	upstreamDir := t.TempDir()
	upstreamFlow := `spec: openflange.org/flow/v0.1
id: ledger-flow
nodes:
  ledger-out:
    outputs:
      posted:
        kind: records
        guarantees:
          completeness:
            id: g_posted_non_null
            notNull: [tx_id]
`
	pinnedSHA := initGitFixtureRepo(t, upstreamDir, map[string]string{
		"flows/ledger.flow.yaml": upstreamFlow,
	})

	localDir := t.TempDir()
	s, err := store.Initialize(filepath.Join(localDir, store.DatabaseFilename))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	localFlow := `spec: openflange.org/flow/v0.1
id: billing-flow
nodes:
  emitter:
    outputs:
      events:
        kind: records
        guarantees:
          completeness:
            id: g_event_id
            notNull: [id]
  consumer:
    inputs:
      in:
        kind: records
        expectations:
          units:
            id: e_currency
            currency: USD
flows:
  - id: f_emit
    from: emitter.outputs.events
    to: consumer.inputs.in
`
	goSrc := `package svc

func Service() {
	// openflange:implements openflange:///billing-flow#system:emitter
	// openflange:produces openflange:///billing-flow#port:emitter.outputs.events
	// openflange:transforms openflange:///billing-flow#flow:f_emit
	// openflange:implements openflange:///billing-flow#guarantee:g_event_id
	// openflange:consumes openflange:///billing-flow#expectation:e_currency
	// openflange:consumes openflange://github.com/acme/ledger/ledger-flow?ref=` + pinnedSHA + `#port:ledger-out.outputs.posted
	// openflange:consumes openflange://github.com/acme/missing/other?ref=` + pinnedSHA + `#port:p
}
`
	for _, it := range []struct {
		p, body string
		lang    model.Language
	}{
		{"flows/billing.flow.yaml", localFlow, model.LangOpenFlange},
		{"svc/svc.go", goSrc, model.LangGo},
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

	reg, err := federation.NewRegistry(map[string]string{
		"github.com/acme/ledger": upstreamDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	stats, err := resolve.ResolveWithOptions(s, localDir, resolve.Options{Federation: reg})
	if err != nil {
		t.Fatalf("ResolveWithOptions: %v", err)
	}
	if len(stats.Diagnostics) == 0 || stats.Diagnostics[0].Status != federation.StatusInconclusiveOffline {
		t.Fatalf("expected inconclusive_offline diagnostic for unmapped acme/missing, got %+v", stats.Diagnostics)
	}

	svcNode := findNamedNode(t, s, "Service")
	outEdges, err := s.GetOutgoingEdges(svcNode.ID, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(outEdges) != 6 {
		t.Fatalf("expected 6 resolved edges (5 local fragments + 1 verified cross-repo port), got %d: %+v", len(outEdges), outEdges)
	}

	// Now advance upstream git HEAD so pin no longer matches; re-resolving on a fresh store must return pin_mismatch.
	if err := os.WriteFile(filepath.Join(upstreamDir, "README.md"), []byte("bump\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "-C", upstreamDir, "add", ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, string(out))
	}
	cmd = exec.Command("git", "-C", upstreamDir, "commit", "-q", "-m", "advance head")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, string(out))
	}

	localDir2 := t.TempDir()
	s2, err := store.Initialize(filepath.Join(localDir2, store.DatabaseFilename))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s2.Close() })
	res2, _ := extract.ExtractFile("svc/svc.go", []byte(`package svc
// openflange:consumes openflange://github.com/acme/ledger/ledger-flow?ref=`+pinnedSHA+`#port:ledger-out.outputs.posted
func MismatchConsumer() {}
`), model.LangGo)
	_ = s2.InsertNodes(res2.Nodes)
	_ = s2.InsertUnresolvedRefs(res2.UnresolvedReferences)

	reg2, err := federation.NewRegistry(map[string]string{
		"github.com/acme/ledger": upstreamDir,
	})
	if err != nil {
		t.Fatal(err)
	}
	stats2, err := resolve.ResolveWithOptions(s2, localDir2, resolve.Options{Federation: reg2})
	if err != nil {
		t.Fatal(err)
	}
	if len(stats2.Diagnostics) == 0 || stats2.Diagnostics[0].Status != federation.StatusPinMismatch {
		t.Fatalf("expected pin_mismatch diagnostic after upstream HEAD moved, got %+v", stats2.Diagnostics)
	}
	misNode := findNamedNode(t, s2, "MismatchConsumer")
	misEdges, _ := s2.GetOutgoingEdges(misNode.ID, []model.EdgeKind{model.EdgeConsumes}, "")
	if len(misEdges) != 0 {
		t.Fatalf("pin_mismatch must NOT emit federated consumes edge, got %+v", misEdges)
	}
}
