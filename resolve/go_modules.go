package resolve

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/specscore/codegrapher/gomod"
)

// goModule is one indexed go.mod.
type goModule struct {
	dir  string // project-relative slash directory; "" is the project root
	path string // declared module path; "" when go.mod could not be parsed
}

// goModuleIndex maps files and import paths to the indexed modules owning them.
type goModuleIndex struct {
	byDir  map[string]*goModule
	byPath map[string][]*goModule
}

// loadGoModules reads the given project-relative go.mod files. A go.mod that
// cannot be parsed still bounds its directory — the files below it do not
// belong to the enclosing module — but no import path resolves to it.
func loadGoModules(projectRoot string, goModFiles []string) *goModuleIndex {
	x := &goModuleIndex{byDir: map[string]*goModule{}, byPath: map[string][]*goModule{}}
	for _, file := range goModFiles {
		dir := goDirOf(file)
		if x.byDir[dir] != nil {
			continue
		}
		m := &goModule{dir: dir}
		if data, err := os.ReadFile(filepath.Join(projectRoot, filepath.FromSlash(file))); err == nil {
			if f, err := gomod.Parse(file, data); err == nil {
				m.path = f.Module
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
// imported from module from. The longest indexed module path that is importPath
// itself or a whole-segment prefix of it owns the import. When several indexed
// modules declare that path the import is ambiguous and all of them are
// returned, unless from is one of them: a module always imports itself.
func (x *goModuleIndex) resolveImport(importPath string, from *goModule) (dir string, ok bool, ambiguous []*goModule) {
	for prefix := importPath; prefix != "." && prefix != "/"; prefix = path.Dir(prefix) {
		owners := x.byPath[prefix]
		if len(owners) == 0 {
			continue
		}
		owner := owners[0]
		if from != nil && from.path == prefix {
			owner = from
		} else if len(owners) > 1 {
			return "", false, owners
		}
		dir = path.Join(owner.dir, strings.TrimPrefix(importPath, prefix))
		dir = strings.TrimPrefix(dir, "/")
		// A nested go.mod whose module path does not follow its directory cuts
		// that directory out of the enclosing module.
		return dir, x.owner(dir) == owner, nil
	}
	return "", false, nil
}

// goDirOf returns the slash directory of a project-relative path, with "" (not
// ".") for the project root.
func goDirOf(p string) string {
	if dir := path.Dir(p); dir != "." {
		return dir
	}
	return ""
}

// NewGoImportLocator returns a function mapping an import path, as written in
// a project-relative Go file, to the project-relative directory of the indexed
// package it denotes. It returns nil when the index is not a multi-module one.
func NewGoImportLocator(projectRoot string, goModFiles []string) func(file, importPath string) (dir string, ok bool) {
	modules := loadGoModules(projectRoot, goModFiles)
	if modules.rootOnly() {
		return nil
	}
	return func(file, importPath string) (string, bool) {
		dir, ok, _ := modules.resolveImport(importPath, modules.owner(goDirOf(file)))
		return dir, ok
	}
}
