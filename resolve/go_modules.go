package resolve

import (
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/specscore/codegrapher/gomod"
)

// goModule is one indexed go.mod.
type goModule struct {
	dir  string // project-relative slash directory; "" is the project root
	path string // declared module path; "" when go.mod could not be parsed
	// replaces holds the replace directives that change what this module's
	// imports denote, by replaced module path.
	replaces map[string]gomod.Replace
}

// goModuleIndex maps files and import paths to the indexed modules owning them.
type goModuleIndex struct {
	root   string
	byDir  map[string]*goModule
	byPath map[string][]*goModule
}

// loadGoModules reads the given project-relative go.mod files. A go.mod that
// cannot be parsed still bounds its directory — the files below it do not
// belong to the enclosing module — but no import path resolves to it.
func loadGoModules(projectRoot string, goModFiles []string) *goModuleIndex {
	x := &goModuleIndex{root: projectRoot, byDir: map[string]*goModule{}, byPath: map[string][]*goModule{}}
	for _, file := range goModFiles {
		dir := goDirOf(file)
		if x.byDir[dir] != nil {
			continue
		}
		m := &goModule{dir: dir}
		if data, err := os.ReadFile(filepath.Join(projectRoot, filepath.FromSlash(file))); err == nil {
			if f, err := gomod.Parse(file, data); err == nil {
				m.path, m.replaces = f.Module, f.ActiveReplaces()
			}
		}
		x.byDir[dir] = m
		if m.path != "" {
			x.byPath[m.path] = append(x.byPath[m.path], m)
		}
	}
	for _, mods := range x.byPath {
		slices.SortFunc(mods, func(a, b *goModule) int { return strings.Compare(a.dir, b.dir) })
	}
	return x
}

// rootOnly reports whether the project is at most one module at its root — the
// layout the project-root go.mod lookup already covers.
func (x *goModuleIndex) rootOnly() bool {
	return len(x.byDir) == 0 || (len(x.byDir) == 1 && x.byDir[""] != nil)
}

// owner returns the module of the nearest go.mod at or above dir, or nil.
func (x *goModuleIndex) owner(dir string) *goModule {
	for {
		if m := x.byDir[dir]; m != nil {
			return m
		}
		if dir == "" {
			return nil
		}
		dir = goDirOf(dir)
	}
}

// resolveImport returns the project-relative directory importPath denotes when
// imported from module from. The longest indexed or replaced module path that is
// importPath itself or a whole-segment prefix of it owns the import. A module
// always imports itself, and a replace directive of from decides before the
// modules declaring the path do. When several of those remain the import is
// ambiguous and all of them are returned.
func (x *goModuleIndex) resolveImport(importPath string, from *goModule) (dir string, ok bool, ambiguous []*goModule) {
	var importer gomod.Importer[*goModule]
	if from != nil {
		importer = gomod.Importer[*goModule]{Module: from, Path: from.path, Replaces: from.replaces}
	}
	owners, prefix := importer.Owners(importPath,
		func(modulePath string) []*goModule { return x.byPath[modulePath] },
		func(r gomod.Replace) []*goModule { return x.replacement(from, r) })
	if len(owners) == 0 {
		return "", false, nil // not indexed
	}
	if len(owners) > 1 {
		return "", false, owners
	}
	owner := owners[0]
	dir = path.Join(owner.dir, strings.TrimPrefix(importPath, prefix))
	dir = strings.TrimPrefix(dir, "/")
	// A nested go.mod whose module path does not follow its directory cuts
	// that directory out of the enclosing module.
	return dir, x.owner(dir) == owner, nil
}

// replacement returns the indexed modules a replace directive of from selects.
func (x *goModuleIndex) replacement(from *goModule, r gomod.Replace) []*goModule {
	target := r.Folder(filepath.Join(x.root, filepath.FromSlash(from.dir)))
	if target == "" {
		return x.byPath[r.NewPath]
	}
	rel, err := filepath.Rel(x.root, target)
	if err != nil {
		return nil
	}
	dir := filepath.ToSlash(rel)
	if dir == "." {
		dir = ""
	}
	if m := x.byDir[dir]; m != nil {
		return []*goModule{m}
	}
	return nil
}

// goDirOf returns the slash directory of a project-relative path, with "" (not
// ".") for the project root.
func goDirOf(p string) string {
	if dir := path.Dir(p); dir != "." {
		return dir
	}
	return ""
}

// GoModules answers which module owns a file and what an import denotes in an
// index that covers several Go modules.
type GoModules struct {
	root  string
	index *goModuleIndex
}

// NewGoModules reads the given project-relative go.mod files. It returns nil
// when the index is not a multi-module one.
func NewGoModules(projectRoot string, goModFiles []string) *GoModules {
	index := loadGoModules(projectRoot, goModFiles)
	if index.rootOnly() {
		return nil
	}
	return &GoModules{projectRoot, index}
}

// ModuleOf returns the project-relative directory of the module owning file;
// ok is false when no go.mod encloses it.
func (m *GoModules) ModuleOf(file string) (dir string, ok bool) {
	if owner := m.index.owner(goDirOf(file)); owner != nil {
		return owner.dir, true
	}
	return "", false
}

// ImportDir returns the project-relative directory of the package that
// importPath denotes when a file imports it.
func (m *GoModules) ImportDir(file, importPath string) (dir string, ok bool) {
	dir, ok, _ = m.index.resolveImport(importPath, m.index.owner(goDirOf(file)))
	return dir, ok
}

// ImportDirs reads the imports of file and returns the project-relative
// directories of the indexed packages among them.
func (m *GoModules) ImportDirs(file string) []string {
	syntax, _ := parser.ParseFile(token.NewFileSet(), filepath.Join(m.root, filepath.FromSlash(file)), nil, parser.ImportsOnly)
	if syntax == nil {
		return nil
	}
	var dirs []string
	for _, spec := range syntax.Imports {
		if importPath, err := strconv.Unquote(spec.Path.Value); err == nil {
			if dir, ok := m.ImportDir(file, importPath); ok {
				dirs = append(dirs, dir)
			}
		}
	}
	return dirs
}
