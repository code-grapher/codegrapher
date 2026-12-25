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

	want := goMembers(t, root, m)
	total := 0
	for _, require := range mod.Requires {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(want)), func(use string) bool { return m.File.Holder(use[strings.Index(use, " ")+1:]) == require.Path }) {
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
		found := f.members(m, require.Path, lib)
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
			if m.File.Holder(member) != require.Path {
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
// root, as "file:line package.Type.Member", from a load with the go command. Type
// is the first one of its module on the way to the member.
func goMembers(t *testing.T, root string, m across.Module) map[string]bool {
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
			add := func(n ast.Node, way []*types.TypeName, name string) {
				at := p.Fset.Position(n.Pos())
				rel, err := filepath.Rel(root, at.Filename)
				if err != nil || strings.HasPrefix(rel, "..") {
					return
				}
				seen := map[string]bool{"": true, m.Path: true}
				for _, t := range way {
					if t.Pkg() == nil || golib.IsStandard(t.Pkg().Path()) || seen[m.File.Holder(t.Pkg().Path())] {
						continue
					}
					seen[m.File.Holder(t.Pkg().Path())] = true
					out[fmt.Sprintf("%s:%d %s.%s.%s", filepath.ToSlash(rel), at.Line, t.Pkg().Path(), t.Name(), name)] = true
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.SelectorExpr:
					if s := p.TypesInfo.Selections[n]; s != nil {
						add(n.Sel, wayTo(s), n.Sel.Name)
					}
				case *ast.CompositeLit:
					for _, e := range n.Elts {
						if kv, ok := e.(*ast.KeyValueExpr); ok {
							if id, ok := kv.Key.(*ast.Ident); ok {
								if v, ok := p.TypesInfo.Uses[id].(*types.Var); ok && v.IsField() {
									add(id, namesOf(p.TypesInfo.TypeOf(n)), id.Name)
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

// wayTo returns the names of the types that lead to a member.
func wayTo(s *types.Selection) []*types.TypeName {
	t := s.Recv()
	way := namesOf(t)
	for _, i := range s.Index()[:len(s.Index())-1] {
		t = deref(t).Underlying().(*types.Struct).Field(i).Type()
		way = append(way, namesOf(t)...)
	}
	if fn, ok := s.Obj().(*types.Func); ok {
		way = append(way, namesOf(fn.Origin().Signature().Recv().Type())...)
	}
	return way
}

func namesOf(t types.Type) []*types.TypeName {
	switch t := t.(type) {
	case *types.Alias:
		return append([]*types.TypeName{t.Obj()}, namesOf(t.Rhs())...)
	case *types.Pointer:
		return namesOf(t.Elem())
	case *types.Named:
		return []*types.TypeName{t.Obj()}
	}
	return nil
}
