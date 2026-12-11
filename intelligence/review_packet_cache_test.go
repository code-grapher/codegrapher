package intelligence_test

import (
	"encoding/json"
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

	// Seed the legacy (v2) key with a poisoned "fresh" packet; the cache holds only it.
	var pkt map[string]any
	if err := json.Unmarshal(entry.Payload, &pkt); err != nil {
		t.Fatal(err)
	}
	pkt["rehearse"] = map[string]any{"overallStatus": "fresh-from-old-binary"}
	poisoned := *entry
	poisoned.Payload, _ = json.Marshal(pkt)
	oldKey := strings.Replace(newKey, "review-packet:v4:", "review-packet:v2:", 1)
	poisoned.Key = oldKey
	if newKey == oldKey && !strings.HasPrefix(newKey, "review-packet:v2:") {
		t.Fatalf("unexpected key %q", newKey)
	}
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
