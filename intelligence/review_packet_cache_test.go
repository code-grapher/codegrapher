package intelligence_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/intelligence"
)

// A report with a model row is never cached: retargeting an ignored alias must
// give the same verdict as a cold evaluation.
func TestReviewPacketModelReportNeverCached(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, root)
	writeRepoFile(t, root, "go.mod", "module example.com/m\n\ngo 1.24\n")
	writeRepoFile(t, root, "a.go", "package m\n\nfunc A() int { return 1 }\n")
	writeRepoFile(t, root, "b.go", "package m\n\nfunc B() int { return 1 }\n")
	runGitCmd(t, root, "add", ".")
	runGitCmd(t, root, "commit", "-q", "-m", "base")
	baseSHA := runGitCmd(t, root, "rev-parse", "HEAD")
	writeRepoFile(t, root, "a.go", "package m\n\nfunc A() int { return 2 }\n")
	writeRepoFile(t, root, "b.go", "package m\n\nfunc B() int { return 2 }\n")
	writeRepoFile(t, root, "spec/features/m/_tests/s1.md", "# s1\nexercises a.go\n")
	writeRepoFile(t, root, "spec/features/m/_tests/s2.md", "# s2\nexercises b.go\n")
	runGitCmd(t, root, "add", ".")
	runGitCmd(t, root, "commit", "-q", "-m", "head")
	head := runGitCmd(t, root, "rev-parse", "HEAD")
	writeRepoFile(t, root, ".git/info/exclude", ".specscore/\n.codegraph/\n.aliases/\n")
	report, _ := json.Marshal(map[string]any{"git_sha": head, "git_dirty": false, "scenarios": []any{
		map[string]any{"file": "spec/features/m/_tests/s1.md", "status": "pass"},
		map[string]any{"file": "spec/features/m/_tests/s2.md", "status": "pass"},
		map[string]any{"file": ".aliases/m.md", "status": "pass", "formal": "model", "evidence_class": "model_proved"},
	}})
	writeRepoFile(t, root, ".specscore/rehearse/latest.json", string(report))
	if err := os.MkdirAll(filepath.Join(root, ".aliases"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, ".aliases/m.md")
	retarget := func(target string) {
		_ = os.Remove(link)
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	idx, _, err := indexer.Init(root, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	newComp := func(cache intelligence.Cache) *intelligence.Compiler {
		return intelligence.NewMultiStoreCompiler(idx.Stores(), intelligence.WithProjectRoot(root), intelligence.WithCache(cache))
	}
	shared := intelligence.NewMemoryCache()
	retarget("../spec/features/m/_tests/s1.md")
	if _, err := newComp(shared).GetReviewPacket(baseSHA, head, intelligence.ReviewPacketOptions{}); err != nil {
		t.Fatal(err)
	}
	retarget("../spec/features/m/_tests/s2.md")
	warm, err := newComp(shared).GetReviewPacket(baseSHA, head, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cold, err := newComp(intelligence.NewMemoryCache()).GetReviewPacket(baseSHA, head, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if warm.Node.CacheHit {
		t.Fatalf("a report with a model row was served from the cache")
	}
	if !slices.Equal(warm.UnknownsAndGaps.UnverifiedModifiedFiles, cold.UnknownsAndGaps.UnverifiedModifiedFiles) {
		t.Fatalf("warm %v != cold %v", warm.UnknownsAndGaps.UnverifiedModifiedFiles, cold.UnknownsAndGaps.UnverifiedModifiedFiles)
	}
}
