package resolve

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

// goWorkspace resolves Go references in an index that covers several modules.
// It follows import paths to the indexed module owning them and reads
// declarations from source, so an edge between modules is always backed by the
// import that makes it possible. A project that is one module at its root does
// not use it.
type goWorkspace struct {
	packages *goPackages
	// targets caches the resolved references of the file last asked for:
	// references are stored, and therefore resolved, file by file.
	targetsFile string
	targets     map[goRefKey]goTarget
}

// newGoWorkspace returns nil when the index holds no Go files in s or is a
// single module at the project root.
func newGoWorkspace(s *store.Store, projectRoot string, goModFiles []string) (*goWorkspace, error) {
	files, err := s.GetAllFiles()
	if err != nil {
		return nil, err
	}
	var goFiles []string
	derive := goModFiles == nil
	for _, f := range files {
		if f.Language == model.LangGo {
			goFiles = append(goFiles, f.Path)
		}
		if derive && path.Base(f.Path) == "go.mod" {
			goModFiles = append(goModFiles, f.Path)
		}
	}
	if len(goFiles) == 0 {
		return nil, nil
	}
	modules := loadGoModules(projectRoot, goModFiles)
	if modules.rootOnly() {
		return nil, nil
	}
	return &goWorkspace{packages: newGoPackages(projectRoot, modules, goFiles)}, nil
}

// resolve returns the edge for ref. final is false when the source did not
// settle what ref denotes and the name heuristics may still try.
func (ws *goWorkspace) resolve(ref model.UnresolvedReference) (edge *model.Edge, final bool) {
	if ws.targets == nil || ws.targetsFile != ref.FilePath {
		ws.targetsFile, ws.targets = ref.FilePath, ws.packages.fileTargets(ref.FilePath)
		if ws.targets == nil {
			ws.targets = map[goRefKey]goTarget{}
		}
	}
	t := ws.targets[goKeyOf(ref)]
	switch t.status {
	case goUnknown:
		return nil, false
	case goOutside:
		return nil, true
	}
	kind := ref.ReferenceKind
	if t.instantiates {
		kind = model.EdgeInstantiates
	}
	return &model.Edge{Source: ref.FromNodeID, Target: t.node, Kind: kind, Line: ref.Line, Column: ref.Column}, true
}

// dropMissingTargets removes edges to declarations that have no graph node,
// such as methods of anonymous interfaces, and returns how many there were.
func (ws *goWorkspace) dropMissingTargets(s *store.Store, edges []model.Edge) ([]model.Edge, int, error) {
	ids := make([]string, len(edges))
	for i, e := range edges {
		ids[i] = e.Target
	}
	existing, err := s.ExistingNodeIDs(ids)
	if err != nil {
		return nil, 0, err
	}
	kept := slices.DeleteFunc(edges, func(e model.Edge) bool {
		_, ok := existing[e.Target]
		return !ok
	})
	return kept, len(ids) - len(kept), nil
}

func (ws *goWorkspace) sameModule(fileA, fileB string) bool {
	modules := ws.packages.modules
	return modules.owner(goDirOf(fileA)) == modules.owner(goDirOf(fileB))
}

// ownModule restricts name lookups to declarations in the module that owns file.
func (ws *goWorkspace) ownModule(s *store.Store, file string) goNodeLookup {
	return goOwnModuleNodes{ws, s, file}
}

type goOwnModuleNodes struct {
	ws   *goWorkspace
	s    *store.Store
	file string
}

func (l goOwnModuleNodes) GetNodesByName(name string) ([]model.Node, error) {
	nodes, err := l.s.GetNodesByName(name)
	nodes = slices.DeleteFunc(nodes, func(n model.Node) bool {
		return n.Kind == model.KindImport || n.Kind == model.KindFile || !l.ws.sameModule(n.FilePath, l.file)
	})
	// Rows come in insertion order, which a sync changes. The heuristics take
	// the first of equals, so give them an order that depends on the tree only.
	slices.SortFunc(nodes, func(a, b model.Node) int {
		return cmp.Or(strings.Compare(a.FilePath, b.FilePath), cmp.Compare(a.StartLine, b.StartLine), strings.Compare(a.ID, b.ID))
	})
	return nodes, err
}

// warnings reports each ambiguous module path that an import ran into.
func (ws *goWorkspace) warnings() []model.ExtractionError {
	var out []model.ExtractionError
	for _, modulePath := range slices.Sorted(maps.Keys(ws.packages.ambiguous)) {
		var files []string
		for _, m := range ws.packages.ambiguous[modulePath] {
			files = append(files, path.Join(m.dir, "go.mod"))
		}
		out = append(out, model.ExtractionError{
			Message: fmt.Sprintf("Go module path %q is declared by %d indexed modules (%s); imports of it from other modules were not linked",
				modulePath, len(files), strings.Join(files, ", ")),
			FilePath: files[0],
			Severity: "warning",
			Code:     "ambiguous_go_module",
		})
	}
	return out
}
