package cli

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/model"
)

// A plain and a forced index both resolve unchanged files again. The shell
// script puts another store before the Go one.
func TestIndexRebuildsEveryStore(t *testing.T) {
	const caller = "package app\n\nimport \"example.com/lib\"\n\nfunc Run() { lib.New().Foo() }\n"
	const before = "package lib\n\ntype A struct{}\n\nfunc (A) Foo() {}\n\ntype B struct{}\n\nfunc (B) Foo() {}\n\nfunc New() A { panic(0) }\n"
	const after = "package lib\n\ntype A struct{}\n\nfunc (A) Foo() {}\n\ntype B struct{}\n\nfunc (B) Foo() {}\n\nfunc New() B { panic(0) }\n"
	for _, args := range [][]string{{"--quiet"}, {"--quiet", "--force"}} {
		t.Run(args[len(args)-1], func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range map[string]string{
				"app/go.mod": "module example.com/app\n\ngo 1.26\n", "app/app.go": caller,
				"lib/go.mod": "module example.com/lib\n\ngo 1.26\n", "lib/lib.go": before,
				"run.sh": "#!/bin/sh\nrun() { echo hi; }\nrun\n",
			} {
				path := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			idx, res, err := indexer.Init(dir, indexer.Options{})
			if err != nil || !res.Success {
				t.Fatalf("Init: %v %+v", err, res)
			}
			if err := idx.Close(); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "lib", "lib.go"), []byte(after), 0o644); err != nil {
				t.Fatal(err)
			}

			command := newIndexCmd()
			command.SetArgs(append(slices.Clone(args), dir))
			if err := command.Execute(); err != nil {
				t.Fatal(err)
			}

			idx, err = indexer.Open(dir, indexer.Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = idx.Close() }()
			var called []string
			for _, s := range idx.Stores() {
				edges, err := s.AllEdges()
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range edges {
					from, _ := s.GetNodeByID(e.Source)
					to, _ := s.GetNodeByID(e.Target)
					if e.Kind == model.EdgeCalls && from != nil && to != nil && from.Name == "Run" {
						called = append(called, to.QualifiedName)
					}
				}
			}
			slices.Sort(called)
			if want := []string{"B::Foo", "New"}; !slices.Equal(called, want) {
				t.Errorf("Run calls %v, want %v", called, want)
			}
		})
	}
}
