package cli

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/internal/across"
)

const (
	coreMod = "module example.com/acme/core\n\ngo 1.24\n"
	coreSrc = "package core\n\ntype Client struct{}\n\nfunc (c *Client) Send() {}\n\nfunc New() *Client { return &Client{} }\n\nfunc Greet() { inner() }\n\nfunc inner() {}\n"
	appSrc  = "package app\n\nimport \"example.com/acme/core\"\n\nfunc Run() { core.Greet() }\n\nfunc Start() { Run() }\n\n" +
		"func Notify(c *core.Client) { c.Send() }\n\nfunc Guess() { c := core.New(); c.Send() }\n"
)

func requireCore(module, version string) string {
	return "module " + module + "\n\ngo 1.24\n\nrequire example.com/acme/core " + version + "\n"
}

// repo writes, commits and indexes a repository at dir.
func repo(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	writeFiles(t, dir, files)
	gitRun(t, dir, "init", "-q")
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-q", "-m", "x")
	indexProject(t, dir, nil)
	return dir
}

func reindex(t *testing.T, dir string) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(dir, ".codegraph")); err != nil {
		t.Fatal(err)
	}
	indexProject(t, dir, nil)
}

func coreRepo(t *testing.T, dir string) string {
	return repo(t, dir, map[string]string{"go.mod": coreMod, "core.go": coreSrc})
}

func appRepo(t *testing.T, dir string) string {
	return repo(t, dir, map[string]string{"go.mod": requireCore("example.com/acme/app", "v1.0.0"), "app.go": appSrc})
}

type acrossJSON struct {
	Callers, Callees, Affected []SymbolRef
	Total                      int
	Steps                      []PathStep
	across.Report
}

func runAcross(t *testing.T, args ...string) acrossJSON {
	t.Helper()
	var r acrossJSON
	out := mustRun(t, append(args, "--across-repos", "--json")...)
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return r
}

func refStrings(refs []SymbolRef) []string {
	out := make([]string, len(refs))
	for i, r := range refs {
		out[i] = fmt.Sprintf("%s:%s:%d:%s", r.Repo, r.FilePath, r.StartLine, r.Name)
	}
	slices.Sort(out)
	return out
}

func wantRefs(t *testing.T, got []SymbolRef, want ...string) {
	t.Helper()
	if g := refStrings(got); !slices.Equal(g, want) {
		t.Errorf("results = %q, want %q", g, want)
	}
}

func contains(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("answer does not say %q:\n%s", w, out)
		}
	}
}

// realTempDir returns a temporary directory without symlinks in its path,
// because answers name repositories by their real paths.
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// A path that leads through a symlink gives the same answer, with real paths.
func TestAcrossReposThroughSymlink(t *testing.T) {
	dir := realTempDir(t)
	coreRepo(t, filepath.Join(dir, "real", "core"))
	app := appRepo(t, filepath.Join(dir, "real", "app"))
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "real"), link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	core := filepath.Join(link, "core")
	wantRefs(t, runAcross(t, "callers", "Greet", "-p", core).Callers, "app:app.go:5:Run")
	contains(t, mustRun(t, "callers", "Greet", "-p", core, "--across-repos"), app)
}

func TestAcrossRepos(t *testing.T) {
	dir := realTempDir(t)
	core, app := coreRepo(t, filepath.Join(dir, "core")), appRepo(t, filepath.Join(dir, "app"))

	t.Run("AC caller-in-other-repo", func(t *testing.T) {
		r := runAcross(t, "callers", "Greet", "-p", core)
		wantRefs(t, r.Callers, "app:app.go:5:Run")
		contains(t, mustRun(t, "callers", "Greet", "-p", core, "--across-repos"), "In app:", "app.go:5 function Run", app)

		r = runAcross(t, "callers", "Send", "-p", core)
		wantRefs(t, r.Callers, "app:app.go:9:Notify")
		if n := r.UnlinkedCalls; n == nil || *n != 1 {
			t.Errorf("unlinked calls = %v, want the one in Guess", n)
		}
		wantRefs(t, runAcross(t, "impact", "inner", "-p", core).Affected,
			":core.go:11:inner", ":core.go:9:Greet", "app:app.go:5:Run")
	})

	t.Run("AC callee-in-other-repo", func(t *testing.T) {
		wantRefs(t, runAcross(t, "callees", "Run", "-p", app).Callees, "core:core.go:9:Greet")
		wantRefs(t, runAcross(t, "callees", "Notify", "-p", app).Callees, "core:core.go:3:Client", "core:core.go:5:Send")

		// A path may start here and end there, or the other way round.
		for from, args := range map[string][]string{app: {"Start", "inner"}, core: {"Start", "inner"}} {
			var steps []string
			for _, s := range runAcross(t, "path", args[0], args[1], "-p", from).Steps {
				steps = append(steps, s.Symbol.Name)
			}
			if want := []string{"Start", "Run", "Greet", "inner"}; !slices.Equal(steps, want) {
				t.Errorf("path from %s = %v, want %v", filepath.Base(from), steps, want)
			}
		}
		contains(t, mustRun(t, "path", "Start", "Greet", "-p", app, "--across-repos", "--source=inline"),
			"core: core.go:9", "func Greet() { inner() }")
	})

	t.Run("after a sync", func(t *testing.T) {
		writeFiles(t, app, map[string]string{"app.go": strings.Replace(appSrc, "func Run()", "\nfunc Run()", 1)})
		mustRun(t, "sync", app)
		wantRefs(t, runAcross(t, "callers", "Greet", "-p", core).Callers, "app:app.go:6:Run")
		writeFiles(t, app, map[string]string{"app.go": strings.Replace(appSrc, "core.Greet()", "", 1)})
		mustRun(t, "sync", app)
		wantRefs(t, runAcross(t, "callers", "Greet", "-p", core).Callers)
	})

	t.Run("declared elsewhere", func(t *testing.T) {
		writeFiles(t, app, map[string]string{"app.go": appSrc})
		mustRun(t, "sync", app)
		contains(t, mustRun(t, "callers", "Greet", "-p", app, "--across-repos"), "Greet is declared in "+core)
	})

	t.Run("AC without-the-flag", func(t *testing.T) {
		if err := os.WriteFile(goDB(t, app), []byte("not a database"), 0o644); err != nil {
			t.Fatal(err)
		}
		alone := realTempDir(t)
		coreRepo(t, filepath.Join(alone, "core"))
		for _, args := range [][]string{{"callers", "Greet"}, {"callees", "Greet"}, {"impact", "Greet"}} {
			beside := mustRun(t, append(args, "-p", core)...)
			if got := mustRun(t, append(args, "-p", filepath.Join(alone, "core"))...); got != beside {
				t.Errorf("%v changes with a neighbour:\n%s\n%s", args, got, beside)
			}
			lines := strings.Split(strings.TrimSpace(beside), "\n")
			if !strings.HasPrefix(lines[len(lines)-1], "--across-repos ") || strings.Count(beside, "--across-repos") != 1 {
				t.Errorf("%v does not end by naming the flag once:\n%s", args, beside)
			}
			if out := mustRun(t, append(args, "-p", core, "--json")...); strings.Contains(out, "repositories") {
				t.Errorf("%v: JSON changed:\n%s", args, out)
			}
		}
		contains(t, mustRun(t, "path", "Greet", "inner", "-p", core), "--across-repos")
		if out := mustRun(t, "callers", "inner", "-p", core); strings.Contains(out, "--across-repos") {
			t.Errorf("an unexported symbol names the flag:\n%s", out)
		}
	})
}

// sharedModules exercises every way a file can name another module's code.
var sharedModules = map[string]map[string]string{
	"base": {
		"go.mod":          "module example.com/x/base\n\ngo 1.24\n",
		"base.go":         "package base\n\ntype T struct{ E }\n\ntype E struct{}\n\nfunc (E) Promoted() {}\n\nfunc (t *T) Do() {}\n\ntype I interface{ Do() }\n\nfunc Make() *T { return nil }\n\nfunc Same() {}\n\nfunc Only() {}\n",
		"odd/pkg.go":      "package strange\n\nfunc Odd() {}\n",
		"sub/go.mod":      "module example.com/x/base/sub\n\ngo 1.24\n",
		"sub/deep/sub.go": "package deep\n\nfunc Same() {}\n\nfunc Deep() {}\n",
	},
	"other": {
		"go.mod":   "module example.com/x/other/v2\n\ngo 1.24\n",
		"other.go": "package other\n\ntype T struct{}\n\nfunc (T) Do() {}\n\nfunc Same() {}\n",
	},
	"user": {
		"go.mod": "module example.com/x/user\n\ngo 1.24\n\nrequire (\n\texample.com/x/base v0.1.0\n\texample.com/x/base/sub v0.1.0\n\texample.com/x/other/v2 v2.0.0\n)\n",
		"a.go": "package user\n\nimport (\n\tb \"example.com/x/base\"\n\t\"example.com/x/base/odd\"\n\t\"example.com/x/base/sub/deep\"\n\t\"example.com/x/other/v2\"\n)\n\n" +
			"type held struct{ t *b.T }\n\nfunc (h held) Field() { h.t.Do() }\n\nfunc Qualified() { b.Same(); strange.Odd(); deep.Deep() }\n\n" +
			"func Others() { other.Same() }\n\nfunc Declared(t *b.T, i b.I) { t.Do(); i.Do() }\n\nfunc Typed() { var t other.T; t.Do() }\n\n" +
			"func Literal() { t := &b.T{}; t.Do() }\n\nfunc Inferred() { t := b.Make(); t.Do() }\n\nfunc Embedded(t b.T) { t.Promoted() }\n\n" +
			"func Shadowed(b other.T) { b.Do() }\n\nfunc Result() *b.T { return nil }\n\nfunc Chain() { b.Make().Do() }\n",
		"local.go":  "package user\n\nfunc Only() {}\n\nfunc UsesLocal() { Only() }\n",
		"a_test.go": "package user\n\nimport \"example.com/x/base\"\n\nfunc checkBase() { base.Same() }\n",
	},
}

func TestAcrossReposAgreesWithSharedIndex(t *testing.T) {
	shared, apart := realTempDir(t), realTempDir(t)
	for name, files := range sharedModules {
		repo(t, filepath.Join(apart, name), files)
		writeFiles(t, filepath.Join(shared, name), files)
	}
	indexProject(t, shared, nil)

	declared := regexp.MustCompile(`(?m)^(?:func (?:\([^)]*\) )?|type )([A-Z]\w*)`)
	t.Run("AC same-as-shared-index", func(t *testing.T) {
		links := 0
		for name, files := range sharedModules {
			for file, src := range files {
				for _, m := range declared.FindAllStringSubmatch(src, -1) {
					if strings.HasSuffix(file, "_test.go") {
						continue
					}
					together := map[string]bool{}
					for _, r := range runJSON(t, "callers", m[1], "-p", shared, "--limit", "0").Callers {
						together[r.FilePath+" "+r.Name] = true
					}
					for _, r := range runAcross(t, "callers", m[1], "-p", filepath.Join(apart, name), "--limit", "0").Callers {
						links++
						if at := filepath.ToSlash(filepath.Join(firstNonEmpty(r.Repo, name), r.FilePath)) + " " + r.Name; !together[at] {
							t.Errorf("callers of %s: %s is not in the shared index, which has %v", m[1], at, slices.Collect(maps.Keys(together)))
						}
					}
				}
			}
		}
		if links == 0 {
			t.Error("no callers compared")
		}
		base, other := filepath.Join(apart, "base"), filepath.Join(apart, "other")
		wantRefs(t, runAcross(t, "callers", "Odd", "-p", base).Callers, "user:a.go:14:Qualified")
		wantRefs(t, runAcross(t, "callers", "Deep", "-p", base).Callers, "user:a.go:14:Qualified")
		wantRefs(t, runAcross(t, "callers", "Make", "-p", base).Callers, "user:a.go:24:Inferred", "user:a.go:32:Chain")
		do := runAcross(t, "callers", "Do", "-p", base)
		wantRefs(t, do.Callers, ":base.go:11:Do", "user:a.go:12:Field", "user:a.go:18:Declared", "user:a.go:22:Literal")
		if n := do.UnlinkedCalls; n == nil || *n != 2 {
			t.Errorf("unlinked calls = %v, want those in Inferred and Chain", n)
		}
		wantRefs(t, runAcross(t, "callers", "Do", "-p", other).Callers, "user:a.go:20:Typed", "user:a.go:28:Shadowed")
		promoted := runAcross(t, "callers", "Promoted", "-p", base)
		if n := promoted.UnlinkedCalls; len(promoted.Callers) != 0 || n == nil || *n != 1 {
			t.Errorf("Promoted: callers %v, unlinked %v; want none, 1", promoted.Callers, promoted.UnlinkedCalls)
		}
	})

	t.Run("AC same-name-elsewhere", func(t *testing.T) {
		wantRefs(t, runAcross(t, "callers", "Same", "-p", filepath.Join(apart, "other")).Callers, "user:a.go:16:Others")
		wantRefs(t, runAcross(t, "callers", "Only", "-p", filepath.Join(apart, "base")).Callers)
	})
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// filesBelow describes every file below dir, except those of the repository
// that is asked: path takes the lock of its own index.
func filesBelow(t *testing.T, dir, asked string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == asked {
			return filepath.SkipDir
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		fmt.Fprintln(&b, p, fi.Mode(), fi.ModTime().UnixNano())
		if fi.Mode().IsRegular() {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			fmt.Fprintf(&b, "%x\n", indexer.HashContent(data))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func goDB(t *testing.T, root string) string {
	t.Helper()
	dbs, _ := filepath.Glob(filepath.Join(root, ".codegraph", "codegraph-go-*.db"))
	if len(dbs) != 1 {
		t.Fatalf("%s: Go indexes = %v", root, dbs)
	}
	return dbs[0]
}

// interruptIndex leaves the index of root as a killed codegrapher index does.
func interruptIndex(t *testing.T, root string) {
	t.Helper()
	idx, err := indexer.Open(root, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if r := recover(); r != "interrupted" {
			t.Fatalf("the index was not interrupted: %v", r)
		}
		if err := idx.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	idx.IndexAll(indexer.Options{OnProgress: func(p indexer.IndexProgress) {
		if p.Phase == indexer.PhaseResolving {
			panic("interrupted")
		}
	}})
}

// An interrupted index can hold all files and still lack links.
func TestAcrossReposSkipsIncompleteIndex(t *testing.T) {
	dir := realTempDir(t)
	core, app := coreRepo(t, filepath.Join(dir, "core")), appRepo(t, filepath.Join(dir, "app"))
	interruptIndex(t, app)
	r := runAcross(t, "callers", "Greet", "-p", core)
	wantRefs(t, r.Callers)
	want := []across.Skipped{{Path: app, Reason: "its index is incomplete, because an update was interrupted", Fix: "codegrapher sync " + app}}
	if !slices.Equal(r.Skipped, want) {
		t.Errorf("skipped %+v, want %+v", r.Skipped, want)
	}
	mustRun(t, "sync", app)
	if r = runAcross(t, "callers", "Greet", "-p", core); len(r.Skipped) != 0 {
		t.Errorf("skipped %+v after the fix", r.Skipped)
	}
	wantRefs(t, r.Callers, "app:app.go:5:Run")
}

// leaveJournal turns a database into what a process killed in a transaction
// leaves: a read-only handle cannot undo it.
func leaveJournal(t *testing.T, db string) {
	t.Helper()
	conn, err := sql.Open("sqlite", "file:"+db)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetMaxOpenConns(1)
	files := map[string][]byte{}
	for _, stmt := range []string{
		"PRAGMA cache_size=1", "BEGIN", "UPDATE nodes SET name = 'Lost'",
		`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < 2000)
			INSERT INTO project_metadata (key, value, updated_at) SELECT 'k' || i, hex(zeroblob(200)), 0 FROM n`,
	} {
		if _, err := conn.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{db, db + "-journal"} {
		if files[name], err = os.ReadFile(name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		if err := os.WriteFile(name, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAcrossReposKilledWriter(t *testing.T) {
	dir := realTempDir(t)
	core, app := coreRepo(t, filepath.Join(dir, "core")), appRepo(t, filepath.Join(dir, "app"))
	leaveJournal(t, goDB(t, app))
	before := filesBelow(t, dir, core)
	r := runAcross(t, "callers", "Greet", "-p", core)
	if len(r.Skipped) != 1 || r.Skipped[0].Fix != "codegrapher sync "+app {
		t.Errorf("skipped %+v, want the advice to sync %s", r.Skipped, app)
	}
	if filesBelow(t, dir, core) != before {
		t.Error("a file of the neighbour changed")
	}
}

// An update of a neighbour, or of this repository, can start and end while an
// answer is being read.
func TestAcrossReposNoticesUpdateDuringRead(t *testing.T) {
	dir := realTempDir(t)
	core, app := coreRepo(t, filepath.Join(dir, "core")), appRepo(t, filepath.Join(dir, "app"))
	idx, err := indexer.OpenReadOnly(core, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	set, err := across.Open(idx, idx.Stores())
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	targets, err := findNodeMatches(idx.Stores(), "Greet")
	if err != nil {
		t.Fatal(err)
	}
	if refs := set.Callers(located(set, targets)); len(refs) != 1 {
		t.Fatalf("callers = %v", refs)
	}
	updated := `INSERT INTO project_metadata (key, value, updated_at) VALUES ('update_incomplete', '', 1)
		ON CONFLICT (key) DO UPDATE SET updated_at = updated_at + 1`
	rawExec(t, goDB(t, app), updated)
	if refs := set.Callers(located(set, targets)); len(refs) != 0 {
		t.Errorf("callers from two states of an index: %v", refs)
	}
	if skipped := set.Report(nil, 0).Skipped; len(skipped) != 1 || skipped[0].Path != app || skipped[0].Fix != "ask again" {
		t.Errorf("skipped %+v, want %s", skipped, app)
	}

	afterOpenAnswer = func(*indexer.Indexer) { rawExec(t, goDB(t, core), updated) }
	defer func() { afterOpenAnswer = nil }()
	var got struct {
		IndexWarning indexer.ReadWarning
		acrossJSON
	}
	if err := json.Unmarshal([]byte(mustRun(t, "callers", "Greet", "-p", core, "--across-repos", "--json")), &got); err != nil {
		t.Fatal(err)
	}
	if got.IndexWarning.State != indexer.ReadChanged {
		t.Errorf("warning %+v, want %q", got.IndexWarning, indexer.ReadChanged)
	}
	wantRefs(t, got.Callers, "app:app.go:5:Run")
}

func TestAcrossReposNeighborUntouched(t *testing.T) {
	dir := realTempDir(t)
	core := coreRepo(t, filepath.Join(dir, "core"))
	appRepo(t, filepath.Join(dir, "app"))
	bad := func(name string) string {
		return repo(t, filepath.Join(dir, name), map[string]string{
			"go.mod": requireCore("example.com/acme/"+name, "v1.0.0"),
			"x.go":   "package " + name + "\n\nimport \"example.com/acme/core\"\n\nfunc Use() { core.Greet() }\n",
		})
	}
	damaged, old, schema, busy, none, partial := bad("damaged"), bad("old"), bad("schema"), bad("busy"), bad("none"), bad("partial")
	unrelated := repo(t, filepath.Join(dir, "unrelated"), map[string]string{"go.mod": "module example.com/u\n", "u.go": "package u\n"})
	for _, root := range []string{damaged, unrelated} {
		if err := os.WriteFile(goDB(t, root), []byte("not a database"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rawExec(t, goDB(t, old), `UPDATE project_metadata SET value = '1' WHERE key = 'indexed_with_extraction_version'`)
	rawExec(t, goDB(t, schema), `DELETE FROM schema_versions WHERE version >= 10`)
	writeFiles(t, busy, map[string]string{".codegraph/codegraph.lock": fmt.Sprint(os.Getppid())})
	if err := os.RemoveAll(filepath.Join(none, ".codegraph")); err != nil {
		t.Fatal(err)
	}

	interruptIndex(t, partial)

	before := filesBelow(t, dir, core)
	fixes := map[string]string{
		damaged: "codegrapher init " + damaged, old: "codegrapher sync " + old, schema: "codegrapher sync " + schema,
		busy: "codegrapher unlock " + busy, none: "codegrapher init " + none, partial: "codegrapher sync " + partial,
	}
	t.Run("AC neighbor-untouched", func(t *testing.T) {
		for _, args := range [][]string{{"callers", "Greet"}, {"impact", "Greet"}, {"path", "Start", "Greet"}} {
			out := mustRun(t, append(args, "-p", core, "--across-repos")...)
			contains(t, out, "Run", "app.go:5")
			for root, fix := range fixes {
				if !regexp.MustCompile(`(?m)^Skipped ` + regexp.QuoteMeta(root) + `: .*` + regexp.QuoteMeta(fix)).MatchString(out) {
					t.Errorf("%v does not name %s and its fix:\n%s", args, filepath.Base(root), out)
				}
			}
			if strings.Contains(out, "unrelated") {
				t.Errorf("%v opened an index that cannot hold an answer:\n%s", args, out)
			}
		}
		if after := filesBelow(t, dir, core); after != before {
			t.Error("a file below the neighbours changed")
		}
	})
	t.Run("AC neighbor-untouched/callees", func(t *testing.T) {
		app := filepath.Join(dir, "app")
		if err := os.WriteFile(goDB(t, core), []byte("not a database"), 0o644); err != nil {
			t.Fatal(err)
		}
		before := filesBelow(t, dir, app)
		out := mustRun(t, "callees", "Run", "-p", app, "--across-repos")
		contains(t, out, "Skipped "+core, "codegrapher init "+core)
		if after := filesBelow(t, dir, app); after != before {
			t.Error("a file below the neighbours changed")
		}
	})
}

func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func TestAcrossReposStatesTheVersion(t *testing.T) {
	dir := realTempDir(t)
	core, app := coreRepo(t, filepath.Join(dir, "core")), appRepo(t, filepath.Join(dir, "app"))
	requirement := func() across.Requirement {
		t.Helper()
		for _, r := range runAcross(t, "callees", "Run", "-p", app).Repositories {
			if r.Name == "core" && len(r.Requires) == 1 {
				return r.Requires[0]
			}
		}
		t.Fatal("no requirement reported")
		return across.Requirement{}
	}
	if r := requirement(); r.Match != across.MatchUnknown {
		t.Errorf("without a tag: %+v, want unknown", r)
	}
	gitRun(t, core, "tag", "v1.0.0")
	if r := requirement(); r.Match != across.MatchSame {
		t.Errorf("at the tag: %+v, want same", r)
	}

	t.Run("AC version-differs", func(t *testing.T) {
		writeFiles(t, core, map[string]string{"more.go": "package core\n\nfunc More() {}\n"})
		gitRun(t, core, "add", "-A")
		gitRun(t, core, "commit", "-q", "-m", "more")
		contains(t, mustRun(t, "callees", "Run", "-p", app, "--across-repos"), "index is older than the files")
		reindex(t, core)
		head := gitOutput(t, core, "rev-parse", "HEAD")
		if r := requirement(); r.Match != across.MatchDifferent || r.Version != "v1.0.0" || r.Indexed != head {
			t.Errorf("after the tag: %+v, want v1.0.0 to differ from %s", r, head)
		}
		out := mustRun(t, "callees", "Run", "-p", app, "--across-repos")
		contains(t, out, "example.com/acme/core v1.0.0, not the indexed one", head[:9])
		if strings.Contains(out, "older") {
			t.Errorf("a fresh index is called stale:\n%s", out)
		}
	})
	for _, change := range []struct{ name, file, content string }{
		{"edited", "core.go", coreSrc + "\nfunc Extra() {}\n"},
		{"added", "new.go", "package core\n"},
	} {
		t.Run("stale "+change.name, func(t *testing.T) {
			reindex(t, core)
			writeFiles(t, core, map[string]string{change.file: change.content})
			contains(t, mustRun(t, "callees", "Run", "-p", app, "--across-repos"), "index is older than the files")
		})
	}
	t.Run("pseudo-version and replace", func(t *testing.T) {
		reindex(t, core)
		head := gitOutput(t, core, "rev-parse", "HEAD")
		for version, want := range map[string]string{
			"v0.0.0-20260101000000-" + head[:12]:                                      across.MatchSame,
			"v0.0.0-20260101000000-0123456789ab":                                      across.MatchDifferent,
			"v1.0.0\n\nreplace example.com/acme/core => ../core":                      across.MatchSame,
			"v1.0.0\n\nreplace example.com/acme/core => example.com/acme/core v1.0.1": across.MatchUnknown,
		} {
			writeFiles(t, app, map[string]string{"go.mod": requireCore("example.com/acme/app", version)})
			if r := requirement(); r.Match != want {
				t.Errorf("%q: %+v, want %s", version, r, want)
			}
		}
	})
}

// An answer must not look complete when a clone that may hold more of it was
// not asked, or was asked with an old index.
func TestAcrossReposNamesWhatMayBeMissing(t *testing.T) {
	setup := func(t *testing.T) (dir, core string) {
		dir = realTempDir(t)
		return dir, coreRepo(t, filepath.Join(dir, "core"))
	}
	quiet := map[string]string{"go.mod": requireCore("example.com/acme/app", "v1.0.0"), "app.go": "package app\n"}
	t.Run("stale index without results", func(t *testing.T) {
		dir, core := setup(t)
		app := repo(t, filepath.Join(dir, "app"), quiet)
		if out := mustRun(t, "callers", "Greet", "-p", core, "--across-repos"); strings.Contains(out, app) {
			t.Errorf("a current index without results is named:\n%s", out)
		}
		writeFiles(t, app, map[string]string{"app.go": appSrc})
		for _, verb := range []string{"callers", "impact"} {
			contains(t, mustRun(t, verb, "Greet", "-p", core, "--across-repos"), "  0 app ("+app+")", "index is older than the files")
		}
		if r := runAcross(t, "callers", "Greet", "-p", core); len(r.Repositories) != 2 || r.Repositories[1].Stale == "" {
			t.Errorf("JSON: %+v, want app as stale", r.Repositories)
		}
	})
	t.Run("only the clone not used has a caller", func(t *testing.T) {
		dir, core := setup(t)
		app := repo(t, filepath.Join(dir, "app"), quiet)
		second := appRepo(t, filepath.Join(dir, "second"))
		check := func(t *testing.T) {
			t.Helper()
			contains(t, mustRun(t, "callers", "Greet", "-p", core, "--across-repos"), "Not asked: "+second+"; "+app+" is used for example.com/acme/app")
			want := []across.NotAsked{{Path: second, Modules: []across.UsedElsewhere{{Module: "example.com/acme/app", Used: app}}, ModuleCount: 1}}
			if r := runAcross(t, "callers", "Greet", "-p", core); r.NotAskedTotal != 1 || !reflect.DeepEqual(r.NotAsked, want) {
				t.Errorf("JSON: %d not asked: %+v, want %+v", r.NotAskedTotal, r.NotAsked, want)
			}
		}
		check(t)
		// The clone that is used need not depend on this one at all.
		writeFiles(t, app, map[string]string{"go.mod": "module example.com/acme/app\n\ngo 1.24\n"})
		check(t)
	})
	t.Run("many modules in many clones", func(t *testing.T) {
		dir, core := setup(t)
		many := map[string]string{}
		imports, calls := "", ""
		for i := range 12 {
			m := fmt.Sprintf("m%02d", i)
			many[m+"/go.mod"], many[m+"/m.go"] = requireCore("example.com/acme/"+m, "v1.0.0"), "package "+m+"\n\nfunc F() {}\n"
			imports += "import \"example.com/acme/" + m + "\"\n"
			calls += "\t" + m + ".F()\n"
		}
		app := repo(t, filepath.Join(dir, "app"), many)
		spares := make([]string, 7)
		for i := range spares {
			spares[i] = repo(t, filepath.Join(dir, fmt.Sprintf("spare%d", i)), many)
		}
		user := repo(t, filepath.Join(dir, "user"), map[string]string{
			"go.mod": "module example.com/acme/user\n\ngo 1.24\n",
			"u.go":   "package user\n\n" + imports + "\nfunc All() {\n" + calls + "}\n\nfunc Idle() {}\n",
		})
		for _, args := range [][]string{
			{"callers", "Greet", "-p", core}, {"impact", "Greet", "-p", core},
			{"callees", "All", "-p", user}, {"path", "All", "Idle", "-p", user},
		} {
			args = append(args, "--across-repos")
			text := func(more ...string) string {
				out, _ := runCmd(t, NewRootCmd(), append(slices.Clone(args), more...)...) // path finds none
				return out
			}
			out := text()
			contains(t, out, "Not asked: "+spares[0]+"; "+app+" is used for example.com/acme/m00, example.com/acme/m01, example.com/acme/m02; and 9 more modules\n",
				"Not asked: 7 clones in total, 5 of them named; --limit 0 names all\n")
			if n := strings.Count(out, "Not asked: "); n != 6 {
				t.Errorf("%s: %d lines, want 6:\n%s", args[0], n, out)
			}
			all := text("--limit", "0")
			if strings.Count(all, "Not asked: ") != 7 || strings.Count(all, "example.com/acme/m11") < 7 || strings.Contains(all, "in total") {
				t.Errorf("%s --limit 0 does not name all:\n%s", args[0], all)
			}
			for limit, want := range map[string][2]int{"5": {5, 3}, "0": {7, 12}} {
				var r acrossJSON
				if err := json.Unmarshal([]byte(text("--json", "--limit", limit)), &r); err != nil {
					t.Fatal(err)
				}
				if r.NotAskedTotal != 7 || len(r.NotAsked) != want[0] || len(r.NotAsked[0].Modules) != want[1] || r.NotAsked[0].ModuleCount != 12 {
					t.Errorf("%s --limit %s: %d not asked: %+v", args[0], limit, r.NotAskedTotal, r.NotAsked)
				}
			}
		}
	})
	t.Run("clones that cannot hold more", func(t *testing.T) {
		dir, core := setup(t)
		for _, name := range []string{"one", "two"} {
			repo(t, filepath.Join(dir, name), map[string]string{"go.mod": "module example.com/other\n", "o.go": "package other\n"})
		}
		if out := mustRun(t, "callers", "Greet", "-p", core, "--across-repos"); strings.Contains(out, dir+"/one") || strings.Contains(out, dir+"/two") {
			t.Errorf("a clone that does not use this module is named:\n%s", out)
		}
	})
}

// Calls that are not listed are counted when the calling file shows where the
// receiver comes from, and the count is never presented as complete.
func TestAcrossReposCountsUnlinkedCalls(t *testing.T) {
	dir := realTempDir(t)
	core := coreRepo(t, filepath.Join(dir, "core"))
	app := repo(t, filepath.Join(dir, "app"), map[string]string{
		"go.mod": requireCore("example.com/acme/app", "v1.0.0"),
		"a.go": `package app

import "example.com/acme/core"

type wrapped struct{ *core.Client }

type pool struct{ byName map[string]*core.Client }

func Promoted(w wrapped) { w.Send() }

func Ranged(list []*core.Client) { for _, c := range list { c.Send() } }

func FromMap(m map[string]*core.Client) { m["a"].Send() }

func FromField(p pool) { p.byName["a"].Send() }

func FromMapOK(m map[string]*core.Client) { c, ok := m["a"]; if ok { c.Send() } }

func Switched(v any) { switch c := v.(type) { case *core.Client: c.Send() } }

func local() *core.Client { return nil }

func FromLocal() { local().Send() }

func Received(ch chan *core.Client) { (<-ch).Send() }

type service struct{ client *core.Client }

var shared *core.Client
`,
		"b.go": "package app\n\nfunc OtherFile(s service) { s.client.Send() }\n",
	})
	r := runAcross(t, "callers", "Send", "-p", core)
	wantRefs(t, r.Callers)
	if n := r.UnlinkedCalls; n == nil || *n != 8 {
		t.Errorf("unlinked calls = %v, want 8", *n)
	}
	contains(t, mustRun(t, "callers", "Send", "-p", core, "--across-repos"), "at least 8 method calls")

	// Only another file states the type: such calls are not counted, but the
	// answer still says that it leaves some out.
	if err := os.Remove(filepath.Join(app, "a.go")); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, app, map[string]string{"a.go": "package app\n\nimport \"example.com/acme/core\"\n\ntype service struct{ client *core.Client }\n"})
	reindex(t, app)
	if r := runAcross(t, "callers", "Send", "-p", core); r.UnlinkedCalls == nil || *r.UnlinkedCalls != 0 {
		t.Errorf("unlinked calls = %v, want 0 as a lower bound", r.UnlinkedCalls)
	}
	contains(t, mustRun(t, "callers", "Send", "-p", core, "--across-repos"), "Not listed: method calls")
	// A function has no receiver, so its callers are all known.
	if out := mustRun(t, "callers", "Greet", "-p", core, "--across-repos"); strings.Contains(out, "Not listed") {
		t.Errorf("the callers of a function are called incomplete:\n%s", out)
	}
}

// Callees are only called incomplete when a method call could be missing.
func TestAcrossReposCalleesWithoutMethodCalls(t *testing.T) {
	dir := realTempDir(t)
	coreRepo(t, filepath.Join(dir, "core"))
	app := repo(t, filepath.Join(dir, "app"), map[string]string{
		"go.mod": requireCore("example.com/acme/app", "v1.0.0"),
		"a.go": `package app

import (
	"strings"

	c "example.com/acme/core"
)

func None() {}

func Packages() { c.Greet(); None(); _ = strings.ToUpper("") }

func Unexported(s service) { s.close() }

func OtherFile(s service) { s.client.Send() }

func Shadowed(c service) { c.Send() }

func Global() { shared.Send() }

func Counted() { c.New().Send() }

type Command struct {
	Use string
	Run func()
}

var CmdMethod = &Command{
	Use: "x",
	Run: func() {
		client := c.New()
		client.Send()
	},
}

var CmdOtherFile = &Command{Run: func() { shared.Send() }}

var CmdPackages = &Command{Run: func() { c.Greet() }}

var (
	Plain   = 1
	Grouped = func() { c.New().Send() }
)

var Initialized = result(c.New().Send)

const Text = "c.New().Send()"

func result(func()) int { return 0 }
`,
		"b.go": "package app\n\nimport \"example.com/acme/core\"\n\ntype service struct{ client *core.Client }\n\nfunc (s service) close() {}\n\nfunc (s service) Send() {}\n\nvar shared *core.Client\n",
	})
	for name, may := range map[string]bool{
		"None": false, "Packages": false, "Unexported": false, "OtherFile": true, "Shadowed": true, "Global": true, "Counted": true,
		"CmdMethod": true, "CmdOtherFile": true, "CmdPackages": false, "Plain": false, "Grouped": true, "Initialized": false,
		"Text": false, "Command": false, "service": false, "a.go": false,
	} {
		if out := mustRun(t, "callees", name, "-p", app, "--across-repos"); strings.Contains(out, "Not listed") != may {
			t.Errorf("%s: want a line on method calls: %t, got:\n%s", name, may, out)
		}
		if r := runAcross(t, "callees", name, "-p", app); (r.UnlinkedCalls != nil) != may {
			t.Errorf("%s: unlinked calls = %v, want a number: %t", name, r.UnlinkedCalls, may)
		}
	}
}

// Most commands of a cobra program are variables that hold function literals.
func TestAcrossReposCommandVariable(t *testing.T) {
	dir := realTempDir(t)
	core := coreRepo(t, filepath.Join(dir, "core"))
	app := repo(t, filepath.Join(dir, "app"), map[string]string{
		"go.mod": requireCore("example.com/acme/app", "v1.0.0"),
		"cmd.go": "package app\n\nimport \"example.com/acme/core\"\n\ntype Command struct{ RunE func() error }\n\n" +
			"var Cmd = &Command{RunE: func() error {\n\tc := core.New()\n\tc.Send()\n\treturn nil\n}}\n",
	})
	for _, args := range [][]string{{"callees", "Cmd", "-p", app}, {"callers", "Send", "-p", core}, {"impact", "Send", "-p", core}} {
		contains(t, mustRun(t, append(args, "--across-repos")...), "Not listed: at least 1 method calls")
		if r := runAcross(t, args...); r.UnlinkedCalls == nil || *r.UnlinkedCalls != 1 {
			t.Errorf("%v: unlinked calls = %v, want 1", args, r.UnlinkedCalls)
		}
	}
	wantRefs(t, runAcross(t, "callees", "Cmd", "-p", app).Callees, "core:core.go:7:New")
	out, err := runCmd(t, NewRootCmd(), "path", "Cmd", "Send", "-p", app, "--across-repos")
	if err == nil {
		t.Errorf("path found a call that is not traced:\n%s", out)
	}
	contains(t, out, "Not listed: at least 1 method calls")
}

func TestAcrossReposVersionTagOfASubdirectory(t *testing.T) {
	for _, tt := range []struct{ dir, module, tag string }{
		{"v2", "example.com/acme/multi/v2", "v2.1.0"},
		{"sub/v2", "example.com/acme/multi/sub/v2", "sub/v2.1.0"},
		{"sub", "example.com/acme/multi/sub/v2", "sub/v2.1.0"},
	} {
		dir, module := tt.dir, tt.module
		t.Run(dir, func(t *testing.T) {
			root := realTempDir(t)
			multi := repo(t, filepath.Join(root, "multi"), map[string]string{
				dir + "/go.mod": "module " + module + "\n\ngo 1.24\n",
				dir + "/m.go":   "package multi\n\nfunc Greet() {}\n",
			})
			gitRun(t, multi, "tag", tt.tag)
			app := repo(t, filepath.Join(root, "app"), map[string]string{
				"go.mod": "module example.com/acme/app\n\ngo 1.24\n\nrequire " + module + " v2.1.0\n",
				"a.go":   "package app\n\nimport multi \"" + module + "\"\n\nfunc Run() { multi.Greet() }\n",
			})
			r := runAcross(t, "callees", "Run", "-p", app)
			if len(r.Repositories) != 2 || len(r.Repositories[1].Requires) != 1 || r.Repositories[1].Requires[0].Match != across.MatchSame {
				t.Errorf("repositories %+v, want multi at the required version", r.Repositories)
			}
		})
	}
}

func TestAcrossReposFindsClones(t *testing.T) {
	t.Run("AC two-clones", func(t *testing.T) {
		dir, far := realTempDir(t), realTempDir(t)
		app := appRepo(t, filepath.Join(dir, "app"))
		core := coreRepo(t, filepath.Join(dir, "core"))
		copied := coreRepo(t, filepath.Join(dir, "a-copy"))
		listed := coreRepo(t, filepath.Join(far, "core"))
		used := func() across.RepoReport {
			t.Helper()
			r := runAcross(t, "callees", "Run", "-p", app)
			if len(r.Callees) != 1 || len(r.Repositories) != 2 {
				t.Fatalf("callees %v from %+v, want one from one clone", r.Callees, r.Repositories)
			}
			return r.Repositories[1]
		}
		if r := used(); r.Path != core {
			t.Errorf("used %s, want %s", r.Path, core)
		}
		contains(t, mustRun(t, "callees", "Run", "-p", app, "--across-repos"), core, "Not asked: "+copied)
		t.Setenv(across.EnvRepos, far)
		if r := used(); r.Path != listed {
			t.Errorf("used %s, want the listed %s", r.Path, listed)
		}
		t.Setenv(across.EnvRepos, listed)
		if r := used(); r.Path != listed {
			t.Errorf("used %s, want the listed %s", r.Path, listed)
		}
	})

	t.Run("folder of clones", func(t *testing.T) {
		here, far := realTempDir(t), realTempDir(t)
		core := coreRepo(t, filepath.Join(here, "core"))
		app := appRepo(t, filepath.Join(far, "work", "app"))
		fresh := filepath.Join(far, "work", "fresh")
		writeFiles(t, fresh, map[string]string{"go.mod": requireCore("example.com/acme/fresh", "v1.0.0")})
		t.Setenv(across.EnvRepos, far)
		r := runAcross(t, "callers", "Greet", "-p", core)
		wantRefs(t, r.Callers, "app:app.go:5:Run")
		if len(r.Repositories) != 2 || r.Repositories[1].Path != app {
			t.Errorf("used %+v, want %s", r.Repositories, app)
		}
		if len(r.Skipped) != 1 || r.Skipped[0].Fix != "codegrapher init "+fresh {
			t.Errorf("skipped %+v, want the advice to index %s", r.Skipped, fresh)
		}
		// An index over the whole folder answers for the clones without their own.
		writeFiles(t, fresh, map[string]string{"f.go": "package fresh\n\nimport \"example.com/acme/core\"\n\nfunc Use() { core.Greet() }\n"})
		indexProject(t, filepath.Join(far, "work"), nil)
		r = runAcross(t, "callers", "Greet", "-p", core)
		wantRefs(t, r.Callers, "app:app.go:5:Run", "work:fresh/f.go:5:Use")
		if len(r.Skipped) != 0 {
			t.Errorf("skipped %+v, want none", r.Skipped)
		}
	})

	t.Run("beside a clone in an indexed folder", func(t *testing.T) {
		dir := realTempDir(t)
		core, app := coreRepo(t, filepath.Join(dir, "core")), appRepo(t, filepath.Join(dir, "app"))
		indexProject(t, dir, nil)
		if r := runAcross(t, "callers", "Greet", "-p", core); len(r.Repositories) != 2 || r.Repositories[1].Path != app {
			t.Errorf("used %+v, want %s", r.Repositories, app)
		}
	})

	t.Run("host layout", func(t *testing.T) {
		dir := realTempDir(t)
		app := appRepo(t, filepath.Join(dir, "example.com", "one", "app"))
		core := coreRepo(t, filepath.Join(dir, "example.org", "two", "core"))
		if r := runAcross(t, "callees", "Run", "-p", app); len(r.Repositories) != 2 || r.Repositories[1].Path != core {
			t.Errorf("used %+v, want %s", r.Repositories, core)
		}
	})

	t.Run("AC from-a-worktree", func(t *testing.T) {
		dir, elsewhere := realTempDir(t), filepath.Join(realTempDir(t), "worktree")
		app := appRepo(t, filepath.Join(dir, "app"))
		core := coreRepo(t, filepath.Join(dir, "core"))
		gitRun(t, app, "worktree", "add", "-q", elsewhere)
		indexProject(t, elsewhere, nil)
		r := runAcross(t, "callees", "Run", "-p", elsewhere)
		wantRefs(t, r.Callees, "core:core.go:9:Greet")
		if len(r.Repositories) != 2 || r.Repositories[1].Path != core {
			t.Errorf("used %+v, want %s", r.Repositories, core)
		}
		// This repository's own module is never answered for by its other clone.
		wantRefs(t, runAcross(t, "callers", "Run", "-p", elsewhere).Callers, ":app.go:7:Start")
	})
}

func TestAcrossReposCombinedLimit(t *testing.T) {
	dir := realTempDir(t)
	core := repo(t, filepath.Join(dir, "core"), map[string]string{
		"go.mod": coreMod, "core.go": coreSrc,
		"zz.go": goFuncs("core", "Here", 15, func(int) string { return "Greet()" }),
	})
	for i, n := range []int{50, 40} {
		name := fmt.Sprintf("app%d", i)
		src := goFuncs(name, "There", n, func(int) string { return "core.Greet()" })
		repo(t, filepath.Join(dir, name), map[string]string{
			"go.mod": requireCore("example.com/acme/"+name, "v1.0.0"),
			"a.go":   strings.Replace(src, "\n", "\n\nimport \"example.com/acme/core\"\n", 1),
		})
	}
	t.Run("AC combined-limit", func(t *testing.T) {
		out := mustRun(t, "callers", "Greet", "-p", core, "--across-repos")
		contains(t, out, `"Greet": 105; first 20 shown`, "  15 this repository", "  50 app0", "  40 app1")
		results := regexp.MustCompile(`(?m)^\s*\S+:\d+ function (\w+)$`).FindAllStringSubmatch(out, -1)
		if len(results) != 20 {
			t.Fatalf("%d results shown, want 20:\n%s", len(results), out)
		}
		for i, r := range results {
			if here := strings.HasPrefix(r[1], "Here"); here != (i < 15) {
				t.Errorf("result %d is %s; the 15 from here come first", i, r[1])
			}
		}
		if r := runAcross(t, "callers", "Greet", "-p", core); r.Total != 105 || len(r.Callers) != 20 || r.Repositories[0].Results != 15 {
			t.Errorf("JSON: total %d, %d shown, %+v", r.Total, len(r.Callers), r.Repositories)
		}
	})
}

// A replace directive decides what its module imports, as inside one index.
func TestAcrossReposFollowsReplace(t *testing.T) {
	dir := realTempDir(t)
	core := coreRepo(t, filepath.Join(dir, "core"))
	fork := repo(t, filepath.Join(dir, "fork"), map[string]string{"go.mod": coreMod, "core.go": coreSrc})
	renamed := repo(t, filepath.Join(dir, "renamed"), map[string]string{
		"go.mod": "module example.net/renamed\n\ngo 1.24\n", "core.go": coreSrc})
	app := appRepo(t, filepath.Join(dir, "app"))
	for _, tt := range []struct {
		replace string
		want    string // the repository that app's calls lead to; "" for none
	}{
		{"", core},
		{"example.com/acme/core => ../fork", fork},
		{"example.com/acme/core v1.0.0 => ../fork", fork},
		{"example.com/acme/core v0.9.0 => ../fork", core},
		{"example.com/acme/core => ../core", core},
		{"example.com/acme/core => ../renamed", renamed},
		{"example.com/acme/core => example.net/renamed v1.1.0", renamed},
		{"example.com/acme/core => example.com/acme/core v1.1.0", core},
		{"example.com/acme/core => ../missing", ""},
		{"example.com/acme/core => example.net/unknown v1.0.0", ""},
	} {
		t.Run(tt.replace, func(t *testing.T) {
			mod := requireCore("example.com/acme/app", "v1.0.0")
			if tt.replace != "" {
				mod += "\nreplace " + tt.replace + "\n"
			}
			writeFiles(t, app, map[string]string{"go.mod": mod})
			var want []string
			if tt.want != "" {
				want = []string{filepath.Base(tt.want) + ":core.go:9:Greet"}
			}
			r := runAcross(t, "callees", "Run", "-p", app)
			wantRefs(t, r.Callees, want...)
			if missing := strings.HasSuffix(tt.replace, "missing"); missing != (len(r.Skipped) == 1) {
				t.Errorf("skipped %+v, want an entry only for a folder without a clone", r.Skipped)
			}
			for _, provider := range []string{core, fork, renamed} {
				var callers []string
				// Unless a directive picks a folder, the repository asked stands for
				// its own module.
				if provider == tt.want || provider == fork && tt.want == core && !strings.HasSuffix(tt.replace, "../core") {
					callers = []string{"app:app.go:5:Run"}
				}
				if got := refStrings(runAcross(t, "callers", "Greet", "-p", provider).Callers); !slices.Equal(got, callers) {
					t.Errorf("callers in %s = %q, want %q", filepath.Base(provider), got, callers)
				}
			}
			if steps := pathNames(t, app); (len(steps) == 3) != (tt.want != "") {
				t.Errorf("path = %v, want one only with a replacement that is cloned", steps)
			}
		})
	}
}

// pathNames returns the names on the path from Run in root to inner.
func pathNames(t *testing.T, root string) []string {
	t.Helper()
	out, _ := runCmd(t, NewRootCmd(), "path", "Run", "inner", "-p", root, "--across-repos", "--json")
	var r acrossJSON
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var names []string
	for _, s := range r.Steps {
		names = append(names, s.Symbol.Name)
	}
	return names
}

// Neighbouring files are untrusted: a go.mod or an index must not lead out of
// its repository.
func TestAcrossReposDistrustsNeighbors(t *testing.T) {
	dir := realTempDir(t)
	core := coreRepo(t, filepath.Join(dir, "core"))
	app := appRepo(t, filepath.Join(dir, "app"))
	rawExec(t, goDB(t, app), `UPDATE nodes SET file_path = '../core/core.go' WHERE name = 'Run'`)
	wantRefs(t, runAcross(t, "callers", "Greet", "-p", core).Callers)

	// An index behind a link is refused, and the answer says so.
	moved := filepath.Join(realTempDir(t), "index")
	if err := os.Rename(filepath.Join(app, ".codegraph"), moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, filepath.Join(app, ".codegraph")); err != nil {
		t.Skip(err)
	}
	contains(t, mustRun(t, "callers", "Greet", "-p", core, "--across-repos"), "Skipped "+app+": its index is a link")

	link := filepath.Join(dir, "link")
	if err := os.MkdirAll(filepath.Join(link, ".codegraph"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(app, "go.mod"), filepath.Join(link, "go.mod")); err != nil {
		t.Skip(err)
	}
	if err := os.RemoveAll(filepath.Join(app, ".codegraph")); err != nil {
		t.Fatal(err)
	}
	out := mustRun(t, "callers", "Greet", "-p", core, "--across-repos")
	contains(t, out, "Skipped "+app)
	if strings.Contains(out, link) {
		t.Errorf("a linked go.mod was read:\n%s", out)
	}
}
