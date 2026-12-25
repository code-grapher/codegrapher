package indexer

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/specscore/codegrapher/lock"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

// PackageVersion stamps the index with the engine that built it
// (indexed_with_version metadata, mirroring CodeGraphPackageVersion).
const PackageVersion = "0.1.0"

// ExtractionVersion is the index schema and projection freshness version.
// Version 17 links Go references between the modules of one index; version 19
// records references to modules outside it. Version 18 did so in development
// builds, but left some out. Version 20 also records the uses of them that are
// neither calls nor types in signatures.
const ExtractionVersion = 20

// Phase identifies a stage of an indexing operation.
type Phase string

// Progress phases, mirroring IndexProgress.phase in src/extraction/index.ts.
const (
	PhaseScanning  Phase = "scanning"
	PhaseParsing   Phase = "parsing"
	PhaseStoring   Phase = "storing"
	PhaseResolving Phase = "resolving"
)

// IndexProgress is reported to the OnProgress callback during indexing.
type IndexProgress struct {
	Phase       Phase
	Current     int
	Total       int
	CurrentFile string
}

// IndexResult is the outcome of a full or partial indexing operation.
type IndexResult struct {
	Success      bool
	FilesIndexed int
	FilesSkipped int
	FilesErrored int
	NodesCreated int
	EdgesCreated int
	Errors       []model.ExtractionError
	DurationMs   int64
}

// SyncResult is the outcome of an incremental sync.
type SyncResult struct {
	// LockUnavailable is true when another process owns the cross-process
	// writer lock and no reconciliation was attempted.
	LockUnavailable  bool
	FilesChecked     int
	FilesAdded       int
	FilesModified    int
	FilesRemoved     int
	NodesUpdated     int
	DurationMs       int64
	ChangedFilePaths []string
	// FullReindex is true when Sync escalated to a from-scratch reindex
	// because the index was built by a different scanner/extraction version.
	FullReindex bool
	// Errors records incremental-update diagnostics. Warning-severity entries
	// are recoverable and remain observable for callers; every other severity
	// is fatal and must prevent callers from treating the refresh as successful.
	Errors []model.ExtractionError
}

// Root returns the absolute project root for source retrieval clients.
func (idx *Indexer) Root() string { return idx.root }

// ChangedFiles classifies pending filesystem changes against the index.
type ChangedFiles struct {
	Added    []string
	Modified []string
	Removed  []string
}

// Options configures indexing operations. The zero value is usable.
type Options struct {
	// Workers bounds the extraction goroutine pool (0 = DefaultWorkers).
	Workers int

	// OnProgress, when non-nil, receives progress updates.
	OnProgress func(IndexProgress)

	// Clock returns the current time in Unix milliseconds. Injectable for
	// deterministic tests (0/nil = time.Now).
	Clock func() int64

	// AllowStale applies to OpenReadOnly only: tolerate old-schema databases
	// (and skip legacy WAL ones) so diagnostics can still report. The caller
	// must check Indexer.UpgradeNeeded.
	AllowStale bool
}

// DefaultWorkers is the default extraction pool size.
const DefaultWorkers = 8

func (o Options) workers() int {
	if o.Workers > 0 {
		return o.Workers
	}
	return DefaultWorkers
}

func (o Options) clock() func() int64 {
	if o.Clock != nil {
		return o.Clock
	}
	return func() int64 { return time.Now().UnixMilli() }
}

func (o Options) progress(p IndexProgress) {
	if o.OnProgress != nil {
		o.OnProgress(p)
	}
}

// Indexer is an open codegraph project: the seam embedding consumers use to
// build and maintain the index. Construct with Init or Open.
type Indexer struct {
	root string
	reg  *Registry
	lock *lock.FileLock

	// mu serializes in-process indexing operations (the indexMutex in
	// src/index.ts); the file lock serializes across processes.
	mu sync.Mutex
	// updating is set, under mu, once the stores are marked incomplete. It holds
	// only until the file lock is taken again; see acquireLock.
	updating bool
}

// storeOptsFrom builds store options from indexer Options.
func storeOptsFrom(opts Options) []store.Option {
	var storeOpts []store.Option
	if opts.Clock != nil {
		storeOpts = append(storeOpts, store.WithNowFunc(opts.Clock))
	}
	return storeOpts
}

// Open opens an existing CodeGraph project.
func Open(projectRoot string, opts Options) (*Indexer, error) {
	root, err := filepath.Abs(projectRoot)
	if err != nil {
		return nil, err
	}
	if !IsInitialized(root) {
		return nil, fmt.Errorf("CodeGraph not initialized in %s. Run Init first", root)
	}
	reg, err := OpenRegistry(root, storeOptsFrom(opts)...)
	if err != nil {
		return nil, err
	}
	return newIndexer(root, reg), nil
}

// OpenReadOnly opens an existing CodeGraph project for reading only: nothing
// is migrated, converted or created. A stale-schema or legacy-WAL index fails
// with a *store.NeedsUpgradeError naming `codegrapher sync` and `--refresh`,
// unless opts.AllowStale is set (see OpenRegistryReadOnly and
// Indexer.UpgradeNeeded). Do not call write operations (Sync, IndexAll, ...)
// on the result.
func OpenReadOnly(projectRoot string, opts Options) (*Indexer, error) {
	root, err := filepath.Abs(projectRoot)
	if err != nil {
		return nil, err
	}
	if !IsInitialized(root) {
		return nil, fmt.Errorf("CodeGraph not initialized in %s. Run Init first", root)
	}
	reg, err := OpenRegistryReadOnly(root, opts.AllowStale, storeOptsFrom(opts)...)
	if err != nil {
		return nil, err
	}
	return newIndexer(root, reg), nil
}

// UpgradeNeeded reports, for an index opened with Options.AllowStale, the
// *store.NeedsUpgradeError of the first database that needs a read-write
// upgrade; nil when none does.
func (idx *Indexer) UpgradeNeeded() error { return idx.reg.UpgradeNeeded() }

func newIndexer(root string, reg *Registry) *Indexer {
	return &Indexer{root: root, reg: reg, lock: projectLock(root)}
}

func projectLock(root string) *lock.FileLock {
	return lock.New(filepath.Join(GetCodeGraphDir(root), "codegraph.lock"))
}

// acquireLock takes the cross-process file lock; the caller holds idx.mu. Another
// process may have repaired the index since this one last held the lock, so what
// it knows about the stores' marks no longer counts.
func (idx *Indexer) acquireLock() error {
	if err := idx.lock.Acquire(); err != nil {
		return err
	}
	idx.updating = false
	return nil
}

// ProjectRoot returns the project root directory.
func (idx *Indexer) ProjectRoot() string { return idx.root }

// Registry exposes the per-scope store registry.
func (idx *Indexer) Registry() *Registry { return idx.reg }

// Stores returns every open scope store, ordered deterministically by scope
// key. Query consumers fan out across these and merge.
func (idx *Indexer) Stores() []*store.Store {
	scopes := idx.reg.Scopes()
	sort.Slice(scopes, func(i, j int) bool { return scopes[i].Key() < scopes[j].Key() })
	out := make([]*store.Store, 0, len(scopes))
	stores := idx.reg.Stores()
	for _, sc := range scopes {
		out = append(out, stores[sc])
	}
	return out
}

// StoresFiltered returns the scope stores whose scope key is in scopeKeys,
// ordered deterministically by key. An empty scopeKeys returns all stores
// (identical to Stores). Unknown keys are silently ignored.
func (idx *Indexer) StoresFiltered(scopeKeys []string) []*store.Store {
	if len(scopeKeys) == 0 {
		return idx.Stores()
	}
	want := make(map[string]struct{}, len(scopeKeys))
	for _, k := range scopeKeys {
		want[k] = struct{}{}
		if nodeKey, ok := nodeScopeForFamilyKey(k); ok {
			want[nodeKey] = struct{}{}
		}
	}
	scopes := idx.reg.Scopes()
	sort.Slice(scopes, func(i, j int) bool { return scopes[i].Key() < scopes[j].Key() })
	stores := idx.reg.Stores()
	out := make([]*store.Store, 0, len(scopes))
	for _, sc := range scopes {
		if _, ok := want[sc.Key()]; ok {
			out = append(out, stores[sc])
		}
	}
	return out
}

// nodeScopeForFamilyKey maps a JS/TS-family scope key to its version-matched
// node scope key (e.g. "typescript-v5" -> "node-v5"), so a scoped query for a
// TS/JS scope also surfaces the package.json dependency graph stored in the
// dedicated node scope. Returns false for non-family keys.
func nodeScopeForFamilyKey(key string) (string, bool) {
	for _, lang := range []model.Language{
		model.LangTypeScript, model.LangJavaScript, model.LangTSX, model.LangJSX,
	} {
		prefix := string(lang) + "-"
		if strings.HasPrefix(key, prefix) {
			return string(model.LangNode) + "-" + key[len(prefix):], true
		}
	}
	return "", false
}

// Store returns the primary (lexicographically-first) scope store. It is a
// convenience for single-scope projects and tests; multi-scope consumers must
// use Stores.
func (idx *Indexer) Store() *store.Store {
	scopes := idx.reg.Scopes()
	sort.Slice(scopes, func(i, j int) bool { return scopes[i].Key() < scopes[j].Key() })
	stores := idx.reg.Stores()
	for _, sc := range scopes {
		// The trace projection is a cross-scope side store and must not become
		// the primary code store used by legacy single-store callers.
		if sc.Language == model.Language("trace") || sc.Language == model.Language("semantic") {
			continue
		}
		return stores[sc]
	}
	return nil
}

// ClearAll clears every scope store.
func (idx *Indexer) ClearAll() error {
	for _, s := range idx.Stores() {
		if err := s.Clear(); err != nil {
			return err
		}
	}
	return nil
}

// Close releases the file lock (if held) and closes every scope store.
func (idx *Indexer) Close() error {
	idx.lock.Release()
	return idx.reg.Close()
}

// Uninit closes the index and removes the project's .codegraph directory.
func (idx *Indexer) Uninit() error {
	if err := idx.Close(); err != nil {
		return err
	}
	return RemoveDirectory(idx.root)
}

// Uninit removes the .codegraph directory of a project that isn't open.
func Uninit(projectRoot string) error {
	root, err := filepath.Abs(projectRoot)
	if err != nil {
		return err
	}
	return RemoveDirectory(root)
}

// statMtimeMs returns the file's mtime in whole milliseconds, matching the
// Math.floor(stats.mtimeMs) comparison in the original.
func statMtimeMs(fi os.FileInfo) int64 {
	return fi.ModTime().UnixMilli()
}
