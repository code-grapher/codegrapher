package across

import (
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/gomod"
	"github.com/specscore/codegrapher/internal/golib"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

// Module is one go.mod of a repository, with what its code uses of others.
type Module struct {
	Path string
	Dir  string // slash path below the repository root; "" is the root
	File *gomod.File
	Uses []Use
	// Files are its indexed Go files, below the repository root, with the hash
	// of the content that was indexed.
	Files map[string]string
}

// Use is a use of a declaration of another module, or an import of a package
// (with Kind model.EdgeImports, and the local name as Name, "" if it has none).
type Use struct {
	// Module is the path by which go.mod knows the module that holds Package.
	Module string
	model.ExternalReference
	Node model.Node
}

// Uses returns the modules of the repository at root, and what each uses.
// stores are the open ones of its index.
func Uses(root string, stores []*store.Store) ([]Module, error) {
	here := &Repo{Root: root, stores: stores}
	if !here.loadState() {
		return nil, here.cause
	}
	byMod := map[*mod]*Module{}
	var out []*Module
	for _, m := range here.bounds {
		if m != nil {
			byMod[m] = &Module{Path: m.path, Dir: m.dir, File: m.file, Files: map[string]string{}}
			out = append(out, byMod[m])
		}
	}
	add := func(ref model.ExternalReference, n model.Node) {
		m := byMod[here.owner(dirOf(n.FilePath))]
		if _, ok := here.ref(n); m == nil || !ok {
			return
		}
		if held := m.Holder(ref.Package); held != "" && held != m.Path {
			m.Uses = append(m.Uses, Use{held, ref, n})
		}
	}
	for _, st := range stores {
		files, err := st.GetAllFiles()
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if m := byMod[here.owner(dirOf(f.Path))]; m != nil && f.Language == model.LangGo {
				m.Files[f.Path] = f.ContentHash
			}
		}
		refs, err := st.AllExternalRefs()
		if err != nil {
			return nil, err
		}
		ids := make([]string, len(refs))
		for i, ref := range refs {
			ids[i] = ref.FromNodeID
		}
		nodes, err := st.GetNodesByIDs(ids)
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			if n, ok := nodes[ref.FromNodeID]; ok {
				add(ref, n)
			}
		}
		err = st.IterateNodesByKind(model.KindImport, func(n model.Node) error {
			if n.Language == model.LangGo {
				name, _, ok := strings.Cut(n.Signature, " ")
				if !ok {
					name = ""
				}
				file := model.Node{Kind: model.KindFile, Language: n.Language, Name: path.Base(n.FilePath), FilePath: n.FilePath, StartLine: n.StartLine}
				add(model.ExternalReference{Package: n.Name, Name: name, Kind: model.EdgeImports, Line: n.StartLine}, file)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(out, func(a, b *Module) int { return strings.Compare(a.Dir, b.Dir) })
	mods := make([]Module, len(out))
	for i, m := range out {
		mods[i] = *m
	}
	return mods, nil
}

// Holder returns the longest module path known to m that can hold pkg. One that
// is only replaced does not count: Go ignores the directive until something
// requires the module, and takes the package from the module above.
func (m *Module) Holder(pkg string) string {
	best := ""
	consider := func(p string) {
		if len(p) > len(best) && (pkg == p || strings.HasPrefix(pkg, p+"/")) {
			best = p
		}
	}
	consider(m.Path)
	for _, r := range m.File.Requires {
		consider(r.Path)
	}
	return best
}

// Clones returns the modules in the clones around the repository at root, those
// of the repository itself first.
func Clones(root string) []golib.Clone {
	here := &Repo{Root: root}
	here.modules = findModules(here)
	var out []golib.Clone
	for _, r := range append([]*Repo{here}, findNeighbors(root)...) {
		if !exists(r.Root, ".git") {
			continue
		}
		for _, m := range r.modules {
			out = append(out, golib.Clone{Root: r.Root, Dir: m.dir, Module: m.path})
		}
	}
	return out
}

// ShellQuote quotes s for a command that is shown to the user.
func ShellQuote(s string) string { return shellQuote(filepath.Clean(s)) }
