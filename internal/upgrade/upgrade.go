// Package upgrade reports what another version of a Go library means for the
// code that uses it: which used declarations are gone, changed or deprecated,
// and which could not be checked. It reads local sources only; see golib.
package upgrade

import (
	"cmp"
	"fmt"
	"go/version"
	"path"
	"slices"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/specscore/codegrapher/internal/across"
	"github.com/specscore/codegrapher/internal/golib"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/query"
	"github.com/specscore/codegrapher/store"
)

// Report answers "what would this version of the library break here?".
type Report struct {
	Library string   `json:"library"`
	Version string   `json:"version"`
	Modules []Module `json:"modules"` // one per go.mod that requires the library
}

// Module is the report for the code of one go.mod.
type Module struct {
	Module string `json:"module"`
	GoMod  string `json:"goMod"`
	// InUse is the version that applies now, and Other the one asked about.
	InUse *golib.Version `json:"inUse"`
	Other *golib.Version `json:"other"`

	// RequiresGo is the Go version that Other needs, if it is newer than the
	// one in this go.mod, which is Go.
	RequiresGo string `json:"requiresGo,omitempty"`
	Go         string `json:"go,omitempty"`
	// Replaced says which replace directive keeps go.mod from selecting Other.
	Replaced string `json:"replaced,omitempty"`

	Gone          Group     `json:"gone"`
	Changed       Group     `json:"changed"`
	Deprecated    Group     `json:"deprecated"`
	NoChangeFound int       `json:"noChangeFound"`
	Unchecked     Unchecked `json:"unchecked"`

	// Missing names a version that is not on this machine; then there are no
	// groups.
	Missing *Missing `json:"missing,omitempty"`
	// Skipped are clones of the library that could not give a version.
	Skipped []across.Skipped `json:"skipped"`
}

// Missing is a version that has to be fetched first.
type Missing struct {
	Module  string `json:"module"`
	Version string `json:"version"`
	Fix     string `json:"fix"`
}

// Group lists names with the same outcome. Of the totals, Tests counts the
// names that only tests use.
type Group struct {
	Names []Name `json:"names"`
	query.Totals
}

// Unchecked holds the names that could not be compared.
type Unchecked struct {
	// UsesAtLeast counts the uses. There can be more: the index does not know
	// where the type of every value comes from.
	UsesAtLeast int `json:"usesAtLeast"`
	Group
}

// Name is a name of the library, and what became of it.
type Name struct {
	// Symbol is package.Name or package.Type.Method; the package goes by its
	// path in the module, or by its name at the root.
	Symbol   string `json:"symbol"`
	Package  string `json:"package"`
	Receiver string `json:"receiver,omitempty"`
	Name     string `json:"name,omitempty"`
	Kind     string `json:"kind,omitempty"`

	Before          string `json:"before,omitempty"`
	After           string `json:"after,omitempty"`
	UnexportedOnly  bool   `json:"unexportedOnly,omitempty"`
	Deprecation     string `json:"deprecation,omitempty"`
	NewlyDeprecated bool   `json:"newlyDeprecated,omitempty"`
	Reason          string `json:"reason,omitempty"` // why it is unchecked

	Uses      []Use `json:"uses"`
	UsesTotal int   `json:"usesTotal"`
}

// Use is a function or other declaration that uses a name, with the line of its
// first use.
type Use struct {
	Name     string         `json:"name"`
	Kind     model.NodeKind `json:"kind"`
	FilePath string         `json:"filePath"`
	Line     int            `json:"line"`
}

// Limits bounds an answer; 0 shows everything.
type Limits struct{ Names, Uses int }

// ParseTarget splits <module>@<version>. The version must be a full one, since
// nothing is asked online.
func ParseTarget(target string) (modulePath, v string, err error) {
	modulePath, v, _ = strings.Cut(target, "@")
	if err := module.CheckPath(modulePath); err != nil {
		return "", "", fmt.Errorf("%q does not name a module that can be required: give <module>@<version>, such as example.com/lib@v1.2.3", target)
	}
	if semver.Canonical(v) != strings.TrimSuffix(v, "+incompatible") || !semver.IsValid(v) {
		return "", "", fmt.Errorf("%q does not name a version: give a full one, such as %s@v1.2.3 (codegrapher does not look online for the latest)", target, modulePath)
	}
	if module.CheckPathMajor(v, majorOf(modulePath)) != nil {
		if majorOf(modulePath) != "" || strings.HasSuffix(v, "+incompatible") {
			return "", "", fmt.Errorf("%s has no version %s: versions of another major version have another module path", modulePath, v)
		}
		v += "+incompatible"
	}
	return modulePath, v, nil
}

func majorOf(modulePath string) string {
	_, major, _ := module.SplitPathVersion(modulePath)
	return major
}

// New compares the version of a library that the repository at root uses with
// another one. stores are the open ones of the repository's index.
func New(root string, stores []*store.Store, modulePath, v string, limits Limits) (*Report, error) {
	if !hasDomain(modulePath) {
		return nil, fmt.Errorf("uses of %s are not recorded, because its path does not start with a domain name", modulePath)
	}
	mods, err := across.Uses(root, stores)
	if err != nil {
		return nil, err
	}
	r := &Report{Library: modulePath, Version: v, Modules: []Module{}}
	find := &finder{cache: golib.CacheDir(), root: root, known: map[module.Version]*golib.Version{}, skipped: map[module.Version][]across.Skipped{}}
	for _, m := range mods {
		as := requiredPath(m, modulePath)
		if as != "" {
			r.Modules = append(r.Modules, find.compare(m, as, modulePath, v, limits))
		}
	}
	if len(r.Modules) == 0 {
		return nil, fmt.Errorf("no go.mod in this repository requires %s, or another major version of it", modulePath)
	}
	return r, nil
}

// hasDomain reports whether the first element of a path has a dot. The index
// takes imports without one for the standard library's.
func hasDomain(p string) bool {
	first, _, _ := strings.Cut(p, "/")
	return strings.Contains(first, ".")
}

// requiredPath returns the module path by which m requires the library: the one
// asked about, or that of its newest other major version. An indirect
// requirement counts only when code uses it.
func requiredPath(m across.Module, modulePath string) string {
	best := ""
	for _, req := range m.File.Requires {
		if !golib.SameLibrary(req.Path, modulePath) ||
			req.Indirect && !slices.ContainsFunc(m.Uses, func(u across.Use) bool { return u.Module == req.Path }) {
			continue
		}
		if req.Path == modulePath {
			return modulePath
		}
		if best == "" || semver.Compare(majorVersion(req.Path), majorVersion(best)) > 0 {
			best = req.Path
		}
	}
	return best
}

func majorVersion(modulePath string) string {
	return cmp.Or(strings.TrimLeft(majorOf(modulePath), "/."), "v1")
}

// finder finds versions of libraries on this machine, each once.
type finder struct {
	cache   string
	root    string
	clones  []golib.Clone
	looked  bool // for clones
	known   map[module.Version]*golib.Version
	skipped map[module.Version][]across.Skipped
}

// version looks for a version in the module cache, and then in the clones.
func (f *finder) version(want module.Version) *golib.Version {
	if v, ok := f.known[want]; ok {
		return v
	}
	v := golib.Cached(f.cache, want.Path, want.Version)
	if v == nil {
		if !f.looked {
			f.clones, f.looked = across.Clones(f.root), true
		}
		for _, c := range f.clones {
			if !c.Holds(want.Path) {
				continue
			}
			var err error
			if v, err = c.Version(want.Path, want.Version); err == nil {
				break
			}
			f.skipped[want] = append(f.skipped[want], across.Skipped{Path: c.Root, Reason: err.Error(),
				Fix: "git -C " + across.ShellQuote(c.Root) + " fetch --tags"})
		}
	}
	f.known[want] = v
	return v
}

func (f *finder) compare(m across.Module, as, modulePath, v string, limits Limits) Module {
	out := Module{Module: m.Path, GoMod: path.Join(m.Dir, "go.mod"), Go: m.File.Go, Skipped: []across.Skipped{}}
	for _, g := range []*Group{&out.Gone, &out.Changed, &out.Deprecated, &out.Unchecked.Group} {
		g.Names = []Name{}
	}
	get := func(want module.Version) *golib.Version {
		found := f.version(want)
		out.Skipped = append(out.Skipped, f.skipped[want]...)
		if found == nil && out.Missing == nil {
			out.Missing = &Missing{want.Path, want.Version, "go mod download " + want.String()}
		}
		return cmp.Or(found, &golib.Version{Module: want.Path, Version: want.Version})
	}
	inUse := selected(f.root, m, as)
	if inUse.folder == "" {
		out.InUse = get(inUse.Version)
	} else if out.InUse = golib.Folder(inUse.folder, as); out.InUse == nil {
		out.InUse = &golib.Version{Module: as, From: golib.FromFolder, Path: inUse.folder}
		out.Missing = &Missing{Module: as, Fix: "restore the folder " + across.ShellQuote(inUse.folder) + ", which " + inUse.by + " names"}
	}
	if inUse.by != "" && as == modulePath {
		out.Replaced = inUse.by
	}
	out.Other = get(module.Version{Path: modulePath, Version: v})
	if mod := out.Other.GoMod; mod != nil && mod.Go != "" && newerGo(mod.Go, cmp.Or(m.File.Go, "1.16")) {
		out.RequiresGo = mod.Go
	}
	if out.Missing == nil {
		out.group(m, as, limits)
	}
	return out
}

func newerGo(a, b string) bool { return version.Compare("go"+a, "go"+b) > 0 }

// Reasons for uses that the index does not spell out.
const (
	reasonReceiver = "the calling file does not state the receiver type"
	reasonFields   = "uses of its fields are not compared"
	reasonUnstated = "uses of fields of types that the file does not state"
	reasonDot      = "imported with a dot; which names are used is not recorded"
)

// group compares every used name of the library.
func (out *Module) group(m across.Module, as string, limits Limits) {
	type key struct{ dir, receiver, name, reason string }
	uses := map[key][]across.Use{}
	named := map[string]bool{} // packages with a use of a name
	imports := map[string][]across.Use{}
	for _, u := range m.Uses {
		if u.Module != as {
			continue
		}
		dir := strings.TrimPrefix(strings.TrimPrefix(u.Package, as), "/")
		k := key{dir: dir, receiver: u.Receiver, name: u.Name}
		switch {
		case u.Kind == model.EdgeImports && u.Name == ".":
			k.name, k.reason = "", reasonDot
		case u.Kind == model.EdgeImports:
			imports[dir] = append(imports[dir], u)
			continue
		// The file has other imports that could go by the same name.
		case u.PackageName != "" && !goesBy(out.InUse.Package(dir), u.PackageName):
			continue
		case u.Kind == model.EdgeFields && u.Name == model.UnknownReceiver:
			k.name, k.reason = "", reasonUnstated
		case u.Kind == model.EdgeFields:
			k.reason = reasonFields
		case u.Receiver == model.UnknownReceiver:
			k.reason = reasonReceiver
		}
		named[dir] = true
		uses[k] = append(uses[k], u)
	}
	// A package can be imported for its side effects only.
	for dir, list := range imports {
		if why := out.Other.Package(dir).Missing; why != "" && !named[dir] {
			uses[key{dir: dir, reason: why}] = list
		}
	}

	groups := map[string][]Name{}
	for k, list := range uses {
		before := out.InUse.Package(k.dir)
		n := Name{Package: path.Join(as, k.dir), Receiver: k.receiver, Name: k.name}
		n.Symbol = symbolName(k.dir, as, before, k.receiver, k.name)
		verdict := golib.Verdict{Outcome: golib.Unchecked, Reason: k.reason}
		if k.reason == "" {
			verdict = golib.Compare(before, out.Other.Package(k.dir), k.receiver, k.name, 0)
		}
		if verdict.Outcome == golib.Same {
			out.NoChangeFound++
			continue
		}
		n.Kind, n.Before, n.After, n.UnexportedOnly = verdict.Kind, verdict.Before, verdict.After, verdict.UnexportedOnly
		n.Deprecation, n.NewlyDeprecated, n.Reason = verdict.Deprecated, verdict.New, verdict.Reason
		n.setUses(list)
		if verdict.Outcome == golib.Unchecked {
			out.Unchecked.UsesAtLeast += n.UsesTotal
		}
		groups[verdict.Outcome] = append(groups[verdict.Outcome], n)
	}
	out.Gone = newGroup(groups[golib.Gone], limits)
	out.Changed = newGroup(groups[golib.Changed], limits)
	out.Deprecated = newGroup(groups[golib.Deprecated], limits)
	out.Unchecked.Group = newGroup(groups[golib.Unchecked], limits)
}

func goesBy(p *golib.Package, name string) bool {
	return len(p.Clauses) == 0 || slices.Contains(p.Clauses, name)
}

func symbolName(dir, modulePath string, p *golib.Package, receiver, name string) string {
	prefix := dir
	if prefix == "" {
		prefix = path.Base(modulePath)
		if len(p.Clauses) > 0 && golib.Printable(p.Clauses[0]) {
			prefix = p.Clauses[0]
		}
	}
	for _, part := range []string{receiver, name} {
		if part != "" {
			prefix += "." + part
		}
	}
	return prefix
}

// setUses stores the uses, one per declaration: production code first, then by
// position.
func (n *Name) setUses(list []across.Use) {
	first := map[query.SymbolRef]int{}
	for _, u := range list {
		user := query.SymbolRef{Name: u.Node.Name, Kind: u.Node.Kind, FilePath: u.Node.FilePath, StartLine: u.Node.StartLine}
		if line, ok := first[user]; !ok || u.Line < line {
			first[user] = u.Line
		}
	}
	refs := make([]query.SymbolRef, 0, len(first))
	for user, line := range first {
		user.StartLine = line
		refs = append(refs, user)
	}
	refs, totals := query.Bound(refs, 0)
	n.UsesTotal = totals.Total
	for _, r := range refs {
		n.Uses = append(n.Uses, Use{r.Name, r.Kind, r.FilePath, r.StartLine})
	}
}

// inTests reports whether only tests use the name; production uses come first.
func (n *Name) inTests() bool {
	return len(n.Uses) > 0 && query.IsTestCode(n.Uses[0].FilePath)
}

func newGroup(names []Name, limits Limits) Group {
	g := Group{Names: names}
	if names == nil {
		g.Names = []Name{}
	}
	g.Total = len(names)
	for i := range names {
		if names[i].inTests() {
			g.Tests++
		}
	}
	slices.SortFunc(g.Names, func(a, b Name) int {
		if a.inTests() != b.inTests() {
			if a.inTests() {
				return 1
			}
			return -1
		}
		return cmp.Or(strings.Compare(a.Package, b.Package), strings.Compare(a.Symbol, b.Symbol), strings.Compare(a.Reason, b.Reason))
	})
	if limits.Names > 0 && len(g.Names) > limits.Names {
		g.Names, g.Truncated = g.Names[:limits.Names], true
	}
	for i := range g.Names {
		if n := &g.Names[i]; limits.Uses > 0 && len(n.Uses) > limits.Uses {
			n.Uses = n.Uses[:limits.Uses]
		}
	}
	return g
}
