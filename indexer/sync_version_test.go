package indexer

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/store"
)

// These tests cover the version-gated reindex behavior (spec feature
// version-gated-reindex): Sync does an additive update when the stored
// scanner/extraction version matches the running binary, and escalates to a
// full from-scratch reindex when either differs or is missing.

func setMeta(t *testing.T, idx *Indexer, key, val string) {
	t.Helper()
	if err := idx.Store().SetMetadata(key, val); err != nil {
		t.Fatalf("SetMetadata(%q): %v", key, err)
	}
}

func storedMeta(t *testing.T, idx *Indexer, key string) string {
	t.Helper()
	v, err := idx.Store().GetMetadata(key)
	if err != nil {
		t.Fatalf("GetMetadata(%q): %v", key, err)
	}
	return v
}

// AC-1: matching version → additive sync, only changed files re-extracted.
func TestSyncAdditiveWhenVersionMatches(t *testing.T) {
	dir, idx := newSyncProject(t)
	target := filepath.Join(dir, "src", "index.ts")
	touchPast(t, target)
	writeFile(t, target, "export function goodbye() { return 'farewell'; }")

	res := idx.Sync(Options{})
	if res.FullReindex {
		t.Fatalf("FullReindex = true, want false when version matches")
	}
	if res.FilesModified != 1 {
		t.Fatalf("FilesModified = %d, want 1 (additive)", res.FilesModified)
	}
	if !hasNodeNamed(t, idx, "goodbye") {
		t.Error("goodbye not in graph after additive sync")
	}
}

// AC-2: stored scanner version differs → full reindex + re-stamp.
func TestSyncEscalatesOnScannerVersionMismatch(t *testing.T) {
	_, idx := newSyncProject(t)
	setMeta(t, idx, "indexed_with_version", "0.0.0-old")

	res := idx.Sync(Options{}) // no file changes

	if !res.FullReindex {
		t.Fatalf("FullReindex = false, want true when scanner version changed")
	}
	if got := storedMeta(t, idx, "indexed_with_version"); got != PackageVersion {
		t.Errorf("indexed_with_version = %q, want %q (re-stamped)", got, PackageVersion)
	}
	if !hasNodeNamed(t, idx, "hello") {
		t.Error("hello missing after full reindex (index should be rebuilt from disk)")
	}
}

// AC-3: stored extraction version differs → full reindex + re-stamp.
func TestSyncEscalatesOnExtractionVersionMismatch(t *testing.T) {
	_, idx := newSyncProject(t)
	setMeta(t, idx, "indexed_with_extraction_version", "0")

	res := idx.Sync(Options{})

	if !res.FullReindex {
		t.Fatalf("FullReindex = false, want true when extraction version changed")
	}
	want := strconv.Itoa(ExtractionVersion)
	if got := storedMeta(t, idx, "indexed_with_extraction_version"); got != want {
		t.Errorf("indexed_with_extraction_version = %q, want %q (re-stamped)", got, want)
	}
}

// AC-4: missing version metadata (pre-feature index) → full reindex.
func TestSyncEscalatesWhenVersionMetadataMissing(t *testing.T) {
	_, idx := newSyncProject(t)
	setMeta(t, idx, "indexed_with_version", "") // GetMetadata("") == absent

	res := idx.Sync(Options{})

	if !res.FullReindex {
		t.Fatalf("FullReindex = false, want true when version metadata is missing")
	}
}

func TestRefreshForReadHonorsStaleExtractionVersion(t *testing.T) {
	dir, idx := newSyncProject(t)
	setMeta(t, idx, "indexed_with_extraction_version", "0")
	writeFile(t, filepath.Join(dir, "src", "index.ts"), "export function refreshed() {}")
	res, err := idx.RefreshForRead(Options{})
	if err != nil || !res.FullReindex {
		t.Fatalf("RefreshForRead = %+v, %v; want successful full rebuild", res, err)
	}
	if !hasNodeNamed(t, idx, "refreshed") {
		t.Fatal("stale-version refresh did not rebuild current source")
	}
}

func TestRefreshForReadRebuildsWhenAnyScopeVersionIsStale(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "package.json"), `{"devDependencies":{"typescript":"5.0.0"}}`)
	writeFile(t, filepath.Join(dir, "src", "a.ts"), "export function A() {}")
	idx, _, err := Init(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	stores := idx.Stores()
	if len(stores) < 2 {
		t.Skip("fixture did not create multiple scopes")
	}
	if err := stores[1].SetMetadata("indexed_with_extraction_version", "0"); err != nil {
		t.Fatal(err)
	}
	res, err := idx.RefreshForRead(Options{})
	if err != nil || !res.FullReindex {
		t.Fatalf("multi-scope refresh = %+v, %v", res, err)
	}
}

func TestStaleVersionRebuildStampsUsableIndexWithSkipWarning(t *testing.T) {
	dir, idx := newSyncProject(t)
	setMeta(t, idx, "indexed_with_extraction_version", "0")
	writeFile(t, filepath.Join(dir, "src", "good.ts"), "export function Good() {}")
	writeFile(t, filepath.Join(dir, "src", "index.ts"), strings.Repeat("x", MaxFileSize+1))
	res := idx.Sync(Options{})
	if len(res.Errors) == 0 {
		t.Fatal("partial rebuild errors = none")
	}
	if got := storedMeta(t, idx, "indexed_with_extraction_version"); got != strconv.Itoa(ExtractionVersion) {
		t.Fatalf("usable rebuild version = %q, want current", got)
	}
}

// A plain index of an unchanged tree must not certify data an older version
// extracted or resolved: like sync, it rebuilds.
func TestIndexAllRebuildsOnVersionMismatch(t *testing.T) {
	_, idx := newGoModulesProject(t)
	want := goEdges(t, idx)
	for _, s := range idx.Stores() {
		if err := s.SetMetadata("indexed_with_extraction_version", "16"); err != nil {
			t.Fatal(err)
		}
	}
	// What a version 16 index of these modules looked like: no links.
	if err := idx.Store().ReplaceHeuristicEdges("implements", nil); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"app/main.go", "lib/db/db.go"} {
		s := storeOf(t, idx, file)
		if err := s.RequeueReferences(file, goReferenceKinds, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !idx.VersionStale() {
		t.Error("VersionStale = false for a version 16 index")
	}

	res := idx.IndexAll(Options{})
	if !res.Success || res.FilesIndexed == 0 {
		t.Fatalf("IndexAll = %+v, want a rebuild", res)
	}
	if got := goEdges(t, idx); !slices.Equal(got, want) {
		t.Errorf("edges after index:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	if idx.VersionStale() {
		t.Error("VersionStale = true after a rebuild")
	}
	if again := idx.IndexAll(Options{}); !again.Success || again.FilesIndexed == 0 && again.NodesCreated != 0 {
		t.Errorf("second IndexAll = %+v", again)
	}
}

func storeOf(t *testing.T, idx *Indexer, file string) *store.Store {
	t.Helper()
	for _, s := range idx.Stores() {
		if rec, err := s.GetFileByPath(file); err != nil {
			t.Fatal(err)
		} else if rec != nil {
			return s
		}
	}
	t.Fatalf("%s is not indexed", file)
	return nil
}
