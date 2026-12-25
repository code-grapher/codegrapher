package gomod

import (
	"path"
	"path/filepath"
)

// ActiveReplaces returns the replace directives of f that change what its own
// imports denote, by the module path they replace. One for a specific version
// applies only when f requires that version, and then goes before a general one.
// One that merely selects another version of the same module changes nothing.
func (f *File) ActiveReplaces() map[string]Replace {
	out := f.replacesInForce()
	for p, r := range out {
		if r.NewPath == p {
			delete(out, p)
		}
	}
	return out
}

// ReplaceOf returns the directive of f in force for modulePath, also when it
// only selects another version.
func (f *File) ReplaceOf(modulePath string) (Replace, bool) {
	r, ok := f.replacesInForce()[modulePath]
	return r, ok
}

func (f *File) replacesInForce() map[string]Replace {
	required := map[string]string{}
	for _, r := range f.Requires {
		required[r.Path] = r.Version
	}
	out := map[string]Replace{}
	for _, r := range f.Replaces {
		specific := r.OldVersion != ""
		if specific && r.OldVersion != required[r.OldPath] {
			continue
		}
		if _, ok := out[r.OldPath]; !ok || specific {
			out[r.OldPath] = r
		}
	}
	return out
}

// Folder returns the folder that r names in the go.mod of the folder modDir, or
// "" when r names a module.
func (r Replace) Folder(modDir string) string {
	if r.NewVersion != "" {
		return ""
	}
	dir := filepath.FromSlash(r.NewPath)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(modDir, dir)
	}
	return filepath.Clean(dir)
}

// Importer is a module as the origin of an import.
type Importer[M any] struct {
	Module   M
	Path     string // its module path
	Replaces map[string]Replace
}

// Owners returns the modules that importPath can lead to, and the module path by
// which the importer knows them. The longest module path that is importPath or a
// parent of it decides: a module always imports itself, then its replace
// directives decide, then the modules that byPath finds. When a directive is in
// force but replacement finds nothing, the import leads nowhere.
func (from Importer[M]) Owners(importPath string, byPath func(modulePath string) []M, replacement func(Replace) []M) (owners []M, as string) {
	for as = importPath; as != "." && as != "/"; as = path.Dir(as) {
		if from.Path == as {
			return []M{from.Module}, as
		}
		if r, ok := from.Replaces[as]; ok {
			return replacement(r), as
		}
		if owners = byPath(as); len(owners) > 0 {
			return owners, as
		}
	}
	return nil, ""
}
