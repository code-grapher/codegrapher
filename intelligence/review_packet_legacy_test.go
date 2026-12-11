package intelligence

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// legacyFunctionsSHA256 pins the text of the verbatim copies in
// review_packet_legacy.go (from origin/main 2b89039d6a643fde23aed066619f5c7d69d1f61d,
// renamed with a Legacy suffix and gofmt'ed). Change it only by re-copying from main.
const legacyFunctionsSHA256 = "c8d7adf79bf77a965a32f2e9d2aa14d9d415b5331dd58da5ada67c29713d4ea7"

func TestLegacyFunctionsUnchanged(t *testing.T) {
	raw, err := os.ReadFile("review_packet_legacy.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	i := strings.Index(body, "\ntype rehearseLatestReport struct {")
	if i < 0 {
		t.Fatal("legacy section missing")
	}
	sum := sha256.Sum256([]byte(body[i+1:]))
	if got := hex.EncodeToString(sum[:]); got != legacyFunctionsSHA256 {
		t.Fatalf("legacy functions changed (copy of origin/main 2b89039d); got %s", got)
	}
}

func TestReportIsFormalAware(t *testing.T) {
	cases := map[string]struct {
		report string
		want   bool
	}{
		"plain":                     {`{"scenarios":[{"file":"a.md","status":"pass"}]}`, false},
		"verification evidence":     {`{"evidence_class":"verification_evidence","evidence_authority":"deterministically_verified","scenarios":[{"file":"a.md","status":"pass"}]}`, false},
		"unknown class":             {`{"scenarios":[{"file":"a.md","status":"pass","evidence_class":"quantum_proved"}]}`, false},
		"case labels":               {`{"scenarios":[{"file":"a.md","status":"pass","case":"x"}]}`, false},
		"report formal Model":       {`{"formal":"Model","scenarios":[]}`, true},
		"row formal conf":           {`{"scenarios":[{"file":"a.md","status":"pass","formal":"conformance"}]}`, true},
		"row formal Model":          {`{"scenarios":[{"file":"a.md","status":"pass","formal":"Model"}]}`, true},
		"row model_evidence":        {`{"scenarios":[{"file":"a.md","status":"pass","model_evidence":{"provider":"lean"}}]}`, true},
		"null model_evidence":       {`{"scenarios":[{"file":"a.md","status":"pass","model_evidence":null}]}`, false},
		"report model_proved":       {`{"evidence_class":"model_proved","scenarios":[]}`, true},
		"row authority":             {`{"scenarios":[{"file":"a.md","status":"pass","evidence_authority":"model_proved"}]}`, true},
		"invalid json":              {`{`, false},
		"report formal bool":        {`{"formal":true,"scenarios":[]}`, true},
		"row formal number":         {`{"scenarios":[{"file":"a.md","status":"pass","formal":1}]}`, true},
		"formal null":               {`{"formal":null,"scenarios":[{"file":"a.md","status":"pass","formal":null}]}`, false},
		"typed error elsewhere":     {`{"formal":true,"scenarios":[{"file":"a.md","status":"pass","case":1,"evidence_class":"model_proved"}]}`, true},
		"report model_evidence":     {`{"model_evidence":{"p":1},"scenarios":[]}`, true},
		"huge number record":        {`{"model_evidence":{"score":1e1000},"scenarios":[{"file":"a.md","status":"pass"}]}`, true},
		"huge number elsewhere":     {`{"scenarios":[{"file":"a.md","status":"pass","n":1e1000}]}`, false},
		"upper-case FORMAL":         {`{"scenarios":[{"file":"a.md","status":"pass","FORMAL":"model"}]}`, true},
		"mixed-case Model_Evidence": {`{"scenarios":[{"file":"a.md","status":"pass","Model_Evidence":{"p":1}}]}`, true},
		"case-only duplicate keys":  {`{"scenarios":[{"file":"a.md","status":"pass","formal":"","Formal":""}]}`, true},
		"upper-case SCENARIOS":      {`{"SCENARIOS":[{"file":"a.md","status":"pass","formal":"model"}]}`, true},
		"exact duplicate formal":    {`{"scenarios":[{"file":"a.md","status":"pass","formal":"model","formal":""}]}`, true},
		"report-level duplicate":    {`{"git_sha":"a","GIT_SHA":"b","scenarios":[]}`, true},
		"duplicate after nesting":   {`{"scenarios":[{"file":"a.md","n":{"x":[1,{"y":2}]},"status":"pass","Status":"fail"}]}`, true},
		"nested duplicate ignored":  {`{"scenarios":[{"file":"a.md","status":"pass","n":{"x":1,"X":2}}],"other":{"k":1,"K":2}}`, false},
		"non-object rows":           {`{"scenarios":[1,[2,{"a":1,"A":2}],"s",{"file":"a.md"}]}`, false},
		"unicode long-s duplicate":  {`{"scenarios":[{"file":"a.md","status":"pass","evidence_class":"model_proved","evidence_cla\u017fs":""}]}`, true},
		"empty formal":              {`{"scenarios":[{"file":"a.md","status":"pass","formal":""}]}`, false},
		"top-level array":           {`[]`, false},
		"trailing garbage":          {`{"scenarios":[]} x`, false},
	}
	for name, tc := range cases {
		root := t.TempDir()
		abs := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
		_ = os.MkdirAll(filepath.Dir(abs), 0o755)
		_ = os.WriteFile(abs, []byte(tc.report), 0o644)
		if got := reportIsFormalAwareDisk(root); got != tc.want {
			t.Errorf("%s: reportIsFormalAware=%v want %v", name, got, tc.want)
		}
	}
	if reportIsFormalAwareDisk(t.TempDir()) {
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
		"numeric case label (main ignores case)":  {rows: []any{row(s1, "pass", map[string]any{"case": 1}), row(s2, "pass", nil)}, want: "fresh"},
		"empty formal string (no dispatch)":       {rows: []any{row(s1, "fail", map[string]any{"case": "first", "formal": ""}), row(s1, "pass", map[string]any{"case": "second"}), row(s2, "pass", nil)}, want: "fresh"},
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
		if reportIsFormalAwareDisk(root) {
			t.Fatalf("%s: ordinary report classified formal-aware", name)
		}
		gotSum, gotUn := evalEntryDisk(args())
		wantSum, wantUn := evalLegacyDisk(args())
		if !reflect.DeepEqual(gotSum, wantSum) || !reflect.DeepEqual(gotUn, wantUn) {
			t.Errorf("%s: entry != legacy\nentry : %+v\nlegacy: %+v", name, gotSum, wantSum)
		}
		if wantSum.OverallStatus != c.want {
			t.Errorf("%s: legacy verdict %q, expected %q (origin/main behaviour)", name, wantSum.OverallStatus, c.want)
		}
	}
}

// Disk-reading adapters: production reads latest.json exactly once per request
// and passes the bytes down; tests that write a report to a temp root use these.
func reportIsFormalAwareDisk(root string) bool {
	data, err := readRehearseReport(root)
	return reportBytesFormalAware(data, err)
}

func evalFormalDisk(root, head, cur string, dirty bool, d []discoveredScenario, c []ChangedFileDiff, sl, ac, fl []string) (ReviewRehearseSummary, []string) {
	data, err := readRehearseReport(root)
	return evaluateRehearseStatus(root, data, err, head, cur, dirty, d, c, sl, ac, fl)
}

func evalLegacyDisk(root, head, cur string, dirty bool, d []discoveredScenario, c []ChangedFileDiff, sl, ac, fl []string) (ReviewRehearseSummary, []string) {
	data, err := readRehearseReport(root)
	return evaluateRehearseStatusLegacy(root, data, err, head, cur, dirty, d, c, sl, ac, fl)
}

func evalEntryDisk(root, head, cur string, dirty bool, d []discoveredScenario, c []ChangedFileDiff, sl, ac, fl []string) (ReviewRehearseSummary, []string) {
	data, err := readRehearseReport(root)
	return evaluateRehearseStatusEntry(root, data, err, head, cur, dirty, d, c, sl, ac, fl)
}

// Dispatch, cache choice and evaluation use one read of latest.json: the bytes
// handed to the entry point decide, never a second look at the disk.
func TestEntryUsesGivenBytesNotTheDisk(t *testing.T) {
	const s = "spec/features/billing-core/_tests/s.md"
	root := t.TempDir()
	abs := filepath.Join(root, filepath.FromSlash(s))
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	_ = os.WriteFile(abs, []byte("scenario\n"), 0o644)
	ordinary, _ := json.Marshal(map[string]any{"git_sha": formalHead, "git_dirty": false,
		"scenarios": []any{map[string]any{"file": s, "status": "pass"}}})
	swapped, _ := json.Marshal(map[string]any{"git_sha": formalHead, "git_dirty": false,
		"scenarios": []any{map[string]any{"file": s, "status": "pass", "formal": "model"}}})
	rep := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
	_ = os.MkdirAll(filepath.Dir(rep), 0o755)
	// The disk already holds the swapped (model) report; the request read the ordinary one.
	_ = os.WriteFile(rep, swapped, 0o644)
	disc := []discoveredScenario{{File: s, Verifies: []string{"billing-core#ac:x"}}}
	if reportBytesFormalAware(ordinary, nil) {
		t.Fatal("ordinary bytes classified formal-aware")
	}
	sum, _ := evaluateRehearseStatusEntry(root, ordinary, nil, formalHead, formalHead, false, disc, nil, []string{"billing-core"}, nil, nil)
	if sum.OverallStatus != "fresh" {
		t.Fatalf("entry re-read the disk instead of using the request's bytes: %+v", sum)
	}
	sum, _ = evaluateRehearseStatusEntry(root, swapped, nil, formalHead, formalHead, false, disc, nil, []string{"billing-core"}, nil, nil)
	if sum.OverallStatus == "fresh" {
		t.Fatalf("model bytes counted as code: %+v", sum)
	}
}

// Decode diagnostics on the legacy path are origin/main's, byte for byte: the
// report structs keep main's type names.
func TestLegacyDiagnosticsMatchMain(t *testing.T) {
	const s = "spec/features/billing-core/_tests/s.md"
	root := t.TempDir()
	abs := filepath.Join(root, filepath.FromSlash(s))
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	_ = os.WriteFile(abs, []byte("scenario\n"), 0o644)
	rep := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
	_ = os.MkdirAll(filepath.Dir(rep), 0o755)
	_ = os.WriteFile(rep, []byte(`{"git_sha":"x","scenarios":[{"file":"s.md","status":1}]}`), 0o644)
	sum, _ := evalEntryDisk(root, formalHead, formalHead, false, []discoveredScenario{{File: s}}, nil, []string{"billing-core"}, nil, nil)
	// origin/main's own struct shapes (same names), decoded independently.
	type rehearseScenarioReport struct {
		File              string   `json:"file"`
		Status            string   `json:"status"`
		Verifies          []string `json:"verifies"`
		EvidenceClass     string   `json:"evidence_class,omitempty"`
		EvidenceAuthority string   `json:"evidence_authority,omitempty"`
	}
	type rehearseLatestReport struct {
		GitSHA            string                   `json:"git_sha"`
		GitDirty          bool                     `json:"git_dirty"`
		EvidenceClass     string                   `json:"evidence_class,omitempty"`
		EvidenceAuthority string                   `json:"evidence_authority,omitempty"`
		StartedAt         string                   `json:"started_at"`
		Scenarios         []rehearseScenarioReport `json:"scenarios"`
	}
	var probe rehearseLatestReport
	uerr := json.Unmarshal([]byte(`{"git_sha":"x","scenarios":[{"file":"s.md","status":1}]}`), &probe)
	want := "invalid_report_json (" + uerr.Error() + ")"
	if len(sum.StalenessReasons) == 0 || sum.StalenessReasons[0] != want {
		t.Fatalf("diagnostic differs from origin/main:\n got %v\nwant %s", sum.StalenessReasons, want)
	}
}

// Duplicate keys (compared case-insensitively, as Go's decoder does) in the
// report or a row fail closed. This deliberately differs from origin/main for
// hand-edited reports: the decoder keeps the last spelling, which can erase a
// model marker and turn a model pass into code verification.
func TestDuplicateKeysNeverFresh(t *testing.T) {
	const f = "spec/features/billing-core/_tests/plain.md"
	for name, row := range map[string]string{
		"model then empty":       `"formal":"model","formal":""`,
		"model then upper empty": `"formal":"model","FORMAL":""`,
		"two empty spellings":    `"formal":"","Formal":""`,
		"class then empty":       `"evidence_class":"model_proved","Evidence_Class":""`,
		"long s spelling":        `"evidence_class":"model_proved","evidence_cla\u017fs":""`,
	} {
		root := t.TempDir()
		touchScenario(t, root, f)
		body := `{"git_sha":"` + formalHead + `","git_dirty":false,"scenarios":[{"file":"` + f + `","status":"pass",` + row + `}]}`
		abs := filepath.Join(root, filepath.FromSlash(defaultReviewPacketReportPath))
		_ = os.MkdirAll(filepath.Dir(abs), 0o755)
		_ = os.WriteFile(abs, []byte(body), 0o644)
		data, err := readRehearseReport(root)
		sum, _ := evaluateRehearseStatusEntry(root, data, err, formalHead, formalHead, false,
			formalScenarios(f), nil, []string{"billing-core"}, nil, nil)
		if sum.OverallStatus == "fresh" || !strings.Contains(strings.Join(sum.StalenessReasons, ","), "duplicate_report_keys") {
			t.Errorf("%s: want inconclusive duplicate_report_keys, got %+v", name, sum)
		}
	}
}

// The captured-bytes hash helper keeps main's dependency format exactly.
func TestCapturedDependencyHashMatchesDiskRead(t *testing.T) {
	root := t.TempDir()
	rel := "x/report.json"
	abs := filepath.Join(root, filepath.FromSlash(rel))
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	c := &Compiler{projectRoot: root}
	sumOf := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	data := []byte(`{"a":1}`)
	cases := map[string]struct {
		write bool
		store string
	}{
		"disk only":        {true, ""},
		"store equal":      {true, sumOf(data)},
		"store differs":    {true, "oldhash"},
		"missing no store": {false, ""},
		"missing store":    {false, "oldhash"},
	}
	for name, tc := range cases {
		_ = os.Remove(abs)
		if tc.write {
			_ = os.WriteFile(abs, data, 0o644)
		}
		sh := map[string]string{rel: tc.store}
		wantH, wantS := c.fileContentHashAndStale(rel, sh)
		var cap *capturedDisk
		if tc.write {
			cap = &capturedDisk{data: data}
		} else {
			cap = &capturedDisk{err: fs.ErrNotExist}
		}
		gotH, gotS := c.fileContentHashAndStaleCaptured(rel, sh, cap)
		if gotH != wantH || gotS != wantS {
			t.Errorf("%s: captured (%q,%v) != disk (%q,%v)", name, gotH, gotS, wantH, wantS)
		}
	}
	// Captured bytes win over a later disk change; both store/stale semantics stay.
	_ = os.WriteFile(abs, []byte("changed"), 0o644)
	h, stale := c.fileContentHashAndStaleCaptured(rel, map[string]string{rel: "oldhash"}, &capturedDisk{data: data})
	if h != "disk:"+sumOf(data)+"|store:oldhash" || !stale {
		t.Errorf("captured bytes not used: %q %v", h, stale)
	}
	// An unreadable (non-missing) capture yields no disk component, as on main.
	if h, _ := c.fileContentHashAndStaleCaptured(rel, map[string]string{rel: "s"}, &capturedDisk{err: os.ErrPermission}); h != "s" {
		t.Errorf("unreadable capture: %q", h)
	}
}
