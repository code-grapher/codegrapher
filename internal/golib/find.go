package golib

import (
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// find returns the declarations of a name, and which type declares it: for a
// method or field, the one that a selector finds, which can be another type
// that receiver is a name for or embeds. why says what keeps the answer from
// being certain, or "". Only the library itself and Go's own packages are
// followed: which version of another module applies is not known for sure.
func (p *Package) find(receiver, name string) (decls []*Decl, from, why string) {
	if receiver == "" {
		return p.decls[name], "", p.Unread
	}
	type place struct {
		*Package
		name string
	}
	seen := map[place]int{} // the level, from 1
	level := []place{{p, receiver}}
	for depth := 1; len(level) > 0; depth++ {
		var deeper []place
		for i := 0; i < len(level); i++ { // aliases add to it
			at := level[i]
			predeclared := len(at.types[at.name]) == 0 && types.Universe.Lookup(at.name) != nil
			if first := seen[at]; first > 0 && first < depth || predeclared && at.name+"."+name != "error.Error" {
				continue
			}
			if seen[at] == depth {
				why = receiver + " embeds " + at.name + " more than once"
				continue
			}
			if own := at.decls[at.name+"."+name]; len(own) > 0 {
				if decls != nil {
					why = "several types that " + receiver + " embeds may provide it"
				}
				decls, from = own, at.version.relative(at.dir)+"."+at.name
				if i == 0 && at.Package == p && at.name == receiver {
					return decls, from, "" // nothing hides it
				}
				continue
			}
			switch {
			case at.Unread != "":
				why = at.Unread
			case len(at.types[at.name]) == 0 && depth == 1 && i == 0:
				return nil, "", "" // the type is gone
			case len(at.types[at.name]) == 0:
				why = "the declaration of " + at.name + " was not found"
			case len(at.types[at.name]) > 1:
				why = at.name + " is declared more than once"
			}
			seen[at] = depth
			for _, t := range at.types[at.name] {
				if t.through != "" {
					why = at.name + " is declared through " + t.through + ", which may provide it"
				}
				follow := func(ref typeRef) (place, bool) {
					q := at.imported(ref.path)
					switch {
					case ref.path == "?.":
						why = "may come from " + ref.name + ", which was not found"
					case q != nil && ref.clause != "" && !slices.Contains(q.Clauses, ref.clause):
						why = "the import of " + ref.clause + " was not found"
					case q == nil:
						why = "may come from " + Clean(ref.path) + "." + ref.name + " of another module"
					}
					return place{q, ref.name}, q != nil
				}
				if t.alias != nil {
					if next, ok := follow(*t.alias); ok {
						level = append(level, next)
					}
				}
				for _, ref := range t.embeds {
					if next, ok := follow(ref); ok {
						deeper = append(deeper, next)
					}
				}
			}
		}
		if why != "" {
			return nil, "", why
		}
		if decls != nil {
			return decls, from, ""
		}
		level = deeper
	}
	return nil, "", ""
}

// imported returns a package of the same version or of Go, nil for others.
func (p *Package) imported(importPath string) *Package {
	if importPath == "" {
		return p
	}
	if dir, ok := strings.CutPrefix(importPath, p.version.path()); ok && (dir == "" || dir[0] == '/') {
		return p.version.Package(strings.TrimPrefix(dir, "/"))
	}
	if v := standard(); v != nil && IsStandard(importPath) {
		return v.Package(importPath)
	}
	return nil
}

// relative tells the packages of a library, by their folder, from Go's.
func (v *Version) relative(dir string) string {
	if v.Module == Standard {
		return Standard + "/" + dir
	}
	return dir
}

// standard returns Go's own packages, nil when they are not on this machine.
var standard = sync.OnceValue(func() *Version {
	if dir := goRoot(); dir != "" {
		return Folder(filepath.Join(dir, "src"), Standard)
	}
	return nil
})
