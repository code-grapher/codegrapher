package indexer

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

// goSyncSeeds is the number of random series.
const goSyncSeeds = 12

// goSyncFiles lists the versions each file of a multi-module tree can take. An
// empty version means that the file does not exist. Module a imports b, which
// imports c and d; a imports neither of those. No package imports a/inner or
// b/inner, so only the name heuristics reach them.
var goSyncFiles = map[string][]string{
	"a/go.mod": {
		"module example.com/a\n\ngo 1.26\n",
		"module example.com/a\n\ngo 1.26\n\nreplace example.com/b => ../bfork\n",
		"module example.com/a\n\ngo 1.26\n\nreplace example.com/b => ../gone\n",
	},
	"b/go.mod": {
		"module example.com/b\n\ngo 1.26\n",
		"module example.com/b\n\ngo 1.26\n\nreplace example.com/c => ../d\n",
		"module example.com/renamed\n\ngo 1.26\n",
	},
	"c/go.mod": {
		"module example.com/c\n\ngo 1.26\n",
		"module example.com/d\n\ngo 1.26\n",
		"",
	},
	"d/go.mod":        {"module example.com/d\n\ngo 1.26\n"},
	"bfork/go.mod":    {"", "module example.com/fork\n\ngo 1.26\n", "module example.com/b\n\ngo 1.26\n"},
	"bfork/b.go":      {"package b\n\ntype E struct{}\n\nfunc (E) Foo() {}\n\nfunc Get() E { return E{} }\n"},
	"a/nested/go.mod": {"", "module example.com/a/nested\n\ngo 1.26\n"},
	"a/nested/n.go":   {"", "package nested\n\ntype N struct{}\n\nfunc (N) Baz() {}\n\nfunc (N) Nest() {}\n"},
	"a/inner/inner.go": {
		"",
		"package inner\n\ntype I struct{}\n\nfunc (I) Baz() {}\n\nfunc (I) Solo() {}\n",
		"package inner\n\ntype I struct{}\n\nfunc (I) Solo() {}\n\nfunc (I) Qux() {}\n\nfunc run() { ext.New().Nest() }\n",
		"package inner\n\ntype J struct{}\n\nfunc (*J) Solo() {}\n",
	},
	"a/inner/more.go": {
		"",
		"package inner\n\ntype K struct{}\n\nfunc (K) Qux() {}\n",
	},
	"b/inner/inner.go": {
		"",
		"package inner\n\nimport \"example.com/c\"\n\ntype I struct{ c.T }\n\nfunc (I) Baz() {}\n\nfunc run(i I) { i.Foo() }\n",
	},
	"c/c.go": {
		"package c\n\ntype T struct{}\n\nfunc (T) Foo() {}\n\nfunc New() T { return T{} }\n",
		"package c\n\ntype T struct{}\n\nfunc (T) Foo() {}\n\nfunc (T) Bar() {}\n\nfunc New() T { return T{} }\n",
		"package c\n\ntype T struct{}\n\nfunc New() T {\n\tx := T{}\n\treturn x\n}\n",
		"package c\n\ntype T struct{ In }\n\ntype In struct{}\n\nfunc (In) Foo() {}\n\nfunc New() *In { return nil }\n",
	},
	"c/foo.go": {
		"",
		"package c\n\nfunc (T) Foo() {}\n",
		"package c\n\n// moved\n\nfunc (T) Bar() {}\n",
	},
	"c/twin_a.go": {"", "//go:build linux\n\npackage c\n\nfunc Twin() T { return T{} }\n"},
	"c/twin_b.go": {"", "//go:build !linux\n\npackage c\n\nfunc Twin() T { return T{} }\n"},
	"d/d.go": {
		"package d\n\ntype T struct{}\n\nfunc (T) Foo() {}\n\ntype Fooer interface{ Foo() }\n",
		"package d\n\ntype T struct{}\n\nfunc (*T) Foo() {}\n\nfunc (T) Bar() {}\n\ntype Fooer interface{ Bar() }\n",
	},
	"b/b.go": {
		bSource("c.T", "c.T", "c.T"),
		bSource("d.T", "c.T", "c.T"),
		bSource("c.T", "d.T", "c.T"),
		bSource("c.T", "c.T", "d.T"),
		bSource("c.T", "*helperless", "d.T"),
		strings.Replace(bSource("c.T", "c.T", "c.T"), "var Var = helper()", "var Var = d.T{}", 1),
	},
	"b/util.go": {
		"",
		"package b\n\nfunc Helper() {}\n\nfunc Foo() {}\n",
		"package b\n\ntype other struct{}\n\nfunc (other) Baz() {}\n",
	},
	"a/a.go": {
		aSource(""),
		aSource("\nfunc extra() { b.Get().Bar() }\n"),
		aSource("\nfunc more(p ext.Pool) *ext.Conn { return p.Take() }\n"),
	},
	"a/other.go":   {"", "package a\n\ntype local struct{}\n\nfunc (local) Baz() {}\n"},
	"a/dup.go":     {"", "package a\n\ntype local2 struct{}\n\nfunc (local2) Baz() {}\n"},
	"tools/run.sh": {"", "#!/bin/sh\nrun() { echo hi; }\nrun\n"},
	"b/export_test.go": {
		"",
		"package b\n\nfunc Hid() E { return E{} }\n",
	},
	"b/b_test.go": {"package b_test\n\nimport \"example.com/b\"\n\nfunc external() { b.Hid().Foo() }\n"},
}

func bSource(embedded, field, helper string) string {
	return fmt.Sprintf(`package b

import (
	"example.com/c"
	"example.com/d"
)

type E struct{ %s }

type F struct{ Field %s }

var Var = helper()

func helper() %s { panic(0) }

func Get() E { return E{} }

func in() {
	c.New().Foo()
	c.Twin().Foo()
	d.T{}.Foo()
}
`, embedded, field, helper)
}

func aSource(tail string) string {
	return `package a

import (
	"example.com/b"
	"example.net/ext"
)

func use(e b.E, f b.F, x any) {
	e.Foo()
	e.Bar()
	f.Field.Foo()
	b.Var.Foo()
	b.Get().Foo()
	b.Helper()
	x.(interface{ Get() any }).Get().Baz()
}

func guess() {
	ext.New().Baz()
	ext.New().Solo()
	ext.New().Qux()
}
` + tail
}

// allGoEdges renders every stored edge in full, so that two indexes of equal
// trees compare equal only when their graphs are identical.
func allGoEdges(t *testing.T, idx *Indexer) []string {
	t.Helper()
	var out []string
	for _, s := range idx.Stores() {
		edges, err := s.AllEdges()
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, 2*len(edges))
		for _, e := range edges {
			ids = append(ids, e.Source, e.Target)
		}
		nodes, err := s.GetNodesByIDs(ids)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range edges {
			from, to := nodes[e.Source], nodes[e.Target]
			if from.Language != model.LangGo {
				continue
			}
			name := func(n model.Node) string { return fmt.Sprintf("%s:%d %s", n.FilePath, n.StartLine, n.QualifiedName) }
			out = append(out, name(from)+" -"+string(e.Kind)+"-> "+name(to)+" "+strings.ReplaceAll(store.EdgeKey(e), "\x00", "|"))
		}
	}
	slices.Sort(out)
	return out
}

// allExternalRefs renders every record of a declaration in another module.
func allExternalRefs(t *testing.T, idx *Indexer) []string {
	t.Helper()
	var out []string
	for _, s := range idx.Stores() {
		tracked, err := s.GetAllFiles()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range tracked {
			nodes, err := s.GetNodesByFile(f.Path)
			if err != nil {
				t.Fatal(err)
			}
			for _, n := range nodes {
				refs, err := s.ExternalRefsFrom([]string{n.ID})
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range refs {
					out = append(out, fmt.Sprintf("%s:%d %s =%s=> %s (%s) %s.%s line %d",
						n.FilePath, n.StartLine, n.QualifiedName, r.Kind, r.Package, r.PackageName, r.Receiver, r.Name, r.Line))
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

// goSyncRenames are files and directories that the random edits move back and
// forth.
var goSyncRenames = [][2]string{
	{"c/foo.go", "c/moved.go"},
	{"a/inner", "a/moved"},
	{"b/inner", "b/moved"},
	{"bfork", "bfork2"},
	{"c", "c2"},
}

// goSyncTree maps the files of a tree to their content.
type goSyncTree map[string]string

func (tree goSyncTree) write(t *testing.T, dir string) {
	t.Helper()
	for file, content := range tree {
		writeFile(t, filepath.Join(dir, filepath.FromSlash(file)), content)
	}
}

func (tree goSyncTree) set(t *testing.T, dir, file, content string) {
	t.Helper()
	writeGoSyncFile(t, dir, file, content)
	if content == "" {
		delete(tree, file)
	} else {
		tree[file] = content
	}
}

// rename moves from to to, or back, and reports whether exactly one of them
// existed.
func (tree goSyncTree) rename(t *testing.T, dir, from, to string) bool {
	t.Helper()
	under := func(name string) (files []string) {
		for file := range tree {
			if file == name || strings.HasPrefix(file, name+"/") {
				files = append(files, file)
			}
		}
		return files
	}
	files := under(from)
	if len(files) == 0 {
		from, to = to, from
		files = under(from)
	}
	if len(files) == 0 || len(under(to)) != 0 {
		return false
	}
	target := filepath.Join(dir, filepath.FromSlash(to))
	if err := os.RemoveAll(target); err != nil { // may be left as an empty directory
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(dir, filepath.FromSlash(from)), target); err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		tree[to+strings.TrimPrefix(file, from)] = tree[file]
		delete(tree, file)
	}
	return true
}

func writeGoSyncFile(t *testing.T, dir, file, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(file))
	if content != "" {
		writeFile(t, full, content)
	} else if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func mustInit(t *testing.T, dir string) *Indexer {
	t.Helper()
	idx, res, err := Init(dir, Options{})
	if err != nil || !res.Success {
		t.Fatalf("Init: %v %+v", err, res)
	}
	return idx
}

// TestSyncMatchesFreshIndexAfterRandomEdits applies random series of edits and
// renames, syncing after each, and compares every edge and every record of an
// external reference with those of a fresh index.
func TestSyncMatchesFreshIndexAfterRandomEdits(t *testing.T) {
	files := make([]string, 0, len(goSyncFiles))
	for f := range goSyncFiles {
		files = append(files, f)
	}
	slices.Sort(files)
	isGoMod := func(f string) bool { return strings.HasSuffix(f, "go.mod") }
	goMods := slices.DeleteFunc(slices.Clone(files), func(f string) bool { return !isGoMod(f) })
	sources := slices.DeleteFunc(slices.Clone(files), isGoMod)
	var externalChanges atomic.Int64
	t.Cleanup(func() {
		if n := externalChanges.Load(); !t.Failed() && n < goSyncSeeds {
			t.Errorf("the edits changed external references only %d times", n)
		}
	})
	for seed := range uint64(goSyncSeeds) {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			rnd := rand.New(rand.NewPCG(seed, 1))
			dir := t.TempDir()
			tree := goSyncTree{}
			for _, f := range files {
				versions := goSyncFiles[f]
				tree.set(t, dir, f, versions[rnd.IntN(len(versions))])
			}
			idx := mustInit(t, dir)
			defer func() { _ = idx.Close() }()

			var history []string
			external := map[string]bool{}
			var changed []string // since the last completed update
			for range 12 {
				for range 1 + rnd.IntN(2) {
					pool := sources
					switch rnd.IntN(10) {
					case 0: // rebuilds the index, so keep it rare
						pool = goMods
					case 1:
						r := goSyncRenames[rnd.IntN(len(goSyncRenames))]
						if tree.rename(t, dir, r[0], r[1]) {
							changed = append(changed, r[0], r[1])
							history = append(history, r[0]+" <-> "+r[1])
						}
						continue
					}
					if rnd.IntN(4) == 0 {
						// Edit bodies and move declarations, but change none.
						present := slices.DeleteFunc(slices.Sorted(maps.Keys(tree)), isGoMod)
						f := present[rnd.IntN(len(present))]
						body := strings.Replace(tree[f], "() {", fmt.Sprintf("() { _ = %d;", len(history)), 1)
						tree.set(t, dir, f, "// moved\n\n"+body)
						changed = append(changed, f)
						history = append(history, f+" body")
						continue
					}
					f := pool[rnd.IntN(len(pool))]
					v := rnd.IntN(len(goSyncFiles[f]))
					tree.set(t, dir, f, goSyncFiles[f][v])
					changed = append(changed, f)
					history = append(history, fmt.Sprintf("%s=%d", f, v))
				}
				names := []string{"Sync", "SyncFiles", "Sync", "SyncFiles", "Sync", "SyncFiles", "IndexAll"}
				name := names[rnd.IntN(len(names))]
				if rnd.IntN(4) == 0 {
					at := 1 + rnd.IntN(12)
					history = append(history, fmt.Sprintf("%s interrupted at %d", name, at))
					idx = interruptUpdate(t, dir, idx, name, changed, at)
					continue // with more edits
				}
				history = append(history, name)
				for _, e := range runUpdate(idx, name, changed, Options{}) {
					if e.Severity == "error" {
						t.Fatalf("after %v: %+v", history, e)
					}
				}
				changed = nil

				freshDir := t.TempDir()
				tree.write(t, freshDir)
				fresh := mustInit(t, freshDir)
				want, got := allGoEdges(t, fresh), allGoEdges(t, idx)
				wantRefs := allExternalRefs(t, fresh)
				want, got = append(want, wantRefs...), append(got, allExternalRefs(t, idx)...)
				external[strings.Join(wantRefs, "\n")] = true
				_ = fresh.Close()
				if !slices.Equal(got, want) {
					t.Fatalf("after %v:\n%s", history, diffLines(got, want))
				}
			}
			externalChanges.Add(int64(len(external) - 1))
		})
	}
}

// The module that holds a file decides which of its references are external, so
// a go.mod changes the records of files that no edit touched. An index of one
// module has no other reason to requeue them.
// Both ways to update an index must notice what an edit changes elsewhere.
func TestUpdateRefreshesExternalReferencesOfUntouchedFiles(t *testing.T) {
	files := goSyncTree{
		"go.mod":    "module example.com/one\n\ngo 1.26\n",
		"use/u.go":  "package use\n\nimport (\n\t\"example.com/one/lib\"\n\t\"example.net/ext\"\n)\n\nfunc Use(p ext.Pool) { lib.Do(); p.Take() }\n",
		"lib/li.go": "package lib\n\nfunc Do() {}\n",
	}
	for name, edit := range map[string]struct{ file, content string }{
		"module renamed":     {"go.mod", "module example.com/two\n\ngo 1.26\n"},
		"nested module":      {"use/go.mod", "module example.com/one/use\n\ngo 1.26\n"},
		"go.mod removed":     {"go.mod", ""},
		"import file edited": {"lib/li.go", "package lib\n\nfunc Do() {}\n\nfunc More() {}\n"},
	} {
		for verb, update := range map[string]func(*testing.T, *Indexer){
			"sync": func(t *testing.T, idx *Indexer) { mustSync(t, idx) },
			"index": func(t *testing.T, idx *Indexer) {
				if res := idx.IndexAll(Options{}); !res.Success {
					t.Fatalf("IndexAll = %+v", res)
				}
			},
		} {
			t.Run(name+"/"+verb, func(t *testing.T) {
				dir, freshDir := t.TempDir(), t.TempDir()
				files.write(t, dir)
				idx := mustInit(t, dir)
				defer func() { _ = idx.Close() }()
				writeGoSyncFile(t, dir, edit.file, edit.content)
				update(t, idx)

				files.write(t, freshDir)
				writeGoSyncFile(t, freshDir, edit.file, edit.content)
				fresh := mustInit(t, freshDir)
				defer func() { _ = fresh.Close() }()
				got, want := allExternalRefs(t, idx), allExternalRefs(t, fresh)
				if len(want) == 0 || !slices.Equal(got, want) {
					t.Errorf("records differ from those of a fresh index (%d):\n%s", len(want), diffLines(got, want))
				}
			})
		}
	}
}

func runUpdate(idx *Indexer, name string, changed []string, opts Options) []model.ExtractionError {
	switch name {
	case "Sync":
		return idx.Sync(opts).Errors
	case "SyncFiles":
		return idx.SyncFiles(changed, opts).Errors
	default:
		return idx.IndexAll(opts).Errors
	}
}

// interruptUpdate runs an update that dies at its at-th progress report, if it
// makes that many, and reopens the index as the next process would.
func interruptUpdate(t *testing.T, dir string, idx *Indexer, name string, changed []string, at int) *Indexer {
	t.Helper()
	func() {
		defer func() {
			if r := recover(); r != nil && r != "interrupted" {
				panic(r)
			}
		}()
		reports := 0
		runUpdate(idx, name, changed, Options{OnProgress: func(IndexProgress) {
			if reports++; reports == at {
				panic("interrupted")
			}
		}})
	}()
	if err := idx.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return reopened
}

// An interruption at any step of an update may cost the next one time, but no
// links and no records of external references, and it leaves none behind. The
// next one has an edit of its own, elsewhere.
func TestUpdateAfterInterruption(t *testing.T) {
	for _, name := range []string{"Sync", "SyncFiles", "IndexAll"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for at := 1; at <= 8; at++ {
				dir := t.TempDir()
				tree := goSyncTree{}
				for f, versions := range goSyncFiles {
					tree.set(t, dir, f, versions[0])
				}
				tree.set(t, dir, "a/a.go", goSyncFiles["a/a.go"][2])
				idx := mustInit(t, dir)
				tree.set(t, dir, "a/a.go", goSyncFiles["a/a.go"][0])
				tree.set(t, dir, "c/c.go", goSyncFiles["c/c.go"][3])
				tree.set(t, dir, "b/export_test.go", goSyncFiles["b/export_test.go"][1])
				changed := []string{"a/a.go", "c/c.go", "b/export_test.go"}
				idx = interruptUpdate(t, dir, idx, name, changed, at)

				tree.set(t, dir, "a/other.go", goSyncFiles["a/other.go"][1])
				for _, e := range runUpdate(idx, "SyncFiles", append(changed, "a/other.go"), Options{}) {
					t.Errorf("interrupted at %d: %+v", at, e)
				}
				freshDir := t.TempDir()
				tree.write(t, freshDir)
				fresh := mustInit(t, freshDir)
				if want, got := allGoEdges(t, fresh), allGoEdges(t, idx); !slices.Equal(got, want) {
					t.Errorf("interrupted at %d:\n%s", at, diffLines(got, want))
				}
				if want, got := allExternalRefs(t, fresh), allExternalRefs(t, idx); len(want) == 0 || !slices.Equal(got, want) {
					t.Errorf("interrupted at %d, external references (%d):\n%s", at, len(want), diffLines(got, want))
				}
				for _, st := range idx.Stores() { // the edit removed the only use
					if refs, err := st.ExternalRefsByName([]string{"Take"}); err != nil || len(refs) != 0 {
						t.Errorf("interrupted at %d: records left behind: %+v, %v", at, refs, err)
					}
				}
				_, _ = fresh.Close(), idx.Close()
			}
		})
	}
}

// A type that changes under an unchanged caller, then a body edit, which on its
// own affects no other file.
func TestIndexAllResolvesUnchangedFiles(t *testing.T) {
	dir := t.TempDir()
	tree := goSyncTree{}
	for f, versions := range goSyncFiles {
		tree.set(t, dir, f, versions[0])
	}
	idx := mustInit(t, dir)
	defer func() { _ = idx.Close() }()
	compare := func(after string) {
		freshDir := t.TempDir()
		tree.write(t, freshDir)
		fresh := mustInit(t, freshDir)
		defer func() { _ = fresh.Close() }()
		if want, got := allGoEdges(t, fresh), allGoEdges(t, idx); !slices.Equal(got, want) {
			t.Errorf("after %s:\n%s", after, diffLines(got, want))
		}
	}

	tree.set(t, dir, "c/c.go", goSyncFiles["c/c.go"][3])
	if res := idx.IndexAll(Options{}); !res.Success {
		t.Fatalf("IndexAll = %+v", res)
	}
	compare("index")
	tree.set(t, dir, "c/c.go", strings.Replace(tree["c/c.go"], "return nil", "return new(In)", 1))
	mustSync(t, idx)
	compare("body edit")
}

func diffLines(got, want []string) string {
	var b strings.Builder
	for _, l := range got {
		if !slices.Contains(want, l) {
			b.WriteString("  only after update:  " + l + "\n")
		}
	}
	for _, l := range want {
		if !slices.Contains(got, l) {
			b.WriteString("  only when fresh:    " + l + "\n")
		}
	}
	return b.String()
}

// Module a reaches c only through b, so no import of a names what changes.
func TestSyncRequeuesTransitiveImporters(t *testing.T) {
	for _, tt := range []struct {
		name    string
		start   map[string]int
		file    string
		version int
		has     string // part of an edge that must exist after the sync
		lacks   string
	}{
		{"embedded type", nil, "b/b.go", 1, "use -calls-> d/d.go:5 T::Foo", ""},
		{"field type", nil, "b/b.go", 2, "use -calls-> d/d.go:5 T::Foo", ""},
		{"unexported helper result", nil, "b/b.go", 3, "use -calls-> d/d.go:5 T::Foo", ""},
		{"inferred variable type", nil, "b/b.go", 5, "use -calls-> d/d.go:5 T::Foo", ""},
		{"added method", nil, "c/c.go", 1, "use -calls-> c/c.go:7 T::Bar", ""},
		{"moved method", map[string]int{"c/c.go": 2}, "c/foo.go", 1, "use -calls-> c/foo.go:3 T::Foo", ""},
		{"name heuristic in another package", nil, "a/inner/inner.go", 1, "guess -calls-> a/inner/inner.go:5 I::Baz", ""},
		{"removed build-tagged twin", map[string]int{"c/twin_a.go": 1, "c/twin_b.go": 1}, "c/twin_a.go", 0, "in -calls-> c/twin_b.go:5 Twin", "twin_a.go"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for f, versions := range goSyncFiles {
				writeGoSyncFile(t, dir, f, versions[tt.start[f]])
			}
			idx := mustInit(t, dir)
			defer func() { _ = idx.Close() }()
			writeGoSyncFile(t, dir, tt.file, goSyncFiles[tt.file][tt.version])
			mustSync(t, idx)
			got := strings.Join(allGoEdges(t, idx), "\n")
			if !strings.Contains(got, tt.has) {
				t.Errorf("missing %q in:\n%s", tt.has, got)
			}
			if tt.lacks != "" && strings.Contains(got, tt.lacks) {
				t.Errorf("stale %q in:\n%s", tt.lacks, got)
			}
		})
	}
}
