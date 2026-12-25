package indexer

import (
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

// goSyncFiles lists the versions each file of a multi-module tree can take. An
// empty version means that the file does not exist. Module a imports b, which
// imports c and d; a imports neither of those.
var goSyncFiles = map[string][]string{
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
	},
	"b/util.go": {
		"",
		"package b\n\nfunc Helper() {}\n\nfunc Foo() {}\n",
		"package b\n\ntype other struct{}\n\nfunc (other) Baz() {}\n",
	},
	"a/a.go": {
		aSource(""),
		aSource("\nfunc extra() { b.Get().Bar() }\n"),
	},
	"a/other.go": {"", "package a\n\ntype local struct{}\n\nfunc (local) Baz() {}\n"},
	"a/dup.go":   {"", "package a\n\ntype local2 struct{}\n\nfunc (local2) Baz() {}\n"},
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

import "example.com/b"

func use(e b.E, f b.F, x any) {
	e.Foo()
	e.Bar()
	f.Field.Foo()
	b.Var.Foo()
	b.Get().Foo()
	b.Helper()
	x.(interface{ Get() any }).Get().Baz()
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

func writeGoSyncTree(t *testing.T, dir string, state map[string]int) {
	t.Helper()
	for _, m := range []string{"a", "b", "c", "d"} {
		writeFile(t, filepath.Join(dir, m, "go.mod"), "module example.com/"+m+"\n\ngo 1.26\n")
	}
	for file, version := range state {
		writeGoSyncFile(t, dir, file, goSyncFiles[file][version])
	}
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

// TestSyncMatchesFreshIndexAfterRandomEdits applies random series of edits,
// syncing after each, and compares every edge with those of a fresh index.
func TestSyncMatchesFreshIndexAfterRandomEdits(t *testing.T) {
	files := make([]string, 0, len(goSyncFiles))
	for f := range goSyncFiles {
		files = append(files, f)
	}
	slices.Sort(files)
	for seed := range uint64(6) {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 1))
			state := map[string]int{}
			for _, f := range files {
				state[f] = rnd.IntN(len(goSyncFiles[f]))
			}
			dir := t.TempDir()
			writeGoSyncTree(t, dir, state)
			idx := mustInit(t, dir)
			defer func() { _ = idx.Close() }()

			for step := range 12 {
				var edits []string
				for range 1 + rnd.IntN(2) {
					f := files[rnd.IntN(len(files))]
					state[f] = rnd.IntN(len(goSyncFiles[f]))
					writeGoSyncFile(t, dir, f, goSyncFiles[f][state[f]])
					edits = append(edits, fmt.Sprintf("%s=%d", f, state[f]))
				}
				if step%2 == 0 {
					mustSync(t, idx)
				} else if res := idx.SyncFiles(editedFiles(edits), Options{}); len(res.Errors) != 0 {
					t.Fatalf("sync files: %+v", res.Errors)
				}

				freshDir := t.TempDir()
				writeGoSyncTree(t, freshDir, state)
				fresh := mustInit(t, freshDir)
				want, got := allGoEdges(t, fresh), allGoEdges(t, idx)
				_ = fresh.Close()
				if !slices.Equal(got, want) {
					t.Fatalf("step %d, after %v (state %v):\n%s", step, edits, state, diffLines(got, want))
				}
			}
		})
	}
}

func editedFiles(edits []string) []string {
	var out []string
	for _, e := range edits {
		file, _, _ := strings.Cut(e, "=")
		if !slices.Contains(out, file) {
			out = append(out, file)
		}
	}
	return out
}

func diffLines(got, want []string) string {
	var b strings.Builder
	for _, l := range got {
		if !slices.Contains(want, l) {
			b.WriteString("  only after sync:  " + l + "\n")
		}
	}
	for _, l := range want {
		if !slices.Contains(got, l) {
			b.WriteString("  only when fresh:  " + l + "\n")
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
		{"added method", nil, "c/c.go", 1, "use -calls-> c/c.go:7 T::Bar", ""},
		{"moved method", map[string]int{"c/c.go": 2}, "c/foo.go", 1, "use -calls-> c/foo.go:3 T::Foo", ""},
		{"removed build-tagged twin", map[string]int{"c/twin_a.go": 1, "c/twin_b.go": 1}, "c/twin_a.go", 0, "in -calls-> c/twin_b.go:5 Twin", "twin_a.go"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			state := map[string]int{}
			for f := range goSyncFiles {
				state[f] = tt.start[f]
			}
			dir := t.TempDir()
			writeGoSyncTree(t, dir, state)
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
