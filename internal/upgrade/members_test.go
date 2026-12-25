package upgrade

import (
	"fmt"
	"go/ast"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/tools/go/packages"

	"github.com/specscore/codegrapher/gomod"
	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/internal/across"
	"github.com/specscore/codegrapher/internal/golib"
	"github.com/specscore/codegrapher/model"
)

// Every method and field of a library that this repository uses is found, with
// the type that declares it: exactly what the go command's own build sees.
func TestMembersAgreeWithGo(t *testing.T) {
	if testing.Short() {
		t.Skip("type-checks this repository twice")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	roots := []string{root}
	if more := os.Getenv("CODEGRAPH_MEMBERS_ROOTS"); more != "" { // others to try by hand
		roots = filepath.SplitList(more)
	}
	for _, root := range roots {
		t.Run(filepath.Base(root), func(t *testing.T) { membersAgreeWithGo(t, root) })
	}
}

func membersAgreeWithGo(t *testing.T, root string) {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	mod, err := gomod.Parse("go.mod", data)
	if err != nil {
		t.Fatal(err)
	}
	m := across.Module{Path: mod.Module, File: mod, Files: map[string]string{}}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name := d.Name(); d.IsDir() && p != root && (strings.HasPrefix(name, ".") || name == "testdata" || name == "vendor") {
			return filepath.SkipDir
		}
		if _, err := os.Stat(filepath.Join(p, "go.mod")); d.IsDir() && p != root && err == nil {
			return filepath.SkipDir
		}
		if filepath.Ext(p) == ".go" {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			m.Files[filepath.ToSlash(rel)] = indexer.HashContent(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	want := goMembers(t, root, mod.Module)
	total := 0
	for _, require := range mod.Requires {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(want)), func(use string) bool { return m.Holder(use[strings.Index(use, " ")+1:]) == require.Path }) {
			continue
		}
		f := newFinder(root)
		s := f.selected(m, require.Path)
		lib := f.version(s.Version)
		if lib == nil {
			t.Errorf("%v is not in the module cache", s.Version)
			continue
		}
		start := time.Now()
		found := f.members(m, require.Path, lib, lib)
		t.Logf("%s in %v, missing %v", require.Path, time.Since(start), found.missing)
		got := map[string]bool{}
		for _, u := range found.uses {
			if u.Receiver != "" {
				got[fmt.Sprintf("%s:%d %s.%s.%s", u.Node.FilePath, u.Line, u.Package, u.Receiver, u.Name)] = true
			} else if u.Kind == model.EdgeFields {
				t.Logf("as a whole: %s:%d %s.%s", u.Node.FilePath, u.Line, u.Package, u.Name)
			}
		}
		for use := range want {
			member := use[strings.Index(use, " ")+1:]
			if m.Holder(member) != require.Path {
				continue
			}
			total++
			if !got[use] {
				t.Errorf("missing %s", use)
			}
		}
		for use := range got {
			if !want[use] {
				t.Errorf("unexpected %s", use)
			}
		}
	}
	t.Logf("%d uses of methods and fields", total)
	if total == 0 {
		t.Error("nothing was compared")
	}
}

// goMembers lists the methods and fields of other modules used in the module at
// root, as "file:line package.Type.Member", from a load with the go command.
func goMembers(t *testing.T, root, own string) map[string]bool {
	t.Helper()
	pkgs, err := packages.Load(&packages.Config{Dir: root, Tests: true,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports | packages.NeedDeps |
			packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo}, "./...")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, p := range pkgs {
		for _, e := range p.Errors {
			t.Logf("go: %v", e)
		}
		for _, f := range p.Syntax {
			add := func(n ast.Node, owner *types.TypeName, name string) {
				at := p.Fset.Position(n.Pos())
				rel, err := filepath.Rel(root, at.Filename)
				if err != nil || strings.HasPrefix(rel, "..") || owner == nil || owner.Pkg() == nil || golib.IsStandard(owner.Pkg().Path()) ||
					owner.Pkg().Path() == own || strings.HasPrefix(owner.Pkg().Path(), own+"/") {
					return
				}
				out[fmt.Sprintf("%s:%d %s.%s.%s", filepath.ToSlash(rel), at.Line, owner.Pkg().Path(), owner.Name(), name)] = true
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if s := p.TypesInfo.Selections[n]; s != nil {
						add(n.Sel, declaringType(s), n.Sel.Name)
					}
				case *ast.CompositeLit:
					for _, e := range n.Elts {
						if kv, ok := e.(*ast.KeyValueExpr); ok {
							if id, ok := kv.Key.(*ast.Ident); ok {
								if v, ok := p.TypesInfo.Uses[id].(*types.Var); ok && v.IsField() {
									add(id, named(p.TypesInfo.TypeOf(n)), id.Name)
								}
							}
						}
					}
				}
				return true
			})
		}
	}
	return out
}

func declaringType(s *types.Selection) *types.TypeName {
	if fn, ok := s.Obj().(*types.Func); ok {
		return named(fn.Origin().Signature().Recv().Type())
	}
	t := s.Recv()
	for _, i := range s.Index()[:len(s.Index())-1] {
		t = deref(t).Underlying().(*types.Struct).Field(i).Type()
	}
	return named(t)
}
