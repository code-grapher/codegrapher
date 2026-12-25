package golib

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// Checker finds out what names mean with Go's type checker, from sources only.
// It goes on after errors: what depends on a package that is not on this
// machine stays without a type, and everything else gets the right one.
// Bodies of functions are checked only in the packages given to Check.
type Checker struct {
	// Find returns the version that holds a package, and the slash path of its
	// folder; nil when it is not on this machine.
	Find func(importPath string) (v *Version, dir string)
	Fset *token.FileSet

	std      *Version // Go's own packages, nil when they are not here
	mu       sync.Mutex
	packages map[string]*types.Package // nil while one is being checked
	sources  map[string][]Source
}

// Source is a Go file.
type Source struct {
	Name string // slash path below the module's root
	Data []byte
	File *ast.File
}

// NewChecker returns a checker for the packages that find knows.
func NewChecker(find func(string) (*Version, string)) *Checker {
	c := &Checker{Find: find, Fset: token.NewFileSet(), packages: map[string]*types.Package{}, sources: map[string][]Source{}}
	if dir := goRoot(); dir != "" {
		c.std = Folder(filepath.Join(dir, "src"), Standard)
	}
	return c
}

// Standard stands for the packages that come with Go.
const Standard = "std"

// HasStandard reports whether Go's own packages were found.
func (c *Checker) HasStandard() bool { return c.std != nil }

// goRoot returns the folder of the Go installation, found without running it.
func goRoot() string {
	candidates := []string{Setting("GOROOT"), build.Default.GOROOT}
	if p, err := exec.LookPath("go"); err == nil {
		if p, err = filepath.EvalSymlinks(p); err == nil {
			candidates = append(candidates, filepath.Dir(filepath.Dir(p)))
		}
	}
	for _, dir := range candidates {
		if dir == "" {
			continue
		}
		if fi, err := os.Stat(filepath.Join(dir, "src", "builtin")); err == nil && fi.IsDir() {
			return dir
		}
	}
	return ""
}

// IsStandard reports whether a package comes with Go.
func IsStandard(importPath string) bool {
	first, _, _ := strings.Cut(importPath, "/")
	return !strings.Contains(first, ".")
}

var errMissing = errors.New("not on this machine")

// Import returns a package without the bodies of its functions.
func (c *Checker) Import(importPath string) (*types.Package, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.load(importPath)
}

// load is Import for the holder of the lock.
func (c *Checker) load(importPath string) (*types.Package, error) {
	if importPath == "unsafe" {
		return types.Unsafe, nil
	}
	if p, ok := c.packages[importPath]; ok {
		if p == nil {
			return nil, fmt.Errorf("%s: %w", importPath, errMissing)
		}
		return p, nil
	}
	c.packages[importPath] = nil // also for an import cycle
	files := c.Sources(importPath)
	if len(files) == 0 {
		return nil, fmt.Errorf("%s: %w", importPath, errMissing)
	}
	c.packages[importPath] = c.check(importPath, files, true, nil, importer(func(p string) (*types.Package, error) {
		if IsStandard(importPath) && !IsStandard(p) { // Go has its own copy
			p = "vendor/" + p
		}
		return c.load(p)
	}))
	return c.packages[importPath], nil
}

type importer func(string) (*types.Package, error)

func (f importer) Import(importPath string) (*types.Package, error) { return f(importPath) }

// Check checks files as the package importPath, bodies included. It can run in
// parallel with others.
func (c *Checker) Check(importPath string, files []Source, info *types.Info) *types.Package {
	return c.check(importPath, files, false, info, c)
}

func (c *Checker) check(importPath string, files []Source, signatures bool, info *types.Info, imports types.Importer) (p *types.Package) {
	syntax := make([]*ast.File, len(files))
	for i, f := range files {
		syntax[i] = f.File
	}
	// The input is untrusted: one that the checker cannot stand has no types.
	defer func() {
		if recover() != nil {
			p = types.NewPackage(importPath, path.Base(importPath))
		}
	}()
	config := types.Config{Importer: imports, IgnoreFuncBodies: signatures, FakeImportC: true, DisableUnusedImportCheck: true,
		Error: func(error) {}, Sizes: types.SizesFor("gc", runtime.GOARCH)}
	p, _ = config.Check(importPath, c.Fset, syntax, info)
	return p
}

// Sources returns the files of a package that a build on this machine uses,
// tests aside.
func (c *Checker) Sources(importPath string) []Source {
	if v, ok := c.sources[importPath]; ok {
		return v
	}
	var files []Source
	if IsStandard(importPath) {
		if c.std != nil {
			files, _ = c.std.Sources(c.Fset, importPath, false)
		}
	} else if v, dir := c.Find(importPath); v != nil {
		files, _ = v.Sources(c.Fset, dir, false)
	}
	c.sources[importPath] = files
	return files
}

// Sources returns the files in a folder that a build on this machine uses, and
// the others without their syntax.
func (v *Version) Sources(fset *token.FileSet, dir string, tests bool) (used, others []Source) {
	names, foreign := v.goFiles(dir, tests)
	if foreign != "" || len(names) == 0 {
		return nil, nil
	}
	data := v.tree.read(names)
	context := build.Default
	out := make([]Source, len(names))
	inParallel(len(names), func(i int) {
		if data[i] == nil {
			return
		}
		ctx := context
		ctx.JoinPath = path.Join
		ctx.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(string(data[i]))), nil }
		if ok, err := ctx.MatchFile(path.Dir(names[i]), path.Base(names[i])); err != nil || !ok {
			out[i] = Source{names[i], data[i], nil}
			return
		}
		f, _ := parser.ParseFile(fset, names[i], data[i], parser.SkipObjectResolution)
		out[i] = Source{names[i], data[i], f}
	})
	for _, s := range out {
		if s.File != nil && s.File.Name != nil && s.File.Name.Name != "" {
			used = append(used, s)
		} else if s.Data != nil {
			others = append(others, s)
		}
	}
	return used, others
}

func inParallel(n int, do func(int)) {
	var wg sync.WaitGroup
	limit := make(chan struct{}, runtime.GOMAXPROCS(0))
	for i := range n {
		limit <- struct{}{}
		wg.Go(func() { do(i); <-limit })
	}
	wg.Wait()
}
