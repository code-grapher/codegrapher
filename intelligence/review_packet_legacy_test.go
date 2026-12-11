package intelligence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// legacyFunctionsSHA256 pins the text of the verbatim copies in
// review_packet_legacy.go (from origin/main 2b89039d6a643fde23aed066619f5c7d69d1f61d,
// renamed with a Legacy suffix and gofmt'ed). Change it only by re-copying from main.
const legacyFunctionsSHA256 = "f623ca17f03ffc66a711e045103644aed09f1ab7acb6a215e172e042065d1825"

func TestLegacyFunctionsUnchanged(t *testing.T) {
	raw, err := os.ReadFile("review_packet_legacy.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	i := strings.Index(body, "func evaluateRehearseStatusLegacy(")
	if i < 0 {
		t.Fatal("legacy evaluator missing")
	}
	sum := sha256.Sum256([]byte(body[i:]))
	if got := hex.EncodeToString(sum[:]); got != legacyFunctionsSHA256 {
		t.Fatalf("legacy functions changed (copy of origin/main 2b89039d); got %s", got)
	}
}

func TestReportIsFormalAware(t *testing.T) {
	cases := map[string]struct {
		report string
		want   bool
	}{
		"plain":                 {`{"scenarios":[{"file":"a.md","status":"pass"}]}`, false},
		"verification evidence": {`{"evidence_class":"verification_evidence","evidence_authority":"deterministically_verified","scenarios":[{"file":"a.md","status":"pass"}]}`, false},
		"unknown class":         {`{"scenarios":[{"file":"a.md","status":"pass","evidence_class":"quantum_proved"}]}`, false},
		"case labels":           {`{"scenarios":[{"file":"a.md","status":"pass","case":"x"}]}`, false},
		"report formal Model":   {`{"formal":"Model","scenarios":[]}`, true},
		"row formal conf":       {`{"scenarios":[{"file":"a.md","status":"pass","formal":"conformance"}]}`, true},
		"row formal Model":      {`{"scenarios":[{"file":"a.md","status":"pass","formal":"Model"}]}`, true},
		"row model_evidence":    {`{"scenarios":[{"file":"a.md","status":"pass","model_evidence":{"provider":"lean"}}]}`, true},
		"null model_evidence":   {`{"scenarios":[{"file":"a.md","status":"pass","model_evidence":null}]}`, false},
		"report model_proved":   {`{"evidence_class":"model_proved","scenarios":[]}`, true},
		"row authority":         {`{"scenarios":[{"file":"a.md","status":"pass","evidence_authority":"model_proved"}]}`, true},
		"invalid json":          {`{`, false},
	}
	for name, tc := range cases {
		root := t.TempDir()
		abs := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
		_ = os.MkdirAll(filepath.Dir(abs), 0o755)
		_ = os.WriteFile(abs, []byte(tc.report), 0o644)
		if got := reportIsFormalAware(root); got != tc.want {
			t.Errorf("%s: reportIsFormalAware=%v want %v", name, got, tc.want)
		}
	}
	if reportIsFormalAware(t.TempDir()) {
		t.Error("missing report must be legacy")
	}
}

// Ordinary reports (no formal evidence) must give exactly origin/main's result
// through the new entry point, including its unapproved list.
func TestOrdinaryReportsMatchLegacyEvaluator(t *testing.T) {
	const s1 = "spec/features/billing-core/_tests/s1.md"
	const s2 = "spec/features/billing-core/_tests/s2.md"
	row := func(file, status string, extra map[string]any) map[string]any {
		m := map[string]any{"file": file, "status": status}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	type tc struct {
		rows    []any
		want    string // expected overall status (also pins main's behaviour)
		symlink bool
	}
	cases := map[string]tc{
		"alias row keeps s1 unrun (string match)": {rows: []any{row(".aliases/s.md", "pass", nil), row(s2, "pass", nil)}, want: "inconclusive", symlink: true},
		"case labels, fail then pass":             {rows: []any{row(s1, "fail", map[string]any{"case": "first"}), row(s1, "pass", map[string]any{"case": "second"}), row(s2, "pass", nil)}, want: "fresh"},
		"unknown class on main":                   {rows: []any{row(s1, "pass", map[string]any{"evidence_class": "quantum_proved"}), row(s2, "pass", nil)}, want: "fresh"},
		"dup fail then pass":                      {rows: []any{row(s1, "fail", nil), row(s1, "pass", nil), row(s2, "pass", nil)}, want: "fresh"},
		"dup pass then fail":                      {rows: []any{row(s1, "pass", nil), row(s1, "fail", nil), row(s2, "pass", nil)}, want: "failing"},
		"deleted-file row ignored":                {rows: []any{row("gone.md", "pass", nil), row(s1, "pass", nil), row(s2, "pass", nil)}, want: "fresh"},
		"dot-slash spelling is a different key":   {rows: []any{row("./"+s1, "pass", nil), row(s2, "pass", nil)}, want: "inconclusive"},
		"ai_inferred scenario":                    {rows: []any{row(s1, "pass", map[string]any{"evidence_class": "ai_inferred"}), row(s2, "pass", nil)}, want: "inconclusive"},
		"not-run":                                 {rows: []any{row(s1, "not-run", nil), row(s2, "pass", nil)}, want: "inconclusive"},
		"verification evidence pair":              {rows: []any{row(s1, "pass", map[string]any{"evidence_class": "verification_evidence", "evidence_authority": "deterministically_verified"}), row(s2, "pass", nil)}, want: "fresh"},
	}
	for name, c := range cases {
		root := t.TempDir()
		for _, f := range []string{s1, s2} {
			abs := filepath.Join(root, filepath.FromSlash(f))
			_ = os.MkdirAll(filepath.Dir(abs), 0o755)
			_ = os.WriteFile(abs, []byte("scenario\n"), 0o644)
		}
		if c.symlink {
			_ = os.MkdirAll(filepath.Join(root, ".aliases"), 0o755)
			if err := os.Symlink("../"+s1, filepath.Join(root, ".aliases/s.md")); err != nil {
				t.Logf("%s: symlinks unavailable, skipping", name)
				continue
			}
		}
		raw, _ := json.Marshal(map[string]any{"git_sha": formalHead, "git_dirty": false, "scenarios": c.rows})
		rep := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
		_ = os.MkdirAll(filepath.Dir(rep), 0o755)
		_ = os.WriteFile(rep, raw, 0o644)
		disc := []discoveredScenario{{File: s1, Verifies: []string{"billing-core#ac:x"}}, {File: s2, Verifies: []string{"billing-core#ac:x"}}}
		args := func() (string, string, string, bool, []discoveredScenario, []ChangedFileDiff, []string, []string, []string) {
			return root, formalHead, formalHead, false, disc, nil, []string{"billing-core"}, nil, nil
		}
		if reportIsFormalAware(root) {
			t.Fatalf("%s: ordinary report classified formal-aware", name)
		}
		gotSum, gotUn := evaluateRehearseStatusEntry(args())
		wantSum, wantUn := evaluateRehearseStatusLegacy(args())
		if !reflect.DeepEqual(gotSum, wantSum) || !reflect.DeepEqual(gotUn, wantUn) {
			t.Errorf("%s: entry != legacy\nentry : %+v\nlegacy: %+v", name, gotSum, wantSum)
		}
		if wantSum.OverallStatus != c.want {
			t.Errorf("%s: legacy verdict %q, expected %q (origin/main behaviour)", name, wantSum.OverallStatus, c.want)
		}
	}
}
