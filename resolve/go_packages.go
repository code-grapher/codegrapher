package resolve

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/scanner"
	"go/token"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/specscore/codegrapher/model"
)

// goFile is one parsed Go file and the package scope its identifiers see.
type goFile struct {
	path    string // project-relative slash path
	fset    *token.FileSet
	syntax  *ast.File
	pkg     *goPackage
	imports []goImport
	builds  bool // satisfies its build constraints; see goBuilds
}

type goImport struct {
	name string // explicit local name; "" when the import has none
	path string
}

func (f *goFile) line(pos token.Pos) int { return f.fset.Position(pos).Line }

func (f *goFile) isTest() bool { return strings.HasSuffix(f.path, "_test.go") }

// goDecl is a package-level declaration or a method.
type goDecl struct {
	name string
	file *goFile
	fn   *ast.FuncDecl
	typ  *ast.TypeSpec
	val  *ast.ValueSpec
	idx  int // position of name in val.Names
	cnst bool
}

// nodeID recomputes the ID the Go extractor gave this declaration.
func (d *goDecl) nodeID() string {
	kind := model.KindVariable
	var pos token.Pos
	switch {
	case d.fn != nil:
		kind, pos = model.KindFunction, d.fn.Pos()
		if d.fn.Recv != nil && len(d.fn.Recv.List) > 0 {
			kind = model.KindMethod
		}
	case d.typ != nil:
		pos = d.typ.Pos()
		switch d.typ.Type.(type) {
		case *ast.StructType:
			kind = model.KindStruct
		case *ast.InterfaceType:
			kind = model.KindInterface
		default:
			kind = model.KindTypeAlias
		}
	default:
		pos = d.val.Names[d.idx].Pos()
		if d.cnst {
			kind = model.KindConstant
		}
	}
	return model.GenerateNodeID(d.file.path, kind, d.name, d.file.line(pos))
}

// goPackage holds the declarations of the files sharing a directory and a
// package clause. In-package tests form an overlay whose base is the package
// under test, so test-only declarations are invisible to importers.
type goPackage struct {
	dir     string
	name    string
	base    *goPackage
	files   []*goFile
	decls   map[string]*goDecl
	methods map[string]map[string]*goDecl // receiver type → method name → decl
}

// lookup finds a package-level declaration by name.
func (p *goPackage) lookup(name string) *goDecl {
	for ; p != nil; p = p.base {
		if d := p.decls[name]; d != nil {
			return d
		}
	}
	return nil
}

// goPackages lazily parses the indexed Go files of a multi-module project.
// Only files the index tracks are read, and only from the project itself: the
// module cache, vendor trees outside the index, and the network are never
// consulted.
type goPackages struct {
	root     string
	modules  *goModuleIndex
	byDir    map[string][]string // directory → indexed Go files, sorted
	loaded   map[string]map[string]*goPackage
	overlays map[string]map[string]*goPackage
	// testView is the package with in-package test files that the file being
	// resolved belongs to or tests; nil for a non-test file.
	testView *goPackage
	// ambiguous records each module path that an import hit while several
	// indexed modules declared it.
	ambiguous map[string][]*goModule
}

func newGoPackages(root string, modules *goModuleIndex, goFiles []string) *goPackages {
	ps := &goPackages{
		root: root, modules: modules,
		byDir:     map[string][]string{},
		loaded:    map[string]map[string]*goPackage{},
		overlays:  map[string]map[string]*goPackage{},
		ambiguous: map[string][]*goModule{},
	}
	for _, f := range goFiles {
		dir := goDirOf(f)
		ps.byDir[dir] = append(ps.byDir[dir], f)
	}
	for _, files := range ps.byDir {
		slices.Sort(files)
	}
	return ps
}

// parse reads one indexed file. Function bodies are dropped unless
// withBodies is set: declarations are all a package scope needs, and the
// scopes of a large project stay in memory for the whole pass.
func (ps *goPackages) parse(file string, withBodies bool) *goFile {
	src, err := os.ReadFile(filepath.Join(ps.root, filepath.FromSlash(file)))
	if err != nil {
		return nil
	}
	fset := token.NewFileSet()
	syntax, _ := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if syntax == nil || syntax.Name == nil {
		return nil
	}
	f := &goFile{path: file, fset: fset, syntax: syntax, builds: goBuilds(file, src)}
	for _, spec := range syntax.Imports {
		importPath, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		imp := goImport{path: importPath}
		if spec.Name != nil {
			imp.name = spec.Name.Name
		}
		f.imports = append(f.imports, imp)
	}
	if !withBodies {
		for _, decl := range syntax.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok {
				fn.Body = nil
			}
		}
	}
	return f
}

// packagesIn groups the files of dir selected by tests into packages by
// package clause.
func (ps *goPackages) packagesIn(dir string, tests bool) map[string]*goPackage {
	var files []*goFile
	for _, file := range ps.byDir[dir] {
		if strings.HasSuffix(file, "_test.go") != tests {
			continue
		}
		if f := ps.parse(file, false); f != nil {
			files = append(files, f)
		}
	}
	// The first declaration of a name wins, so files that build come first.
	slices.SortStableFunc(files, func(a, b *goFile) int {
		switch {
		case a.builds == b.builds:
			return 0
		case a.builds:
			return -1
		}
		return 1
	})
	pkgs := map[string]*goPackage{}
	for _, f := range files {
		name := f.syntax.Name.Name
		p := pkgs[name]
		if p == nil {
			p = &goPackage{dir: dir, name: name, decls: map[string]*goDecl{}, methods: map[string]map[string]*goDecl{}}
			pkgs[name] = p
		}
		p.add(f)
	}
	return pkgs
}

// goBuildContext is the platform on which build constraints are evaluated. It is
// fixed so that an index does not depend on the machine that built it.
var goBuildContext = build.Context{
	GOOS: "linux", GOARCH: "amd64", Compiler: "gc", CgoEnabled: true,
	ReleaseTags: build.Default.ReleaseTags,
}

// goBuilds reports whether file is part of its package on goBuildContext, going
// by its name and its build constraint.
func goBuilds(file string, src []byte) bool {
	ctx := goBuildContext
	ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil }
	ok, err := ctx.MatchFile("", path.Base(file))
	return err == nil && ok
}

// add records f's declarations. Build-constrained twins declare a name more
// than once; the first file added wins.
func (p *goPackage) add(f *goFile) {
	f.pkg = p
	p.files = append(p.files, f)
	put := func(d *goDecl) {
		if p.decls[d.name] == nil {
			p.decls[d.name] = d
		}
	}
	for _, decl := range f.syntax.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			fn := &goDecl{name: d.Name.Name, file: f, fn: d}
			if d.Recv == nil || len(d.Recv.List) == 0 {
				put(fn)
				continue
			}
			recv, _ := goReceiver(d)
			if p.methods[recv] == nil {
				p.methods[recv] = map[string]*goDecl{}
			}
			if p.methods[recv][fn.name] == nil {
				p.methods[recv][fn.name] = fn
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					put(&goDecl{name: s.Name.Name, file: f, typ: s})
				case *ast.ValueSpec:
					for i, name := range s.Names {
						put(&goDecl{name: name.Name, file: f, val: s, idx: i, cnst: d.Tok == token.CONST})
					}
				}
			}
		}
	}
}

// goReceiver returns a method's receiver type name and its type parameters.
func goReceiver(d *ast.FuncDecl) (name string, typeParams []ast.Expr) {
	expr := d.Recv.List[0].Type
	for {
		switch e := expr.(type) {
		case *ast.ParenExpr:
			expr = e.X
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr, typeParams = e.X, []ast.Expr{e.Index}
		case *ast.IndexListExpr:
			expr, typeParams = e.X, e.Indices
		case *ast.Ident:
			return e.Name, typeParams
		default:
			return "", nil
		}
	}
}

// packages returns the non-test packages declared in dir, by package name.
func (ps *goPackages) packages(dir string) map[string]*goPackage {
	pkgs, ok := ps.loaded[dir]
	if !ok {
		pkgs = ps.packagesIn(dir, false)
		ps.loaded[dir] = pkgs
	}
	return pkgs
}

// importable returns the package an import of dir denotes, or nil. When files
// excluded by build constraints put a second package clause in the directory
// (typically a "main" generator), the clause most files use wins.
func (ps *goPackages) importable(dir string) *goPackage {
	better := func(a, b *goPackage) bool {
		if (a.name == "main") != (b.name == "main") {
			return b.name == "main"
		}
		return len(a.files) > len(b.files)
	}
	pkgs := ps.packages(dir)
	var best *goPackage
	for _, name := range slices.Sorted(maps.Keys(pkgs)) {
		if p := pkgs[name]; best == nil || better(p, best) {
			best = p
		}
	}
	return best
}

// open parses one file in full and attaches the package scope it sees.
func (ps *goPackages) open(file string) *goFile {
	f := ps.parse(file, true)
	if f == nil {
		return nil
	}
	dir, name := goDirOf(file), f.syntax.Name.Name
	base := ps.packages(dir)[name]
	if !f.isTest() {
		f.pkg = base
		return f
	}
	f.pkg = ps.testPackages(dir)[name]
	return f
}

// testPackages returns the packages the test files of dir declare, by name.
func (ps *goPackages) testPackages(dir string) map[string]*goPackage {
	pkgs, ok := ps.overlays[dir]
	if !ok {
		pkgs = ps.packagesIn(dir, true)
		for name, p := range pkgs {
			p.base = ps.packages(dir)[name]
		}
		ps.overlays[dir] = pkgs
	}
	return pkgs
}

// testViewOf returns the package with in-package tests that the test file f is
// compiled with, or nil when there is none.
func (ps *goPackages) testViewOf(f *goFile) *goPackage {
	if !f.isTest() {
		return nil
	}
	return ps.testPackages(goDirOf(f.path))[strings.TrimSuffix(f.syntax.Name.Name, "_test")]
}

// goImportState classifies what a package qualifier denotes.
type goImportState uint8

const (
	goNotImported goImportState = iota
	goImportIndexed
	goImportOutside // stdlib, a module that is not indexed, or an ambiguous one
)

// importNamed resolves the package qualifier name as f's import block binds it.
func (ps *goPackages) importNamed(f *goFile, name string) (*goPackage, goImportState) {
	for _, imp := range f.imports {
		if imp.name != "" {
			if imp.name != name {
				continue
			}
			if p := ps.imported(f, imp.path); p != nil {
				return p, goImportIndexed
			}
			return nil, goImportOutside
		}
		// The local name of a plain import is its package clause, which the
		// path only suggests. Read it when the package is indexed.
		if p := ps.imported(f, imp.path); p != nil {
			if p.name == name {
				return p, goImportIndexed
			}
		} else if goDefaultImportName(imp.path) == name {
			return nil, goImportOutside
		}
	}
	return nil, goNotImported
}

// dotImports returns the indexed packages f dot-imports.
func (ps *goPackages) dotImports(f *goFile) []*goPackage {
	var out []*goPackage
	for _, imp := range f.imports {
		if imp.name == "." {
			if p := ps.imported(f, imp.path); p != nil {
				out = append(out, p)
			}
		}
	}
	return out
}

// imported returns the indexed package importPath denotes in f, or nil.
func (ps *goPackages) imported(f *goFile, importPath string) *goPackage {
	dir, ok, ambiguous := ps.modules.resolveImport(importPath, ps.modules.owner(goDirOf(f.path)))
	if len(ambiguous) > 0 {
		ps.ambiguous[ambiguous[0].path] = ambiguous
	}
	if !ok {
		return nil
	}
	p := ps.importable(dir)
	// An external test imports the package under test together with the
	// declarations its in-package test files add (export_test.go).
	if v := ps.testView; v != nil && v.base == p && v.dir == goDirOf(f.path) && f.isTest() {
		return v
	}
	return p
}

var goMajorSegment = regexp.MustCompile(`^v[0-9]+$`)
var gopkgInVersion = regexp.MustCompile(`\.v[0-9]+$`)

// goDefaultImportName guesses the package name of an import whose source is not
// indexed: the last path segment that is not a major-version suffix.
func goDefaultImportName(importPath string) string {
	name := path.Base(importPath)
	if goMajorSegment.MatchString(name) && strings.Contains(importPath, "/") {
		name = path.Base(path.Dir(importPath))
	}
	return gopkgInVersion.ReplaceAllString(name, "")
}

// GoDeclarationsHash identifies what the source src of file declares to other
// files. It changes unless an edit is confined to function bodies, comments and
// layout, none of which the resolution of another file reads.
func GoDeclarationsHash(file string, src []byte) string {
	h := sha256.New()
	fset := token.NewFileSet()
	syntax, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		// Recovery from an error in a body can swallow later declarations.
		h.Write(src)
		return hex.EncodeToString(h.Sum(nil))
	}
	var bodies []*ast.BlockStmt // in source order
	for _, decl := range syntax.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			bodies = append(bodies, fn.Body)
		}
	}
	_, _ = fmt.Fprintln(h, goBuilds(file, src))
	var s scanner.Scanner
	s.Init(fset.File(syntax.FileStart), src, nil, 0)
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			return hex.EncodeToString(h.Sum(nil))
		}
		for len(bodies) > 0 && pos >= bodies[0].Rbrace {
			bodies = bodies[1:]
		}
		if len(bodies) == 0 || pos <= bodies[0].Lbrace {
			_, _ = fmt.Fprintf(h, "%d %q\n", tok, lit)
		}
	}
}
