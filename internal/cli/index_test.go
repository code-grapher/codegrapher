package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/coverage"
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

// Coverage comes from outside the source tree, so no re-index may lose it.
func TestIndexKeepsCoverage(t *testing.T) {
	const profile = "mode: set\n" +
		"example.com/fx/widget.go:21.1,21.24 2 0\n" +
		"example.com/fx/widget.go:22.1,22.25 1 1\n" +
		"example.com/fx/other.go:3.1,3.25 1 0\n"
	index := func(args ...string) func(t *testing.T, root string) {
		return func(t *testing.T, root string) {
			command := newIndexCmd()
			command.SetArgs(append(args, "--quiet", root))
			if err := command.Execute(); err != nil {
				t.Fatal(err)
			}
		}
	}
	interrupted := func(at int) func(t *testing.T, root string) {
		return func(t *testing.T, root string) {
			idx, err := indexer.Open(root, indexer.Options{})
			if err != nil {
				t.Fatal(err)
			}
			func() {
				defer func() {
					if r := recover(); r != "interrupted" {
						t.Fatalf("the index was not interrupted: %v", r)
					}
				}()
				reports := 0
				idx.IndexAll(indexer.Options{OnProgress: func(indexer.IndexProgress) {
					if reports++; reports == at {
						panic("interrupted")
					}
				}})
			}()
			if err := idx.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	remove := func(t *testing.T, root string) {
		if err := os.Remove(filepath.Join(root, "other.go")); err != nil {
			t.Fatal(err)
		}
	}
	edit := func(t *testing.T, root string) {
		if err := os.WriteFile(filepath.Join(root, "other.go"), []byte("package fx\n\nfunc Other() {}\n\n// edited\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	type steps = []func(t *testing.T, root string)
	both, first := []string{"Rename", "Other"}, []string{"Rename"}
	for _, tt := range []struct {
		name  string
		steps steps
		want  []string // functions with current coverage
		stale []string
	}{
		{"plain", steps{index()}, both, nil},
		{"force", steps{index("--force")}, both, nil},
		{"changed file", steps{edit, index()}, first, []string{"other.go"}},
		{"deleted file", steps{remove, index()}, first, []string{"other.go"}},
		{"interrupted while storing", steps{interrupted(4), index()}, both, nil},
		{"interrupted twice", steps{interrupted(1), interrupted(6), index()}, both, nil},
		{"interrupted, then a changed file", steps{interrupted(4), edit, index()}, first, []string{"other.go"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := newContextFixture(t)
			if err := os.WriteFile(filepath.Join(root, "other.go"), []byte("package fx\n\nfunc Other() { println() }\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			index()(t, root)
			idx, err := indexer.Open(root, indexer.Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range idx.Stores() {
				if _, err := coverage.NewIngestor().Ingest(context.Background(), s, strings.NewReader(profile), coverage.Options{Root: root}); err != nil {
					t.Fatal(err)
				}
			}
			if err := idx.Close(); err != nil {
				t.Fatal(err)
			}

			for _, step := range tt.steps {
				step(t, root)
			}

			if idx, err = indexer.Open(root, indexer.Options{}); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = idx.Close() }()
			targets, err := coverageTargets(idx.Stores())
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, target := range targets {
				got = append(got, target.QualifiedName)
				if target.Freshness != "current" {
					t.Errorf("%s is %s", target.QualifiedName, target.Freshness)
				}
			}
			stale, err := staleCoverageFiles(idx.Stores())
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) || !slices.Equal(stale, tt.stale) {
				t.Errorf("coverage of %v, stale %v; want %v, %v", got, stale, tt.want, tt.stale)
			}
		})
	}
}
