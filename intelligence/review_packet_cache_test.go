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

type spyCache struct {
	intelligence.Cache
	puts map[string]*intelligence.CachedEntry
}

func (s *spyCache) Put(key string, e *intelligence.CachedEntry) error {
	s.puts[key] = e
	return s.Cache.Put(key, e)
}

// A packet cached by a pre-model-evidence binary (key prefix v2) must never be
// reused: it may have credited a model proof as code verification.
func TestReviewPacketOldCacheEntryNotReused(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	repoDir := t.TempDir()
	initGitRepo(t, repoDir)
	writeRepoFile(t, repoDir, "go.mod", "module example.com/c\n\ngo 1.24\n")
	writeRepoFile(t, repoDir, "a.go", "package c\n\nfunc A() int { return 1 }\n")
	runGitCmd(t, repoDir, "add", ".")
	runGitCmd(t, repoDir, "commit", "-q", "-m", "base")
	baseSHA := runGitCmd(t, repoDir, "rev-parse", "HEAD")
	writeRepoFile(t, repoDir, "a.go", "package c\n\nfunc A() int { return 2 }\n")
	runGitCmd(t, repoDir, "add", ".")
	runGitCmd(t, repoDir, "commit", "-q", "-m", "head")
	headSHA := runGitCmd(t, repoDir, "rev-parse", "HEAD")

	idx, _, err := indexer.Init(repoDir, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })

	spy := &spyCache{Cache: intelligence.NewMemoryCache(), puts: map[string]*intelligence.CachedEntry{}}
	comp := intelligence.NewMultiStoreCompiler(idx.Stores(), intelligence.WithProjectRoot(repoDir), intelligence.WithCache(spy))
	if _, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{}); err != nil {
		t.Fatal(err)
	}
	var newKey string
	var entry *intelligence.CachedEntry
	for k, e := range spy.puts {
		if strings.HasPrefix(k, "review-packet:") {
			newKey, entry = k, e
		}
	}
	if entry == nil {
		t.Fatal("no review packet cached")
	}

	// Build a genuine legacy v2 entry: the v2 key layout (no current-HEAD
	// segment), its own neighborhood digest, and a v2-shaped "fresh" payload.
	digestOf := func(key string) string {
		sum := sha256.Sum256([]byte(key + "\n")) // this repo has no rehearse scenarios
		return hex.EncodeToString(sum[:])
	}
	if entry.NeighborhoodDigest != digestOf(newKey) {
		t.Fatalf("digest recipe drifted: %q vs %q", entry.NeighborhoodDigest, digestOf(newKey))
	}
	parts := strings.Split(newKey, ":") // review-packet, v5, base, head, cur-X, root-Y, dirty, fed, depth, target...
	oldKey := "review-packet:v2:" + strings.Join(append(append([]string{}, parts[2:4]...), parts[6:]...), ":")
	var pkt map[string]any
	if err := json.Unmarshal(entry.Payload, &pkt); err != nil {
		t.Fatal(err)
	}
	pkt["rehearse"] = map[string]any{"overallStatus": "fresh-from-old-binary"}
	poisoned := *entry
	poisoned.Payload, _ = json.Marshal(pkt)
	poisoned.Key = oldKey
	poisoned.NeighborhoodDigest = digestOf(oldKey)
	old := intelligence.NewMemoryCache()
	if err := old.Put(oldKey, &poisoned); err != nil {
		t.Fatal(err)
	}

	comp2 := intelligence.NewMultiStoreCompiler(idx.Stores(), intelligence.WithProjectRoot(repoDir), intelligence.WithCache(old))
	got, err := comp2.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Rehearse.OverallStatus == "fresh-from-old-binary" {
		t.Fatalf("reused a packet cached under the old key %q (new key %q)", oldKey, newKey)
	}
}

// A packet cached at one checkout HEAD must never be served at another: the
// freshness check compares the report against the current HEAD.
func TestReviewPacketCacheNotServedAfterHeadAdvances(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	repoDir := t.TempDir()
	initGitRepo(t, repoDir)
	writeRepoFile(t, repoDir, "go.mod", "module example.com/h\n\ngo 1.24\n")
	writeRepoFile(t, repoDir, "a.go", "package h\n\nfunc A() int { return 1 }\n")
	runGitCmd(t, repoDir, "add", ".")
	runGitCmd(t, repoDir, "commit", "-q", "-m", "base")
	baseSHA := runGitCmd(t, repoDir, "rev-parse", "HEAD")
	writeRepoFile(t, repoDir, "a.go", "package h\n\nfunc A() int { return 2 }\n")
	runGitCmd(t, repoDir, "add", ".")
	runGitCmd(t, repoDir, "commit", "-q", "-m", "head")
	headSHA := runGitCmd(t, repoDir, "rev-parse", "HEAD")

	idx, _, err := indexer.Init(repoDir, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	comp := intelligence.NewMultiStoreCompiler(idx.Stores(), intelligence.WithProjectRoot(repoDir), intelligence.WithCache(intelligence.NewMemoryCache()))
	if _, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{}); err != nil {
		t.Fatal(err)
	}
	warm, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil || !warm.Node.CacheHit {
		t.Fatalf("precondition: expected a warm cache hit, err=%v hit=%v", err, warm != nil && warm.Node.CacheHit)
	}
	runGitCmd(t, repoDir, "commit", "-q", "--allow-empty", "-m", "advance HEAD")
	got, err := comp.GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Node.CacheHit {
		t.Fatalf("served a packet cached at a different checkout HEAD")
	}
}

// The report-path validation depends on the repository root, so a packet cached
// in one worktree must not be served in another with identical commits.
func TestReviewPacketCacheNotSharedAcrossWorktrees(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	repoA := t.TempDir()
	initGitRepo(t, repoA)
	writeRepoFile(t, repoA, "go.mod", "module example.com/w\n\ngo 1.24\n")
	writeRepoFile(t, repoA, "a.go", "package w\n\nfunc A() int { return 1 }\n")
	runGitCmd(t, repoA, "add", ".")
	runGitCmd(t, repoA, "commit", "-q", "-m", "base")
	baseSHA := runGitCmd(t, repoA, "rev-parse", "HEAD")
	writeRepoFile(t, repoA, "a.go", "package w\n\nfunc A() int { return 2 }\n")
	runGitCmd(t, repoA, "add", ".")
	runGitCmd(t, repoA, "commit", "-q", "-m", "head")
	headSHA := runGitCmd(t, repoA, "rev-parse", "HEAD")
	repoB := filepath.Join(t.TempDir(), "b")
	runGitCmd(t, repoA, "worktree", "add", "-q", "--detach", repoB, headSHA)

	shared := intelligence.NewMemoryCache()
	var comps [2]*intelligence.Compiler
	for i, root := range []string{repoA, repoB} {
		idx, _, err := indexer.Init(root, indexer.Options{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = idx.Close() })
		comps[i] = intelligence.NewMultiStoreCompiler(idx.Stores(), intelligence.WithProjectRoot(root), intelligence.WithCache(shared))
	}
	if _, err := comps[0].GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{}); err != nil {
		t.Fatal(err)
	}
	warm, err := comps[0].GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil || !warm.Node.CacheHit {
		t.Fatalf("precondition: worktree A should hit its own cache, err=%v", err)
	}
	got, err := comps[1].GetReviewPacket(baseSHA, headSHA, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Node.CacheHit {
		t.Fatalf("worktree B was served worktree A's cached packet")
	}
}

// The verdict must not depend on how the repository root is spelled: warm the
// cache via the real path, then request via a symlinked spelling.
func TestReviewPacketRootSpellingDoesNotChangeVerdict(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realRoot := filepath.Join(parent, "repo")
	linkRoot := filepath.Join(parent, "link")
	if err := os.Mkdir(realRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	initGitRepo(t, realRoot)
	writeRepoFile(t, realRoot, "go.mod", "module example.com/r\n\ngo 1.24\n")
	writeRepoFile(t, realRoot, "a.go", "package r\n\nfunc A() int { return 1 }\n")
	runGitCmd(t, realRoot, "add", ".")
	runGitCmd(t, realRoot, "commit", "-q", "-m", "base")
	baseSHA := runGitCmd(t, realRoot, "rev-parse", "HEAD")
	const scen = "spec/features/r/_tests/s.md"
	writeRepoFile(t, realRoot, "a.go", "package r\n\nfunc A() int { return 2 }\n")
	writeRepoFile(t, realRoot, scen, "# Scenario\nexercises a.go\n")
	runGitCmd(t, realRoot, "add", ".")
	runGitCmd(t, realRoot, "commit", "-q", "-m", "head")
	headSHA := runGitCmd(t, realRoot, "rev-parse", "HEAD")
	report, _ := json.Marshal(map[string]any{"git_sha": headSHA, "git_dirty": false, "scenarios": []any{
		map[string]any{"file": filepath.Join(realRoot, scen), "status": "pass"}, // absolute, real spelling
	}})
	// The report is git-ignored so it can name the HEAD it was recorded at.
	writeRepoFile(t, realRoot, ".git/info/exclude", ".specscore/\n.codegraph/\n")
	writeRepoFile(t, realRoot, ".specscore/rehearse/latest.json", string(report))

	idx, _, err := indexer.Init(realRoot, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	newComp := func(root string, cache intelligence.Cache) *intelligence.Compiler {
		return intelligence.NewMultiStoreCompiler(idx.Stores(), intelligence.WithProjectRoot(root), intelligence.WithCache(cache))
	}
	head := headSHA
	shared := intelligence.NewMemoryCache()
	pa, err := newComp(realRoot, shared).GetReviewPacket(baseSHA, head, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pa.Rehearse.OverallStatus != "fresh" {
		t.Fatalf("precondition: real-root packet should be fresh, got %+v", pa.Rehearse)
	}
	cold, err := newComp(linkRoot, intelligence.NewMemoryCache()).GetReviewPacket(baseSHA, head, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	warm, err := newComp(linkRoot, shared).GetReviewPacket(baseSHA, head, intelligence.ReviewPacketOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if pa.Rehearse.OverallStatus != cold.Rehearse.OverallStatus || warm.Rehearse.OverallStatus != cold.Rehearse.OverallStatus {
		t.Fatalf("root spelling changed the verdict: real=%s symlink-cold=%s symlink-warm=%s",
			pa.Rehearse.OverallStatus, cold.Rehearse.OverallStatus, warm.Rehearse.OverallStatus)
	}
}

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
