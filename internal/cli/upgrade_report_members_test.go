package cli

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/internal/upgrade"
)

// libraryPair puts two versions of the library in a new module cache.
func libraryPair(t *testing.T, before, after string) string {
	t.Helper()
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": before})
	inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": after})
	return cache
}

func reasonOf(t *testing.T, m upgrade.Module, symbol, reason string) {
	t.Helper()
	if n := nameIn(t, m.Unchecked.Group, symbol); !strings.Contains(n.Reason, reason) {
		t.Errorf("reason for %s = %q, want %q", symbol, n.Reason, reason)
	}
}

const libImport = "import \"example.com/acme/lib\"\n\n"

// AC types-across-files
func TestUpgradeReportTypesAcrossFiles(t *testing.T) {
	libraryPair(t, "package lib\n\ntype Client struct{ Name string }\n\nfunc (*Client) Send() {}\n\nfunc (*Client) Stay() {}\n\ntype Base struct{}\n\nfunc (Base) Valid() {}\n",
		"package lib\n\ntype Client struct{ Name string }\n\nfunc (*Client) Stay() {}\n\ntype Base struct{}\n")
	app := consumer(t, "v1.0.0", map[string]string{
		"a.go":        "package app\n\n" + libImport + "type S struct{ c *lib.Client }\n\ntype own struct{ lib.Base }\n\nfunc client() *lib.Client { return nil }\n",
		"b.go":        "package app\n\nfunc (s *S) Run(o own) string {\n\ts.c.Send()\n\ts.c.Stay()\n\to.Valid()\n\treturn client().Name\n}\n",
		"a_test.go":   "package app\n\nfunc check(s S) { s.c.Send() }\n",
		"out_test.go": "package app_test\n\nimport \"example.com/acme/app/deep\"\n\nfunc check() { deep.C.Send(); deep.D.Send() }\n",
		"deep/d.go":   "package deep\n\n" + libImport + "var C lib.Client\n\nvar D = New()\n\nfunc New() (c lib.Client) { return }\n",
		"other_js.go": "package app\n\nfunc other(s S) { s.c.Send() }\n", "other_plan9.go": "package app\n\nfunc other(s S) { s.c.Send() }\n",
	})
	m := upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "gone", m.Gone, "lib.Client.Send")
	// Another type that own embeds could have Valid, and deep.D have another type.
	wantNames(t, "unchecked", m.Unchecked.Group, "lib.Base.Valid", "lib.Client.Send")
	reasonOf(t, m, "lib.Client.Send", "the value may have another type now")
	var lines []string
	for _, u := range nameIn(t, m.Gone, "lib.Client.Send").Uses {
		lines = append(lines, u.FilePath+" "+u.Name)
	}
	if want := []string{"b.go Run", "a_test.go check", "out_test.go check"}; !slices.Equal(lines, want) {
		t.Errorf("uses = %q, want %q", lines, want)
	}
	if m.NoChangeFound != 4 { // Client, Base, Stay, Name
		t.Errorf("without a change = %d", m.NoChangeFound)
	}
	if m.OtherFiles != 2 {
		t.Errorf("files without types = %d", m.OtherFiles)
	}
	contains(t, mustRun(t, "upgrade-report", libModule+"@v1.1.0", "-p", app), "Uses may be missing: a build on this machine leaves out")

	if text := mustRun(t, "upgrade-report", libModule+"@v1.1.0", "-p", app); strings.Contains(text, "older") {
		t.Errorf("the index is up to date:\n%s", text)
	}
	// Uses in files that are not as they were indexed can be missing.
	writeFiles(t, app, map[string]string{"b.go": "package app\n\n\n\n", "new.go": "package app\n\n" + libImport + "func New(c *lib.Client) { c.Send() }\n", "notes.txt": "x"})
	contains(t, mustRun(t, "upgrade-report", libModule+"@v1.1.0", "-p", app), "the index is older than 2 Go files; fix: codegrapher sync")
}

// AC unstated-types: what cannot be resolved is counted, not dropped.
func TestUpgradeReportUnresolvedTypes(t *testing.T) {
	lib := "package lib\n\ntype T struct{ Name string }\n\nfunc (T) Do() {}\n\nfunc New() T { return T{} }\n\nfunc (T) Close() {}\n\nfunc Close() {}\n"
	libraryPair(t, lib, lib)
	app := consumer(t, "v1.0.0", map[string]string{
		"go.mod": "module example.com/acme/app\n\ngo 1.24\n\nrequire (\n\t" + libModule + " v1.0.0\n\texample.com/acme/far v0.1.0\n)\n",
		"a.go":   "package app\n\nimport \"example.com/acme/far\"\n\ntype S struct{ f far.F }\n",
		"b.go":   "package app\n\n" + libImport + "func Run(s S) { s.f.T.Do(); s.f.Unrelated(); lib.New() }\n",
		"d.go":   "package app\n\n" + libImport + "func End(s S) { lib.Close(); s.f.Get().Close() }\n",
		// Left out here, so only the index speaks for it.
		"c.go": "//go:build special\n\npackage app\n\n" + libImport + "func c() string { t := lib.New(); t.Do(); return t.Name }\n",
	})
	m := upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "unchecked", m.Unchecked.Group, "lib", "lib.?.Close", "lib.?.Do", "lib.?.Do")
	reasonOf(t, m, "lib", "fields")
	reasons := map[string]int{}
	for _, r := range m.Unchecked.Reasons {
		reasons[r.Reason] = r.Uses
	}
	if len(reasons) != 3 || m.Unchecked.UsesAtLeast != 4 {
		t.Errorf("reasons = %v", m.Unchecked.Reasons)
	}
	if len(m.Unavailable) != 1 || m.Unavailable[0].Module != "example.com/acme/far" {
		t.Errorf("unavailable = %+v", m.Unavailable)
	}
}

// AC checked-members
func TestUpgradeReportMembers(t *testing.T) {
	const same = "\n\ntype Inner struct{ Deep int }\n\ntype Same struct{ Inner; A int }\n\nfunc (Same) Get() int { return 0 }\n\ntype Doer interface{ Do() }\n\ntype Both interface{ Doer }\n\nfunc New() Same { return Same{} }\n"
	libraryPair(t, "package lib"+same+"\ntype Changed struct{ Keep int; Drop, Only int }\n\ntype E1 struct{}\n\nfunc (E1) Move() {}\n\ntype E2 struct{}\n\ntype Mixed struct{ E1; E2 }\n\ntype Plain struct{ A, B int }\n\ntype Shell struct{ e E1 }\n\nfunc (Shell) Lost() {}\n\nfunc (Shell) Hidden() {}\n",
		"package lib"+same+"\ntype Changed struct{ Keep int; New int }\n\ntype E1 struct{}\n\nfunc (E1) Move() {}\n\ntype E2 struct{}\n\nfunc (E2) Move() {}\n\ntype Mixed struct{ E1; E2 }\n\ntype Plain struct{ A, B, C int }\n\ntype Shell struct{ e E1 }\n\ntype shell = Shell\n\nfunc (shell) Hidden() {}\n")
	app := consumer(t, "v1.0.0", map[string]string{"app.go": "package app\n\n" + libImport +
		"func Run(b lib.Both, c lib.Changed, m lib.Mixed, h lib.Shell) {\n\th.Lost()\n\th.Hidden()\n\ts := lib.New()\n\t_ = s.Get() + s.A + s.Deep\n\tb.Do()\n\t_ = c.Keep + c.Drop\n\tm.Move()\n\t_ = []lib.Plain{{1, 2}}\n\t_ = lib.Changed{Only: 1}\n}\n"})
	m := upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "gone", m.Gone, "lib.Shell.Lost")
	wantNames(t, "changed", m.Changed, "lib.Changed", "lib.Plain")
	wantNames(t, "unchecked", m.Unchecked.Group, "lib.Both.Do", "lib.Changed.Drop", "lib.Changed.Only", "lib.Mixed.Move", "lib.Plain", "lib.Same.Deep", "lib.Shell.Hidden")
	reasonOf(t, m, "lib.Changed.Drop", "field")
	if n := nameIn(t, m.Unchecked.Group, "lib.Plain"); len(n.ChangedFields) != 0 {
		t.Errorf("A and B did not change: %+v", n)
	}
	// Both, Mixed, Shell, New; Get, A, Keep
	if m.NoChangeFound != 7 {
		t.Errorf("without a change = %d", m.NoChangeFound)
	}
}

// AC promoted-from-other-module: lib.T loses its own M, but embeds a type of
// another module that has one after the upgrade.
func TestUpgradeReportPromotedFromOtherModule(t *testing.T) {
	const far, further = "example.com/acme/far", "example.com/acme/further"
	goMod := func(mod string, requires ...string) string {
		return "module " + mod + "\n\ngo 1.16\n\nrequire (\n\t" + strings.Join(requires, "\n\t") + "\n)\n"
	}
	lib := "package lib\n\nimport \"example.com/acme/far\"\n\ntype T struct{ far.Base }\n"
	base := "package far\n\ntype Base struct{}\n"
	with := base + "\nfunc (Base) M() {}\n"
	embeds := "package far\n\nimport \"example.com/acme/further\"\n\ntype Base struct{ further.Base }\n"
	for _, c := range []struct {
		what    string
		before  map[string]string // far v1.0.0
		after   map[string]string // far v1.1.0
		inApp   map[string]string
		replace string
	}{
		{what: "from a module that far needs in a newer version",
			before: map[string]string{"far.go": embeds, "go.mod": goMod(far, further+" v1.0.0")},
			after:  map[string]string{"far.go": embeds, "go.mod": goMod(far, further+" v1.1.0")}},
		{what: "a replaced version that the upgrade leaves",
			before: map[string]string{"far.go": base}, after: map[string]string{"far.go": with},
			replace: far + " v1.0.0 => ./fork", inApp: map[string]string{"fork/go.mod": "module " + far + "\n", "fork/far.go": base}},
		{what: "in a large file",
			before: map[string]string{"far.go": base},
			after:  map[string]string{"far.go": base, "m.go": "package far\n\nfunc (Base) M() {}\n\nvar X = []int{" + strings.Repeat("0,", 1<<20) + "}\n"}},
		{what: "in a link", before: map[string]string{"far.go": base}, after: map[string]string{"far.go": base},
			replace: far + " => ./fork", inApp: map[string]string{"fork/go.mod": "module " + far + "\n", "fork/far.go": base, "m.txt": "package far\n\nfunc (Base) M() {}\n"}},
		{what: "not at all", before: map[string]string{"far.go": base}, after: map[string]string{"far.go": base}},
	} {
		t.Run(c.what, func(t *testing.T) {
			cache := moduleCache(t)
			inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": lib + "\nfunc (T) M() {}\n", "go.mod": goMod(libModule, far+" v1.0.0")})
			inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": lib, "go.mod": goMod(libModule, far+" v1.1.0")})
			inCache(t, cache, far, "v1.0.0", c.before)
			inCache(t, cache, far, "v1.1.0", c.after)
			inCache(t, cache, further, "v1.0.0", map[string]string{"further.go": "package further\n\ntype Base struct{}\n"})
			inCache(t, cache, further, "v1.1.0", map[string]string{"further.go": "package further\n\ntype Base struct{}\n\nfunc (Base) M() {}\n"})
			files := map[string]string{"app.go": "package app\n\n" + libImport + "func Run(t lib.T) { t.M() }\n",
				"go.mod": goMod("example.com/acme/app", libModule+" v1.0.0", far+" v1.0.0 // indirect", further+" v1.0.0 // indirect")}
			if c.replace != "" {
				files["go.mod"] += "\nreplace " + c.replace + "\n"
			}
			maps.Copy(files, c.inApp)
			app := consumer(t, "", files)
			if c.what == "in a link" {
				if err := os.Symlink(filepath.Join(app, "m.txt"), filepath.Join(app, "fork", "m.go")); err != nil {
					t.Skip(err)
				}
			}
			m := upgradeReport(t, app, libModule+"@v1.1.0")
			wantNames(t, "gone", m.Gone)
			reasonOf(t, m, "lib.T.M", "its type embeds others")
		})
	}
}

// AC old-go-mod: before Go 1.17, go.mod does not list all dependencies.
func TestUpgradeReportOldGoMod(t *testing.T) {
	cache := moduleCache(t)
	const far, mid = "example.com/acme/far", "example.com/acme/mid"
	goMod := func(mod, requires string) string {
		return "module " + mod + "\n\ngo 1.16\n\nrequire (\n" + requires + ")\n"
	}
	for _, v := range []string{"v1.0.0", "v1.0.5", "v1.1.0"} {
		inCache(t, cache, libModule, v, map[string]string{"go.mod": goMod(libModule, "\t"+far+" v0.1.0\n"),
			"lib.go": "package lib\n\nimport \"example.com/acme/far\"\n\nfunc New() far.F { return far.F{} }\n\ntype T struct{ far.F }\n\ntype Also = far.F\n\ntype List []int\n\ntype Like Named\n\ntype Named struct{ A int }\n"})
	}
	inCache(t, cache, mid, "v1.0.0", map[string]string{"go.mod": goMod(mid, "\t"+libModule+" v1.0.5\n"), "mid.go": "package mid\n"})
	inCache(t, cache, far, "v0.1.0", map[string]string{"far.go": "package far\n\ntype F struct{}\n\nfunc (F) Do() {}\n"})
	app := consumer(t, "", map[string]string{"go.mod": goMod("example.com/acme/app", "\t"+libModule+" v1.0.0\n\t"+mid+" v1.0.0\n"),
		"app.go": "package app\n\n" + libImport + "func Run(t lib.T, a lib.Also) { lib.New().Do(); t.Do(); a.Do(); _ = lib.Like{A: 1} }\n"})
	m := upgradeReport(t, app, libModule+"@v1.1.0")
	if m.InUse.Version != "v1.0.5" || len(m.Unavailable) != 0 {
		t.Errorf("in use = %+v, unavailable %+v", m.InUse, m.Unavailable)
	}
	wantNames(t, "unchecked", m.Unchecked.Group, "lib.Also.Do", "lib.Like.A", "lib.T.Do")
	reasonOf(t, m, "lib.Like.A", "which is not followed")
	reasonOf(t, m, "lib.T.Do", "which is not followed")

	// Without that list, the report says what is missing.
	if err := os.Remove(filepath.Join(cache, "cache", "download", filepath.FromSlash(libModule), "@v", "v1.0.5.mod")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(cache, "cache", "download", filepath.FromSlash(libModule), "@v", "v1.0.0.mod")); err != nil {
		t.Fatal(err)
	}
	m = upgradeReport(t, app, libModule+"@v1.1.0")
	if len(m.Unavailable) != 1 || m.Unavailable[0].Module != far || m.Unavailable[0].Fix != "go mod download" {
		t.Errorf("unavailable = %+v", m.Unavailable)
	}
}

// AC moved-type: the type has another name now, and the old one stands for it.
func TestUpgradeReportMovedType(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": "package lib\n\ntype P struct{}\n\ntype T struct {\n\tKeep string\n\tLost int\n\tOther []P\n\tTag int `json:\"a\"`\n\tDeep int\n}\n"})
	inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": "package lib\n\nimport \"example.com/acme/lib/sub\"\n\ntype P = sub.P\n\ntype T = sub.T\n",
		"sub/sub.go": "package sub\n\ntype P struct{}\n\ntype Base struct{ Deep int }\n\ntype T struct {\n\tKeep string\n\tOther []P\n\tTag int `json:\"b\"`\n\tBase\n}\n"})
	app := consumer(t, "v1.0.0", map[string]string{"app.go": "package app\n\n" + libImport + "func Run(t lib.T) { _, _, _, _ = t.Keep, t.Lost, t.Other, t.Tag; _ = lib.T{Deep: 1} }\n"})
	m := upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "changed", m.Changed, "lib.T")
	wantNames(t, "unchecked", m.Unchecked.Group, "lib.T.Deep", "lib.T.Keep", "lib.T.Lost", "lib.T.Other", "lib.T.Tag")
}

// AC hidden-receiver
func TestUpgradeReportHiddenReceiver(t *testing.T) {
	libraryPair(t, "package lib\n\ntype T struct{}\n\nfunc (*T) M() {}\n\nfunc (*T) N() {}\n\ntype L[E any] struct{}\n\nfunc (*L[E]) Add(e E) {}\n\nfunc Map[A, B any](a A) (b B) { return }\n\nfunc Any[A any](a A) {}\n",
		"package lib\n\ntype T struct{}\n\ntype hidden = T\n\ntype pointer = *hidden\n\nfunc (*hidden) M() {}\n\nfunc (pointer) N() {}\n\ntype L[X any] struct{}\n\nfunc (*L[X]) Add(e X) {}\n\nfunc Map[In, Out any](a In) (b Out) { return }\n\nfunc Any[A comparable](a A) {}\n")
	app := consumer(t, "v1.0.0", map[string]string{"app.go": "package app\n\n" + libImport + "func Run(t *lib.T, l *lib.L[int]) { t.M(); t.N(); l.Add(1); _ = lib.Map[int, int](1); lib.Any(1) }\n"})
	m := upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "gone", m.Gone)
	wantNames(t, "unchecked", m.Unchecked.Group, "lib.T.M", "lib.T.N")
	wantNames(t, "changed", m.Changed, "lib.Any")
	if n := nameIn(t, m.Changed, "lib.Any"); n.Before != "func Any[A any](a A)" || n.After != "func Any[A comparable](a A)" {
		t.Errorf("a changed constraint is not shown: %q, %q", n.Before, n.After)
	}
}

// AC still-compiles: what works after the upgrade is not gone.
func TestUpgradeReportStillCompiles(t *testing.T) {
	const m = "type T struct{}\n\nfunc (*T) M() {}\n\n"
	const u = "type U struct{}\n\nfunc (*U) M() {}\n\n"
	for _, c := range []struct {
		what          string
		before, after map[string]string
		app           string
		gone, unsure  []string
	}{
		{"a method of Go's own type in a newer version",
			map[string]string{"lib.go": "package lib\n\nimport \"sync\"\n\ntype T struct{ sync.WaitGroup }\n\nfunc (*T) M() {}\n"},
			map[string]string{"lib.go": "package lib\n\nimport \"sync\"\n\ntype T struct{ sync.WaitGroup }\n", "go.mod": "module " + libModule + "\n\ngo 1.99.0\n"},
			"func Run(t *lib.T) { t.M() }\n", nil, []string{"lib.T.M"}},
		{"another name that depends on the platform", map[string]string{"lib.go": "package lib\n\n" + m},
			map[string]string{"lib.go": "package lib\n\ntype T struct{}\n\ntype U struct{}\n\nfunc (*hidden) M() {}\n",
				"a_linux.go": "package lib\n\ntype hidden = T\n", "a_windows.go": "package lib\n\ntype hidden = U\n"},
			"func Run(t *lib.T) { t.M() }\n", nil, []string{"lib.T.M"}},
		{"a name for a type of another package", map[string]string{"lib.go": "package lib\n\nimport \"example.com/acme/lib/sub\"\n\ntype T = sub.S\n\nfunc New() *sub.S { return nil }\n", "sub/s.go": "package sub\n\ntype S struct{}\n\nfunc (*S) M() {}\n"},
			map[string]string{"lib.go": "package lib\n\nimport \"example.com/acme/lib/sub\"\n\nfunc New() *sub.S { return nil }\n", "sub/s.go": "package sub\n\ntype S struct{}\n\nfunc (*S) M() {}\n"},
			"func Run() { var _ *lib.T; lib.New().M() }\n", []string{"lib.T"}, nil},
		{"a renamed type", map[string]string{"lib.go": "package lib\n\n" + m + "func New() *T { return nil }\n"},
			map[string]string{"lib.go": "package lib\n\n" + u + "func New() *U { return nil }\n"},
			"func Run() { lib.New().M() }\n", nil, []string{"lib.T.M"}},
		{"a function that returns another type", map[string]string{"lib.go": "package lib\n\n" + m + "func New() *T { return nil }\n\ntype Holder struct{ V *T }\n"},
			map[string]string{"lib.go": "package lib\n\ntype T struct{}\n\n" + u + "func New() *U { return nil }\n\ntype Holder struct{ V *U }\n"},
			"var v = lib.New()\n\ntype Box[A any] struct{ V A }\n\nfunc (b Box[A]) Get() A { return b.V }\n\nfunc id[A any](a A) A { return a }\n\nfunc Run() {\n\tlib.New().M()\n\tt := lib.New()\n\tt.M()\n\tv.M()\n\tid(lib.New()).M()\n\tb := Box[*lib.T]{}\n\tb.V.M()\n\tb.Get().M()\n\tvar w = lib.New()\n\tw.M()\n}\n\nfunc hold(h lib.Holder) { h.V.M() }\n",
			nil, []string{"lib.Holder.V", "lib.T.M"}},
		{"an own type that embeds another one", map[string]string{"lib.go": "package lib\n\n" + m + "type I interface{ M() }\n"},
			map[string]string{"lib.go": "package lib\n\ntype T struct{}\n\ntype I interface{}\n"},
			"type deep struct{}\n\nfunc (deep) M() {}\n\ntype mid struct{ deep }\n\ntype own struct {\n\t*lib.T\n\tmid\n}\n\ntype both interface {\n\tlib.I\n\tinterface{ M() }\n}\n\nfunc Run(o own, b both) { o.M(); b.M() }\n",
			nil, []string{"lib.I.M", "lib.T.M"}},
		{"a field that can be called", map[string]string{"lib.go": "package lib\n\n" + m}, map[string]string{"lib.go": "package lib\n\ntype T struct{ M func() }\n"},
			"func Run(t *lib.T) { t.M() }\n", nil, nil},
		// These do not compile.
		{"stated types", map[string]string{"lib.go": "package lib\n\n" + m}, map[string]string{"lib.go": "package lib\n\ntype T struct{}\n"},
			"type own struct{ t *lib.T }\n\nfunc get() *lib.T { return nil }\n\nfunc Run(t *lib.T, o own, x any) {\n\tt.M()\n\to.t.M()\n\tget().M()\n\ta := &lib.T{}\n\ta.M()\n\tvar b lib.T\n\tb.M()\n\t(*lib.T).M(t)\n\tx.(*lib.T).M()\n}\n",
			[]string{"lib.T.M"}, nil},
	} {
		t.Run(c.what, func(t *testing.T) {
			cache := moduleCache(t)
			inCache(t, cache, libModule, "v1.0.0", c.before)
			inCache(t, cache, libModule, "v1.1.0", c.after)
			app := consumer(t, "v1.0.0", map[string]string{"app.go": "package app\n\n" + libImport + c.app})
			report := upgradeReport(t, app, libModule+"@v1.1.0")
			wantNames(t, "gone", report.Gone, c.gone...)
			wantNames(t, "unchecked", report.Unchecked.Group, c.unsure...)
		})
	}
}

// Another module's name for a type can stand for another one after the upgrade.
func TestUpgradeReportNameFromOtherModule(t *testing.T) {
	const far = "example.com/acme/far"
	cache := libraryPair(t, "package lib\n\ntype T struct{}\n\nfunc (T) M() {}\n", "package lib\n\ntype T struct{}\n")
	inCache(t, cache, far, "v1.0.0", map[string]string{"far.go": "package far\n\n" + libImport + "type A = lib.T\n"})
	app := consumer(t, "", map[string]string{"app.go": "package app\n\nimport (\n\t\"example.com/acme/far\"\n\t\"example.com/acme/lib\"\n)\n\ntype own = far.A\n\nvar _ lib.T\n\nfunc Run(a far.A, o own) { a.M(); o.M() }\n",
		"go.mod": "module example.com/acme/app\n\ngo 1.24\n\nrequire (\n\t" + libModule + " v1.0.0\n\t" + far + " v1.0.0\n)\n"})
	m := upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "gone", m.Gone)
	wantNames(t, "unchecked", m.Unchecked.Group, "lib.T.M")
}

// AC two-majors
func TestUpgradeReportTwoMajorVersions(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": goLibrary})
	inCache(t, cache, libModule+"/v2", "v2.0.0", map[string]string{"lib.go": goLibraryNext})
	inCache(t, cache, libModule+"/v2", "v2.1.0", map[string]string{"lib.go": goLibraryNext})
	require := "module example.com/acme/app\n\ngo 1.24\n\nrequire (\n\t" + libModule + " v1.0.0\n\t" + libModule + "/v2 v2.0.0\n)\n"
	app := consumer(t, "", map[string]string{"go.mod": require, "app.go": goConsumer})

	mods := upgradeReports(t, app, libModule+"/v2@v2.1.0")
	if len(mods) != 2 || mods[0].Requires != libModule+"/v2" || mods[1].Requires != libModule {
		t.Fatalf("modules = %+v", mods)
	}
	wantNames(t, "gone for v2", mods[0].Gone)
	wantNames(t, "gone for v1", mods[1].Gone, "lib.Removed")
	if mods[0].ChangeImports || !mods[1].ChangeImports {
		t.Errorf("change the imports: %v, %v", mods[0].ChangeImports, mods[1].ChangeImports)
	}
	contains(t, mustRun(t, "upgrade-report", libModule+"/v2@v2.1.0", "-p", app), "1 gone", "change the imports of "+libModule+" to "+libModule+"/v2")
	// The other way round, v2 stays as it is.
	inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": goLibrary})
	if m := upgradeReport(t, app, libModule+"@v1.1.0"); m.Requires != libModule || m.NoChangeFound != 5 {
		t.Errorf("v1 alone = %+v", m)
	}
	writeFiles(t, app, map[string]string{"new.go": "package app\n\nimport lib2 \"example.com/acme/lib/v2\"\n\nfunc New() { lib2.Same() }\n"})
	reindex(t, app)
	contains(t, mustRun(t, "upgrade-report", libModule+"@v1.1.0", "-p", app), "go.mod also requires "+libModule+"/v2, with at least 1 use")
}

// AC renamed-package
func TestUpgradeReportRenamedPackage(t *testing.T) {
	libraryPair(t, goLibrary, strings.Replace(goLibrary, "package lib", "package library", 1))
	app := consumer(t, "v1.0.0", map[string]string{"app.go": goConsumer,
		"named.go": "package app\n\nimport lib \"example.com/acme/lib\"\n\nfunc Named() { lib.Same() }\n"})
	m := upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "changed", m.Changed, "lib")
	if n := nameIn(t, m.Changed, "lib"); n.Kind != "package" || n.After != "package library" || len(n.Uses) != 1 || n.Uses[0].FilePath != "app.go" {
		t.Errorf("the package = %+v", n)
	}
}

// AC build-constraints
func TestUpgradeReportBuildConstraints(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": goLibrary, "gen.go": "//go:build ignore\n\npackage other\n"})
	inCache(t, cache, libModule, "v1.1.0", map[string]string{
		"lib.go": "package lib\n\nfunc Widened(a int) {}\n\nfunc Moved() {}\n",
		"old.go": "//go:build ignore\n\npackage lib\n\nfunc Removed() {}\n", "tag.go": "//go:build legacy\n\npackage lib\n\nfunc Old() {}\n",
		"same_windows.go": "package lib\n\nfunc Same() {}\n", "moved.go": "//go:build ignore\n\npackage lib\n\nfunc Moved(a int) {}\n"})
	app := consumer(t, "v1.0.0", map[string]string{"app.go": goConsumer})
	m := upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "gone", m.Gone)
	wantNames(t, "changed", m.Changed)
	wantNames(t, "unchecked", m.Unchecked.Group, "lib.Old", "lib.Removed", "lib.Same")
	reasonOf(t, m, "lib.Removed", "build tag")
	reasonOf(t, m, "lib.Same", "no longer declared on linux")

	// Code for one platform needs the library only there, and what the go
	// command ignores needs nothing.
	app = consumer(t, "v1.0.0", map[string]string{"app_windows.go": goConsumer, "testdata/x.go": goConsumer, "_old/x.go": goConsumer})
	m = upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "unchecked", m.Unchecked.Group, "lib.Old", "lib.Removed")
	if n := nameIn(t, m.Unchecked.Group, "lib.Old"); len(n.Uses) != 1 || n.Uses[0].FilePath != "app_windows.go" {
		t.Errorf("uses = %+v", n.Uses)
	}
}

// AC replaced-version, proof-command: the report reads what Go would use after
// the upgrade, and the command builds the same.
func TestUpgradeReportReplacedVersion(t *testing.T) {
	const fork, target = "example.com/fork/lib", libModule + "@v1.1.0"
	const with, without = "package lib\n\ntype T struct{}\n\nfunc (T) M() {}\n\nfunc F() {}\n", "package lib\n\ntype T struct{}\n"
	const proof = " && go build ./... && go test ./..."
	goMod := func(more string) string {
		return "module example.com/acme/app\n\ngo 1.24\n\nrequire " + libModule + " v1.0.0\n\n" + more
	}
	work := func(more string) string { return "go 1.24\n\nuse (\n\t.\n\t./tool\n)\n\n" + more }
	tool := "module example.com/acme/tool\n\ngo 1.24\n\n"
	const dormant, always = "replace " + libModule + " v1.1.0 => ", "replace " + libModule + " => "
	for _, c := range []struct {
		what, goMod, goWork, tool string
		published                 string // v1.1.0; the forks are the opposite
		gone                      bool
		by, env                   string
	}{
		{"none", goMod(""), "", "", without, true, "", ""},
		{"a folder", goMod(dormant + "./fork\n"), "", "", without, false, "go.mod", ""},
		{"a folder that lacks them", goMod(dormant + "./fork\n"), "", "", with, true, "go.mod", ""},
		{"a module", goMod(dormant + fork + " v0.0.1\n"), "", "", without, false, "go.mod", ""},
		{"a module that lacks them", goMod(dormant + fork + " v0.0.1\n"), "", "", with, true, "go.mod", ""},
		{"another version of the module", goMod(dormant + libModule + " v1.0.0\n"), "", "", without, false, "go.mod", ""},
		{"only the version in use", goMod("replace " + libModule + " v1.0.0 => " + libModule + " v1.0.0\n"), "", "", without, true, "", ""},
		{"a directive for the version before one for all", goMod(always + "./same\n\n" + dormant + "./fork\n"), "", "", with, true, "go.mod", ""},
		{"go.work, a folder", goMod(""), work(dormant + "./fork\n"), tool, without, false, "go.work", ""},
		{"go.work, a module", goMod(""), work(dormant + fork + " v0.0.1\n"), tool, without, false, "go.work", ""},
		{"go.work for all before go.mod for the version", goMod(dormant + "./fork\n"), work(always + "./same\n"), tool, with, false, "go.work", ""},
		{"another module of the go.work", goMod(""), work(""), tool + dormant + "../fork\n", without, false, "tool/go.mod", ""},
		{"go.work with a module that requires more", goMod(""), work(always + "./fork\n"), tool + "require " + libModule + " v1.2.0\n", without, true, "", "GOWORK=off "},
	} {
		t.Run(c.what, func(t *testing.T) {
			forked := with
			if c.published == with {
				forked = without
			}
			cache := moduleCache(t)
			inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": with})
			inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": c.published})
			inCache(t, cache, libModule, "v1.2.0", map[string]string{"lib.go": with})
			inCache(t, cache, fork, "v0.0.1", map[string]string{"lib.go": forked, "go.mod": "module " + libModule + "\n"})
			files := map[string]string{"go.mod": c.goMod, "app.go": "package app\n\n" + libImport + "func Run(t lib.T) { t.M(); lib.F() }\n",
				"fork/go.mod": "module " + libModule + "\n", "fork/lib.go": forked, "same/go.mod": "module " + libModule + "\n", "same/lib.go": with}
			if c.goWork != "" {
				files["go.work"], files["tool/go.mod"], files["tool/t.go"] = c.goWork, c.tool, "package tool\n"
			}
			m := upgradeReports(t, consumer(t, "", files), target)[0]
			var gone []string
			if c.gone {
				gone = []string{"lib.F", "lib.T.M"}
			}
			wantNames(t, "gone", m.Gone, gone...)
			want := "go get " + target + proof
			if c.env != "" {
				want = "GOWORK=off go get " + target + " && GOWORK=off go build ./... && GOWORK=off go test ./..."
			}
			if m.Replaced != c.by || m.Prove != want {
				t.Errorf("replaced by %q, prove %q; want %q, %q", m.Replaced, m.Prove, c.by, want)
			}
			note := ""
			if c.by != "" {
				note = "This builds and tests the replacement that " + c.by + " names, not the published v1.1.0"
			}
			if m.ProveNote != note {
				t.Errorf("note on the proof = %q, want %q", m.ProveNote, note)
			}
		})
	}

	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": with})
	inCache(t, cache, libModule+"/v2", "v2.0.0", map[string]string{"lib.go": without})
	app := consumer(t, "", map[string]string{"go.mod": goMod(dormant + "./fork\n\n" + "replace " + libModule + "/v2 => ./v2\n"),
		"app.go":    "package app\n\n" + libImport + "func Run(t lib.T) { t.M(); lib.F() }\n",
		"v2/go.mod": "module " + libModule + "/v2\n", "v2/lib.go": with})
	m := upgradeReport(t, app, libModule+"/v2@v2.0.0")
	wantNames(t, "gone in a replaced major version", m.Gone)
	contains(t, mustRun(t, "upgrade-report", libModule+"/v2@v2.0.0", "-p", app), "v2.0.0 (replaced)", "go.mod replaces v2.0.0, so Go would use, and this report reads, ", filepath.Join(app, "v2"))
	// The folder is not there.
	out, err := runCLI(t, "upgrade-report", target, "-p", app)
	if err == nil || !strings.Contains(out, "restore the folder ") {
		t.Errorf("a missing folder: %v\n%s", err, out)
	}
	writeFiles(t, app, map[string]string{"go.mod": goMod(always + "./fork\n"), "fork/go.mod": "module " + libModule + "\n", "fork/lib.go": without})
	reindex(t, app)
	contains(t, mustRun(t, "upgrade-report", target, "-p", app), "changes nothing until that directive is removed",
		"go get "+target+proof+"\nThis builds and tests the replacement that go.mod names, not the published v1.1.0\n")
	// The replacement is the published version.
	inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": without})
	writeFiles(t, app, map[string]string{"go.mod": goMod(always + libModule + " v1.1.0\n")})
	reindex(t, app)
	if m := upgradeReport(t, app, target); m.Replaced != "go.mod" || m.ProveNote != "" {
		t.Errorf("replaced by %q, note on the proof = %q", m.Replaced, m.ProveNote)
	}

	out, err = runCLI(t, "upgrade-report", libModule+"/v3@v3.0.0", "-p", app, "--json")
	if err == nil || !strings.Contains(out, `"missing"`) || !strings.Contains(out, `"prove"`) {
		t.Errorf("a missing version: %v\n%s", err, out)
	}
}

// AC nested-replace: Go ignores a directive for a module that nothing requires.
func TestUpgradeReportNestedReplace(t *testing.T) {
	const nested = libModule + "/sub"
	const split = "the package is not in this version; a module of its own may provide it now"
	lib := map[string]string{"lib.go": "package lib\n"}
	withSub := map[string]string{"lib.go": "package lib\n", "sub/sub.go": "package sub\n\ntype T struct{}\n\nfunc (T) M() {}\n\nfunc F() {}\n"}
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", withSub)
	inCache(t, cache, libModule, "v1.1.0", lib)
	inCache(t, cache, libModule, "v1.2.0", map[string]string{"lib.go": "package lib\n", "sub/sub.go": "package sub\n\ntype T struct{}\n"})
	inCache(t, cache, libModule, "v0.9.0", lib)
	inCache(t, cache, nested, "v0.1.0", map[string]string{"sub.go": withSub["sub/sub.go"]})
	const source = "package app\n\nimport \"" + nested + "\"\n\nfunc Run(t sub.T) { t.M(); sub.F() }\n"
	report := func(t *testing.T, inUse, more, version string, files map[string]string) upgrade.Module {
		t.Helper()
		all := map[string]string{"app.go": source, "x/go.mod": "module " + nested + "\n", "x/sub.go": withSub["sub/sub.go"],
			"go.mod": "module example.com/acme/app\n\ngo 1.24\n\nrequire " + libModule + " " + inUse + "\n\n" + more}
		maps.Copy(all, files)
		return upgradeReports(t, consumer(t, "", all), libModule+"@"+version)[0]
	}
	for what, directive := range map[string]string{
		"a folder": nested + " => ./x", "a folder for a version": nested + " v0.1.0 => ./x",
		"a module": nested + " => " + nested + " v0.1.0",
	} {
		t.Run(what, func(t *testing.T) {
			m := report(t, "v1.0.0", "replace "+directive+"\n", "v1.1.0", nil)
			wantNames(t, "gone", m.Gone)
			for _, name := range []string{"sub.F", "sub.T", "sub.T.M"} {
				if n := nameIn(t, m.Unchecked.Group, name); n.Reason != split || !n.Missing {
					t.Errorf("%s: %+v", name, n)
				}
			}
			m = report(t, "v1.0.0", "replace "+directive+"\n", "v1.2.0", nil)
			wantNames(t, "gone", m.Gone, "sub.F", "sub.T.M")
		})
	}
	t.Run("required", func(t *testing.T) {
		m := report(t, "v0.9.0", "require "+nested+" v0.1.0\n\nreplace "+nested+" => ./x\n", "v1.1.0", nil)
		wantNames(t, "gone", m.Gone)
		wantNames(t, "unchecked", m.Unchecked.Group)
	})
	// That go.mod is not looked at, so the uses are unchecked, not left out.
	t.Run("required by another module of the go.work", func(t *testing.T) {
		m := report(t, "v0.9.0", "replace "+nested+" => ./x\n", "v1.1.0", map[string]string{"go.work": "go 1.24\n\nuse (\n\t.\n\t./tool\n)\n",
			"tool/go.mod": "module example.com/acme/tool\n\ngo 1.24\n\nrequire " + nested + " v0.1.0\n", "tool/t.go": "package tool\n",
			"app.go": source + "\nfunc Chain() { sub.New().Own() }\n"})
		wantNames(t, "gone", m.Gone)
		wantNames(t, "unchecked", m.Unchecked.Group, "sub.F", "sub.New", "sub.T", "sub.T.M")
		if len(m.Unavailable) != 1 || m.Unavailable[0].Module != nested {
			t.Errorf("what sub.New returns is not known: %+v", m.Unavailable)
		}
	})
}

// AC workspace-version
func TestUpgradeReportWorkspaceVersion(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": goLibrary})
	inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": goLibraryNext})
	inCache(t, cache, libModule, "v1.2.0", map[string]string{"lib.go": goLibraryNext})
	app := consumer(t, "v1.0.0", map[string]string{"app.go": goConsumer, "go.work": "go 1.24\n\nuse (\n\t.\n\t./tool\n)\n",
		"tool/go.mod": "module example.com/acme/tool\n\ngo 1.24\n\nrequire " + libModule + " v1.1.0\n", "tool/t.go": "package tool\n"})
	mods := upgradeReports(t, app, libModule+"@v1.2.0")
	if len(mods) != 2 || mods[0].InUse.Version != "v1.1.0" { // the highest one applies to all
		t.Errorf("in use = %+v", mods[0].InUse)
	}
}

// AC import-names: a name that can come from two imports counts for the one
// whose package goes by it.
func TestUpgradeReportImportNames(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, "example.com/acme/go-one", "v1.0.0", map[string]string{"one.go": "package first\n\nfunc F() {}\n"})
	inCache(t, cache, "example.com/acme/go-one", "v1.1.0", map[string]string{"one.go": "package first\n"})
	inCache(t, cache, "example.com/acme/go-two", "v1.0.0", map[string]string{"two.go": "package second\n\nfunc F() {}\n"})
	app := consumer(t, "", map[string]string{
		"go.mod": "module example.com/acme/app\n\ngo 1.24\n\nrequire (\n\texample.com/acme/go-one v1.0.0\n\texample.com/acme/go-two v1.0.0\n)\n",
		"app.go": "package app\n\nimport (\n\t\"example.com/acme/go-one\"\n\t\"example.com/acme/go-two\"\n)\n\nfunc One() { first.F() }\n\nfunc Two() { second.F() }\n"})
	m := upgradeReport(t, app, "example.com/acme/go-one@v1.1.0")
	wantNames(t, "gone", m.Gone, "first.F")
	if n := nameIn(t, m.Gone, "first.F"); len(n.Uses) != 1 || n.Uses[0].Name != "One" {
		t.Errorf("uses = %+v", n.Uses)
	}
	wantNames(t, "unchecked", m.Unchecked.Group)
}

// The text is short: totals by reason and the names with most uses.
func TestUpgradeReportUncheckedText(t *testing.T) {
	var before, after, source strings.Builder
	before.WriteString("package lib\n\ntype T struct {\n")
	after.WriteString("package lib\n\ntype T struct {\n")
	source.WriteString("package app\n\n" + libImport)
	for i, name := range []string{"A", "B", "C", "D", "E"} {
		before.WriteString("\t" + name + " int\n")
		after.WriteString("\t" + name + " string\n")
		for j := range i + 1 {
			source.WriteString("func f" + name + strings.Repeat("x", j) + "(t lib.T) { _ = t." + name + " }\n\n")
		}
	}
	libraryPair(t, before.String()+"}\n", after.String()+"}\n")
	app := consumer(t, "v1.0.0", map[string]string{"app.go": source.String()})
	text := mustRun(t, "upgrade-report", libModule+"@v1.1.0", "-p", app)
	contains(t, text, "Unchecked: at least 15 uses", "lib.T.E (5), lib.T.D (4), lib.T.C (3) and 2 more; --limit 0 shows all")
	contains(t, mustRun(t, "upgrade-report", libModule+"@v1.1.0", "-p", app, "--limit", "0"), "lib.T.C (3), lib.T.B (2), lib.T.A (1)\n")
	if m := upgradeReport(t, app, libModule+"@v1.1.0"); len(m.Unchecked.Names) != 5 || len(m.Unchecked.Reasons) != 1 || m.Unchecked.Reasons[0].Uses != 15 {
		t.Errorf("unchecked = %+v", m.Unchecked)
	}
	if m := upgradeReport(t, app, libModule+"@v1.1.0", "--limit", "2"); len(m.Unchecked.Names) != 2 || !m.Unchecked.Truncated {
		t.Errorf("limited = %+v", m.Unchecked)
	}
}

// What is missing comes before what is there, but cannot be compared.
func TestUpgradeReportMissingFirst(t *testing.T) {
	libraryPair(t, "package lib\n\ntype T struct{ A int }\n\nfunc (T) M() {}\n\nfunc New() T { return T{} }\n", "package lib\n\ntype T struct{ A string }\n\nfunc New() T { return T{} }\n")
	app := consumer(t, "v1.0.0", map[string]string{"app.go": "package app\n\n" + libImport + "func a(t lib.T) { _ = t.A }\n\nfunc b(t lib.T) { _ = t.A }\n\nfunc c() { lib.New().M() }\n"})
	m := upgradeReport(t, app, libModule+"@v1.1.0", "--limit", "1")
	if u := m.Unchecked; len(u.Names) != 1 || u.Names[0].Symbol != "lib.T.M" || !u.Names[0].Missing || len(u.Reasons) != 2 ||
		!u.Reasons[0].Missing || !strings.HasPrefix(u.Reasons[0].Reason, "missing, ") || u.Reasons[1].Missing {
		t.Errorf("unchecked = %+v", u)
	}
}

// AC hostile-library: a file that does not parse at all has no package name.
// Its uses are unchecked, not dropped.
func TestUpgradeReportHostileNesting(t *testing.T) {
	hostile := goLibrary + "\nvar N " + strings.Repeat("[]", 200000) + "int\n"
	libraryPair(t, hostile, hostile)
	m := upgradeReport(t, consumer(t, "v1.0.0", map[string]string{"app.go": goConsumer}), libModule+"@v1.1.0")
	if m.Unchecked.UsesAtLeast != 5 {
		t.Errorf("unchecked = %+v", m.Unchecked)
	}
	reasonOf(t, m, "lib.Same", "lib.go does not parse")
}

// AC hostile-library: input made to exhaust memory does not.
func TestUpgradeReportHostileSize(t *testing.T) {
	names := make([]string, 16000)
	for i := range names {
		names[i] = "A" + strings.Repeat("a", i%3) + string(rune('a'+i%26)) + string(rune('a'+i/26%26)) + string(rune('a'+i/676))
	}
	long := "struct{ " + strings.Repeat("x int; ", 1500) + "}"
	hostile := "package lib\n\ntype T struct {\n\t" + strings.Join(names, ", ") + " " + long + "\n}\n\nfunc F() {}\n\nvar X struct{ a, b struct{ a, b struct{ a, b struct{ a, b struct{ a, b struct{ a, b struct{ a, b " + long + " } } } } } } }\n"
	libraryPair(t, hostile, strings.Replace(hostile, "func F() {}", "func F(a int) {}", 1))
	app := consumer(t, "v1.0.0", map[string]string{"app.go": "package app\n\n" + libImport + "func Run(t *lib.T) { lib.F(); _ = lib.X }\n"})
	m := upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "changed", m.Changed, "lib.F")
}
