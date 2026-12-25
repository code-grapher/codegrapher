package indexer

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"

	"github.com/specscore/codegrapher/internal/extract"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/resolve"
	"github.com/specscore/codegrapher/scope"
	"github.com/specscore/codegrapher/semantic"
	"github.com/specscore/codegrapher/store"
	"github.com/specscore/codegrapher/trace"
)

// lockUnavailableMessage mirrors the error message the original returns when
// the cross-process file lock is held.
const lockUnavailableMessage = "Could not acquire file lock - another process may be indexing"

// Init initializes a new CodeGraph project: creates the .codegraph directory
// and database, then runs a full index (scan → concurrent extraction →
// batched store writes → resolution → maintenance) and stamps the project
// metadata. Mirrors CodeGraph.init(root, {index: true}).
func Init(projectRoot string, opts Options) (*Indexer, IndexResult, error) {
	root, err := filepath.Abs(projectRoot)
	if err != nil {
		return nil, IndexResult{}, err
	}
	if IsInitialized(root) {
		return nil, IndexResult{}, fmt.Errorf("CodeGraph already initialized in %s", root)
	}
	if err := CreateDirectory(root); err != nil {
		return nil, IndexResult{}, err
	}
	reg, err := OpenRegistry(root, storeOptsFrom(opts)...)
	if err != nil {
		return nil, IndexResult{}, err
	}
	idx := newIndexer(root, reg)
	idx.mu.Lock()
	defer idx.mu.Unlock()
	// Readers find the index as soon as it has a store. That one is therefore
	// created under the lock and incomplete, so that they never take the empty
	// index for a complete one, even if this process dies before it is filled.
	if err := idx.acquireLock(); err != nil {
		return idx, lockUnavailableResult(), nil
	}
	defer idx.lock.Release()
	if _, err := reg.createStore(scope.Scope{Language: model.LangUnknown, Version: "1"}, store.WithInitialMetadata(updateIncompleteKey, "1")); err != nil {
		return nil, IndexResult{}, err
	}
	return idx, idx.rebuildLocked(opts), nil
}

// scopeStoreForFile returns the scope store a project-relative file belongs to,
// creating the scope database on first use.
func (idx *Indexer) scopeStoreForFile(relPath string, lang model.Language) (*store.Store, error) {
	ver := scope.DetectVersion(idx.root, filepath.Join(idx.root, relPath), lang)
	return idx.reg.Store(scope.Scope{Language: scopeLanguage(lang), Version: ver})
}

// scopeLanguage maps a detection language to its storage-partition language.
// go.mod folds into the Go partition and package.json into the Node partition,
// so module/dependency nodes are co-located with the source they govern.
func scopeLanguage(lang model.Language) model.Language {
	switch lang {
	case model.LangGoMod:
		return model.LangGo
	case model.LangPackageJSON:
		return model.LangNode
	default:
		return lang
	}
}

// aggregateStats sums node/edge/file counts across every scope store.
func (idx *Indexer) aggregateStats() (store.GraphStats, error) {
	var agg store.GraphStats
	for _, s := range idx.Stores() {
		st, err := s.GetStats()
		if err != nil {
			return store.GraphStats{}, err
		}
		agg.NodeCount += st.NodeCount
		agg.EdgeCount += st.EdgeCount
		agg.FileCount += st.FileCount
	}
	return agg, nil
}

// IndexAll indexes every source file in the project. It holds the in-process
// mutex and the cross-process file lock for the duration; when the file lock
// is held elsewhere it returns a failed result (not an error), like the
// original.
func (idx *Indexer) IndexAll(opts Options) IndexResult {
	idx.mu.Lock()
	defer idx.mu.Unlock()

	if err := idx.acquireLock(); err != nil {
		return lockUnavailableResult()
	}
	defer idx.lock.Release()
	return idx.rebuildLocked(opts)
}

func lockUnavailableResult() IndexResult {
	return IndexResult{
		Success: false,
		Errors: []model.ExtractionError{
			{Message: lockUnavailableMessage, Severity: "error"},
		},
	}
}

// rebuildLocked is IndexAll for a caller that holds idx.mu and the file lock.
func (idx *Indexer) rebuildLocked(opts Options) IndexResult {
	if err := idx.invalidateGitHead(); err != nil {
		return IndexResult{Success: false, Errors: []model.ExtractionError{{Message: err.Error(), Severity: "error", Code: "git_head_metadata_error"}}}
	}
	observedHead, gitRepo := gitHead(idx.root)
	dirtyBefore := workingTreeDirty(idx.root)
	// Start over: storing skips unchanged files, whose links would then not be
	// resolved against the changed ones.
	if err := idx.clearForRebuild(); err != nil {
		return IndexResult{Success: false, Errors: []model.ExtractionError{{Message: err.Error(), Severity: "error", Code: "clear_error"}}}
	}
	result := idx.indexAllLocked(opts)
	if gitRepo && result.Success {
		// Record the base commit the full build matches (see Sync).
		_ = idx.markGitHeadIfCurrent(observedHead, dirtyBefore)
	}
	return result
}

// indexVersionStale reports whether the stored index was built by a different
// scanner or extraction version than the running binary — or predates version
// stamping entirely (missing metadata reads as ""). Read from the primary
// scope store, which carries the same stamp as every other scope.
func (idx *Indexer) indexVersionStale() bool {
	stores := idx.Stores()
	if len(stores) == 0 {
		return true
	}
	for _, s := range stores {
		v, err := s.GetMetadata("indexed_with_version")
		if err != nil || v != PackageVersion {
			return true
		}
		ev, err := s.GetMetadata("indexed_with_extraction_version")
		if err != nil || ev != strconv.Itoa(ExtractionVersion) {
			return true
		}
	}
	return false
}

// VersionStale reports whether another version of codegrapher built the index.
// Its answers may then miss or misplace links until a sync rebuilds it.
func (idx *Indexer) VersionStale() bool { return idx.indexVersionStale() }

// indexAllLocked indexes every source file into stores that the caller cleared
// with clearForRebuild. The caller MUST already hold idx.mu and the cross-process
// file lock: IndexAll and Init acquire them, and Sync's version-gated escalation already
// holds them.
func (idx *Indexer) indexAllLocked(opts Options) IndexResult {
	now := opts.clock()
	start := now()
	result := IndexResult{}

	before, err := idx.aggregateStats()
	if err != nil {
		result.Errors = append(result.Errors, model.ExtractionError{
			Message: err.Error(), Severity: "error",
		})
		result.DurationMs = now() - start
		return result
	}

	// Phase 1: scan.
	opts.progress(IndexProgress{Phase: PhaseScanning})
	files := ScanDirectory(idx.root)

	// Phase 2: concurrent extraction, serialized store writes.
	idx.extractAndStore(files, opts, &result)

	// Phase 3: resolution. The files that were stored get their links even if
	// others failed.
	var resolved IndexResult
	if result.FilesIndexed > 0 {
		idx.resolveAll(opts, &resolved)
		result.Errors = append(result.Errors, resolved.Errors...)
	}
	if result.FilesErrored == 0 { // else the coverage of an unread file waits for its nodes
		for _, s := range idx.Stores() {
			if err := s.DropOrphanCoverage(); err != nil {
				result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "warning", Code: "coverage_error"})
			}
		}
	}
	result.Success = !hasSevereError(result.Errors)
	stored := result.Success

	// Phase 4: maintenance, projections, then metadata. Clearing emptied the
	// semantic projection too, so files that failed do not hold it up.
	complete := !hasSevereError(resolved.Errors) && (stored || result.FilesIndexed > 0)
	if complete {
		if result.FilesIndexed > 0 {
			for _, s := range idx.Stores() {
				s.RunMaintenance()
			}
			if err := idx.indexTrace(); err != nil {
				complete = false
				result.Errors = append(result.Errors, model.ExtractionError{
					Message: err.Error(), Severity: "error", Code: "trace_index_error",
				})
			}
		}
		if err := idx.indexSemantic(); err != nil {
			complete = false
			result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "semantic_index_error"})
		}
		result.Success = !hasSevereError(result.Errors)
	}
	// A revision stamp is a freshness certificate, so write it only after the
	// whole rebuild.
	if result.Success {
		for _, s := range idx.Stores() {
			if err := s.SetMetadata("indexed_with_version", PackageVersion); err != nil {
				result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "metadata_error"})
			}
			if err := s.SetMetadata("indexed_with_extraction_version", strconv.Itoa(ExtractionVersion)); err != nil {
				result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "metadata_error"})
			}
		}
		result.Success = !hasSevereError(result.Errors)
	}
	if complete {
		if err := idx.completeUpdate(func(string) bool { return true }, opts); err != nil {
			result.Errors = append(result.Errors, *err)
		}
	}
	if stored && result.FilesIndexed > 0 {
		if after, err := idx.aggregateStats(); err == nil {
			result.NodesCreated = after.NodeCount - before.NodeCount
			result.EdgesCreated = after.EdgeCount - before.EdgeCount
		}
	}
	result.DurationMs = now() - start
	return result
}

const traceScopeVersion = "1"

func (idx *Indexer) indexTrace() error {
	projection, err := idx.reg.Store(scope.Scope{Language: model.Language("trace"), Version: traceScopeVersion})
	if err != nil {
		return fmt.Errorf("trace: open projection: %w", err)
	}
	if err := trace.Index(idx.root, idx.Stores(), projection); err != nil {
		return err
	}
	_ = projection.SetMetadata("indexed_with_version", PackageVersion)
	_ = projection.SetMetadata("indexed_with_extraction_version", strconv.Itoa(ExtractionVersion))
	return nil
}

func (idx *Indexer) indexSemantic() error {
	projection, err := idx.reg.Store(scope.Scope{Language: model.Language("semantic"), Version: "1"})
	if err != nil {
		return fmt.Errorf("semantic: open projection: %w", err)
	}
	files := ScanDirectory(idx.root)
	graph, err := semantic.Build(idx.root, files, idx.Stores())
	if err != nil {
		return fmt.Errorf("semantic: build: %w", err)
	}
	// The projection and language file records are separate stores. Pin each
	// semantic node to the source revision used for this projection so a later
	// partial file update cannot make old line ranges appear verified.
	hashes := make(map[string]string)
	for i := range graph.Nodes {
		n := &graph.Nodes[i]
		hash, ok := hashes[n.FilePath]
		if !ok {
			hash = graph.SourceHashes[n.FilePath]
			if hash == "" {
				return fmt.Errorf("semantic: source snapshot missing for %s", n.FilePath)
			}
			rec, err := idx.fileRecord(n.FilePath)
			if err != nil {
				return fmt.Errorf("semantic: source record %s: %w", n.FilePath, err)
			}
			if rec == nil {
				return fmt.Errorf("semantic: no indexed source record for %s", n.FilePath)
			}
			currentHash, err := semantic.CurrentSourceHash(idx.root, filepath.Join(idx.root, filepath.FromSlash(n.FilePath)))
			if err != nil {
				return fmt.Errorf("semantic: read source %s: %w", n.FilePath, err)
			}
			if currentHash != hash || rec.ContentHash != hash {
				return fmt.Errorf("semantic: source %s changed during indexing", n.FilePath)
			}
			hashes[n.FilePath] = hash
		}
		if n.Metadata == nil {
			n.Metadata = make(map[string]any)
		}
		n.Metadata["indexedSourceHash"] = hash
	}
	if err := projection.ReplaceSemantic(graph.Nodes, graph.Edges); err != nil {
		return err
	}
	if err := projection.SetMetadata("indexed_with_version", PackageVersion); err != nil {
		return err
	}
	return projection.SetMetadata("indexed_with_extraction_version", strconv.Itoa(ExtractionVersion))
}

// resolveAll runs the full resolution pass with progress reporting.
func (idx *Indexer) resolveAll(opts Options, result *IndexResult) {
	stores := idx.Stores()
	total := 0
	for _, s := range stores {
		n, err := s.GetUnresolvedReferencesCount()
		if err != nil {
			result.Errors = append(result.Errors, model.ExtractionError{
				Message: err.Error(), Severity: "error",
			})
			return
		}
		total += n
	}
	opts.progress(IndexProgress{Phase: PhaseResolving, Current: 0, Total: total})
	goModFiles, err := idx.goModFiles()
	if err != nil {
		result.Errors = append(result.Errors, model.ExtractionError{
			Message: err.Error(), Severity: "error",
		})
		return
	}
	// Each scope resolves independently; cross-language references stay
	// unresolved (their targets live in another scope's database).
	for _, s := range stores {
		stats, err := resolve.ResolveWithOptions(s, idx.root, resolve.Options{GoModFiles: goModFiles})
		if err != nil {
			result.Errors = append(result.Errors, model.ExtractionError{
				Message: err.Error(), Severity: "error",
			})
			return
		}
		result.Errors = append(result.Errors, stats.Warnings...)
	}
	opts.progress(IndexProgress{Phase: PhaseResolving, Current: total, Total: total})
}

// goModFiles returns the tracked go.mod files of every scope. Modules on
// different Go major versions live in different stores, but each still bounds
// the import paths it owns.
func (idx *Indexer) goModFiles() ([]string, error) {
	tracked, err := idx.allTrackedFiles()
	if err != nil {
		return nil, err
	}
	files := []string{}
	for _, f := range tracked {
		if filepath.Base(f.Path) == "go.mod" {
			files = append(files, f.Path)
		}
	}
	sort.Strings(files)
	return files, nil
}

// extractJob carries one file through the read → parse → store pipeline.
type extractJob struct {
	path     string
	content  []byte
	lang     model.Language
	size     int64
	mtimeMs  int64
	result   model.ExtractionResult
	readErr  error
	tooLarge bool
	skip     bool
}

// extractAndStore reads and parses files concurrently (bounded pool of
// opts.Workers goroutines per batch) and writes results to the store
// serially, in deterministic file order. Replaces the original's
// worker-thread machinery; Go needs no WASM-memory recycling or retry passes.
func (idx *Indexer) extractAndStore(files []string, opts Options, result *IndexResult) {
	workers := opts.workers()
	now := opts.clock()
	total := len(files)
	processed := 0

	opts.progress(IndexProgress{Phase: PhaseParsing, Current: 0, Total: total})

	for batchStart := 0; batchStart < total; batchStart += workers {
		batchEnd := min(batchStart+workers, total)
		batch := files[batchStart:batchEnd]
		jobs := make([]extractJob, len(batch))

		var wg sync.WaitGroup
		for i, relPath := range batch {
			wg.Add(1)
			go func(i int, relPath string) {
				defer wg.Done()
				jobs[i] = extractOne(idx.root, relPath)
			}(i, relPath)
		}
		wg.Wait()

		// Store on this goroutine — writes stay serialized and deterministic.
		for i := range jobs {
			job := &jobs[i]
			opts.progress(IndexProgress{
				Phase: PhaseParsing, Current: processed, Total: total, CurrentFile: job.path,
			})
			processed++

			if job.readErr != nil {
				result.FilesErrored++
				result.Errors = append(result.Errors, model.ExtractionError{
					Message:  fmt.Sprintf("Failed to read file: %v", job.readErr),
					FilePath: job.path,
					Severity: "error",
					Code:     "read_error",
				})
				continue
			}
			if job.skip {
				result.FilesSkipped++
				continue
			}
			if job.tooLarge {
				result.FilesSkipped++
				skipErr := model.ExtractionError{
					Message:  fmt.Sprintf("File exceeds max size (%d > %d)", job.size, MaxFileSize),
					FilePath: job.path,
					Severity: "warning",
					Code:     "size_exceeded",
				}
				// Keep a content fingerprint for policy-skipped source files. Without
				// it, every freshness pass treats an unchanged generated file as a
				// new candidate and makes normal symbol reads fail forever.
				hash, readErr := hashFile(filepath.Join(idx.root, job.path))
				if readErr != nil {
					result.FilesErrored++
					result.Errors = append(result.Errors, model.ExtractionError{Message: fmt.Sprintf("Failed to read file: %v", readErr), FilePath: job.path, Severity: "error", Code: "read_error"})
					continue
				}
				s, serr := idx.scopeStoreForFile(job.path, job.lang)
				if serr == nil {
					// A policy skip must not leave symbols from the previous, now
					// uninspectable source body available to node/source retrieval.
					if err := s.DeleteFile(job.path); err != nil {
						serr = err
					}
				}
				if serr == nil {
					serr = s.UpsertFile(model.FileRecord{Path: job.path, ContentHash: hash, Language: job.lang, Size: job.size, ModifiedAt: job.mtimeMs, IndexedAt: now(), Errors: []model.ExtractionError{skipErr}})
				}
				if serr != nil {
					result.FilesErrored++
					result.Errors = append(result.Errors, model.ExtractionError{Message: serr.Error(), FilePath: job.path, Severity: "error", Code: "store_error"})
					continue
				}
				result.Errors = append(result.Errors, skipErr)
				continue
			}

			if len(job.result.Nodes) > 0 || len(job.result.Errors) == 0 {
				lang := job.lang
				s, serr := idx.scopeStoreForFile(job.path, lang)
				if serr == nil {
					serr = storeExtractionResult(
						s, job.path, job.content, lang,
						job.size, job.mtimeMs, job.result, now,
					)
					if serr == nil {
						serr = idx.removeFileFromOtherStores(job.path, s)
					}
				}
				if serr != nil {
					result.FilesErrored++
					result.Errors = append(result.Errors, model.ExtractionError{
						Message:  serr.Error(),
						FilePath: job.path,
						Severity: "error",
						Code:     "store_error",
					})
					continue
				}
			}

			for _, e := range job.result.Errors {
				if e.FilePath == "" {
					e.FilePath = job.path
				}
				result.Errors = append(result.Errors, e)
			}

			if len(job.result.Nodes) > 0 {
				result.FilesIndexed++
			} else if hasSevereError(job.result.Errors) {
				result.FilesErrored++
			} else {
				result.FilesSkipped++
			}
		}
	}

	opts.progress(IndexProgress{Phase: PhaseParsing, Current: total, Total: total})
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, f)
	closeErr := f.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// removeFileFromOtherStores completes a successful scope transition. A path
// may move from unknown to content-detected SpecsCore (or back); leaving its
// old file node behind would make every freshness pass rediscover it.
func (idx *Indexer) removeFileFromOtherStores(path string, keep *store.Store) error {
	for _, s := range idx.Stores() {
		if s == keep {
			continue
		}
		rec, err := s.GetFileByPath(path)
		if err != nil {
			return err
		}
		if rec != nil {
			if err := s.DeleteFile(path); err != nil {
				return err
			}
		}
	}
	return nil
}

// extractOne reads and parses a single file (no store access — safe to run
// concurrently).
func extractOne(rootDir, relPath string) extractJob {
	job := extractJob{path: relPath}
	fullPath := filepath.Join(rootDir, relPath)

	fi, err := os.Stat(fullPath)
	if err != nil {
		job.readErr = err
		return job
	}
	job.size = fi.Size()
	job.mtimeMs = statMtimeMs(fi)
	if fi.IsDir() {
		// Directory events can reach incremental indexing through external
		// hooks or editors. They are not files and must never become a noisy
		// "is a directory" read error.
		job.skip = true
		return job
	}

	// The size cap only guards parsing of recognized languages. A file whose
	// extension is unrecognized can still be a content-detected language (only
	// SpecsCore .md artifacts qualify), so the cap is bypassed solely for the
	// pure-unknown case — a large binary then gets a bare file-level node with
	// no parse. Recognized-by-extension files keep the cap as before.
	pathLang := extract.DetectLanguage(relPath)
	job.lang = pathLang
	if pathLang != model.LangUnknown && job.size > MaxFileSize {
		job.tooLarge = true
		return job
	}

	content, err := os.ReadFile(fullPath)
	if err != nil {
		job.readErr = err
		return job
	}
	job.content = content

	lang := extract.DetectLanguageContent(relPath, content)
	job.lang = lang

	// Unknown-language files (unrecognized extension or undetectable content)
	// get exactly one bare file-level node: no tree-sitter parse, no symbols,
	// edges, or unresolved references. The hash still comes from the content
	// already read above; no content blob is stored.
	if lang == model.LangUnknown {
		job.result, _ = extract.ExtractFile(relPath, nil, model.LangUnknown)
		return job
	}

	res, err := extract.ExtractFile(relPath, content, lang)
	if err != nil {
		res.Errors = append(res.Errors, model.ExtractionError{
			Message:  err.Error(),
			FilePath: relPath,
			Severity: "error",
			Code:     "parse_error",
		})
	}
	res.ExternalReferences = dropOwnModule(rootDir, relPath, res.ExternalReferences)
	job.result = res
	return job
}

func hasSevereError(errs []model.ExtractionError) bool {
	for _, e := range errs {
		if e.Severity == "error" {
			return true
		}
	}
	return false
}
