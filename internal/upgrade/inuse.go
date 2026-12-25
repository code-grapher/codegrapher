package upgrade

import (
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
}

// selected returns the version of the library that applies to m, a module of
// the repository at root: the one that go.mod requires, after the replace
// directives of a go.work and of go.mod.
func selected(root string, m across.Module, as string) inUse {
	dir := filepath.Join(root, filepath.FromSlash(m.Dir))
	out := inUse{Version: module.Version{Path: as}}
	require := func(f *gomod.File) {
		for _, r := range f.Requires {
			if r.Path == as && semver.Compare(r.Version, out.Version.Version) > 0 {
				out.Version.Version = r.Version
			}
		}
	}
	require(m.File)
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
		i := slices.IndexFunc(d.list, func(r gomod.Replace) bool { return r.OldPath == as && r.OldVersion == out.Version.Version })
		if i < 0 {
			i = slices.IndexFunc(d.list, func(r gomod.Replace) bool { return r.OldPath == as && r.OldVersion == "" })
		}
		if i < 0 {
			continue
		}
		if folder := d.list[i].Folder(d.dir); folder != "" {
			return inUse{Version: out.Version, folder: folder, by: d.file}
		}
		return inUse{Version: module.Version{Path: d.list[i].NewPath, Version: d.list[i].NewVersion}, by: d.file}
	}
	return out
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
