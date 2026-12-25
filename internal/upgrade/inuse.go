package upgrade

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/specscore/codegrapher/gomod"
	"github.com/specscore/codegrapher/internal/across"
	"github.com/specscore/codegrapher/internal/golib"
)

// inUse is what the imports of a module lead to.
type inUse struct {
	module.Version
	folder string // instead of a version
	by     string // the file with the directive that decided, or ""
	// replaced is what the replace directive replaces, as the go command
	// writes it.
	replaced string
}

// selected returns the version of the library that applies to m, a module of
// the repository at root: the one that go.mod requires, after the replace
// directives of a go.work and of go.mod.
func (f *finder) selected(m across.Module, as string) inUse {
	dir := filepath.Join(f.root, filepath.FromSlash(m.Dir))
	out := inUse{Version: module.Version{Path: as}}
	require := func(f *gomod.File) {
		for _, r := range f.Requires {
			if r.Path == as && semver.Compare(r.Version, out.Version.Version) > 0 {
				out.Version.Version = r.Version
			}
		}
	}
	require(m.File)
	if v := f.graph(m)[as]; semver.Compare(v, out.Version.Version) > 0 {
		out.Version.Version = v
	}
	type directives struct {
		dir, file string
		list      []gomod.Replace
	}
	order := []directives{{dir, "go.mod", m.File.Replaces}}
	if work := workspace(dir); work != nil {
		var list []gomod.Replace
		for _, r := range work.file.Replace {
			list = append(list, gomod.Replace{OldPath: r.Old.Path, OldVersion: r.Old.Version, NewPath: r.New.Path, NewVersion: r.New.Version})
		}
		order = append([]directives{{work.dir, "go.work", list}}, order...)
		for _, used := range work.modules {
			if used.file.Module == as {
				return inUse{Version: module.Version{Path: as}, folder: used.dir, by: "go.work"}
			}
			require(used.file) // the highest one applies to all
		}
	}
	for _, d := range order {
		r, ok := replacing(d.list, out.Version)
		if !ok {
			continue
		}
		replaced := module.Version{Path: as, Version: r.OldVersion}.String()
		if folder := r.Folder(d.dir); folder != "" {
			return inUse{Version: out.Version, folder: folder, by: d.file, replaced: replaced}
		}
		return inUse{Version: module.Version{Path: r.NewPath, Version: r.NewVersion}, by: d.file, replaced: replaced}
	}
	return out
}

// graph returns the versions that Go selects for m's dependencies, by module
// path. It is nil when go.mod lists them all, as it does since Go 1.17; before,
// it left out most that only dependencies require.
func (f *finder) graph(m across.Module) map[string]string {
	if newerGo(cmp.Or(m.File.Go, "1.16"), "1.16.99") {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if g, ok := f.graphs[m.Dir]; ok {
		return g
	}
	g := map[string]string{}
	seen := map[module.Version]bool{}
	next := slices.Clone(m.File.Requires)
	for len(next) > 0 && len(seen) < 100_000 { // the files are untrusted
		req := next[len(next)-1]
		next = next[:len(next)-1]
		at := module.Version{Path: req.Path, Version: req.Version}
		if seen[at] || req.Path == m.Path {
			continue
		}
		seen[at] = true
		if semver.Compare(req.Version, g[req.Path]) > 0 {
			g[req.Path] = req.Version
		}
		var file *gomod.File
		if by, ok := replacing(m.File.Replaces, at); !ok {
			file = golib.CachedGoMod(f.cache, at)
		} else if folder := by.Folder(filepath.Join(f.root, filepath.FromSlash(m.Dir))); folder == "" {
			file = golib.CachedGoMod(f.cache, module.Version{Path: by.NewPath, Version: by.NewVersion})
		} else if v := golib.Folder(folder, at.Path); v != nil {
			file = v.GoMod
		}
		if file != nil {
			next = append(next, file.Requires...)
		}
	}
	f.graphs[m.Dir] = g
	return g
}

// replacing returns the directive that applies to a version.
func replacing(list []gomod.Replace, v module.Version) (gomod.Replace, bool) {
	for _, version := range []string{v.Version, ""} {
		if i := slices.IndexFunc(list, func(r gomod.Replace) bool { return r.OldPath == v.Path && r.OldVersion == version }); i >= 0 {
			return list[i], true
		}
	}
	return gomod.Replace{}, false
}

type work struct {
	dir     string
	file    *modfile.WorkFile
	modules []workModule
}

type workModule struct {
	dir  string
	file *gomod.File
}

// workspace returns the go.work that applies in the module folder dir, or nil:
// the one that GOWORK names, or else the nearest above, if it uses the module.
func workspace(dir string) *work {
	name := golib.Setting("GOWORK")
	if name == "off" {
		return nil
	}
	if name == "" {
		for at := dir; ; at = filepath.Dir(at) {
			if fi, err := os.Stat(filepath.Join(at, "go.work")); err == nil && fi.Mode().IsRegular() {
				name = filepath.Join(at, "go.work")
				break
			}
			if at == filepath.Dir(at) {
				return nil
			}
		}
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return nil
	}
	file, err := modfile.ParseWork(name, data, nil)
	if err != nil {
		return nil
	}
	out := &work{dir: filepath.Dir(name), file: file}
	applies := false
	for _, use := range file.Use {
		used := filepath.FromSlash(use.Path)
		if !filepath.IsAbs(used) {
			used = filepath.Join(out.dir, used)
		}
		applies = applies || used == dir
		if data, err := os.ReadFile(filepath.Join(used, "go.mod")); err == nil {
			if f, err := gomod.Parse("go.mod", data); err == nil {
				out.modules = append(out.modules, workModule{used, f})
			}
		}
	}
	if !applies {
		return nil
	}
	return out
}
