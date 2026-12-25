package indexer

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/resolve"
)

// goReferenceKinds are the edges the Go resolver derives from declarations in
// other files.
var goReferenceKinds = []model.EdgeKind{model.EdgeCalls, model.EdgeReferences, model.EdgeInstantiates, model.EdgeExtends}

// requeueGoDependents makes the next resolution redo the references of the
// unchanged Go files that an edit may affect. Resolution consumes references,
// so without this those files would keep links that a fresh index does not have
// and miss links that it has. before holds the state of the re-extracted files
// until now, and removed the files that are gone. It returns how many
// files it queued.
//
// It only applies to indexes that cover several Go modules.
func (idx *Indexer) requeueGoDependents(before map[string]goFileState, removed []string, opts Options) (int, error) {
	files, err := idx.goDependents(before, removed, opts)
	if err != nil {
		return 0, err
	}
	for batch := range slices.Chunk(files, opts.workers()) {
		jobs := make([]extractJob, len(batch))
		var wg sync.WaitGroup
		for i, file := range batch {
			wg.Go(func() { jobs[i] = extractOne(idx.root, file) })
		}
		wg.Wait()
		for i := range jobs {
			if err := idx.requeueReferences(&jobs[i]); err != nil {
				return 0, fmt.Errorf("requeue references of %s: %w", jobs[i].path, err)
			}
		}
	}
	return len(files), nil
}

func (idx *Indexer) requeueReferences(job *extractJob) error {
	if job.readErr != nil || job.skip || job.tooLarge {
		return nil
	}
	s, err := idx.scopeStoreForFile(job.path, job.lang)
	if err != nil {
		return err
	}
	rec, err := s.GetFileByPath(job.path)
	if err != nil {
		return err
	}
	if rec == nil || rec.ContentHash != HashContent(job.content) {
		return nil // edited since the scan; the next sync picks it up
	}
	refs := slices.DeleteFunc(job.result.UnresolvedReferences, func(r model.UnresolvedReference) bool {
		return !slices.Contains(goReferenceKinds, r.ReferenceKind)
	})
	for i := range refs {
		refs[i].FilePath, refs[i].Language = job.path, job.lang
	}
	return s.RequeueReferences(job.path, goReferenceKinds, refs)
}

// goDependents returns the indexed Go files that the edit can affect. An edit
// confined to function bodies affects none. Any other affects
//   - packages that import a changed package, directly or through other indexed
//     packages, because a type can reach a file that does not name its package;
//   - in the rest of a changed module, files that mention a name whose
//     declarations changed, because the name heuristics search the whole module
//     but look up nothing else. The names of a removed file are not known any
//     more, so it affects its whole module.
func (idx *Indexer) goDependents(before map[string]goFileState, removed []string, opts Options) ([]string, error) {
	changed := map[string]bool{}
	for file := range before {
		changed[file] = true
	}
	for _, file := range removed {
		if strings.HasSuffix(file, ".go") {
			changed[file] = true
		}
	}
	if len(changed) == 0 {
		return nil, nil
	}
	goModFiles, err := idx.goModFiles()
	if err != nil {
		return nil, err
	}
	modules := resolve.NewGoModules(idx.root, goModFiles)
	if modules == nil {
		return nil, nil
	}

	importers := map[string][]string{} // package directory → directories importing it
	for _, s := range idx.Stores() {
		err := s.IterateNodesByKind(model.KindImport, func(n model.Node) error {
			if n.Language == model.LangGo {
				if dir, ok := modules.ImportDir(n.FilePath, n.Name); ok {
					importers[dir] = append(importers[dir], goPackageDir(n.FilePath))
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read imports: %w", err)
		}
	}

	tracked, err := idx.allTrackedFiles()
	if err != nil {
		return nil, err
	}
	// Files over the size limit have no nodes, but types still reach through
	// them, because the resolver reads their source.
	for _, f := range tracked {
		if f.Language == model.LangGo && f.Size > MaxFileSize {
			for _, dir := range modules.ImportDirs(f.Path) {
				importers[dir] = append(importers[dir], goPackageDir(f.Path))
			}
		}
	}

	type module struct {
		dir string
		ok  bool
	}
	moduleOf := func(file string) module {
		dir, ok := modules.ModuleOf(file)
		return module{dir, ok}
	}
	var queue []string // changed package directories
	wholeModules := map[module]bool{}
	for _, file := range removed {
		if changed[file] {
			queue = append(queue, goPackageDir(file))
			wholeModules[moduleOf(file)] = true
		}
	}
	declarations := idx.loadGoDeclarations()
	changedNames := map[module]map[string]bool{}
	for file, old := range before {
		now, err := idx.goFileStates([]string{file})
		if err != nil {
			return nil, err
		}
		names := old.names.changed(now[file].names)
		if len(names) == 0 && idx.sameGoDeclarations(file, declarations[file], old.content, now[file].content) {
			continue // as far as other files can see, nothing changed
		}
		queue = append(queue, goPackageDir(file))
		m := moduleOf(file)
		if changedNames[m] == nil {
			changedNames[m] = map[string]bool{}
		}
		maps.Copy(changedNames[m], names)
	}
	reached := map[string]bool{}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		if !reached[dir] {
			reached[dir] = true
			queue = append(queue, importers[dir]...)
		}
	}

	var out, unsure []string
	for _, f := range tracked {
		if f.Language != model.LangGo || changed[f.Path] {
			continue
		}
		m := moduleOf(f.Path)
		switch {
		case reached[goPackageDir(f.Path)] || wholeModules[m]:
			out = append(out, f.Path)
		case len(changedNames[m]) > 0:
			unsure = append(unsure, f.Path)
		}
	}
	mentions := make([]bool, len(unsure))
	var wg sync.WaitGroup
	for w := range opts.workers() {
		wg.Go(func() {
			for i := w; i < len(unsure); i += opts.workers() {
				src, err := os.ReadFile(filepath.Join(idx.root, filepath.FromSlash(unsure[i])))
				mentions[i] = err != nil || mentionsAny(src, changedNames[moduleOf(unsure[i])])
			}
		})
	}
	wg.Wait()
	for i, file := range unsure {
		if mentions[i] {
			out = append(out, file)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// sameGoDeclarations reports whether file, indexed with content hash before when
// entry was cached, still declares the same with content hash now.
func (idx *Indexer) sameGoDeclarations(file string, entry goDeclarationsEntry, before, now string) bool {
	if entry.Content == "" || entry.Content != before {
		return false
	}
	src, err := os.ReadFile(filepath.Join(idx.root, filepath.FromSlash(file)))
	return err == nil && HashContent(src) == now && resolve.GoDeclarationsHash(file, src) == entry.Declarations
}

// goFileState is what the index holds of a Go file.
type goFileState struct {
	content string // hash; "" when the file is not indexed
	names   goNames
}

// goNames maps each name that a file declares to its declarations in source
// order, as far as another file can tell them apart: positions are left out.
type goNames map[string][]string

// goFileStates returns the state of the Go files among files.
func (idx *Indexer) goFileStates(files []string) (map[string]goFileState, error) {
	out := map[string]goFileState{}
	for _, file := range files {
		if !strings.HasSuffix(file, ".go") {
			continue
		}
		rec, err := idx.fileRecord(file)
		if err != nil {
			return nil, fmt.Errorf("read record of %s: %w", file, err)
		}
		nodes, err := idx.nodesByFile(file)
		if err != nil {
			return nil, fmt.Errorf("read declarations of %s: %w", file, err)
		}
		state := goFileState{names: goNames{}}
		if rec != nil {
			state.content = rec.ContentHash
		}
		slices.SortFunc(nodes, func(a, b model.Node) int {
			return cmp.Or(cmp.Compare(a.StartLine, b.StartLine), strings.Compare(a.ID, b.ID))
		})
		lines := map[string]int{} // line of the last declaration of a name
		for _, n := range nodes {
			if n.Kind == model.KindFile || n.Kind == model.KindImport {
				continue
			}
			key := declarationKey(n)
			if lines[n.Name] == n.StartLine {
				key += "\x00" + n.ID // the ID, which any move changes, decides their order
			}
			lines[n.Name] = n.StartLine
			state.names[n.Name] = append(state.names[n.Name], key)
		}
		out[file] = state
	}
	return out, nil
}

// changed returns the names whose declarations differ between old and now.
// Incoming links to an unchanged declaration have been restored; that cannot
// tell equal declarations apart, so a repeated one counts as changed.
func (old goNames) changed(now goNames) map[string]bool {
	changed := map[string]bool{}
	for name, decls := range old {
		distinct := slices.Compact(slices.Sorted(slices.Values(decls)))
		if !slices.Equal(decls, now[name]) || len(distinct) != len(decls) {
			changed[name] = true
		}
	}
	for name := range now {
		if old[name] == nil {
			changed[name] = true
		}
	}
	return changed
}

// mentionsAny reports whether one of names occurs in src as a whole word. The
// name of every reference is a word of its file.
func mentionsAny(src []byte, names map[string]bool) bool {
	isWord := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	for word := range bytes.FieldsFuncSeq(src, func(r rune) bool { return !isWord(r) }) {
		if names[string(word)] {
			return true
		}
	}
	return false
}

// goPackageDir returns the directory of file as the resolve package names it:
// "" is the project root.
func goPackageDir(file string) string {
	if dir := path.Dir(file); dir != "." {
		return dir
	}
	return ""
}
