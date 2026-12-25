package indexer

import (
	"fmt"
	"go/scanner"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/resolve"
)

// goAPI is the exported declarations of some Go files: package directory →
// declaration identity → name.
type goAPI map[string]map[string]string

func (idx *Indexer) goAPIOf(files []string) (goAPI, error) {
	api := goAPI{}
	for _, file := range files {
		if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			continue
		}
		nodes, err := idx.nodesByFile(file)
		if err != nil {
			return nil, fmt.Errorf("read declarations of %s: %w", file, err)
		}
		for _, n := range nodes {
			if n.Kind == model.KindFile || n.Kind == model.KindImport || n.Language != model.LangGo || !token.IsExported(n.Name) {
				continue
			}
			dir := path.Dir(file)
			if api[dir] == nil {
				api[dir] = map[string]string{}
			}
			identity := strings.Join([]string{file, string(n.Kind), n.QualifiedName, n.Signature, n.ReturnType}, "\x00")
			api[dir][identity] = n.Name
		}
	}
	return api, nil
}

// changedNames returns, per directory, the names declared differently in a and b.
func (a goAPI) changedNames(b goAPI) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	collect := func(from, to goAPI) {
		for dir, decls := range from {
			for identity, name := range decls {
				if _, same := to[dir][identity]; same {
					continue
				}
				if out[dir] == nil {
					out[dir] = map[string]bool{}
				}
				out[dir][name] = true
			}
		}
	}
	collect(a, b)
	collect(b, a)
	return out
}

// requeueGoDependents makes the next resolution redo the references of unchanged
// Go files that a sync of changedFiles may affect. Resolution consumes
// references, so without this a call written before its target was indexed would
// stay unlinked, and one whose receiver changed type would keep its old target,
// until the calling file itself changes.
//
// It only applies to indexes that cover several Go modules.
func (idx *Indexer) requeueGoDependents(before goAPI, changedFiles []string) error {
	files, err := idx.goDependents(before, changedFiles)
	if err != nil {
		return err
	}
	for _, file := range files {
		job := extractOne(idx.root, file)
		if job.readErr != nil || job.skip || job.tooLarge {
			continue
		}
		s, err := idx.scopeStoreForFile(file, job.lang)
		if err != nil {
			return err
		}
		rec, err := s.GetFileByPath(file)
		if err != nil {
			return err
		}
		if rec == nil || rec.ContentHash != HashContent(job.content) {
			continue // edited since the scan; the next sync picks it up
		}
		refs := slices.DeleteFunc(job.result.UnresolvedReferences, func(r model.UnresolvedReference) bool {
			return !slices.Contains(goReferenceKinds, r.ReferenceKind)
		})
		for i := range refs {
			refs[i].FilePath, refs[i].Language = file, job.lang
		}
		if err := s.RequeueReferences(file, goReferenceKinds, refs); err != nil {
			return fmt.Errorf("requeue references of %s: %w", file, err)
		}
	}
	return nil
}

// goReferenceKinds are the edges the Go resolver derives from what an imported
// package declares.
var goReferenceKinds = []model.EdgeKind{model.EdgeCalls, model.EdgeReferences, model.EdgeInstantiates}

// goDependents returns the unchanged Go files that import a package in which an
// exported declaration was added, removed, moved or given another signature, and
// that mention its name.
func (idx *Indexer) goDependents(before goAPI, changedFiles []string) ([]string, error) {
	after, err := idx.goAPIOf(changedFiles)
	if err != nil {
		return nil, err
	}
	changed := before.changedNames(after)
	if len(changed) == 0 {
		return nil, nil
	}
	goModFiles, err := idx.goModFiles()
	if err != nil {
		return nil, err
	}
	locate := resolve.NewGoImportLocator(idx.root, goModFiles)
	if locate == nil {
		return nil, nil
	}

	names := map[string]map[string]bool{} // importing file → changed names it can see
	for _, s := range idx.Stores() {
		err := s.IterateNodesByKind(model.KindImport, func(n model.Node) error {
			if n.Language != model.LangGo || slices.Contains(changedFiles, n.FilePath) {
				return nil
			}
			dir, ok := locate(n.FilePath, n.Name)
			if !ok {
				return nil
			}
			if dir == "" {
				dir = "."
			}
			for name := range changed[dir] {
				if names[n.FilePath] == nil {
					names[n.FilePath] = map[string]bool{}
				}
				names[n.FilePath][name] = true
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("read imports: %w", err)
		}
	}
	var out []string
	for file, wanted := range names {
		src, err := os.ReadFile(filepath.Join(idx.root, filepath.FromSlash(file)))
		if err == nil && goMentions(src, wanted) {
			out = append(out, file)
		}
	}
	slices.Sort(out)
	return out, nil
}

// goMentions reports whether src uses one of names as an identifier.
func goMentions(src []byte, names map[string]bool) bool {
	var s scanner.Scanner
	fset := token.NewFileSet()
	s.Init(fset.AddFile("", fset.Base(), len(src)), src, nil, 0)
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return false
		}
		if tok == token.IDENT && names[lit] {
			return true
		}
	}
}
