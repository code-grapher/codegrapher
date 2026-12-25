package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/indexer"
)

// writeFiles writes path → content below root.
func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// indexProject writes files to root and indexes them.
func indexProject(t *testing.T, root string, files map[string]string) {
	t.Helper()
	writeFiles(t, root, files)
	idx, _, err := indexer.Init(root, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
}

// goFuncs returns n functions named prefix0… whose bodies body builds.
func goFuncs(pkg, prefix string, n int, body func(i int) string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "package %s\n", pkg)
	for i := range n {
		fmt.Fprintf(&b, "\nfunc %s%d() { %s }\n", prefix, i, body(i))
	}
	return b.String()
}

// hubProject is one function with 105 production callers, 48 test callers and
// more than 600 affected symbols. A test file has the path that sorts first.
func hubProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod":     "module example.com/hub\n\ngo 1.24\n",
		"zz_hub.go":  "package hub\n\nfunc Hub() {}\n\nfunc Quiet() { Hub() }\n",
		"zz_use.go":  goFuncs("hub", "Direct", 104, func(int) string { return "Hub()" }),
		"a_test.go":  goFuncs("hub", "checkHub", 48, func(int) string { return "Hub()" }),
		"zz_far.go":  goFuncs("hub", "Far", 520, func(i int) string { return fmt.Sprintf("Direct%d()", i%104) }),
		"zz_few.go":  "package hub\n\nfunc Few() {}\n",
		"zz_few1.go": goFuncs("hub", "CallsFew", 3, func(int) string { return "Few()" }),
	}
	indexProject(t, root, files)
	return root
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()
	cmd := NewRootCmd()
	out, err := runCmd(t, cmd, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

type verbJSON struct {
	Callers, Callees, Affected []SymbolRef
	Total, Tests, Direct       int
	NodeCount                  int
	Truncated                  *bool
}

func runJSON(t *testing.T, args ...string) verbJSON {
	t.Helper()
	var r verbJSON
	if err := json.Unmarshal([]byte(mustRun(t, append(args, "--json")...)), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestBoundedAnswers(t *testing.T) {
	root := hubProject(t)
	resultLine := regexp.MustCompile(`(?m)^\S+:\d+ \S+ \S+$`)

	t.Run("AC cut-list-says-so", func(t *testing.T) {
		out := mustRun(t, "callers", "Hub", "-p", root)
		if n := len(resultLine.FindAllString(out, -1)); n != 20 {
			t.Errorf("%d results shown, want 20", n)
		}
		if strings.Contains(out, "_test.go") {
			t.Error("a test caller took the place of a production caller")
		}
		for _, want := range []string{"153", "48 of them in tests", "--limit 0"} {
			if !strings.Contains(out, want) {
				t.Errorf("answer does not say %q:\n%s", want, out)
			}
		}
		r := runJSON(t, "callers", "Hub", "-p", root)
		if r.Total != 153 || r.Tests != 48 || r.Truncated == nil || !*r.Truncated || len(r.Callers) != 20 {
			t.Errorf("JSON = %d shown, total %d, tests %d, truncated %v", len(r.Callers), r.Total, r.Tests, r.Truncated)
		}
		all := mustRun(t, "callers", "Hub", "-p", root, "--limit", "0")
		if n := len(resultLine.FindAllString(all, -1)); n != 153 {
			t.Errorf("--limit 0 shows %d results, want 153", n)
		}
	})

	t.Run("AC complete-list-says-so", func(t *testing.T) {
		r := runJSON(t, "callers", "Few", "-p", root)
		if r.Total != 3 || len(r.Callers) != 3 || r.Truncated == nil || *r.Truncated {
			t.Errorf("total %d, %d shown, truncated %v; want 3, 3, false", r.Total, len(r.Callers), r.Truncated)
		}
		if out := mustRun(t, "callers", "Few", "-p", root); strings.Contains(out, "--limit") {
			t.Errorf("a complete answer suggests more:\n%s", out)
		}
	})

	t.Run("AC tests-last", func(t *testing.T) {
		first := mustRun(t, "callers", "Hub", "-p", root, "--limit", "0")
		if second := mustRun(t, "callers", "Hub", "-p", root, "--limit", "0"); first != second {
			t.Error("two runs differ")
		}
		if strings.LastIndex(first, "zz_") > strings.Index(first, "a_test.go") {
			t.Error("a test caller comes before a production caller")
		}
	})

	t.Run("AC impact-fits", func(t *testing.T) {
		out := mustRun(t, "impact", "Hub", "-p", root)
		if len(out) > 4096 {
			t.Errorf("answer is %d bytes, want at most 4096", len(out))
		}
		for _, want := range []string{"674 affected symbols", "Direct callers: 153, 48 of them in tests", "Affected packages: 1", "  674 .", "--all"} {
			if !strings.Contains(out, want) {
				t.Errorf("answer does not say %q:\n%s", want, out)
			}
		}
		if n := len(resultLine.FindAllString(out, -1)); n != 20 {
			t.Errorf("%d direct callers shown, want 20", n)
		}
	})

	t.Run("AC impact-all", func(t *testing.T) {
		out := mustRun(t, "impact", "Hub", "-p", root, "--all")
		lines := resultLine.FindAllString(out, -1)
		slices.Sort(lines)
		if n := len(slices.Compact(lines)); n != 674 || n != len(resultLine.FindAllString(out, -1)) {
			t.Errorf("%d distinct results of %d, want 674 of 674", n, len(resultLine.FindAllString(out, -1)))
		}
	})

	t.Run("AC json-readers", func(t *testing.T) {
		out := mustRun(t, "impact", "Hub", "-p", root, "--json")
		var fields map[string]any
		if err := json.Unmarshal([]byte(out), &fields); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"symbol", "depth", "nodeCount", "edgeCount", "affected"} {
			if _, ok := fields[name]; !ok {
				t.Errorf("field %q is gone", name)
			}
		}
		if n := len(fields["affected"].([]any)); n != 674 || fields["nodeCount"] != 674.0 || fields["truncated"] != false {
			t.Errorf("%d affected symbols (nodeCount %v, truncated %v), want all 674", n, fields["nodeCount"], fields["truncated"])
		}
		r := runJSON(t, "impact", "Hub", "-p", root, "--limit", "5")
		if len(r.Affected) != 5 || r.Total != 674 || r.Direct != 153 || !*r.Truncated {
			t.Errorf("--limit 5: %d shown, total %d, direct %d, truncated %v", len(r.Affected), r.Total, r.Direct, *r.Truncated)
		}
	})

	t.Run("limit rule", func(t *testing.T) {
		for _, verb := range []string{"callers", "callees", "impact"} {
			if _, err := runCmd(t, NewRootCmd(), verb, "Hub", "-p", root, "--limit", "-1"); err == nil || !strings.Contains(err.Error(), "--limit") {
				t.Errorf("%s --limit -1: error = %v", verb, err)
			}
			if help := mustRun(t, verb, "--help"); !strings.Contains(help, "0 shows all") {
				t.Errorf("%s --help does not explain --limit 0", verb)
			}
		}
		if out := mustRun(t, "impact", "Hub", "-p", root, "--limit", "0"); len(resultLine.FindAllString(out, -1)) != 153 {
			t.Error("impact --limit 0 does not list all direct callers")
		}
	})
}

// A directory shared by neighbouring results is written once, and joining it
// with a line gives path:line.
func TestWriteRefsGroupsDirectories(t *testing.T) {
	var b strings.Builder
	writeRefs(&b, []SymbolRef{
		{Name: "A", Kind: "function", FilePath: "x/y/a.go", StartLine: 1},
		{Name: "B", Kind: "method", FilePath: "x/y/b.go", StartLine: 2},
		{Name: "C", Kind: "function", FilePath: "x/z/c.go", StartLine: 3},
		{Name: "D", Kind: "function", FilePath: "main.go", StartLine: 4},
	})
	want := "x/y/\n  a.go:1 function A\n  b.go:2 method B\nx/z/c.go:3 function C\nmain.go:4 function D\n"
	if b.String() != want {
		t.Errorf("got\n%swant\n%s", b.String(), want)
	}
}

// An exact name is looked up as such: the size of a search result page does not
// limit how many definitions an answer covers.
func TestAnswersCoverEveryDefinitionOfAName(t *testing.T) {
	const n = 70
	root := t.TempDir()
	files := map[string]string{"go.mod": "module example.com/dup\n\ngo 1.24\n"}
	for i := range n {
		files[fmt.Sprintf("p%02d/p.go", i)] = fmt.Sprintf("package p\n\nfunc Dup() { leaf() }\n\nfunc leaf() {}\n\nfunc Use%02d() { Dup() }\n", i)
	}
	indexProject(t, root, files)
	for verb, want := range map[string]int{"callers": n, "callees": n, "impact": 2 * n} {
		r := runJSON(t, verb, "Dup", "-p", root, "--limit", "0")
		if got := len(r.Callers) + len(r.Callees) + len(r.Affected); got != want || r.Total != want {
			t.Errorf("%s: %d results, total %d; want %d", verb, got, r.Total, want)
		}
	}
	if r := runJSON(t, "impact", "Dup", "-p", root); r.Total != 2*n || *r.Truncated {
		t.Errorf("impact: total %d, truncated %v; want %d, false", r.Total, *r.Truncated, 2*n)
	}
}
