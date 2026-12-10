package extract

import (
	"slices"
	"testing"

	"github.com/specscore/codegrapher/model"
)

func TestDetectOpenFlangeParityGuard(t *testing.T) {
	genericYAML := []byte("name: ci\non: [push]\njobs:\n  test:\n    runs-on: ubuntu-latest\n")
	if got := DetectLanguageContent(".github/workflows/ci.yml", genericYAML); got != model.LangYAML {
		t.Fatalf("generic .yml got %q, want %q", got, model.LangYAML)
	}
	if res, err := ExtractFile(".github/workflows/ci.yml", genericYAML, model.LangYAML); err != nil || len(res.Nodes) != 0 {
		t.Fatalf("generic YAML expected 0 nodes and nil err, got nodes=%d err=%v", len(res.Nodes), err)
	}

	plainConfig := []byte("database:\n  host: localhost\n  port: 5432\n")
	if got := DetectLanguageContent("config/app.yaml", plainConfig); got != model.LangYAML {
		t.Fatalf("plain .yaml got %q, want %q", got, model.LangYAML)
	}

	if got := DetectLanguageContent("pipes/normalize/OPENFLANGE.md", []byte("---\nspec: openflange.org/pipe/v0.1\n---\n")); got != model.LangOpenFlange {
		t.Fatalf("OPENFLANGE.md got %q, want %q", got, model.LangOpenFlange)
	}
	if got := DetectLanguageContent("pipeline.yaml", []byte("spec: openflange.org/pipeline/v0.1\nnodes: {}\n")); got != model.LangOpenFlange {
		t.Fatalf("pipeline.yaml got %q, want %q", got, model.LangOpenFlange)
	}
	if got := DetectLanguageContent("flow.yml", []byte("spec: openflange.org/flow/v0.1\nnodes: {}\n")); got != model.LangOpenFlange {
		t.Fatalf("flow.yml got %q, want %q", got, model.LangOpenFlange)
	}
}

func TestExtractOpenFlangeFlowAndPipe(t *testing.T) {
	flowYAML := []byte(`spec: openflange.org/flow/v0.1
id: billing-flow
provenance: declared
meaning: meaning://billing/revenue-flow
specscore: spec/features/billing#req:pipeline
nodes:
  ingestor:
    pipe: ./pipes/ingestor
    outputs:
      events:
        kind: records
        guarantees:
          units: cents
          zero_value_handling: preserve
        meaning: meaning://billing/event
  biller:
    pipe: ./pipes/biller
    inputs:
      events:
        from: ingestor.outputs.events
        expectations:
          units: cents
          zero_value_handling: preserve
`)
	res, err := ExtractFile("flows/billing.flow.yaml", flowYAML, model.LangOpenFlange)
	if err != nil {
		t.Fatalf("ExtractFile: %v", err)
	}
	if len(res.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", res.Errors)
	}

	var flowCount, pipeCount, portCount, contractCount int
	for _, n := range res.Nodes {
		switch n.Kind {
		case model.KindFlow:
			flowCount++
		case model.KindFlowPipe:
			pipeCount++
		case model.KindFlowPort:
			portCount++
		case model.KindFlowContract:
			contractCount++
		}
	}
	if flowCount != 1 || pipeCount != 2 || portCount != 2 || contractCount != 2 {
		t.Fatalf("counts flow=%d pipe=%d port=%d contract=%d, want 1/2/2/2", flowCount, pipeCount, portCount, contractCount)
	}

	var hasFlowsTo, hasGuarantees, hasExpects bool
	for _, e := range res.Edges {
		if e.Provenance != "openflange" {
			t.Errorf("edge provenance = %q, want openflange (%+v)", e.Provenance, e)
		}
		switch e.Kind {
		case model.EdgeFlowsTo:
			hasFlowsTo = true
		case model.EdgeGuarantees:
			hasGuarantees = true
		case model.EdgeExpects:
			hasExpects = true
		}
	}
	if !hasFlowsTo || !hasGuarantees || !hasExpects {
		t.Errorf("missing expected edges: flows_to=%v guarantees=%v expects=%v", hasFlowsTo, hasGuarantees, hasExpects)
	}

	var sawMeaning, sawSpec bool
	for _, r := range res.UnresolvedReferences {
		if r.ReferenceKind == model.EdgeReferencesMeaning {
			sawMeaning = true
		}
		if r.ReferenceKind == model.EdgeReferencesSpec {
			sawSpec = true
		}
	}
	if !sawMeaning || !sawSpec {
		t.Errorf("expected meaning and spec unresolved refs, got meaning=%v spec=%v", sawMeaning, sawSpec)
	}
}

func TestExtractOpenFlangeCodeDirectives(t *testing.T) {
	goCode := []byte(`package billing

// openflange:produces ingestor.outputs.events
func EmitEvents() {}

func ProcessOrder() {
	// openflange:consumes biller.inputs.events
	// openflange:transforms billing-flow::ingestor
}

// openflange:implements billing-pipe
type BillingPipe struct{}
`)
	res, err := ExtractFile("billing/emit.go", goCode, model.LangGo)
	if err != nil {
		t.Fatalf("ExtractFile: %v", err)
	}

	got := map[model.EdgeKind]string{}
	for _, r := range res.UnresolvedReferences {
		if slices.Contains(r.Candidates, "openflange") {
			got[r.ReferenceKind] = r.ReferenceName
		}
	}
	if got[model.EdgeProduces] != "ingestor.outputs.events" {
		t.Errorf("produces ref = %q, want ingestor.outputs.events", got[model.EdgeProduces])
	}
	if got[model.EdgeConsumes] != "biller.inputs.events" {
		t.Errorf("consumes ref = %q, want biller.inputs.events", got[model.EdgeConsumes])
	}
	if got[model.EdgeFlowsTo] != "billing-flow::ingestor" {
		t.Errorf("transforms/flows_to ref = %q, want billing-flow::ingestor", got[model.EdgeFlowsTo])
	}
	if got[model.EdgeImplements] != "billing-pipe" {
		t.Errorf("implements ref = %q, want billing-pipe", got[model.EdgeImplements])
	}
}

func TestScanOpenFlangeDirectivesIgnoresStringLiterals(t *testing.T) {
	goCode := []byte(`package billing

func Example() string {
	_ = "https://example.com // openflange:produces fake-pipe"
	_ = ` + "`/* openflange:consumes fake-port */`" + `
	_ = '//'
	_ = "inline /* openflange:implements not-a-comment */"
	return "ok" // openflange:produces real-pipe.outputs.events
}
`)
	res, err := ExtractFile("billing/strings.go", goCode, model.LangGo)
	if err != nil {
		t.Fatalf("ExtractFile: %v", err)
	}
	var found []string
	for _, r := range res.UnresolvedReferences {
		if slices.Contains(r.Candidates, "openflange") {
			found = append(found, r.ReferenceName)
		}
	}
	if len(found) != 1 || found[0] != "real-pipe.outputs.events" {
		t.Fatalf("expected only real comment directive real-pipe.outputs.events, got %v", found)
	}
}
