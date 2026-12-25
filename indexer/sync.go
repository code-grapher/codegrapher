package indexer

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	graphlock "github.com/specscore/codegrapher/lock"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

// Sync reconciles the index with the current filesystem state. Change
// detection is filesystem-based, never git: a (size, mtime) stat pre-filter
// skips unchanged files, then a content-hash compare confirms real changes.
// Changed files are deleted and re-extracted, references are re-resolved, and
// maintenance runs when anything changed. When the cross-process file lock is
// held elsewhere, SyncResult.LockUnavailable is returned so callers can retry
// without confusing an empty, fast repository with contention. Mirrors
// ExtractionOrchestrator.sync + CodeGraph.sync.
func (idx *Indexer) Sync(opts Options) SyncResult {
	idx.mu.Lock()
	defer idx.mu.Unlock()

	if err := idx.acquireLock(); err != nil {
		return syncLockFailure(err)
	}
	defer idx.lock.Release()
	if err := idx.invalidateGitHead(); err != nil {
		return SyncResult{Errors: []model.ExtractionError{{Message: err.Error(), Severity: "error", Code: "git_head_metadata_error"}}}
	}
	observedHead, gitRepo := gitHead(idx.root)
	dirtyBefore := workingTreeDirty(idx.root)
	result := idx.syncLocked(opts)
	if gitRepo && firstFatalExtractionError(result.Errors) == nil {
		// A whole-tree sync leaves the index matching the working tree: record
		// the base commit (and its dirtiness) so worktrees seeded from it can
		// take the git-diff fast path. Skipped if HEAD moved meanwhile.
		_ = idx.markGitHeadIfCurrent(observedHead, dirtyBefore)
	}
	return result
}

// syncLocked is Sync's body; the caller holds idx.mu and the file lock.
func (idx *Indexer) syncLocked(opts Options) SyncResult {
	now := opts.clock()
	start := now()
	result := SyncResult{}

	// Version gate: an index built by a different scanner/extraction version
	// (or one predating version stamping) can't be safely updated in place —
	// incrementally merging new-format data onto stale-format data yields a
	// silently inconsistent graph. Rebuild from scratch instead. indexAllLocked
	// re-stamps the current version metadata when it finishes.
	// The same goes for an index that an interrupted update left behind.
	if idx.indexVersionStale() || idx.updateIncomplete() {
		return idx.fullRebuildLocked(opts, start, now)
	}

	opts.progress(IndexProgress{Phase: PhaseScanning})

	currentFiles := ScanDirectory(idx.root)
	result.FilesChecked = len(currentFiles)
	currentSet := make(map[string]bool, len(currentFiles))
	for _, f := range currentFiles {
		currentSet[f] = true
	}

	tracked, err := idx.allTrackedFiles()
	if err != nil {
		result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "files_read_error"})
		result.DurationMs = now() - start
		return result
	}
	trackedMap := make(map[string]model.FileRecord, len(tracked))
	for _, f := range tracked {
		trackedMap[f.Path] = f
	}
	dirtyPaths := make(map[string]struct{})
	if changes, ok := gitChangedFiles(idx.root); ok {
		for _, path := range append(append(changes.modified, changes.added...), changes.deleted...) {
			dirtyPaths[path] = struct{}{}
		}
	}

	// Removals: tracked in the DB but no longer a present source file. Check
	// the filesystem directly — `git ls-files` still lists a file deleted
	// from disk but not yet staged.
	goModRemoved := false
	var removed []string
	for _, rec := range tracked {
		exists := true
		if _, err := os.Stat(filepath.Join(idx.root, filepath.FromSlash(rec.Path))); err != nil {
			if !os.IsNotExist(err) {
				result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), FilePath: rec.Path, Severity: "error", Code: "stat_error"})
				continue
			}
			exists = false
		}
		if !currentSet[rec.Path] || !exists {
			deleted, err := idx.deleteFileEverywhere(rec.Path)
			if err != nil {
				result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), FilePath: rec.Path, Severity: "error", Code: "delete_error"})
				continue
			}
			if deleted {
				result.FilesRemoved++
				// The files below a removed go.mod now belong to the enclosing
				// module, and its module path no longer resolves here.
				removed = append(removed, rec.Path)
				goModRemoved = goModRemoved || filepath.Base(rec.Path) == "go.mod"
			}
		}
	}

	// Adds / modifications.
	var filesToIndex []string
	for _, filePath := range currentFiles {
		fullPath := filepath.Join(idx.root, filepath.FromSlash(filePath))
		rec, isTracked := trackedMap[filePath]
		fi, err := os.Stat(fullPath)
		if err != nil {
			result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), FilePath: filePath, Severity: "error", Code: "stat_error"})
			continue
		}
		// Git reports tracked symlinks to directories as files. Remove any stale
		// regular-file record left by a path-kind transition, then skip the
		// directory instead of passing it to os.ReadFile.
		if fi.IsDir() {
			if isTracked {
				deleted, deleteErr := idx.deleteFileEverywhere(filePath)
				if deleteErr != nil {
					result.Errors = append(result.Errors, model.ExtractionError{Message: deleteErr.Error(), FilePath: filePath, Severity: "error", Code: "delete_error"})
				} else if deleted {
					removed = append(removed, filePath)
					result.FilesRemoved++
					result.ChangedFilePaths = append(result.ChangedFilePaths, filePath)
				}
			}
			continue
		}
		if isTracked {
			if fi.Size() == rec.Size && statMtimeMs(fi) == rec.ModifiedAt {
				// Git lists dirty candidates cheaply; always hash those so a
				// same-size change within one millisecond is never missed.
				if _, dirty := dirtyPaths[filePath]; !dirty {
					continue
				}
			}
		}

		var hash string
		if fi.Size() > MaxFileSize && IsSourceFile(filePath) {
			hash, err = hashFile(fullPath)
		} else {
			content, readErr := os.ReadFile(fullPath)
			err = readErr
			if err == nil {
				hash = HashContent(content)
			}
		}
		if err != nil {
			result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), FilePath: filePath, Severity: "error", Code: "read_error"})
			continue
		}

		if !isTracked {
			filesToIndex = append(filesToIndex, filePath)
			result.ChangedFilePaths = append(result.ChangedFilePaths, filePath)
			result.FilesAdded++
		} else if rec.ContentHash != hash {
			filesToIndex = append(filesToIndex, filePath)
			result.ChangedFilePaths = append(result.ChangedFilePaths, filePath)
			result.FilesModified++
		}
	}
	if goModRemoved || requiresScopeRebuild(result.ChangedFilePaths) {
		return idx.fullRebuildLocked(opts, start, now)
	}

	idx.applyChanges(filesToIndex, removed, opts, &result)
	result.DurationMs = now() - start
	return result
}

// applyChanges brings links and projections in line with the changed files.
func (idx *Indexer) applyChanges(filesToIndex, removed []string, opts Options, result *SyncResult) {
	linked := idx.syncChangedFiles(filesToIndex, removed, opts, result)
	// Keep the cross-scope trace projection aligned with the exact working tree
	// revision even when only directives or spec files changed.
	if err := idx.indexTrace(); err != nil {
		result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "trace_error"})
	}
	if err := idx.indexSemantic(); err != nil {
		result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "semantic_error"})
	}
	// A projection that failed keeps its earlier content, and every sync builds
	// it again.
	if linked {
		reindexed := func(file string) bool { return slices.Contains(filesToIndex, file) }
		if err := idx.completeUpdate(reindexed, opts); err != nil {
			result.Errors = append(result.Errors, *err)
		}
	}
	if result.FilesAdded > 0 || result.FilesModified > 0 || result.FilesRemoved > 0 {
		idx.runMaintenanceAll()
	}
}

// SyncFiles incrementally re-indexes a known set of changed files (e.g. from
// a git hook or watcher event): hash-compares each candidate against the
// index, deletes + re-extracts real changes, removes entries whose file is
// gone, and re-resolves references. Paths are project-relative (POSIX or
// native separators).
func (idx *Indexer) SyncFiles(changed []string, opts Options) SyncResult {
	var expandErr error
	changed, expandErr = idx.expandSyncCandidates(changed)
	if expandErr != nil {
		return SyncResult{Errors: []model.ExtractionError{{Message: expandErr.Error(), Severity: "error", Code: "files_read_error"}}}
	}
	if requiresScopeRebuild(changed) {
		return idx.Rebuild(opts)
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()

	if err := idx.acquireLock(); err != nil {
		return syncLockFailure(err)
	}
	defer idx.lock.Release()
	if err := idx.invalidateGitHead(); err != nil {
		return SyncResult{Errors: []model.ExtractionError{{Message: err.Error(), Severity: "error", Code: "git_head_metadata_error"}}}
	}

	now := opts.clock()
	start := now()
	if idx.updateIncomplete() {
		return idx.fullRebuildLocked(opts, start, now)
	}
	result := SyncResult{FilesChecked: len(changed)}

	var filesToIndex []string
	for _, raw := range changed {
		filePath := filepath.ToSlash(strings.TrimPrefix(raw, "./"))
		fullPath := filepath.Join(idx.root, filepath.FromSlash(filePath))
		rec, err := idx.fileRecord(filePath)
		if err != nil {
			result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), FilePath: filePath, Severity: "error", Code: "file_record_error"})
			continue
		}

		fi, statErr := os.Stat(fullPath)
		if statErr != nil {
			// Gone from disk — drop it from the index if tracked.
			if !os.IsNotExist(statErr) {
				result.Errors = append(result.Errors, model.ExtractionError{Message: statErr.Error(), FilePath: filePath, Severity: "error", Code: "stat_error"})
				continue
			}
			if rec != nil {
				deleted, err := idx.deleteFileEverywhere(filePath)
				if err != nil {
					result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), FilePath: filePath, Severity: "error", Code: "delete_error"})
				} else if deleted {
					result.FilesRemoved++
					result.ChangedFilePaths = append(result.ChangedFilePaths, filePath)
				}
			} else if removed, removeErrs := idx.deleteTrackedPrefix(filePath); len(removeErrs) > 0 {
				result.Errors = append(result.Errors, removeErrs...)
			} else {
				result.FilesRemoved += len(removed)
				result.ChangedFilePaths = append(result.ChangedFilePaths, removed...)
			}
			continue
		}
		if fi.IsDir() {
			if rec != nil {
				deleted, deleteErr := idx.deleteFileEverywhere(filePath)
				if deleteErr != nil {
					result.Errors = append(result.Errors, model.ExtractionError{Message: deleteErr.Error(), FilePath: filePath, Severity: "error", Code: "delete_error"})
				} else if deleted {
					result.FilesRemoved++
					result.ChangedFilePaths = append(result.ChangedFilePaths, filePath)
				}
			}
			continue
		}
		if isIgnoredSyncPath(idx.root, filePath) {
			if rec != nil {
				deleted, deleteErr := idx.deleteFileEverywhere(filePath)
				if deleteErr != nil {
					result.Errors = append(result.Errors, model.ExtractionError{Message: deleteErr.Error(), FilePath: filePath, Severity: "error", Code: "delete_error"})
				} else if deleted {
					result.FilesRemoved++
					result.ChangedFilePaths = append(result.ChangedFilePaths, filePath)
				}
			}
			continue
		}
		var hash string
		if fi.Size() > MaxFileSize && IsSourceFile(filePath) {
			hash, err = hashFile(fullPath)
		} else {
			content, readErr := os.ReadFile(fullPath)
			err = readErr
			if err == nil {
				hash = HashContent(content)
			}
		}
		if err != nil {
			result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), FilePath: filePath, Severity: "error", Code: "read_error"})
			continue
		}

		if rec == nil {
			filesToIndex = append(filesToIndex, filePath)
			result.ChangedFilePaths = append(result.ChangedFilePaths, filePath)
			result.FilesAdded++
		} else if rec.ContentHash != hash {
			filesToIndex = append(filesToIndex, filePath)
			result.ChangedFilePaths = append(result.ChangedFilePaths, filePath)
			result.FilesModified++
		}
	}

	// A removed directory is reported as one path, so the check above could not
	// see which files it held.
	if requiresScopeRebuild(result.ChangedFilePaths) {
		return idx.fullRebuildLocked(opts, start, now)
	}

	// Everything reported as changed but not re-extracted was deleted above.
	removed := slices.DeleteFunc(slices.Clone(result.ChangedFilePaths), func(p string) bool {
		return slices.Contains(filesToIndex, p)
	})
	idx.applyChanges(filesToIndex, removed, opts, &result)
	result.DurationMs = now() - start
	return result
}

// expandSyncCandidates turns a directory event into the authoritative admitted
// descendants plus any previously tracked descendants. The latter ensures a
// directory hint also removes children that disappeared or became ignored.
func (idx *Indexer) expandSyncCandidates(changed []string) ([]string, error) {
	seen := make(map[string]bool, len(changed))
	var directories []string
	for _, raw := range changed {
		path := filepath.ToSlash(strings.TrimPrefix(raw, "./"))
		if path == "" || path == "." {
			continue
		}
		seen[path] = true
		info, err := os.Lstat(filepath.Join(idx.root, filepath.FromSlash(path)))
		if err == nil && info.IsDir() {
			directories = append(directories, path)
		}
	}
	if len(directories) == 0 {
		return sortedKeys(seen), nil
	}
	tracked, err := idx.allTrackedFiles()
	if err != nil {
		return nil, err
	}
	for _, directory := range directories {
		visible, scanErr := idx.scanAdmittedDescendants(directory)
		if scanErr != nil {
			return nil, fmt.Errorf("scan changed directory %s: %w", directory, scanErr)
		}
		prefix := directory + "/"
		for _, path := range visible {
			if strings.HasPrefix(path, prefix) {
				seen[path] = true
			}
		}
		for _, file := range tracked {
			if strings.HasPrefix(file.Path, prefix) {
				seen[file.Path] = true
			}
		}
	}
	return sortedKeys(seen), nil
}

// scanAdmittedDescendants is the fail-closed counterpart to the best-effort
// whole-project scanner. A watcher/read-refresh directory hint must not certify
// a revision when part of that changed subtree could not be enumerated.
func (idx *Indexer) scanAdmittedDescendants(directory string) ([]string, error) {
	root := filepath.Join(idx.root, filepath.FromSlash(directory))
	var files []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == root {
			return nil
		}
		relative, err := filepath.Rel(idx.root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if entry.IsDir() {
			if isIgnoredSyncPath(idx.root, relative+"/") {
				return filepath.SkipDir
			}
			return nil
		}
		if !isIgnoredSyncPath(idx.root, relative) {
			files = append(files, relative)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func sortedKeys(values map[string]bool) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (idx *Indexer) deleteTrackedPrefix(prefix string) ([]string, []model.ExtractionError) {
	if prefix == "" || prefix == "." {
		return nil, nil
	}
	tracked, err := idx.allTrackedFiles()
	if err != nil {
		return nil, []model.ExtractionError{{Message: err.Error(), FilePath: prefix, Severity: "error", Code: "files_read_error"}}
	}
	prefix += "/"
	var removed []string
	var errs []model.ExtractionError
	for _, file := range tracked {
		if !strings.HasPrefix(file.Path, prefix) {
			continue
		}
		deleted, deleteErr := idx.deleteFileEverywhere(file.Path)
		if deleteErr != nil {
			errs = append(errs, model.ExtractionError{Message: deleteErr.Error(), FilePath: file.Path, Severity: "error", Code: "delete_error"})
		} else if deleted {
			removed = append(removed, file.Path)
		}
	}
	sort.Strings(removed)
	return removed, errs
}

// Rebuild performs a strict from-scratch reconstruction. It is used when a
// manifest can move many files between versioned scopes.
func (idx *Indexer) Rebuild(opts Options) SyncResult {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if err := idx.acquireLock(); err != nil {
		return syncLockFailure(err)
	}
	defer idx.lock.Release()
	if err := idx.invalidateGitHead(); err != nil {
		return SyncResult{Errors: []model.ExtractionError{{Message: err.Error(), Severity: "error", Code: "git_head_metadata_error"}}}
	}
	now := opts.clock()
	start := now()
	return idx.fullRebuildLocked(opts, start, now)
}

func syncLockFailure(err error) SyncResult {
	if errors.Is(err, graphlock.ErrLockUnavailable) {
		return SyncResult{LockUnavailable: true}
	}
	return SyncResult{Errors: []model.ExtractionError{{
		Message: err.Error(), Severity: "error", Code: "lock_error",
	}}}
}

func (idx *Indexer) fullRebuildLocked(opts Options, start int64, now func() int64) SyncResult {
	result := SyncResult{FullReindex: true}
	if err := idx.clearForRebuild(); err != nil {
		result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "clear_error"})
		result.DurationMs = now() - start
		return result
	}
	ir := idx.indexAllLocked(opts)
	result.FilesChecked = ir.FilesIndexed
	result.NodesUpdated = ir.NodesCreated
	result.Errors = append(result.Errors, ir.Errors...)
	result.DurationMs = now() - start
	return result
}

func requiresScopeRebuild(paths []string) bool {
	for _, path := range paths {
		switch filepath.Base(filepath.ToSlash(path)) {
		case ".gitignore", "package.json", "go.mod", "pom.xml", "build.gradle", "build.gradle.kts":
			return true
		}
	}
	return false
}

// syncChangedFiles extracts + stores the changed files and re-resolves the
// references they recorded. Resolution is naturally scoped: the unresolved
// table only ever holds refs from files (re-)extracted since the last
// resolution pass, matching the original's changed-file scoping.
//
// removed lists the files whose nodes the caller has already deleted. They only
// matter to a multi-module Go index, where other files may now link elsewhere.
//
// linked reports that there were changes and that all links are resolved again.
func (idx *Indexer) syncChangedFiles(filesToIndex, removed []string, opts Options, result *SyncResult) (linked bool) {
	if len(filesToIndex) == 0 && len(removed) == 0 {
		return false
	}
	if err := idx.beginUpdate(); err != nil {
		result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "metadata_error"})
		return false
	}
	sort.Strings(filesToIndex)
	backups, err := idx.captureIncomingEdges(filesToIndex)
	if err != nil {
		result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "edge_backup_error"})
		return false
	}

	goBefore, err := idx.goFileStates(filesToIndex)
	if err != nil {
		result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "go_dependents_error"})
		return false
	}

	var ir IndexResult
	idx.extractAndStore(filesToIndex, opts, &ir)
	if err := idx.restoreIncomingEdges(backups); err != nil {
		result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "edge_restore_error"})
		return false
	}
	requeued, err := idx.requeueGoDependents(goBefore, removed, opts)
	if err != nil {
		result.Errors = append(result.Errors, model.ExtractionError{Message: err.Error(), Severity: "error", Code: "go_dependents_error"})
	}
	// nodesUpdated is the sum of nodes now stored for the changed files
	// (the original's `nodesUpdated += result.nodes.length`).
	nodesUpdated := 0
	for _, f := range filesToIndex {
		nodes, err := idx.nodesByFile(f)
		if err == nil {
			nodesUpdated += len(nodes)
		}
	}
	result.NodesUpdated = nodesUpdated

	var resolved IndexResult
	if ir.FilesIndexed > 0 || requeued > 0 {
		idx.resolveAll(opts, &resolved)
		result.Errors = append(result.Errors, resolved.Errors...)
	}
	// Report failed files only after resolving every successfully stored file.
	// Otherwise a later retry of an unrelated failed file leaves valid callers'
	// unresolved references stranded indefinitely.
	result.Errors = append(result.Errors, ir.Errors...)
	return err == nil && !hasSevereError(resolved.Errors)
}

// incomingEdgeBackup retains an edge from an unchanged source while its target
// file is re-extracted. Deleting the old target node otherwise cascades the
// edge, and the source's unresolved reference was cleared by the prior resolve
// pass. The target's stable symbol identity lets us restore only edges whose
// definition still exists after the update; renames deliberately remain gone.
type incomingEdgeBackup struct {
	store  *store.Store
	target model.Node
	edge   model.Edge
}

func (idx *Indexer) captureIncomingEdges(changedFiles []string) ([]incomingEdgeBackup, error) {
	changed := make(map[string]struct{}, len(changedFiles))
	for _, file := range changedFiles {
		changed[file] = struct{}{}
	}
	var out []incomingEdgeBackup
	for _, s := range idx.Stores() {
		edges, err := s.GetIncomingEdgesForTargetFiles(changedFiles)
		if err != nil {
			return nil, fmt.Errorf("read incoming edges: %w", err)
		}
		ids := make([]string, 0, len(edges)*2)
		for _, edge := range edges {
			ids = append(ids, edge.Source, edge.Target)
		}
		nodes, err := s.GetNodesByIDs(ids)
		if err != nil {
			return nil, fmt.Errorf("read edge endpoints: %w", err)
		}
		for _, edge := range edges {
			source, sourceOK := nodes[edge.Source]
			target, targetOK := nodes[edge.Target]
			if !sourceOK || !targetOK {
				continue
			}
			if _, isChanging := changed[source.FilePath]; isChanging {
				continue
			}
			out = append(out, incomingEdgeBackup{store: s, target: target, edge: edge})
		}
	}
	return out, nil
}

// declarationKey identifies a declaration within its file across an edit that
// may move it.
func declarationKey(n model.Node) string {
	return strings.Join(append([]string{string(n.Kind), n.Name, n.QualifiedName, n.Signature, n.ReturnType}, n.TypeParameters...), "\x00")
}

func (idx *Indexer) restoreIncomingEdges(backups []incomingEdgeBackup) error {
	byStoreFile := make(map[*store.Store]map[string][]model.Node)
	for _, backup := range backups {
		files := byStoreFile[backup.store]
		if files == nil {
			files = make(map[string][]model.Node)
			byStoreFile[backup.store] = files
		}
		if _, loaded := files[backup.target.FilePath]; !loaded {
			nodes, err := backup.store.GetNodesByFile(backup.target.FilePath)
			if err != nil {
				return fmt.Errorf("read reindexed nodes for %s: %w", backup.target.FilePath, err)
			}
			files[backup.target.FilePath] = nodes
		}
	}
	restore := make(map[*store.Store][]model.Edge)
	existing := make(map[*store.Store]map[string]bool)
	byStoreSources := make(map[*store.Store][]string)
	for _, backup := range backups {
		byStoreSources[backup.store] = append(byStoreSources[backup.store], backup.edge.Source)
	}
	for s, sources := range byStoreSources {
		keys, err := s.ExistingEdgeKeys(sources)
		if err != nil {
			return fmt.Errorf("read preserved edges: %w", err)
		}
		existing[s] = keys
	}
	for _, backup := range backups {
		// Node IDs can remain stable for a body-only edit even though deleting
		// the file cascaded its incoming edges. The edge, not the node ID, is
		// the authoritative indication that restoration is needed.
		if existing[backup.store][store.EdgeKey(backup.edge)] {
			continue
		}
		for _, candidate := range byStoreFile[backup.store][backup.target.FilePath] {
			if declarationKey(candidate) != declarationKey(backup.target) {
				continue
			}
			edge := backup.edge
			edge.Target = candidate.ID
			restore[backup.store] = append(restore[backup.store], edge)
			break
		}
	}
	for s, edges := range restore {
		if err := s.InsertEdges(edges); err != nil {
			return fmt.Errorf("restore incoming edges: %w", err)
		}
	}
	return nil
}

const indexedGitHeadKey = "indexed_git_head"

// GetChangedFiles prefers a persisted git revision plus git's own change
// lists. That avoids a whole-tree walk for each symbol read while still
// catching clean commits made after indexing. Non-git projects, and old
// indexes without a revision stamp, retain the filesystem/hash fallback.
func (idx *Indexer) GetChangedFiles() ChangedFiles {
	changes, _ := idx.ChangedFilesForRead()
	return changes
}

// ChangedFilesForRead is GetChangedFiles for callers that must not take a failure
// for "nothing changed".
func (idx *Indexer) ChangedFilesForRead() (ChangedFiles, error) {
	if tracked, err := idx.allTrackedFiles(); err == nil && idx.hasEmbeddedRepository(tracked) {
		return idx.getChangedFilesByScan(true)
	} else if err != nil {
		return ChangedFiles{}, err
	}
	if changed, ok := idx.gitChangedFilesSinceIndex(); ok {
		return changed, nil
	}
	// Non-git and legacy indexes must not trust coarse filesystem timestamps.
	return idx.getChangedFilesByScan(true)
}

// RefreshForRead is the strict freshness boundary for symbol consumers. It
// honors the extraction-version gate, refreshes only the Git/metadata
// candidates, and stamps the observed revision only when HEAD did not move
// during the operation.
func (idx *Indexer) RefreshForRead(opts Options) (SyncResult, error) {
	res, err := idx.refreshForRead(opts)
	if err != nil {
		return res, err
	}
	// A refresh that found nothing to change must still leave a complete index:
	// build the trace projection if it was never built (or its database was lost).
	if err := idx.ensureTraceProjection(); err != nil {
		return res, fmt.Errorf("build trace projection: %w", err)
	}
	return res, nil
}

// ensureTraceProjection builds the cross-scope trace projection when it is
// missing or was never completed. It takes the writer lock like Sync does.
func (idx *Indexer) ensureTraceProjection() error {
	for sc, st := range idx.reg.Stores() {
		if sc.Language == model.Language("trace") {
			if built, _ := st.GetMetadata("indexed_with_version"); built != "" {
				return nil
			}
		}
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if err := idx.acquireLock(); err != nil {
		return fmt.Errorf("index is locked: %w", err)
	}
	defer idx.lock.Release()
	return idx.indexTrace()
}

func (idx *Indexer) refreshForRead(opts Options) (SyncResult, error) {
	if idx.indexVersionStale() {
		observedHead, gitRepo := gitHead(idx.root)
		dirtyBefore := workingTreeDirty(idx.root)
		if err := idx.invalidateGitHead(); err != nil {
			return SyncResult{}, err
		}
		result := idx.Sync(opts)
		if result.LockUnavailable {
			return result, fmt.Errorf("index is locked; cannot safely rebuild symbol data")
		}
		if fatal := firstFatalExtractionError(result.Errors); fatal != nil {
			return result, fmt.Errorf("full index rebuild failed: %w", fatal)
		}
		if !result.FullReindex {
			return result, fmt.Errorf("full index rebuild failed")
		}
		if gitRepo {
			if current, ok := gitHead(idx.root); !ok || current != observedHead {
				_ = idx.invalidateGitHead() // invalidate an internally written unseen revision
				return result, fmt.Errorf("repository HEAD changed during rebuild; no freshness stamp written")
			}
			if err := idx.markGitHead(observedHead, dirtyBefore); err != nil {
				return result, err
			}
		}
		return result, nil
	}
	if idx.updateIncomplete() {
		result := idx.Sync(opts)
		if !result.LockUnavailable {
			if fatal := firstFatalExtractionError(result.Errors); fatal != nil {
				return result, fmt.Errorf("rebuild of an incomplete index failed: %w", fatal)
			}
			return result, nil
		}
		// Not interrupted: another process is updating the index right now.
	}
	observedHead, gitRepo := gitHead(idx.root)
	// An incremental refresh re-extracts only changed candidates, so content
	// indexed from an earlier dirty tree can survive it (a reverted edit is no
	// candidate). Dirtiness is therefore sticky here: only a whole-tree build
	// or sync may record "clean" from scratch.
	dirtyBefore := stickyDirty(idx.recordedDirty(), workingTreeDirty(idx.root))
	changes, err := idx.ChangedFilesForRead()
	if err != nil {
		return SyncResult{}, fmt.Errorf("inspect index freshness: %w", err)
	}
	paths := append(append([]string{}, changes.Added...), changes.Modified...)
	paths = append(paths, changes.Removed...)
	if len(paths) == 0 {
		if gitRepo {
			if err := idx.markGitHeadIfCurrent(observedHead, dirtyBefore); err != nil {
				return SyncResult{}, err
			}
		}
		return SyncResult{}, nil
	}
	if err := idx.invalidateGitHead(); err != nil {
		return SyncResult{}, err
	}
	result := idx.SyncFiles(paths, opts)
	if result.LockUnavailable {
		return result, fmt.Errorf("index is locked; cannot safely refresh symbol data")
	}
	if fatal := firstFatalExtractionError(result.Errors); fatal != nil {
		return result, fmt.Errorf("incremental refresh failed: %w", fatal)
	}
	if gitRepo {
		if err := idx.markGitHeadIfCurrent(observedHead, dirtyBefore); err != nil {
			return result, err
		}
	}
	return result, nil
}

func firstFatalExtractionError(extractionErrors []model.ExtractionError) error {
	for _, extractionErr := range extractionErrors {
		if strings.EqualFold(extractionErr.Severity, "warning") {
			continue
		}
		if extractionErr.FilePath != "" {
			return fmt.Errorf("%s: %s", extractionErr.FilePath, extractionErr.Message)
		}
		return errors.New(extractionErr.Message)
	}
	return nil
}

func (idx *Indexer) getChangedFilesByScan(forceHash bool) (ChangedFiles, error) {
	currentFiles := ScanDirectory(idx.root)
	currentSet := make(map[string]bool, len(currentFiles))
	for _, f := range currentFiles {
		currentSet[f] = true
	}
	tracked, err := idx.allTrackedFiles()
	if err != nil {
		return ChangedFiles{}, err
	}
	out := ChangedFiles{}
	for _, rec := range tracked {
		// Always stat persisted paths: indexed untracked files may disappear
		// without appearing in git status or ScanDirectory's git candidate set.
		if !currentSet[rec.Path] {
			out.Removed = append(out.Removed, rec.Path)
		}
	}
	trackedMap := make(map[string]model.FileRecord, len(tracked))
	for _, f := range tracked {
		trackedMap[f.Path] = f
	}
	dirty := map[string]struct{}{}
	if changes, ok := gitChangedFiles(idx.root); ok {
		for _, p := range append(append(changes.modified, changes.added...), changes.deleted...) {
			dirty[p] = struct{}{}
		}
	}
	for _, filePath := range currentFiles {
		rec, isTracked := trackedMap[filePath]
		if !isTracked {
			out.Added = append(out.Added, filePath)
			continue
		}
		fi, err := os.Stat(filepath.Join(idx.root, filepath.FromSlash(filePath)))
		if err != nil {
			return ChangedFiles{}, err
		}
		_, gitDirty := dirty[filePath]
		if !forceHash && !gitDirty && fi.Size() == rec.Size && statMtimeMs(fi) == rec.ModifiedAt {
			continue
		}
		full := filepath.Join(idx.root, filepath.FromSlash(filePath))
		var hash string
		if fi.Size() > MaxFileSize && IsSourceFile(filePath) {
			hash, err = hashFile(full)
		} else {
			content, readErr := os.ReadFile(full)
			err = readErr
			if err == nil {
				hash = HashContent(content)
			}
		}
		if err != nil {
			return ChangedFiles{}, err
		}
		if rec.ContentHash != hash {
			out.Modified = append(out.Modified, filePath)
		}
	}
	sort.Strings(out.Added)
	sort.Strings(out.Modified)
	sort.Strings(out.Removed)
	return out, nil
}

func (idx *Indexer) gitChangedFilesSinceIndex() (ChangedFiles, bool) {
	stores := idx.Stores()
	if len(stores) == 0 {
		return ChangedFiles{}, false
	}
	indexedHead, err := stores[0].GetMetadata(indexedGitHeadKey)
	if err != nil || indexedHead == "" {
		return ChangedFiles{}, false
	}
	for _, s := range stores[1:] {
		head, err := s.GetMetadata(indexedGitHeadKey)
		if err != nil || head != indexedHead {
			return ChangedFiles{}, false
		}
	}
	currentHead, ok := gitHead(idx.root)
	if !ok {
		return ChangedFiles{}, false
	}
	trackedNow, ok := gitTrackedFiles(idx.root)
	if !ok {
		return ChangedFiles{}, false
	}
	tracked, err := idx.allTrackedFiles()
	if err != nil {
		return ChangedFiles{}, false
	}
	if idx.hasEmbeddedRepository(tracked) {
		// Root git cannot describe clean commits made inside an embedded repo.
		// Its scan already recurses into those repositories, so use the exact
		// scan/hash fallback only for this exceptional topology.
		return ChangedFiles{}, false
	}
	candidates := newChangedFilesSet()
	if indexedHead != currentHead {
		committed, ok := gitDiffFiles(idx.root, indexedHead, currentHead)
		if !ok {
			return ChangedFiles{}, false
		}
		candidates.merge(committed)
	}
	working, ok := gitChangedFiles(idx.root)
	if !ok {
		return ChangedFiles{}, false
	}
	candidates.merge(working)
	records := make(map[string]model.FileRecord, len(tracked))
	for _, rec := range tracked {
		records[rec.Path] = rec
	}
	changes := newChangedFilesSet()
	candidatePaths := map[string]struct{}{}
	for _, group := range []map[string]struct{}{candidates.added, candidates.modified, candidates.removed} {
		for path := range group {
			candidatePaths[path] = struct{}{}
		}
	}
	for path := range candidatePaths {
		rec, indexed := records[path]
		fullPath := filepath.Join(idx.root, filepath.FromSlash(path))
		fi, err := os.Stat(fullPath)
		if err != nil {
			if indexed {
				changes.removed[path] = struct{}{}
			}
			continue
		}
		var hash string
		if fi.Size() > MaxFileSize && IsSourceFile(path) {
			hash, err = hashFile(fullPath)
		} else {
			content, readErr := os.ReadFile(fullPath)
			err = readErr
			if err == nil {
				hash = HashContent(content)
			}
		}
		if err != nil {
			// Preserve the candidate rather than claiming a fresh index when a
			// file could not be inspected. SyncFiles will surface its read error.
			if indexed {
				changes.modified[path] = struct{}{}
			} else {
				changes.added[path] = struct{}{}
			}
			continue
		}
		if !indexed {
			changes.added[path] = struct{}{}
		} else if rec.ContentHash != hash {
			changes.modified[path] = struct{}{}
		}
	}

	// A formerly-untracked file can disappear without either a diff against
	// HEAD or status output. Find those by checking only persisted paths that
	// git says are not tracked now, rather than statting every indexed file.
	for _, rec := range tracked {
		if trackedNow[rec.Path] {
			continue
		}
		if _, candidate := candidatePaths[rec.Path]; candidate {
			continue
		}
		if _, err := os.Stat(filepath.Join(idx.root, filepath.FromSlash(rec.Path))); err != nil {
			changes.removed[rec.Path] = struct{}{}
		}
	}
	return changes.result(), true
}

func (idx *Indexer) hasEmbeddedRepository(records []model.FileRecord) bool {
	seen := map[string]struct{}{}
	for _, rec := range records {
		path := filepath.ToSlash(rec.Path)
		for dir := filepath.Dir(path); dir != "." && dir != "/"; dir = filepath.Dir(dir) {
			if _, ok := seen[dir]; ok {
				continue
			}
			seen[dir] = struct{}{}
			if _, err := os.Stat(filepath.Join(idx.root, filepath.FromSlash(dir), ".git")); err == nil {
				return true
			}
		}
	}
	return false
}

// MarkCurrentGitHead records the repository revision only after a caller has
// successfully refreshed every candidate it chose. It is public so the CLI's
// freshness path can make that completion explicit without making SyncFiles
// (which deliberately accepts arbitrary subsets) claim whole-tree freshness.
func (idx *Indexer) MarkCurrentGitHead() error { return idx.markCurrentGitHead() }

func (idx *Indexer) markCurrentGitHead() error {
	head, ok := gitHead(idx.root)
	if !ok {
		return nil
	}
	return idx.markGitHead(head, dirtyUnmeasured)
}

// dirtyUnmeasured marks a stamp whose pre-operation dirtiness was not taken;
// only the state at stamp time is recorded.
const dirtyUnmeasured = "-"

// markGitHead stamps the indexed revision and its dirtiness. dirtyBefore is
// the working tree's state when the operation observed head; the recorded
// value is "1" when the tree was dirty before or after, "0" only when it was
// clean both times (so a stash between scan and stamp cannot fake "clean").
func (idx *Indexer) markGitHead(head, dirtyBefore string) error {
	dirty := ""
	switch {
	case head == "":
	case dirtyBefore == "1":
		dirty = "1" // no need to ask git again
	default:
		dirty = workingTreeDirty(idx.root)
		if dirtyBefore == "" && dirty != "1" {
			dirty = "" // unknown before, clean now: still unknown
		}
	}
	for _, s := range idx.Stores() {
		if err := s.SetMetadata(indexedGitHeadKey, head); err != nil {
			return err
		}
		if err := s.SetMetadata(indexedGitDirtyKey, dirty); err != nil {
			return err
		}
	}
	return nil
}

// recordedDirty returns the dirtiness stamp every scope agrees on, "" when
// they disagree or none is recorded.
func (idx *Indexer) recordedDirty() string {
	value := ""
	for i, s := range idx.Stores() {
		v, err := s.GetMetadata(indexedGitDirtyKey)
		if err != nil || (i > 0 && v != value) {
			return ""
		}
		value = v
	}
	return value
}

// stickyDirty combines the recorded stamp with the working tree's state for
// an incremental refresh: dirty stays dirty, and "clean" survives only when
// the index was already recorded clean. A tree that is clean now but held
// dirty content before is unknown ("").
func stickyDirty(prior, now string) string {
	switch {
	case now == "1" || prior == "1":
		return "1"
	case prior == "0" && now == "0":
		return "0"
	default:
		return ""
	}
}

// workingTreeDirty records, beside the indexed revision, whether the indexed
// tree also held uncommitted or untracked changes: "1" dirty, "0" clean, ""
// unknown. A worktree seeded from this index trusts the revision for its
// git-diff fast path only when it was clean (see SeedFromCanonical).
func workingTreeDirty(root string) string {
	changes, ok := gitChangedFiles(root)
	if !ok {
		return ""
	}
	if len(changes.modified)+len(changes.added)+len(changes.deleted) > 0 {
		return "1"
	}
	return "0"
}

func (idx *Indexer) invalidateGitHead() error { return idx.markGitHead("", "") }

func (idx *Indexer) markGitHeadIfCurrent(observed, dirtyBefore string) error {
	current, ok := gitHead(idx.root)
	if !ok || current != observed {
		return fmt.Errorf("repository HEAD changed during refresh; no freshness stamp written")
	}
	return idx.markGitHead(observed, dirtyBefore)
}

type changedFilesSet struct {
	added, modified, removed map[string]struct{}
}

func newChangedFilesSet() changedFilesSet {
	return changedFilesSet{added: map[string]struct{}{}, modified: map[string]struct{}{}, removed: map[string]struct{}{}}
}

func (s changedFilesSet) merge(changes gitChanges) {
	for _, path := range changes.added {
		s.added[path] = struct{}{}
	}
	for _, path := range changes.modified {
		s.modified[path] = struct{}{}
	}
	for _, path := range changes.deleted {
		s.removed[path] = struct{}{}
	}
}

func (s changedFilesSet) result() ChangedFiles {
	// A delete followed by an add is a modification (for example an unstaged
	// replacement after a committed rename), while an add followed by a delete
	// is absent from both candidates.
	for path := range s.added {
		if _, removed := s.removed[path]; removed {
			delete(s.added, path)
			delete(s.removed, path)
			s.modified[path] = struct{}{}
		}
	}
	out := ChangedFiles{}
	for path := range s.added {
		out.Added = append(out.Added, path)
	}
	for path := range s.modified {
		out.Modified = append(out.Modified, path)
	}
	for path := range s.removed {
		out.Removed = append(out.Removed, path)
	}
	sort.Strings(out.Added)
	sort.Strings(out.Modified)
	sort.Strings(out.Removed)
	return out
}

// --- multi-scope fan-out helpers ---------------------------------------------
//
// A file belongs to exactly one scope, so these read across every scope store
// and concatenate; lookups return the first scope that has the path.

// allTrackedFiles returns the union of tracked files across all scope stores.
func (idx *Indexer) allTrackedFiles() ([]model.FileRecord, error) {
	var all []model.FileRecord
	for _, s := range idx.Stores() {
		files, err := s.GetAllFiles()
		if err != nil {
			return nil, err
		}
		all = append(all, files...)
	}
	return all, nil
}

// fileRecord returns the record for path from whichever scope store has it, or
// (nil, nil) when no scope tracks it.
func (idx *Indexer) fileRecord(path string) (*model.FileRecord, error) {
	for _, s := range idx.Stores() {
		rec, err := s.GetFileByPath(path)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			return rec, nil
		}
	}
	return nil, nil
}

// deleteFileEverywhere removes path from every scope store that tracks it,
// reporting whether any deletion succeeded.
func (idx *Indexer) deleteFileEverywhere(path string) (bool, error) {
	deleted := false
	for _, s := range idx.Stores() {
		rec, err := s.GetFileByPath(path)
		if err != nil {
			return false, err
		}
		if rec == nil {
			continue
		}
		if err := idx.beginUpdate(); err != nil {
			return false, err
		}
		if err := s.DeleteFile(path); err != nil {
			return false, err
		}
		deleted = true
	}
	return deleted, nil
}

// nodesByFile returns the nodes recorded for path across all scope stores.
func (idx *Indexer) nodesByFile(path string) ([]model.Node, error) {
	var all []model.Node
	for _, s := range idx.Stores() {
		nodes, err := s.GetNodesByFile(path)
		if err != nil {
			return nil, err
		}
		all = append(all, nodes...)
	}
	return all, nil
}

// runMaintenanceAll runs store maintenance on every scope store.
func (idx *Indexer) runMaintenanceAll() {
	for _, s := range idx.Stores() {
		s.RunMaintenance()
	}
}

// gitChanges classifies `git status --porcelain` output.
type gitChanges struct {
	modified []string
	added    []string
	deleted  []string
}

// gitChangedFiles parses the NUL-delimited porcelain format. Filenames are
// opaque byte sequences here: unlike line porcelain, spaces and quotes never
// need C-style unquoting.
func gitChangedFiles(rootDir string) (gitChanges, bool) {
	out, err := gitOutputRaw(rootDir, "status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all")
	if err != nil {
		return gitChanges{}, false
	}
	return parsePorcelainZ(out), true
}

func parsePorcelainZ(out string) gitChanges {
	changes := gitChanges{}
	for record := range strings.SplitSeq(out, "\x00") {
		if len(record) < 4 {
			continue // minimum: "XY file"
		}
		statusCode := record[:2]
		filePath := filepath.ToSlash(record[3:])
		if inDataDir(filePath) {
			continue
		}
		switch {
		case statusCode == "??":
			changes.added = append(changes.added, filePath)
		case strings.Contains(statusCode, "D"):
			changes.deleted = append(changes.deleted, filePath)
		default:
			changes.modified = append(changes.modified, filePath)
		}
	}
	return changes
}

func gitHead(rootDir string) (string, bool) {
	head, err := gitOutput(rootDir, "rev-parse", "HEAD")
	return head, err == nil && head != ""
}

func gitTrackedFiles(rootDir string) (map[string]bool, bool) {
	out, err := gitOutputRaw(rootDir, "ls-files", "-z")
	if err != nil {
		return nil, false
	}
	files := map[string]bool{}
	for path := range strings.SplitSeq(out, "\x00") {
		if path != "" {
			files[filepath.ToSlash(path)] = true
		}
	}
	return files, true
}

func gitDiffFiles(rootDir, from, to string) (gitChanges, bool) {
	out, err := gitOutputRaw(rootDir, "diff", "--name-status", "-z", "--no-renames", from, to)
	if err != nil {
		return gitChanges{}, false
	}
	changes := gitChanges{}
	parts := strings.Split(out, "\x00")
	for i := 0; i+1 < len(parts); i += 2 {
		status, path := parts[i], parts[i+1]
		if status == "" || path == "" {
			continue
		}
		path = filepath.ToSlash(path)
		switch status[0] {
		case 'A':
			changes.added = append(changes.added, path)
		case 'D':
			changes.deleted = append(changes.deleted, path)
		default:
			changes.modified = append(changes.modified, path)
		}
	}
	return changes, true
}
