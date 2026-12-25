package indexer

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/resolve"
)

// goReferenceKinds are the edges the Go resolver derives from declarations in
// other files.
var goReferenceKinds = []model.EdgeKind{model.EdgeCalls, model.EdgeReferences, model.EdgeInstantiates, model.EdgeExtends}

// requeueGoDependents makes the next resolution redo the references of the
// unchanged Go files that a change of changedFiles, removed ones included, may
// affect. Resolution consumes references, so without this those files would
// keep links that a fresh index does not have and miss links that it has. It
// returns how many files it queued.
//
// It only applies to indexes that cover several Go modules.
func (idx *Indexer) requeueGoDependents(changedFiles []string, opts Options) (int, error) {
	files, err := idx.goDependents(changedFiles)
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

// goDependents returns the indexed Go files that changedFiles can affect: those
// in the modules that own a changed file, because the name heuristics search a
// whole module, and those in packages that import a changed package, directly
// or through other indexed packages, because a type can reach a file that does
// not name its package.
func (idx *Indexer) goDependents(changedFiles []string) ([]string, error) {
	changed := map[string]bool{}
	for _, file := range changedFiles {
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

	type module struct {
		dir string
		ok  bool
	}
	moduleOf := func(file string) module {
		dir, ok := modules.ModuleOf(file)
		return module{dir, ok}
	}
	changedModules := map[module]bool{}
	reached := map[string]bool{}
	var queue []string
	for file := range changed {
		changedModules[moduleOf(file)] = true
		queue = append(queue, goPackageDir(file))
	}
	for len(queue) > 0 {
		dir := queue[0]
		queue = queue[1:]
		if !reached[dir] {
			reached[dir] = true
			queue = append(queue, importers[dir]...)
		}
	}

	tracked, err := idx.allTrackedFiles()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range tracked {
		if f.Language != model.LangGo || changed[f.Path] {
			continue
		}
		if reached[goPackageDir(f.Path)] || changedModules[moduleOf(f.Path)] {
			out = append(out, f.Path)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// goPackageDir returns the directory of file as the resolve package names it:
// "" is the project root.
func goPackageDir(file string) string {
	if dir := path.Dir(file); dir != "." {
		return dir
	}
	return ""
}
