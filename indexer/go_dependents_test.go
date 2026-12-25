package indexer

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/model"
)

const (
	libDB = `package db

type Conn struct{}

func Open() *Conn { return nil }

func (*Conn) Close() error { return nil }
`
	appMain = `package app

import "example.com/lib/db"

type Closer interface{ Close() error }

func Run() {
	c := db.Open()
	c.Close()
	db.Later()
}
`
)

// newGoModulesProject indexes two sibling modules, app calling into lib.
func newGoModulesProject(t *testing.T) (string, *Indexer) {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "lib", "go.mod"), "module example.com/lib\n\ngo 1.26\n")
	writeFile(t, filepath.Join(dir, "lib", "db", "db.go"), libDB)
	writeFile(t, filepath.Join(dir, "app", "go.mod"), "module example.com/app\n\ngo 1.26\n")
	writeFile(t, filepath.Join(dir, "app", "main.go"), appMain)
	idx, res, err := Init(dir, Options{})
	if err != nil || !res.Success {
		t.Fatalf("Init: %v %+v", err, res)
	}
	t.Cleanup(func() { _ = idx.Close() })
	return dir, idx
}

// goEdges returns every Go edge except contains and imports, duplicates
// included, so that two indexes of the same tree can be compared.
func goEdges(t *testing.T, idx *Indexer) []string {
	t.Helper()
	var out []string
	for _, s := range idx.Stores() {
		edges, err := s.AllEdges()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range edges {
			if e.Kind == model.EdgeContains || e.Kind == model.EdgeImports {
				continue
			}
			nodes, err := s.GetNodesByIDs([]string{e.Source, e.Target})
			if err != nil {
				t.Fatal(err)
			}
			from, to := nodes[e.Source], nodes[e.Target]
			if from.Language == model.LangGo {
				out = append(out, from.QualifiedName+" "+string(e.Kind)+" "+to.FilePath+":"+to.QualifiedName)
			}
		}
	}
	slices.Sort(out)
	return out
}

// assertSameAsFreshIndex is the contract of an incremental sync: its edges are
// those a full index of the same tree has.
func assertSameAsFreshIndex(t *testing.T, dir string, idx *Indexer) []string {
	t.Helper()
	got := goEdges(t, idx)
	fresh := t.TempDir()
	if err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".codegraph" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		data, err := os.ReadFile(p)
		if err == nil {
			writeFile(t, filepath.Join(fresh, rel), string(data))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	other, res, err := Init(fresh, Options{})
	if err != nil || !res.Success {
		t.Fatalf("Init: %v %+v", err, res)
	}
	defer func() { _ = other.Close() }()
	if want := goEdges(t, other); !slices.Equal(got, want) {
		t.Errorf("edges after sync:\n  %s\nfresh index:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	return got
}

func mustSync(t *testing.T, idx *Indexer) SyncResult {
	t.Helper()
	res := idx.Sync(Options{})
	if len(res.Errors) != 0 {
		t.Fatalf("sync errors: %+v", res.Errors)
	}
	return res
}

func TestInitLinksGoModules(t *testing.T) {
	dir, idx := newGoModulesProject(t)
	want := []string{
		"Closer::Close calls lib/db/db.go:Conn::Close",
		"Conn implements app/main.go:Closer",
		"Open references lib/db/db.go:Conn",
		"Run calls lib/db/db.go:Conn::Close",
		"Run calls lib/db/db.go:Open",
	}
	if got := assertSameAsFreshIndex(t, dir, idx); !slices.Equal(got, want) {
		t.Errorf("edges:\n  %s", strings.Join(got, "\n  "))
	}
}

func TestSyncGoModules(t *testing.T) {
	const later = "\nfunc Later() {}\n"
	tests := []struct {
		name  string
		edit  func(t *testing.T, dir string)
		has   string // edge expected after the sync
		lacks string // edge that must be gone
	}{
		{"calling module changes", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "app", "main.go"), appMain+"\nfunc Again() { db.Open() }\n")
		}, "Again calls lib/db/db.go:Open", ""},
		{"defining module changes a body", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "lib", "db", "db.go"), strings.Replace(libDB, "return nil }\n\nfunc (", "return &Conn{} }\n\nfunc (", 1))
		}, "Run calls lib/db/db.go:Open", ""},
		{"defining module adds the missing function", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "lib", "db", "db.go"), libDB+later)
		}, "Run calls lib/db/db.go:Later", ""},
		{"defining module adds it in a new file", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "lib", "db", "later.go"), "package db\n"+later)
		}, "Run calls lib/db/later.go:Later", ""},
		{"signature changes the receiver of a later call", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "lib", "db", "db.go"), strings.Replace(libDB, "func Open() *Conn", "type Other struct{}\n\nfunc (Other) Close() {}\n\nfunc Open() *Other", 1))
		}, "Run calls lib/db/db.go:Other::Close", "Run calls lib/db/db.go:Conn::Close"},
		{"function moves to another file", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "lib", "db", "db.go"), strings.Replace(libDB, "func Open() *Conn { return nil }\n", "", 1))
			writeFile(t, filepath.Join(dir, "lib", "db", "open.go"), "package db\n\nfunc Open() *Conn { return nil }\n")
		}, "Run calls lib/db/open.go:Open", "Run calls lib/db/db.go:Open"},
		{"file is renamed", func(t *testing.T, dir string) {
			if err := os.Rename(filepath.Join(dir, "lib", "db", "db.go"), filepath.Join(dir, "lib", "db", "conn.go")); err != nil {
				t.Fatal(err)
			}
		}, "Run calls lib/db/conn.go:Conn::Close", "Run calls lib/db/db.go:Open"},
		{"struct stops implementing the interface", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "lib", "db", "db.go"), strings.Replace(libDB, "Close() error { return nil }", "Close() {}", 1))
		}, "Run calls lib/db/db.go:Conn::Close", "Conn implements app/main.go:Closer"},
		{"module path changes", func(t *testing.T, dir string) {
			writeFile(t, filepath.Join(dir, "lib", "go.mod"), "module example.com/renamed\n\ngo 1.26\n")
		}, "Open references lib/db/db.go:Conn", "Run calls lib/db/db.go:Open"},
		{"module goes away", func(t *testing.T, dir string) {
			if err := os.Remove(filepath.Join(dir, "lib", "go.mod")); err != nil {
				t.Fatal(err)
			}
		}, "", "Run calls lib/db/db.go:Open"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, idx := newGoModulesProject(t)
			tt.edit(t, dir)
			mustSync(t, idx)
			got := assertSameAsFreshIndex(t, dir, idx)
			if tt.has != "" && !slices.Contains(got, tt.has) {
				t.Errorf("missing %q", tt.has)
			}
			if slices.Contains(got, tt.lacks) {
				t.Errorf("stale %q", tt.lacks)
			}
		})
	}
}

// Files re-resolved because their imports changed were not modified and must
// not be reported as such.
func TestSyncGoDependentsAreNotCountedAsChanges(t *testing.T) {
	dir, idx := newGoModulesProject(t)
	writeFile(t, filepath.Join(dir, "lib", "db", "db.go"), libDB+"\nfunc Later() {}\n")
	res := mustSync(t, idx)
	if res.FilesModified != 1 || res.FilesAdded != 0 || !slices.Equal(res.ChangedFilePaths, []string{"lib/db/db.go"}) {
		t.Errorf("sync result = %+v", res)
	}
}

func TestSyncDoesNotDuplicateHeuristicEdges(t *testing.T) {
	dir := t.TempDir()
	const src = "package app\n\ntype I interface{ Do() }\n\ntype S struct{}\n\nfunc (S) Do() {}\n"
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.26\n")
	writeFile(t, filepath.Join(dir, "a.go"), src)
	writeFile(t, filepath.Join(dir, "b.go"), "package app\n")
	idx, res, err := Init(dir, Options{})
	if err != nil || !res.Success {
		t.Fatalf("Init: %v %+v", err, res)
	}
	defer func() { _ = idx.Close() }()
	writeFile(t, filepath.Join(dir, "b.go"), "package app\n\nfunc B() {}\n")
	mustSync(t, idx)
	assertSameAsFreshIndex(t, dir, idx)
}

func TestInitReportsAmbiguousGoModule(t *testing.T) {
	dir := t.TempDir()
	for _, m := range []string{"one", "two"} {
		writeFile(t, filepath.Join(dir, m, "go.mod"), "module example.com/lib\n\ngo 1.26\n")
		writeFile(t, filepath.Join(dir, m, "db", "db.go"), libDB)
	}
	writeFile(t, filepath.Join(dir, "app", "go.mod"), "module example.com/app\n\ngo 1.26\n")
	writeFile(t, filepath.Join(dir, "app", "main.go"), appMain)
	idx, res, err := Init(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	if !res.Success {
		t.Errorf("an ambiguous module must not fail the index: %+v", res)
	}
	if !slices.ContainsFunc(res.Errors, func(e model.ExtractionError) bool {
		return e.Code == "ambiguous_go_module" && e.Severity == "warning"
	}) {
		t.Errorf("errors = %+v, want ambiguous_go_module", res.Errors)
	}
	for _, e := range goEdges(t, idx) {
		if strings.HasPrefix(e, "Run ") && !strings.Contains(e, " app/") {
			t.Errorf("ambiguous import was linked: %s", e)
		}
	}
}

// A watcher reports a removed directory as one path. Removing a copy of a
// module makes its path unambiguous again, so the links to it come back.
func TestSyncFilesRemovedModuleDirectory(t *testing.T) {
	dir, idx := newGoModulesProject(t)
	copyDir := filepath.Join(dir, "libcopy")
	writeFile(t, filepath.Join(copyDir, "go.mod"), "module example.com/lib\n\ngo 1.26\n")
	writeFile(t, filepath.Join(copyDir, "db", "db.go"), libDB)
	idx.Rebuild(Options{}) // warns about the ambiguous path
	assertSameAsFreshIndex(t, dir, idx)

	if err := os.RemoveAll(copyDir); err != nil {
		t.Fatal(err)
	}
	if res := idx.SyncFiles([]string{"libcopy"}, Options{}); len(res.Errors) != 0 {
		t.Fatalf("SyncFiles: %+v", res.Errors)
	}
	assertSameAsFreshIndex(t, dir, idx)
}

// Which files an edit of lib/db/db.go requeues, beyond that file. The results
// themselves are covered by the comparisons with a fresh index.
func TestSyncRequeuesOnlyAffectedGoFiles(t *testing.T) {
	for _, tt := range []struct {
		name, content string
		noCache       bool
		want          []string
	}{
		{"body, comment and layout", "// Package db.\n" + strings.Replace(libDB, "{ return nil }", "{\n\treturn new(Conn)\n}", 1), false, nil},
		{"same without the cache", "// Package db.\n" + libDB, true, []string{"app/main.go"}},
		{"new method", libDB + "\nfunc (*Conn) Ping() {}\n", false, []string{"app/main.go", "lib/ping/ping.go"}},
		{"new function nobody names", libDB + "\nfunc Other() {}\n", false, []string{"app/main.go"}},
		{"field", strings.Replace(libDB, "type Conn struct{}", "type Conn struct{ n int }", 1), false, []string{"app/main.go"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir, idx := newGoModulesProject(t)
			writeFile(t, filepath.Join(dir, "lib", "ping", "ping.go"), "package ping\n\nfunc run() { ext.New().Ping() }\n")
			writeFile(t, filepath.Join(dir, "lib", "idle", "idle.go"), "package idle\n\nfunc run() { ext.New().Pinged() }\n")
			mustSync(t, idx)
			if tt.noCache {
				if err := os.Remove(filepath.Join(GetCodeGraphDir(dir), goDeclarationsFile)); err != nil {
					t.Fatal(err)
				}
			}
			const file = "lib/db/db.go"
			if tt.content == libDB {
				t.Fatal("the edit changes nothing")
			}
			writeFile(t, filepath.Join(dir, filepath.FromSlash(file)), tt.content)
			before, err := idx.goFileStates([]string{file})
			if err != nil {
				t.Fatal(err)
			}
			idx.extractAndStore([]string{file}, Options{}, &IndexResult{})
			got, err := idx.goDependents(before, nil, Options{})
			if err != nil || !slices.Equal(got, tt.want) {
				t.Errorf("requeued %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

// The resolver reads a file over the size limit although the index holds none of
// its symbols, so a type still reaches app through it.
func TestSyncFollowsImportsOfOversizedGoFile(t *testing.T) {
	dir, idx := newGoModulesProject(t)
	writeFile(t, filepath.Join(dir, "mid", "go.mod"), "module example.com/mid\n\ngo 1.26\n")
	writeFile(t, filepath.Join(dir, "mid", "mid.go"), "package mid\n\nimport \"example.com/lib/db\"\n\nvar Conn = db.Open()\n\n// "+strings.Repeat("x", MaxFileSize)+"\n")
	writeFile(t, filepath.Join(dir, "app", "far", "far.go"), "package far\n\nimport \"example.com/mid\"\n\nfunc Far() { mid.Conn.Close() }\n")
	idx.Sync(Options{}) // warns about the size
	const link = "Far calls lib/db/db.go:Other::Close"
	if got := goEdges(t, idx); slices.Contains(got, link) {
		t.Fatalf("premature %q", link)
	}
	writeFile(t, filepath.Join(dir, "lib", "db", "db.go"), strings.Replace(libDB, "func Open() *Conn", "type Other struct{}\n\nfunc (Other) Close() {}\n\nfunc Open() *Other", 1))
	mustSync(t, idx)
	if got := goEdges(t, idx); !slices.Contains(got, link) {
		t.Errorf("missing %q in:\n  %s", link, strings.Join(got, "\n  "))
	}
}
