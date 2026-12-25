// Package upgrade reports what another version of a Go library means for the
// code that uses it: which used declarations are gone, changed or deprecated,
// and which could not be checked. It reads local sources only; see golib.
package upgrade

import (
	"cmp"
	"fmt"
	"go/version"
	"maps"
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
	Modules []Module `json:"modules"`
	// Others are the newer major versions that the code uses next to the
	// library. The upgrade leaves them alone, so nothing is said about them.
	Others []OtherMajor `json:"otherMajors,omitempty"`
	// StaleFiles counts the Go files that were added, changed or removed since
	// the index was built. Uses in them may be missing.
	StaleFiles int `json:"staleFiles"`
	// Unread says why the sources could not be read, if that took too much time
	// or memory. Then nothing was compared: all uses are unchecked.
	Unread string `json:"unread,omitempty"`
}

// OtherMajor is a major version that is not part of the report.
type OtherMajor struct {
	GoMod  string `json:"goMod"`
	Module string `json:"module"`
	Uses   int    `json:"usesAtLeast"`
}

// Module is the report for the code of one go.mod. If that requires several
// major versions of the library, each has a report of its own.
type Module struct {
	Module string `json:"module"`
	GoMod  string `json:"goMod"`
	// Requires is the path by which GoMod requires the library.
	Requires string `json:"requires"`
	// InUse is the version that applies now, and Other the one asked about.
	InUse *golib.Version `json:"inUse"`
	Other *golib.Version `json:"other"`

	// RequiresGo is the Go version that Other needs, if it is newer than the
	// one in this go.mod, which is Go.
	RequiresGo string `json:"requiresGo,omitempty"`
	Go         string `json:"go,omitempty"`
	// Replaced names the file with a replace directive that applies to the
	// version asked about. Then Other is the replacement, which Go would use.
	Replaced string `json:"replaced,omitempty"`

	// ChangeImports says that the code must first import Other by its own path.
	ChangeImports bool `json:"changeImports,omitempty"`
	// Prove is the command that proves the upgrade, to run in the folder of
	// GoMod.
	Prove string `json:"prove"`
	// ProveNote says what Prove does not test, because of a replace directive.
	ProveNote string `json:"proveNote,omitempty"`

	// Missing names a version that is not on this machine. Then nothing was
	// compared, and there is no Result.
	Missing *Missing `json:"missing,omitempty"`
	*Result
	// Skipped are clones of the library that could not give a version.
	Skipped []across.Skipped `json:"skipped"`
}

// Result is the outcome of a comparison.
type Result struct {
	Gone          Group     `json:"gone"`
	Changed       Group     `json:"changed"`
	Deprecated    Group     `json:"deprecated"`
	NoChangeFound int       `json:"noChangeFound"`
	Unchecked     Unchecked `json:"unchecked"`

	// Unavailable are modules that this code imports, but that are not on this
	// machine: uses that lead through their types may be missing.
	Unavailable []Missing `json:"unavailable"`
	// OtherFiles counts those that a build on this machine leaves out. The types
	// in them are not known, so uses of methods and fields may be missing.
	OtherFiles int `json:"otherFiles"`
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
	UsesAtLeast int      `json:"usesAtLeast"`
	Reasons     []Reason `json:"reasons"`
	Group
}

// Reason is why names could not be compared, with the totals. Those of missing
// names come first.
type Reason struct {
	Reason  string `json:"reason"`
	Missing bool   `json:"missing,omitempty"`
	Names   int    `json:"names"`
	Uses    int    `json:"usesAtLeast"`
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
	// Missing says that an unchecked name is not declared in the other version.
	Missing bool `json:"missing,omitempty"`
	// ChangedFields are the fields that differ, if uses of any are unchecked.
	ChangedFields []string `json:"changedFields,omitempty"`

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
type Limits struct{ Names, Unchecked, Uses int }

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
	q := question{Root: root, Library: modulePath, Version: v, Limits: limits}
	for _, m := range mods {
		if len(requiredPaths(m, modulePath)) > 0 {
			q.Mods = append(q.Mods, builtOnly(m))
		}
	}
	if len(q.Mods) == 0 {
		return nil, fmt.Errorf("no go.mod in this repository requires %s, or another major version of it", modulePath)
	}
	return q.ask(), nil
}

// question is what a report answers.
type question struct {
	Root             string
	Mods             []across.Module
	Library, Version string
	Limits           Limits
}

// answer makes the report. unread says why the sources cannot be read, or "".
func (q *question) answer(unread string) *Report {
	r := &Report{Library: q.Library, Version: q.Version, Modules: []Module{}, Unread: unread}
	find := newFinder(q.Root)
	for _, m := range q.Mods {
		if unread != "" {
			find.graphs[m.Dir] = nil
		}
		for _, as := range requiredPaths(m, q.Library) {
			r.Modules = append(r.Modules, find.compare(m, as, q.Library, q.Version, q.Limits, unread))
		}
		r.Others = append(r.Others, otherMajors(m, q.Library, r.Modules)...)
	}
	return r
}

// builtOnly leaves out what the go command ignores: test data and the like.
func builtOnly(m across.Module) across.Module {
	ignored := func(file string) bool {
		dir := path.Dir(strings.TrimPrefix("/"+file, "/"+m.Dir))
		for part := range strings.SplitSeq(dir, "/") {
			if part == "testdata" || part == "vendor" || part != "" && part != "." && (part[0] == '_' || part[0] == '.') {
				return true
			}
		}
		return false
	}
	m.Uses = slices.DeleteFunc(slices.Clone(m.Uses), func(u across.Use) bool { return ignored(u.Node.FilePath) })
	m.Files = maps.Clone(m.Files)
	maps.DeleteFunc(m.Files, func(file, _ string) bool { return ignored(file) })
	return m
}

// hasDomain reports whether the first element of a path has a dot. The index
// takes imports without one for the standard library's.
func hasDomain(p string) bool {
	first, _, _ := strings.Cut(p, "/")
	return strings.Contains(first, ".")
}

// requiredPaths returns the module paths by which m requires the library: the
// one asked about, and those of older major versions that code uses, which the
// upgrade would replace. If there are neither, it is the newest other one.
func requiredPaths(m across.Module, modulePath string) []string {
	var out []string
	other := ""
	for _, req := range m.File.Requires {
		if !golib.SameLibrary(req.Path, modulePath) || slices.Contains(out, req.Path) {
			continue
		}
		used := slices.ContainsFunc(m.Uses, func(u across.Use) bool { return u.Module == req.Path })
		older := semver.Compare(majorVersion(req.Path), majorVersion(modulePath)) < 0
		switch {
		case !used && req.Indirect:
		case req.Path == modulePath, used && older:
			out = append(out, req.Path)
		case other == "" || semver.Compare(majorVersion(req.Path), majorVersion(other)) > 0:
			other = req.Path
		}
	}
	if len(out) == 0 && other != "" {
		out = append(out, other)
	}
	slices.SortFunc(out, func(a, b string) int { return semver.Compare(majorVersion(b), majorVersion(a)) })
	return out
}

// otherMajors returns the major versions that m uses, but no report covers.
func otherMajors(m across.Module, modulePath string, covered []Module) []OtherMajor {
	var out []OtherMajor
	goMod := path.Join(m.Dir, "go.mod")
	for _, u := range m.Uses {
		if u.Kind == model.EdgeImports || !golib.SameLibrary(u.Module, modulePath) ||
			slices.ContainsFunc(covered, func(c Module) bool { return c.GoMod == goMod && c.Requires == u.Module }) {
			continue
		}
		i := slices.IndexFunc(out, func(o OtherMajor) bool { return o.Module == u.Module })
		if i < 0 {
			i = len(out)
			out = append(out, OtherMajor{GoMod: goMod, Module: u.Module})
		}
		out[i].Uses++
	}
	return out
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
	graphs  map[string]map[string]string // see graph
}

func newFinder(root string) *finder {
	return &finder{cache: golib.CacheDir(), root: root, known: map[module.Version]*golib.Version{},
		skipped: map[module.Version][]across.Skipped{}, graphs: map[string]map[string]string{}}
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

func (f *finder) compare(m across.Module, as, modulePath, v string, limits Limits, unread string) Module {
	out := Module{Module: m.Path, GoMod: path.Join(m.Dir, "go.mod"), Requires: as, Go: m.File.Go, Skipped: []across.Skipped{}}
	get := func(want module.Version) *golib.Version {
		if unread != "" {
			return golib.NotRead(want)
		}
		found := f.version(want)
		out.Skipped = append(out.Skipped, f.skipped[want]...)
		if found == nil && out.Missing == nil {
			out.Missing = &Missing{want.Path, want.Version, "go mod download " + want.String()}
		}
		return cmp.Or(found, &golib.Version{Module: want.Path, Version: want.Version})
	}
	open := func(it inUse, as string) *golib.Version {
		if it.folder == "" || unread != "" {
			return get(it.Version)
		}
		found := golib.Folder(it.folder, as)
		if found == nil {
			found = &golib.Version{Module: as, From: golib.FromFolder, Path: it.folder}
			out.Missing = cmp.Or(out.Missing, &Missing{Module: as, Fix: "restore the folder " + across.ShellQuote(it.folder) + ", which " + it.by + " names"})
		}
		return found
	}
	out.InUse = open(f.selected(m, as), as)
	to := module.Version{Path: modulePath, Version: v}
	upgraded, alone := f.upgraded(m, to)
	out.Other, out.Replaced = open(upgraded, modulePath), upgraded.by
	out.ChangeImports = as != modulePath
	env := ""
	if alone {
		env = "GOWORK=off "
	}
	out.Prove = fmt.Sprintf("%sgo get %s && %sgo build ./... && %sgo test ./...", env, to, env, env)
	if upgraded.folder != "" || upgraded.Version != to {
		out.ProveNote = fmt.Sprintf("This builds and tests the replacement that %s names, not the published %s", upgraded.by, v)
	}
	if mod := out.Other.GoMod; mod != nil && mod.Go != "" && newerGo(mod.Go, cmp.Or(m.File.Go, "1.16")) {
		out.RequiresGo = mod.Go
	}
	if out.Missing == nil {
		found := &memberFinder{unread: unread, uses: slices.DeleteFunc(slices.Clone(m.Uses), func(u across.Use) bool { return u.Module != as })}
		if unread == "" {
			found = f.members(m, as, out.InUse)
		}
		out.Result = &Result{Unavailable: []Missing{}, OtherFiles: found.others}
		for v := range found.missing {
			fix := "go mod download " + v.String()
			switch {
			case v.Path == golib.Standard:
				fix = "install Go, or set GOROOT"
			case v.Version == "": // a package that no known go.mod provides
				fix = "go mod download"
			}
			out.Unavailable = append(out.Unavailable, Missing{v.Path, v.Version, fix})
		}
		slices.SortFunc(out.Unavailable, func(a, b Missing) int {
			return cmp.Or(strings.Compare(a.Module, b.Module), semver.Compare(a.Version, b.Version))
		})
		out.group(found, as, limits)
	}
	return out
}

func newerGo(a, b string) bool { return version.Compare("go"+a, "go"+b) > 0 }

// Reasons for uses that the index does not spell out.
const (
	reasonReceiver = "the calling file does not state the receiver type"
	reasonUnstated = "uses of fields of types that the file does not state"
	reasonOpen     = "the type of the value is not known, so it can be another library's"
	reasonValue    = "missing, but the value may have another type now"
	reasonDot      = "imported with a dot; which names are used is not recorded"
)

// group compares every used name of the library.
func (out *Module) group(found *memberFinder, as string, limits Limits) {
	type key struct {
		dir, receiver, name, reason string
		fields                      bool // of the type name, not told which
	}
	uses := map[key][]across.Use{}
	named := map[string]bool{} // packages with a use of a name
	imports, unnamed := map[string][]across.Use{}, map[string][]across.Use{}
	for _, u := range found.uses {
		dir := strings.TrimPrefix(strings.TrimPrefix(u.Package, as), "/")
		k := key{dir: dir, receiver: u.Receiver, name: u.Name}
		switch {
		case u.Kind == model.EdgeImports && u.Name == ".":
			k.name, k.reason = "", reasonDot
		case u.Kind == model.EdgeImports && u.Name == "":
			unnamed[dir] = append(unnamed[dir], u)
			imports[dir] = append(imports[dir], u)
			continue
		case u.Kind == model.EdgeImports:
			imports[dir] = append(imports[dir], u)
			continue
		// The file has other imports that could go by the same name.
		case u.PackageName != "" && !goesBy(out.InUse.Package(dir), u.PackageName):
			continue
		case u.Kind == kindOpen:
			k.receiver, k.reason = model.UnknownReceiver, reasonOpen
		case u.Kind == model.EdgeFields && u.Name == model.UnknownReceiver:
			k.name, k.reason = "", reasonUnstated
		case u.Kind == model.EdgeFields:
			k.fields = u.Receiver == ""
		case u.Receiver == model.UnknownReceiver:
			k.reason = reasonReceiver
		}
		if found.unread != "" {
			k = key{dir: dir, receiver: k.receiver, name: k.name, reason: found.unread}
		}
		named[dir] = true
		uses[k] = append(uses[k], u)
	}
	// A package can be imported for its side effects only.
	for dir, list := range imports {
		if why := out.Other.Package(dir).Missing; why != "" && !named[dir] && found.unread == "" {
			uses[key{dir: dir, reason: why}] = list
		}
	}

	groups := map[string][]Name{}
	for dir, list := range unnamed {
		before, after := out.InUse.Package(dir), out.Other.Package(dir)
		if was, now, ok := golib.CompareClause(before, after); ok {
			n := Name{Package: path.Join(as, dir), Symbol: symbolName(dir, as, before, "", ""), Kind: "package", Before: "package " + was, After: "package " + now}
			n.setUses(list)
			groups[golib.Changed] = append(groups[golib.Changed], n)
		}
	}
	for k, list := range uses {
		before := out.InUse.Package(k.dir)
		n := Name{Package: path.Join(as, k.dir), Receiver: k.receiver, Name: k.name}
		n.Symbol = symbolName(k.dir, as, before, k.receiver, k.name)
		where := found.platforms(list)
		verdict := golib.Verdict{Outcome: golib.Unchecked, Reason: k.reason}
		if k.fields {
			verdict, n.ChangedFields = golib.CompareFields(before, out.Other.Package(k.dir), k.name, where)
		} else if k.reason == "" {
			verdict = golib.Compare(before, out.Other.Package(k.dir), k.receiver, k.name, where)
		}
		if verdict.Outcome == golib.Gone && k.receiver != "" {
			rest := slices.DeleteFunc(slices.Clone(list), func(u across.Use) bool { return u.Kind == kindStated })
			list = slices.DeleteFunc(slices.Clone(list), func(u across.Use) bool { return u.Kind != kindStated })
			if len(rest) > 0 {
				unsure := n
				unsure.Reason, unsure.Missing = reasonValue, true
				unsure.setUses(rest)
				out.Unchecked.UsesAtLeast += unsure.UsesTotal
				groups[golib.Unchecked] = append(groups[golib.Unchecked], unsure)
			}
			if len(list) == 0 {
				continue
			}
		}
		if verdict.Outcome == golib.Same {
			if !k.fields { // the type counts already
				out.NoChangeFound++
			}
			continue
		}
		n.Kind, n.Before, n.After, n.UnexportedOnly = verdict.Kind, verdict.Before, verdict.After, verdict.UnexportedOnly
		n.Deprecation, n.NewlyDeprecated, n.Reason = verdict.Deprecated, verdict.New, verdict.Reason
		n.Missing = verdict.Missing || k.reason != "" && k.reason == out.Other.Package(k.dir).Missing
		n.setUses(list)
		if verdict.Outcome == golib.Unchecked {
			out.Unchecked.UsesAtLeast += n.UsesTotal
		}
		groups[verdict.Outcome] = append(groups[verdict.Outcome], n)
	}
	out.Unchecked.Reasons = []Reason{}
	reasons := map[string]*Reason{}
	for _, n := range groups[golib.Unchecked] {
		if reasons[n.Reason] == nil {
			reasons[n.Reason] = &Reason{Reason: n.Reason}
		}
		reasons[n.Reason].Missing = reasons[n.Reason].Missing || n.Missing
		reasons[n.Reason].Names++
		reasons[n.Reason].Uses += n.UsesTotal
	}
	for _, r := range reasons {
		out.Unchecked.Reasons = append(out.Unchecked.Reasons, *r)
	}
	slices.SortFunc(out.Unchecked.Reasons, func(a, b Reason) int {
		return cmp.Or(missingFirst(a.Missing, b.Missing), cmp.Compare(b.Uses, a.Uses), strings.Compare(a.Reason, b.Reason))
	})
	out.Gone = newGroup(groups[golib.Gone], limits)
	out.Changed = newGroup(groups[golib.Changed], limits)
	out.Deprecated = newGroup(groups[golib.Deprecated], limits)
	out.Unchecked.Group = newGroup(groups[golib.Unchecked], Limits{Names: limits.Unchecked, Uses: limits.Uses})
}

func missingFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}

func goesBy(p *golib.Package, name string) bool {
	return len(p.Clauses) == 0 || p.Unread != "" || slices.Contains(p.Clauses, name)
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
		if c := missingFirst(a.Missing, b.Missing); c != 0 {
			return c
		}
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
