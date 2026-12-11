package intelligence_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// swapOnGet replaces the report inside the cache lookup, i.e. after the request
// captured its bytes and before dependency hashes are computed.
type swapOnGet struct {
	intelligence.Cache
	swap func()
	done bool
}

func (s *swapOnGet) Get(key string) (*intelligence.CachedEntry, bool) {
	if !s.done && s.swap != nil {
		s.done = true
		s.swap()
	}
	return s.Cache.Get(key)
}

// The cached dependency hash must describe the captured report bytes: swapping
// the report mid-request must not bind a verdict to the new report's hash.
func TestReviewPacketCacheHashesCapturedReportBytes(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, root)
	writeRepoFile(t, root, "go.mod", "module example.com/h\n\ngo 1.24\n")
	writeRepoFile(t, root, "a.go", "package h\n\nfunc A() int { return 1 }\n")
	runGitCmd(t, root, "add", ".")
	runGitCmd(t, root, "commit", "-q", "-m", "base")
	baseSHA := runGitCmd(t, root, "rev-parse", "HEAD")
	writeRepoFile(t, root, "a.go", "package h\n\nfunc A() int { return 2 }\n")
	writeRepoFile(t, root, "spec/features/h/_tests/s.md", "# s\nexercises a.go\n")
	runGitCmd(t, root, "add", ".")
	runGitCmd(t, root, "commit", "-q", "-m", "head")
	head := runGitCmd(t, root, "rev-parse", "HEAD")
	writeRepoFile(t, root, ".git/info/exclude", ".specscore/\n.codegraph/\n")
	report := func(status string) string {
		b, _ := json.Marshal(map[string]any{"git_sha": head, "git_dirty": false, "scenarios": []any{
			map[string]any{"file": "spec/features/h/_tests/s.md", "status": status}}})
		return string(b)
	}
	writeRepoFile(t, root, ".specscore/rehearse/latest.json", report("pass"))
	idx, _, err := indexer.Init(root, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	mem := intelligence.NewMemoryCache()
	swap := &swapOnGet{Cache: mem, swap: func() {
		writeRepoFile(t, root, ".specscore/rehearse/latest.json", report("fail"))
	}}
	comp := func(c intelligence.Cache) *intelligence.Compiler {
		return intelligence.NewMultiStoreCompiler(idx.Stores(), intelligence.WithProjectRoot(root), intelligence.WithCache(c))
	}
	first, err := comp(swap).GetReviewPacket(baseSHA, head, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if first.Rehearse.OverallStatus != "fresh" {
		t.Fatalf("precondition: the captured pass report should evaluate fresh, got %s", first.Rehearse.OverallStatus)
	}
	// The report on disk is now the failing one; a second request over the same
	// cache must not be served the pass verdict.
	second, err := comp(mem).GetReviewPacket(baseSHA, head, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Rehearse.OverallStatus != "failing" {
		t.Fatalf("a verdict computed from the pass bytes was bound to the fail report: %s", second.Rehearse.OverallStatus)
	}
}

// An ordinary report that changed on disk after indexing keeps main's
// dependency format: disk:<sha of the captured bytes>|store:<indexed hash>, with
// IndexStale set.
func TestReviewPacketReportDependencyKeepsStoreSuffix(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, root)
	writeRepoFile(t, root, "go.mod", "module example.com/d\n\ngo 1.24\n")
	writeRepoFile(t, root, "a.go", "package d\n\nfunc A() int { return 1 }\n")
	runGitCmd(t, root, "add", ".")
	runGitCmd(t, root, "commit", "-q", "-m", "base")
	baseSHA := runGitCmd(t, root, "rev-parse", "HEAD")
	writeRepoFile(t, root, "a.go", "package d\n\nfunc A() int { return 2 }\n")
	writeRepoFile(t, root, "spec/features/d/_tests/s.md", "# s\nexercises a.go\n")
	runGitCmd(t, root, "add", ".")
	runGitCmd(t, root, "commit", "-q", "-m", "head")
	head := runGitCmd(t, root, "rev-parse", "HEAD")
	report := func(status string) string {
		b, _ := json.Marshal(map[string]any{"git_sha": head, "git_dirty": false, "scenarios": []any{
			map[string]any{"file": "spec/features/d/_tests/s.md", "status": status}}})
		return string(b)
	}
	writeRepoFile(t, root, ".specscore/rehearse/latest.json", report("pass"))
	idx, _, err := indexer.Init(root, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	failing := report("fail")
	writeRepoFile(t, root, ".specscore/rehearse/latest.json", failing)
	sum := sha256.Sum256([]byte(failing))
	pkt, err := intelligence.NewMultiStoreCompiler(idx.Stores(), intelligence.WithProjectRoot(root)).
		GetReviewPacket(baseSHA, head, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	got := pkt.Node.DependencyHashes[".specscore/rehearse/latest.json"]
	if want := "disk:" + hex.EncodeToString(sum[:]) + "|store:"; !strings.HasPrefix(got, want) || !pkt.Node.IndexStale {
		t.Fatalf("dependency %q (IndexStale=%v), want prefix %q", got, pkt.Node.IndexStale, want)
	}
}
