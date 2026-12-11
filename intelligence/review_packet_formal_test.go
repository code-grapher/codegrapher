package intelligence

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const formalHead = "abcdef0123456789abcdef0123456789abcdef01"

func formalScenarios(files ...string) []discoveredScenario {
	out := make([]discoveredScenario, 0, len(files))
	for _, f := range files {
		out = append(out, discoveredScenario{File: f, Verifies: []string{"billing-core#ac:compute-charge"}})
	}
	return out
}

// evalFormal writes a latest.json (report map) and evaluates the status for
// the given discovered scenarios, all matched through the billing-core slug.
func touchScenario(t *testing.T, root, rel string) {
	t.Helper()
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("scenario\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func evalFormal(t *testing.T, report map[string]any, files ...string) ReviewRehearseSummary {
	t.Helper()
	root := t.TempDir()
	for _, f := range files {
		touchScenario(t, root, f)
	}
	if report != nil {
		report["git_sha"] = formalHead
		report["git_dirty"] = false
		raw, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		abs := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sum, _ := evalFormalDisk(root, formalHead, formalHead, false,
		formalScenarios(files...), nil, []string{"billing-core"}, nil, nil)
	return sum
}

func scen(file, status string, extra map[string]any) map[string]any {
	m := map[string]any{"file": file, "status": status}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

const (
	fModel = "spec/features/billing-core/_tests/model.md"
	fConf  = "spec/features/billing-core/_tests/conformance.md"
	fPlain = "spec/features/billing-core/_tests/plain.md"
)

func TestFormalOrdinaryPassStillFresh(t *testing.T) {
	sum := evalFormal(t, map[string]any{"scenarios": []any{scen(fPlain, "pass", nil)}}, fPlain)
	if sum.OverallStatus != "fresh" || sum.MatchedScenarios[0].EffectiveStatus != "pass" || len(sum.ModelEvidenceFiles) != 0 {
		t.Fatalf("ordinary pass changed: %+v", sum)
	}
	sum = evalFormal(t, map[string]any{"evidence_class": "verification_evidence", "evidence_authority": "deterministically_verified",
		"scenarios": []any{scen(fPlain, "pass", map[string]any{"evidence_class": "verification_evidence", "evidence_authority": "deterministically_verified"})}}, fPlain)
	if sum.OverallStatus != "fresh" {
		t.Fatalf("known code classes must stay fresh: %+v", sum)
	}
}

func TestFormalModelProvedPassIsNotCodeVerification(t *testing.T) {
	sum := evalFormal(t, map[string]any{"scenarios": []any{
		scen(fModel, "pass", map[string]any{"evidence_class": "model_proved", "evidence_authority": "model_proved", "formal": "model"}),
	}}, fModel)
	t.Logf("overall=%s reasons=%v scenario=%+v", sum.OverallStatus, sum.StalenessReasons, sum.MatchedScenarios[0])
	ms := sum.MatchedScenarios[0]
	if sum.OverallStatus == "fresh" || ms.EffectiveStatus == "pass" || !ms.ModelEvidence || ms.ReportedStatus != "pass" {
		t.Fatalf("model_proved pass counted as code verification: %+v", sum)
	}
	if sum.OverallStatus != "inconclusive" || len(sum.ModelEvidenceFiles) != 1 {
		t.Fatalf("want inconclusive + model file listed, got %+v", sum)
	}
	if !strings.Contains(strings.Join(sum.StalenessReasons, ","), "model_evidence_only_no_code_verification") {
		t.Fatalf("missing reason: %v", sum.StalenessReasons)
	}
	md := FormatReviewPacketMarkdown(&ReviewPacket{Node: &IntelligenceNode{}, Rehearse: sum})
	if !strings.Contains(md, "not verification of the code") {
		t.Fatalf("markdown does not flag model evidence:\n%s", md)
	}
}

func TestFormalModelByFormalFieldOnly(t *testing.T) {
	sum := evalFormal(t, map[string]any{"scenarios": []any{
		scen(fModel, "pass", map[string]any{"formal": "model"}),
	}}, fModel)
	if sum.OverallStatus == "fresh" || !sum.MatchedScenarios[0].ModelEvidence {
		t.Fatalf("formal=model must be model evidence: %+v", sum)
	}
}

func TestFormalMixedModelAndConformance(t *testing.T) {
	sum := evalFormal(t, map[string]any{"scenarios": []any{
		scen(fModel, "pass", map[string]any{"evidence_class": "model_proved", "formal": "model"}),
		scen(fConf, "pass", map[string]any{"evidence_class": "verification_evidence", "evidence_authority": "deterministically_verified", "formal": "conformance"}),
	}}, fModel, fConf)
	if sum.OverallStatus != "fresh" {
		t.Fatalf("conformance pass is testing evidence, want fresh: %+v", sum)
	}
	for _, ms := range sum.MatchedScenarios {
		if ms.File == fModel && (ms.EffectiveStatus == "pass" || !ms.ModelEvidence) {
			t.Fatalf("model scenario must not be pass: %+v", ms)
		}
		if ms.File == fConf && (ms.EffectiveStatus != "pass" || ms.ModelEvidence || ms.Formal != "conformance") {
			t.Fatalf("conformance must count: %+v", ms)
		}
	}
	// Conformance that fails still fails the packet.
	sum = evalFormal(t, map[string]any{"scenarios": []any{
		scen(fModel, "pass", map[string]any{"evidence_class": "model_proved"}),
		scen(fConf, "fail", map[string]any{"formal": "conformance"}),
	}}, fModel, fConf)
	if sum.OverallStatus != "failing" {
		t.Fatalf("want failing: %+v", sum)
	}
}

func TestFormalReportLevelModelProvedNeverCodeEvidence(t *testing.T) {
	// Scenarios carry no class of their own and inherit the report-level one.
	sum := evalFormal(t, map[string]any{"evidence_class": "model_proved", "evidence_authority": "model_proved",
		"scenarios": []any{scen(fPlain, "pass", nil)}}, fPlain)
	if sum.OverallStatus == "fresh" || sum.MatchedScenarios[0].EffectiveStatus == "pass" || !sum.MatchedScenarios[0].ModelEvidence {
		t.Fatalf("report-level model_proved made the report code evidence: %+v", sum)
	}
	// Even a scenario with its own code class cannot make such a report fresh.
	sum = evalFormal(t, map[string]any{"evidence_class": "model_proved",
		"scenarios": []any{scen(fPlain, "pass", map[string]any{"evidence_class": "verification_evidence", "evidence_authority": "deterministically_verified"})}}, fPlain)
	if sum.OverallStatus != "inconclusive" || !strings.Contains(strings.Join(sum.StalenessReasons, ","), "report_evidence_not_code_verification") {
		t.Fatalf("want inconclusive via report-level reason: %+v", sum)
	}
	if got := sum.MatchedScenarios[0].EffectiveStatus; got != "pass (stale)" {
		t.Fatalf("effective status = %q, want pass (stale): never plain pass", got)
	}
	raw, err := json.Marshal(sum)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"overallStatus":"inconclusive"`) || strings.Contains(string(raw), `"effectiveStatus":"pass"`) {
		t.Fatalf("serialized report: %s", raw)
	}
}

func TestFormalModelJSONAdditiveAndLegacyUnchanged(t *testing.T) {
	model := evalFormal(t, map[string]any{"scenarios": []any{scen(fModel, "pass", map[string]any{"evidence_class": "model_proved", "formal": "model"})}}, fModel)
	raw, _ := json.Marshal(model)
	for _, want := range []string{`"modelEvidence":true`, `"formal":"model"`, `"modelEvidenceFiles":["` + fModel + `"]`, `"effectiveStatus":"model evidence, not code verification"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("model JSON missing %s: %s", want, raw)
		}
	}
	legacy := evalFormal(t, map[string]any{"scenarios": []any{scen(fPlain, "pass", nil)}}, fPlain)
	raw, _ = json.Marshal(legacy)
	for _, bad := range []string{"modelEvidence", `"formal"`} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("legacy JSON gained %s: %s", bad, raw)
		}
	}
}

func TestFormalUnrecognisedFormalFailsClosed(t *testing.T) {
	for _, v := range []string{"Model", "proof", "model "} {
		sum := evalFormal(t, map[string]any{"scenarios": []any{scen(fPlain, "pass", map[string]any{"formal": v})}}, fPlain)
		if sum.OverallStatus != "inconclusive" || sum.MatchedScenarios[0].EffectiveStatus == "pass" {
			t.Fatalf("scenario formal=%q counted: %+v", v, sum)
		}
		sum = evalFormal(t, map[string]any{"formal": v, "scenarios": []any{scen(fPlain, "pass", nil)}}, fPlain)
		if sum.OverallStatus != "inconclusive" || sum.MatchedScenarios[0].EffectiveStatus == "pass" {
			t.Fatalf("report formal=%q counted: %+v", v, sum)
		}
	}
	sum := evalFormal(t, map[string]any{"scenarios": []any{scen(fPlain, "pass", map[string]any{"formal": "conformance"})}}, fPlain)
	if sum.OverallStatus != "fresh" {
		t.Fatalf("conformance must stay code evidence: %+v", sum)
	}
}

func TestFormalDuplicateRowsFailClosed(t *testing.T) {
	model := scen(fPlain, "pass", map[string]any{"evidence_class": "model_proved", "formal": "model"})
	unknown := scen(fPlain, "pass", map[string]any{"evidence_authority": "quantum_attested"})
	untagged := scen(fPlain, "pass", nil)
	fail := scen(fPlain, "fail", nil)
	for name, rows := range map[string][]any{
		"model then untagged": {model, untagged},
		"untagged then model": {untagged, model},
	} {
		sum := evalFormal(t, map[string]any{"scenarios": rows}, fPlain)
		if sum.OverallStatus != "inconclusive" || sum.MatchedScenarios[0].EffectiveStatus == "pass" {
			t.Fatalf("%s: duplicate row erased non-code evidence: %+v", name, sum)
		}
	}
	// On the formal path rows are never reduced: the worst verdict wins.
	for name, tc := range map[string]struct {
		rows []any
		want string
	}{
		"pass then fail":        {[]any{untagged, fail}, "failing"},
		"fail then pass":        {[]any{fail, untagged}, "failing"},
		"unknown then untagged": {[]any{unknown, untagged}, "inconclusive"}, // formal path: an unknown row is never dropped
		"untagged then unknown": {[]any{untagged, unknown}, "inconclusive"},
	} {
		if sum := evalFormal(t, map[string]any{"scenarios": tc.rows}, fPlain); sum.OverallStatus != tc.want {
			t.Fatalf("%s: worst row must win: want %s, got %+v", name, tc.want, sum)
		}
	}
}

func TestFormalNotRunIsMissingNeverPass(t *testing.T) {
	sum := evalFormal(t, map[string]any{"scenarios": []any{scen(fPlain, "not-run", nil)}}, fPlain)
	if sum.OverallStatus != "inconclusive" || sum.MatchedScenarios[0].EffectiveStatus == "pass" {
		t.Fatalf("not-run must not pass: %+v", sum)
	}
}

func TestFormalUnknownClassIsNotCodeVerification(t *testing.T) {
	sum := evalFormal(t, map[string]any{"scenarios": []any{
		scen(fPlain, "pass", map[string]any{"evidence_class": "quantum_proved"}),
	}}, fPlain)
	ms := sum.MatchedScenarios[0]
	if sum.OverallStatus != "inconclusive" || ms.EffectiveStatus != "inconclusive (unknown_evidence_class)" {
		t.Fatalf("unknown class counted: %+v", sum)
	}
	// Report-level unknown class.
	sum = evalFormal(t, map[string]any{"evidence_class": "future_class",
		"scenarios": []any{scen(fPlain, "pass", nil)}}, fPlain)
	if sum.OverallStatus != "inconclusive" || sum.MatchedScenarios[0].EffectiveStatus == "pass" {
		t.Fatalf("report-level unknown class counted: %+v", sum)
	}
}

func TestFormalClassifyEvidence(t *testing.T) {
	for _, c := range []struct {
		class, auth, formal string
		want                evidenceKind
	}{
		{"", "", "", evidenceCode},
		{"verification_evidence", "deterministically_verified", "conformance", evidenceCode},
		{"deterministically_verified", "", "", evidenceUnknown}, // CCI token in the class field
		{"", "verification_evidence", "", evidenceUnknown},      // class token in the authority field
		{"model_proved", "bogus", "", evidenceModel},
		{"ai_inferred", "bogus", "", evidenceUnapproved},
		{"observed_runtime", "runtime_observed", "", evidenceCode},
		{"ai_inferred", "", "", evidenceUnapproved},
		{"", "proposed_unapproved", "", evidenceUnapproved},
		{"", "discovered_candidate", "", evidenceUnapproved},
		{"model_proved", "", "", evidenceModel},
		{"", "model_proved", "", evidenceModel},
		{"", "", "model", evidenceModel},
		{"something_new", "", "", evidenceUnknown},
	} {
		if got := classifyEvidence(c.class, c.auth, c.formal); got != c.want {
			t.Errorf("classifyEvidence(%q,%q,%q)=%v want %v", c.class, c.auth, c.formal, got, c.want)
		}
	}
}

func TestFormalScenarioLevelUnapprovedStillInconclusive(t *testing.T) {
	sum := evalFormal(t, map[string]any{"scenarios": []any{
		scen(fPlain, "pass", map[string]any{"evidence_authority": "proposed_unapproved"}),
	}}, fPlain)
	if sum.OverallStatus != "inconclusive" || sum.MatchedScenarios[0].EffectiveStatus != "inconclusive (unapproved_ai_evidence)" {
		t.Fatalf("unapproved scenario counted: %+v", sum)
	}
}

func TestFormalRealReportShapeIsFresh(t *testing.T) {
	sum := evalFormal(t, map[string]any{"evidence_class": "verification_evidence", "evidence_authority": "deterministically_verified",
		"scenarios": []any{scen(fPlain, "pass", map[string]any{"evidence_class": "verification_evidence", "evidence_authority": "deterministically_verified"})}}, fPlain)
	if sum.OverallStatus != "fresh" {
		t.Fatalf("real report shape must be fresh: %+v", sum)
	}
}

func TestFormalUnknownTokenPerVocabulary(t *testing.T) {
	for _, extra := range []map[string]any{
		{"evidence_class": "quantum_proved"},
		{"evidence_class": "deterministically_verified"}, // CCI token in class field
		{"evidence_authority": "verification_evidence"},  // class token in authority field
		{"evidence_authority": "quantum_attested"},
	} {
		sum := evalFormal(t, map[string]any{"scenarios": []any{scen(fPlain, "pass", extra)}}, fPlain)
		if sum.OverallStatus != "inconclusive" || sum.MatchedScenarios[0].EffectiveStatus == "pass" {
			t.Fatalf("%v counted as code verification: %+v", extra, sum)
		}
	}
}

func TestFormalDuplicateModelPassAndCodeFailNeverFresh(t *testing.T) {
	const fA, fB = fPlain, fConf
	model := scen(fA, "pass", map[string]any{"evidence_class": "model_proved", "formal": "model"})
	codeFail := scen(fA, "fail", nil)
	codePassB := scen(fB, "pass", nil)
	for name, rows := range map[string][]any{
		"model, fail, B": {model, codeFail, codePassB},
		"fail, model, B": {codeFail, model, codePassB},
		"B, model, fail": {codePassB, model, codeFail},
		"B, fail, model": {codePassB, codeFail, model},
	} {
		sum := evalFormal(t, map[string]any{"scenarios": rows}, fA, fB)
		if sum.OverallStatus != "failing" {
			t.Fatalf("%s: want failing, got %+v", name, sum)
		}
	}
	// A model pass next to a code pass for the same file is a conflict: never fresh.
	sum := evalFormal(t, map[string]any{"scenarios": []any{model, scen(fA, "pass", nil)}}, fA)
	if sum.OverallStatus != "inconclusive" {
		t.Fatalf("model + code pass rows: %+v", sum)
	}
}

func TestFormalNestedCasesAreSeparateRows(t *testing.T) {
	modelCase := scen(fPlain, "pass", map[string]any{"case": "model holds", "evidence_class": "model_proved", "formal": "model"})
	codeCase := scen(fPlain, "pass", map[string]any{"case": "impl agrees", "evidence_class": "verification_evidence", "evidence_authority": "deterministically_verified"})
	codeFail := scen(fPlain, "fail", map[string]any{"case": "impl agrees"})

	// One model case + one code case in the same file, both pass: both rows are
	// listed, the model case as model evidence; the file earns no credit.
	for _, rows := range [][]any{{modelCase, codeCase}, {codeCase, modelCase}} {
		sum := evalFormal(t, map[string]any{"scenarios": rows}, fPlain)
		// A file with a model row earns no match credit, so alone it is never fresh.
		if sum.OverallStatus != "inconclusive" || len(sum.MatchedScenarios) != 2 || len(sum.ModelEvidenceFiles) != 1 {
			t.Fatalf("want inconclusive with two rows: %+v", sum)
		}
		for _, ms := range sum.MatchedScenarios {
			if (ms.Case == "model holds") != ms.ModelEvidence || (ms.Case == "impl agrees" && ms.EffectiveStatus != "pass") {
				t.Fatalf("row misclassified: %+v", ms)
			}
		}
		md := FormatReviewPacketMarkdown(&ReviewPacket{Node: &IntelligenceNode{}, Rehearse: sum})
		raw, _ := json.Marshal(sum)
		for _, want := range []string{"model holds", "impl agrees"} {
			if !strings.Contains(md, want) || !strings.Contains(string(raw), `"case":"`+want+`"`) {
				t.Fatalf("case %q missing from markdown/JSON:\n%s\n%s", want, md, raw)
			}
		}
	}

	// A failing code case is never hidden behind a model pass, and is listed.
	for _, rows := range [][]any{{modelCase, codeFail}, {codeFail, modelCase}} {
		sum := evalFormal(t, map[string]any{"scenarios": rows}, fPlain)
		if sum.OverallStatus != "failing" || len(sum.MatchedScenarios) != 2 {
			t.Fatalf("want failing with both rows listed: %+v", sum)
		}
	}

	// True duplicates of the same (file, case) still conflict.
	dup := scen(fPlain, "pass", map[string]any{"case": "impl agrees"})
	model2 := scen(fPlain, "pass", map[string]any{"case": "impl agrees", "formal": "model"})
	if sum := evalFormal(t, map[string]any{"scenarios": []any{dup, model2}}, fPlain); sum.OverallStatus != "inconclusive" {
		t.Fatalf("same-case model+code duplicates must conflict: %+v", sum)
	}
}

func evalBody(t *testing.T, body string, rows []any) ReviewRehearseSummary {
	t.Helper()
	root := t.TempDir()
	touchScenario(t, root, fPlain)
	raw, _ := json.Marshal(map[string]any{"git_sha": formalHead, "git_dirty": false, "scenarios": rows})
	abs := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	disc := []discoveredScenario{{File: fPlain, Verifies: []string{"billing-core#ac:x"}, Body: body}}
	sum, _ := evalFormalDisk(root, formalHead, formalHead, false, disc,
		[]ChangedFileDiff{{Path: "pkg/foo.go"}}, []string{"billing-core"}, nil, nil)
	return sum
}

func verifiedViaPass(sum ReviewRehearseSummary, path string) bool {
	if sum.OverallStatus != "fresh" {
		return false
	}
	for _, ms := range sum.MatchedScenarios {
		if ms.EffectiveStatus == "pass" && slices.Contains(ms.MatchedBy, "file:"+path) {
			return true
		}
	}
	return false
}

func TestFormalFileWithModelRowGivesNoChangedFileCredit(t *testing.T) {
	const modelHead, codeHead = "When the model holds", "When the code agrees"
	model := scen(fPlain, "pass", map[string]any{"case": modelHead, "evidence_class": "model_proved", "formal": "model"})
	bodies := map[string]string{
		"plain":       "Given pkg/foo.go\n### " + modelHead + "\nmodel\n### " + codeHead + "\ncode\n",
		"code-branch": "Given\n### " + modelHead + "\nmodel\n### " + codeHead + "\nchecks pkg/foo.go\n",
		"tilde":       "Given\n~~~\n### " + modelHead + "\n~~~\npkg/foo.go\n### " + codeHead + "\ncode\n",
	}
	codeRows := map[string]map[string]any{
		"unlabeled": {},
		"labeled":   {"case": codeHead},
	}
	for bn, body := range bodies {
		for rn, extra := range codeRows {
			code := scen(fPlain, "pass", extra)
			for _, rows := range [][]any{{model, code}, {code, model}} {
				sum := evalBody(t, body, rows)
				if verifiedViaPass(sum, "pkg/foo.go") {
					t.Fatalf("%s/%s: mixed file credited a changed file: %+v", bn, rn, sum)
				}
				for _, ms := range sum.MatchedScenarios {
					if ms.Note != noChangedFileCreditNote || slices.Contains(ms.MatchedBy, "file:pkg/foo.go") {
						t.Fatalf("%s/%s: entry lacks note or kept file credit: %+v", bn, rn, ms)
					}
				}
			}
		}
	}
	// A file with no model rows keeps whole-body matching.
	code := scen(fPlain, "pass", nil)
	if sum := evalBody(t, "mentions pkg/foo.go\n", []any{code}); !verifiedViaPass(sum, "pkg/foo.go") {
		t.Fatalf("plain file must still verify: %+v", sum)
	}
}

func TestFormalSameLabelDisplaysFailingCodeRow(t *testing.T) {
	for _, label := range []string{"", "When x"} {
		model := scen(fPlain, "pass", map[string]any{"case": label, "evidence_class": "model_proved", "formal": "model"})
		fail := scen(fPlain, "fail", map[string]any{"case": label})
		for _, rows := range [][]any{{model, fail}, {fail, model}} {
			sum := evalFormal(t, map[string]any{"scenarios": rows}, fPlain)
			ms := sum.MatchedScenarios[0]
			if sum.OverallStatus != "failing" || ms.ReportedStatus != "fail" || ms.ModelEvidence {
				t.Fatalf("label %q: displayed row must be the failing code row: %+v", label, sum)
			}
			if !slices.Contains(sum.ModelEvidenceFiles, fPlain) {
				t.Fatalf("label %q: model row dropped from modelEvidenceFiles: %+v", label, sum)
			}
		}
	}
}

func TestFormalMarkdownEscapesCaseLabel(t *testing.T) {
	for _, tc := range []struct{ label, want string }{
		{"a `b` c", "``a `b` c``"},
		{"x``y", "```x``y```"},
		{"`edge`", "`` `edge` ``"},
		{"line\nbreak", "`line break`"},
	} {
		if got := mdCodeSpan(tc.label); got != tc.want {
			t.Errorf("mdCodeSpan(%q)=%q want %q", tc.label, got, tc.want)
		}
	}
	sum := ReviewRehearseSummary{MatchedScenarios: []RehearseScenarioStatus{{File: fPlain, Case: "a `b` [x](y)", EffectiveStatus: "pass"}}}
	md := FormatReviewPacketMarkdown(&ReviewPacket{Node: &IntelligenceNode{}, Rehearse: sum})
	if !strings.Contains(md, "[case: ``a `b` [x](y)``]") {
		t.Fatalf("label not code-spanned:\n%s", md)
	}
}

func TestFormalModelFileGetsNoCreditOfAnyKind(t *testing.T) {
	root := t.TempDir()
	touchScenario(t, root, fModel)
	rows := []any{
		scen(fModel, "pass", map[string]any{"case": "model", "evidence_class": "model_proved", "formal": "model"}),
		scen(fModel, "pass", map[string]any{"case": "code"}),
	}
	raw, _ := json.Marshal(map[string]any{"git_sha": formalHead, "git_dirty": false, "scenarios": rows})
	abs := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	if err := os.WriteFile(abs, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	// The flow id is mentioned only in the model case; no slug/AC reference.
	disc := []discoveredScenario{{File: fModel, Body: "### When model\nflow-x\n### When code\nunrelated\n"}}
	sum, _ := evalFormalDisk(root, formalHead, formalHead, false, disc, nil, nil, nil, []string{"flow-x"})
	if sum.OverallStatus == "fresh" || len(sum.MatchedScenarios) != 2 {
		t.Fatalf("flow match through a model file made the packet fresh: %+v", sum)
	}
	for _, ms := range sum.MatchedScenarios {
		if len(ms.MatchedBy) != 0 || ms.Note != noChangedFileCreditNote {
			t.Fatalf("model file kept match credit: %+v", ms)
		}
	}
	// A failing code row in the same file still fails the packet.
	rows[1] = scen(fModel, "fail", map[string]any{"case": "code"})
	raw, _ = json.Marshal(map[string]any{"git_sha": formalHead, "git_dirty": false, "scenarios": rows})
	_ = os.WriteFile(abs, raw, 0o644)
	sum, _ = evalFormalDisk(root, formalHead, formalHead, false, disc, nil, nil, nil, []string{"flow-x"})
	if sum.OverallStatus != "failing" {
		t.Fatalf("want failing: %+v", sum)
	}
}

func TestFormalExplicitModelMarkerWithUnknownAuthority(t *testing.T) {
	odd := scen(fPlain, "pass", map[string]any{"case": "m", "formal": "model", "evidence_authority": "bogus"})
	code := scen(fPlain, "pass", map[string]any{"case": "c"})
	sum := evalFormal(t, map[string]any{"scenarios": []any{odd, code}}, fPlain)
	if !slices.Contains(sum.ModelEvidenceFiles, fPlain) || sum.OverallStatus == "fresh" {
		t.Fatalf("explicit formal=model must count as model for the file: %+v", sum)
	}
	for _, ms := range sum.MatchedScenarios {
		if ms.Note != noChangedFileCreditNote {
			t.Fatalf("mixed-file rule missed: %+v", ms)
		}
	}
}

func TestFormalEquivalentPathSpellingsShareOneBucket(t *testing.T) {
	// Model row "./x" and code row "x" for one discovered file: must not be fresh.
	for _, spellings := range [][2]string{
		{"./" + fPlain, fPlain},
		{fPlain, "./" + fPlain},
		{"spec/features/billing-core/../billing-core/_tests/plain.md", fPlain},
	} {
		sum := evalFormal(t, map[string]any{"scenarios": []any{
			scen(spellings[0], "pass", map[string]any{"evidence_class": "model_proved", "formal": "model"}),
			scen(spellings[1], "pass", nil),
		}}, fPlain)
		if sum.OverallStatus == "fresh" || !slices.Contains(sum.ModelEvidenceFiles, fPlain) {
			t.Fatalf("%v: spelling bypassed the model-file rule: %+v", spellings, sum)
		}
	}
	// Rows whose path escapes the repository are ignored (and noted).
	sum := evalFormal(t, map[string]any{"scenarios": []any{
		scen(fPlain, "pass", nil),
		scen("../outside.md", "pass", nil),
	}}, fPlain)
	if sum.OverallStatus != "fresh" || !slices.Contains(sum.IgnoredReportRows, "../outside.md") {
		t.Fatalf("escaping row must be ignored and noted, not taint a fresh packet: %+v", sum)
	}
}

func TestFormalModelMarkerFlagAndReportLevelFormal(t *testing.T) {
	// Explicit marker with unknown authority: the row itself is flagged.
	sum := evalFormal(t, map[string]any{"scenarios": []any{
		scen(fPlain, "pass", map[string]any{"formal": "model", "evidence_authority": "bogus"}),
	}}, fPlain)
	if !sum.MatchedScenarios[0].ModelEvidence {
		t.Fatalf("marker row not flagged: %+v", sum.MatchedScenarios[0])
	}
	// Report-level formal=model with unknown authority: inheriting rows' files listed.
	sum = evalFormal(t, map[string]any{"formal": "model", "evidence_authority": "bogus",
		"scenarios": []any{scen(fPlain, "pass", nil)}}, fPlain)
	if !slices.Contains(sum.ModelEvidenceFiles, fPlain) || sum.OverallStatus == "fresh" {
		t.Fatalf("report-level formal=model not propagated: %+v", sum)
	}
}

// evalFiles evaluates one discovered scenario against explicit report rows in a
// root where the given files already exist.
func evalIn(t *testing.T, root, discovered string, rows []any) ReviewRehearseSummary {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"git_sha": formalHead, "git_dirty": false, "scenarios": rows})
	abs := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	if err := os.WriteFile(abs, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	sum, _ := evalFormalDisk(root, formalHead, formalHead, false,
		[]discoveredScenario{{File: discovered, Verifies: []string{"billing-core#ac:x"}}}, nil, []string{"billing-core"}, nil, nil)
	return sum
}

func TestFormalCaseAliasOnCaseInsensitiveFSSharesBucket(t *testing.T) {
	root := t.TempDir()
	const lower = "spec/features/billing-core/_tests/proof.md"
	const upper = "spec/features/billing-core/_tests/Proof.md"
	touchScenario(t, root, lower)
	a, errA := os.Stat(filepath.Join(root, filepath.FromSlash(lower)))
	b, errB := os.Stat(filepath.Join(root, filepath.FromSlash(upper)))
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		t.Skip("filesystem is case-sensitive: aliases are distinct files")
	}
	sum := evalIn(t, root, lower, []any{
		scen(upper, "pass", map[string]any{"evidence_class": "model_proved", "formal": "model"}),
		scen(lower, "pass", nil),
	})
	if sum.OverallStatus == "fresh" || !slices.Contains(sum.ModelEvidenceFiles, lower) {
		t.Fatalf("case alias bypassed the model-file rule: %+v", sum)
	}
}

func TestFormalCaseSensitiveDistinctFilesStaySeparate(t *testing.T) {
	root := t.TempDir()
	const lower = "spec/features/billing-core/_tests/proof.md"
	const upper = "spec/features/billing-core/_tests/Proof.md"
	touchScenario(t, root, lower)
	touchScenario(t, root, upper)
	a, _ := os.Stat(filepath.Join(root, filepath.FromSlash(lower)))
	b, _ := os.Stat(filepath.Join(root, filepath.FromSlash(upper)))
	if os.SameFile(a, b) {
		t.Skip("filesystem is case-insensitive")
	}
	// A pass for proof.md never credits the distinct file Proof.md.
	sum := evalIn(t, root, upper, []any{scen(lower, "pass", nil)})
	if sum.OverallStatus == "fresh" || sum.MatchedScenarios[0].EffectiveStatus != "unrun" {
		t.Fatalf("proof.md credited Proof.md: %+v", sum)
	}
	// With both files discovered, the model row on proof.md leaves proof.md
	// without code credit, but does not taint Proof.md's own code pass. (A model
	// row on a file that is not discovered fails closed, by design.)
	raw, _ := json.Marshal(map[string]any{"git_sha": formalHead, "git_dirty": false, "scenarios": []any{
		scen(lower, "pass", map[string]any{"evidence_class": "model_proved", "formal": "model"}),
		scen(upper, "pass", nil),
	}})
	abs := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	if err := os.WriteFile(abs, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	sum, _ = evalFormalDisk(root, formalHead, formalHead, false,
		[]discoveredScenario{{File: lower, Verifies: []string{"billing-core#ac:x"}}, {File: upper, Verifies: []string{"billing-core#ac:x"}}},
		nil, []string{"billing-core"}, nil, nil)
	if sum.OverallStatus != "fresh" || !slices.Equal(sum.ModelEvidenceFiles, []string{lower}) {
		t.Fatalf("distinct files were merged: %+v", sum)
	}
	for _, ms := range sum.MatchedScenarios {
		if ms.File == lower && (ms.MatchedBy != nil || ms.Note != noChangedFileCreditNote) {
			t.Fatalf("model file earned credit: %+v", ms)
		}
		if ms.File == upper && ms.ModelEvidence {
			t.Fatalf("model flag leaked to the distinct file: %+v", ms)
		}
	}
	// A model row on a file that is not discovered still fails closed.
	sum = evalIn(t, root, upper, []any{
		scen(lower, "pass", map[string]any{"evidence_class": "model_proved", "formal": "model"}),
		scen(upper, "pass", nil),
	})
	if sum.OverallStatus != "inconclusive" {
		t.Fatalf("undiscovered model row must fail closed: %+v", sum)
	}
}

func TestFormalSymlinkAliasSharesModelBucket(t *testing.T) {
	root := t.TempDir()
	const real = "spec/features/billing-core/_tests/real.md"
	const alias = "spec/features/billing-core/_tests/alias.md"
	touchScenario(t, root, real)
	if err := os.Symlink("real.md", filepath.Join(root, filepath.FromSlash(alias))); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	sum := evalIn(t, root, real, []any{
		scen(real, "pass", map[string]any{"evidence_class": "model_proved", "formal": "model"}),
		scen(alias, "pass", nil),
	})
	if sum.OverallStatus == "fresh" || !slices.Contains(sum.ModelEvidenceFiles, real) {
		t.Fatalf("symlink alias bypassed the model-file rule: %+v", sum)
	}
	// A symlink resolving outside the root fails closed.
	outside := filepath.Join(t.TempDir(), "o.md")
	if err := os.WriteFile(outside, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "spec/features/billing-core/_tests/out.md")); err != nil {
		t.Fatal(err)
	}
	sum = evalIn(t, root, real, []any{scen(real, "pass", nil), scen("spec/features/billing-core/_tests/out.md", "pass", nil)})
	if sum.OverallStatus != "fresh" || len(sum.IgnoredReportRows) != 1 {
		t.Fatalf("outside symlink row must be ignored and noted: %+v", sum)
	}
}

func TestFormalAnyRawMarkerIsModel(t *testing.T) {
	// Report-level formal=model + proposed_unapproved authority: untagged rows inherit.
	sum := evalFormal(t, map[string]any{"formal": "model", "evidence_authority": "proposed_unapproved",
		"scenarios": []any{scen(fPlain, "pass", nil)}}, fPlain)
	if !slices.Contains(sum.ModelEvidenceFiles, fPlain) || !sum.MatchedScenarios[0].ModelEvidence || sum.OverallStatus == "fresh" {
		t.Fatalf("inherited markers lost: %+v", sum)
	}
	// Row class model_proved + unknown authority.
	sum = evalFormal(t, map[string]any{"scenarios": []any{
		scen(fPlain, "pass", map[string]any{"evidence_class": "model_proved", "evidence_authority": "bogus"}),
	}}, fPlain)
	if !slices.Contains(sum.ModelEvidenceFiles, fPlain) || !sum.MatchedScenarios[0].ModelEvidence || sum.OverallStatus == "fresh" {
		t.Fatalf("model_proved class with unknown authority lost its flag: %+v", sum)
	}
}

func TestFormalRowForDeletedScenarioIsIgnored(t *testing.T) {
	// A passing row for a deleted file next to a normal fresh scenario: stays
	// fresh, exactly as on origin/main, with a non-blocking note.
	sum := evalFormal(t, map[string]any{"scenarios": []any{
		scen("spec/features/billing-core/_tests/deleted.md", "pass", nil),
		scen(fPlain, "pass", nil),
	}}, fPlain)
	if sum.OverallStatus != "fresh" || len(sum.StalenessReasons) != 0 || len(sum.IgnoredReportRows) != 1 {
		t.Fatalf("deleted-file row must not change the verdict: %+v", sum)
	}
	md := FormatReviewPacketMarkdown(&ReviewPacket{Node: &IntelligenceNode{}, Rehearse: sum})
	if !strings.Contains(md, "Ignored report rows") {
		t.Fatalf("note missing:\n%s", md)
	}
}

func evalRoot(t *testing.T, rootArg, root, discovered string, rows []any) ReviewRehearseSummary {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"git_sha": formalHead, "git_dirty": false, "scenarios": rows})
	abs := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	if err := os.WriteFile(abs, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	sum, _ := evalFormalDisk(rootArg, formalHead, formalHead, false,
		[]discoveredScenario{{File: discovered, Verifies: []string{"billing-core#ac:x"}}}, nil, []string{"billing-core"}, nil, nil)
	return sum
}

func TestFormalRelativeRootResolvesAbsoluteModelRows(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	touchScenario(t, root, fPlain)
	t.Chdir(root)
	rows := []any{
		scen(filepath.Join(root, fPlain), "pass", map[string]any{"formal": "model", "evidence_class": "model_proved"}),
		scen(fPlain, "pass", nil),
	}
	for _, arg := range []string{".", root} {
		sum := evalRoot(t, arg, root, fPlain, rows)
		if sum.OverallStatus == "fresh" || !slices.Contains(sum.ModelEvidenceFiles, fPlain) {
			t.Fatalf("root %q: absolute model row dropped: %+v", arg, sum)
		}
	}
}

func TestFormalDotDotAfterSymlinkIsAppliedByTheOS(t *testing.T) {
	root := t.TempDir()
	const scn = "rehearse/sub/s.md"
	touchScenario(t, root, scn)
	if err := os.MkdirAll(filepath.Join(root, "rehearse/sub/inner"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("rehearse/sub/inner", filepath.Join(root, "alias")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// alias/../s.md is rehearse/sub/s.md on disk, though cleaning gives <root>/s.md (absent).
	sum := evalRoot(t, root, root, scn, []any{
		scen("alias/../s.md", "pass", map[string]any{"formal": "model", "evidence_class": "model_proved"}),
		scen(scn, "pass", nil),
	})
	if sum.OverallStatus == "fresh" || !slices.Contains(sum.ModelEvidenceFiles, scn) {
		t.Fatalf("alias/../ bypassed the model-file rule: %+v", sum)
	}
}

func TestFormalUnmatchedModelRowFailsClosed(t *testing.T) {
	root := t.TempDir()
	touchScenario(t, root, fPlain)
	modelRow := scen(".aliases/s.md", "pass", map[string]any{"formal": "model", "evidence_class": "model_proved"})
	rows := []any{scen(fPlain, "pass", nil), modelRow}
	sum := evalRoot(t, root, root, fPlain, rows)
	if sum.OverallStatus != "inconclusive" || !strings.Contains(strings.Join(sum.StalenessReasons, ","), "model_row_matches_no_discovered_scenario") {
		t.Fatalf("absent model row must fail closed: %+v", sum)
	}
	// Creating the alias afterwards must not turn the packet fresh either.
	if err := os.MkdirAll(filepath.Join(root, ".aliases"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../"+fPlain, filepath.Join(root, ".aliases/s.md")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	sum = evalRoot(t, root, root, fPlain, rows)
	if sum.OverallStatus == "fresh" || !slices.Contains(sum.ModelEvidenceFiles, fPlain) {
		t.Fatalf("alias created later: %+v", sum)
	}
	// An ordinary unmatched row is still ignored.
	sum = evalRoot(t, root, root, fPlain, []any{scen(fPlain, "pass", nil), scen("gone.md", "pass", nil)})
	if sum.OverallStatus != "fresh" {
		t.Fatalf("ordinary unmatched row must be ignored: %+v", sum)
	}
	// A model row resolving to a real file that was not discovered fails closed.
	touchScenario(t, root, "other/not-discovered.md")
	sum = evalRoot(t, root, root, fPlain, []any{scen(fPlain, "pass", nil),
		scen("other/not-discovered.md", "pass", map[string]any{"formal": "model"})})
	if sum.OverallStatus != "inconclusive" {
		t.Fatalf("model row for an undiscovered file: %+v", sum)
	}
}

func TestFormalProposedUnapprovedAloneIsNotModel(t *testing.T) {
	sum := evalFormal(t, map[string]any{"scenarios": []any{
		scen(fPlain, "pass", map[string]any{"evidence_class": "ai_inferred", "evidence_authority": "proposed_unapproved"}),
	}}, fPlain)
	if len(sum.ModelEvidenceFiles) != 0 || sum.MatchedScenarios[0].ModelEvidence || sum.OverallStatus != "inconclusive" {
		t.Fatalf("ordinary unapproved proposal mislabeled as model: %+v", sum)
	}
	// A model_evidence record marks model even with an otherwise ordinary class.
	sum = evalFormal(t, map[string]any{"scenarios": []any{
		scen(fPlain, "pass", map[string]any{"model_evidence": map[string]any{"provider": "lean"}}),
	}}, fPlain)
	if !slices.Contains(sum.ModelEvidenceFiles, fPlain) || sum.OverallStatus == "fresh" {
		t.Fatalf("model_evidence record not treated as model: %+v", sum)
	}
}

func TestFormalModelRecordFailNeverFailsCodeVerdict(t *testing.T) {
	root := t.TempDir()
	touchScenario(t, root, fModel)
	touchScenario(t, root, fPlain)
	rows := []any{
		scen(fModel, "fail", map[string]any{"model_evidence": map[string]any{"provider": "lean"}}),
		scen(fPlain, "pass", nil),
	}
	raw, _ := json.Marshal(map[string]any{"git_sha": formalHead, "git_dirty": false, "scenarios": rows})
	abs := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	if err := os.WriteFile(abs, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	disc := []discoveredScenario{{File: fModel, Verifies: []string{"billing-core#ac:x"}}, {File: fPlain, Verifies: []string{"billing-core#ac:x"}}}
	sum, _ := evalFormalDisk(root, formalHead, formalHead, false, disc, nil, []string{"billing-core"}, nil, nil)
	if sum.OverallStatus != "fresh" {
		t.Fatalf("model_evidence fail must not fail the code verdict: %+v", sum)
	}
	if !slices.Contains(sum.ModelEvidenceFiles, fModel) {
		t.Fatalf("model file not listed: %+v", sum)
	}
}

func TestFormalDuplicateFailThenPassIsFailing(t *testing.T) {
	rows := []any{scen(fPlain, "fail", nil), scen(fPlain, "pass", nil)}
	if sum := evalFormal(t, map[string]any{"scenarios": rows}, fPlain); sum.OverallStatus != "failing" {
		t.Fatalf("fail then pass must be failing on the formal path: %+v", sum)
	}
}

func TestFormalUnmatchedModelRowWithNoMatchedScenarioIsInconclusive(t *testing.T) {
	root := t.TempDir()
	touchScenario(t, root, fPlain)
	// No impacted slug: nothing matches, yet a model row points nowhere.
	raw, _ := json.Marshal(map[string]any{"git_sha": formalHead, "git_dirty": false, "scenarios": []any{
		scen("gone.md", "pass", map[string]any{"formal": "model"}),
	}})
	abs := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	if err := os.WriteFile(abs, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	sum, _ := evalFormalDisk(root, formalHead, formalHead, false,
		[]discoveredScenario{{File: fPlain}}, nil, []string{"nothing-matches"}, nil, nil)
	if sum.OverallStatus != "inconclusive" {
		t.Fatalf("want inconclusive before the early missing return: %+v", sum)
	}
}

func TestFormalReportLevelModelEvidenceRecordNeverFresh(t *testing.T) {
	sum := evalFormal(t, map[string]any{"model_evidence": map[string]any{"provider": "lean"},
		"scenarios": []any{scen(fPlain, "pass", nil)}}, fPlain)
	if sum.OverallStatus == "fresh" || !slices.Contains(sum.ModelEvidenceFiles, fPlain) {
		t.Fatalf("report-level model_evidence laundered into a code pass: %+v", sum)
	}
}

func TestFormalMalformedFormalMarkerNeverDroppedByDuplicates(t *testing.T) {
	bad := scen(fPlain, "pass", map[string]any{"formal": "Model"})
	ok := scen(fPlain, "pass", nil)
	for _, rows := range [][]any{{bad, ok}, {ok, bad}} {
		sum := evalFormal(t, map[string]any{"scenarios": rows}, fPlain)
		if sum.OverallStatus == "fresh" {
			t.Fatalf("duplicate reduction erased a malformed formal marker: %+v", sum)
		}
	}
	// All-ordinary duplicates are not reduced either.
	if sum := evalFormal(t, map[string]any{"scenarios": []any{scen(fPlain, "fail", nil), ok}}, fPlain); sum.OverallStatus != "failing" {
		t.Fatalf("ordinary duplicates: %+v", sum)
	}
}

func TestFormalUnresolvedRowWithMalformedMarkerFailsClosed(t *testing.T) {
	for _, extra := range []map[string]any{
		{"formal": "Model"},
		{"formal": "conformance"},
		{"model_evidence": map[string]any{"p": 1}},
		{"evidence_authority": "model_proved"},
	} {
		sum := evalFormal(t, map[string]any{"scenarios": []any{
			scen(fPlain, "pass", nil),
			scen("gone.md", "pass", extra),
		}}, fPlain)
		if sum.OverallStatus == "fresh" {
			t.Fatalf("%v: unresolved row with a formal marker was ignored: %+v", extra, sum)
		}
	}
}

// Rows are never reduced on the formal path: a failing code row survives a
// later passing row with the same case label, next to a model row.
func TestFormalRepeatedCaseKeepsFailingRow(t *testing.T) {
	const other = "spec/features/billing-core/_tests/other.md"
	sum := evalFormal(t, map[string]any{"scenarios": []any{
		scen(fPlain, "fail", map[string]any{"case": "When retrying"}),
		scen(fPlain, "pass", map[string]any{"case": "When retrying"}),
		scen(fPlain, "pass", map[string]any{"case": "When modelled", "formal": "model"}),
		scen(other, "pass", nil),
	}}, fPlain, other)
	if sum.OverallStatus != "failing" {
		t.Fatalf("want failing, got %s %+v", sum.OverallStatus, sum)
	}
}

// A conformance row recorded at another commit must not verify this one.
func TestFormalStaleConformanceCommitNeverFresh(t *testing.T) {
	row := func(commit string) map[string]any {
		return scen(fPlain, "pass", map[string]any{"formal": "conformance",
			"conformance_evidence": map[string]any{"commit": commit}})
	}
	sum := evalFormal(t, map[string]any{"scenarios": []any{row("1111111111111111111111111111111111111111")}}, fPlain)
	if sum.OverallStatus != "inconclusive" || !strings.Contains(strings.Join(sum.StalenessReasons, ","), "conformance_commit_differs_from_report") {
		t.Fatalf("stale conformance commit: %+v", sum)
	}
	if sum := evalFormal(t, map[string]any{"scenarios": []any{row(formalHead)}}, fPlain); sum.OverallStatus != "fresh" {
		t.Fatalf("matching conformance commit must stay fresh: %+v", sum)
	}
	if sum := evalFormal(t, map[string]any{"scenarios": []any{row("")}}, fPlain); sum.OverallStatus != "fresh" {
		t.Fatalf("absent commit must stay fresh: %+v", sum)
	}
}

// A failing row that cannot be placed inside the root is never ignored, e.g. a
// case alias of the root on a case-insensitive filesystem.
func TestFormalUnplacedFailingRowNeverFresh(t *testing.T) {
	for name, file := range map[string]string{
		"outside root": "/nonexistent-elsewhere/spec/s.md",
		"unresolvable": "spec/features/billing-core/_tests/gone.md",
	} {
		sum := evalFormal(t, map[string]any{"scenarios": []any{
			scen(fPlain, "pass", map[string]any{"formal": "conformance"}),
			scen(file, "fail", nil),
		}}, fPlain)
		if sum.OverallStatus != "inconclusive" || !strings.Contains(strings.Join(sum.StalenessReasons, ","), "failing_row_not_placed_in_repository") {
			t.Errorf("%s: %+v", name, sum)
		}
	}
	// A passing unplaced row stays ignored.
	if sum := evalFormal(t, map[string]any{"scenarios": []any{
		scen(fPlain, "pass", map[string]any{"formal": "conformance"}),
		scen("/elsewhere/s.md", "pass", nil)}}, fPlain); sum.OverallStatus != "fresh" {
		t.Fatalf("unplaced passing row must stay ignored: %+v", sum)
	}
}
