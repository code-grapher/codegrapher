package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/module"

	"github.com/specscore/codegrapher/internal/upgrade"
	"github.com/specscore/codegrapher/store"
)

const libModule = "example.com/acme/lib"

// goLibrary has five functions; goLibraryNext changes four of them.
const (
	goLibrary = "package lib\n\nfunc Removed() {}\n\nfunc Widened(a int) {}\n\nfunc Old() {}\n\nfunc Moved() {}\n\nfunc Same() {}\n"

	goLibraryNext = "package lib\n\nfunc Widened(a int, b string) {}\n\n// Old does a thing.\n//\n// Deprecated: use Same,\n// which is better.\nfunc Old() {}\n\n" +
		"func Same() {}\n\n\n\n// Moved is lower now.\nfunc Moved() {}\n"

	goConsumer = "package app\n\nimport \"example.com/acme/lib\"\n\nfunc Run() {\n\tlib.Removed()\n\tlib.Widened(1)\n\tlib.Old()\n\tlib.Moved()\n\tlib.Same()\n}\n"
)

// moduleCache points the go command's module cache, for the test, to an empty
// folder, and hides the clones and settings of the machine.
func moduleCache(t *testing.T) string {
	t.Helper()
	cache := filepath.Join(realTempDir(t), "mod")
	t.Setenv("GOMODCACHE", cache)
	t.Setenv("GOWORK", "")
	t.Setenv("GOENV", "off")
	return cache
}

// inCache writes a module version as `go mod download` leaves it.
func inCache(t *testing.T, cache, mod, version string, files map[string]string) string {
	t.Helper()
	p, err := module.EscapePath(mod)
	if err != nil {
		t.Fatal(err)
	}
	if files["go.mod"] == "" {
		files["go.mod"] = "module " + mod + "\n\ngo 1.24\n"
	}
	dir := filepath.Join(cache, filepath.FromSlash(p)+"@"+version)
	writeFiles(t, dir, files)
	writeFiles(t, cache, map[string]string{
		"cache/download/" + p + "/@v/" + version + ".mod":  files["go.mod"],
		"cache/download/" + p + "/@v/" + version + ".info": `{"Version":"` + version + `","Origin":{"VCS":"git","Hash":"0123456789abcdef0123456789abcdef01234567"}}`,
	})
	return dir
}

// consumer writes and indexes a repository that requires the library.
func consumer(t *testing.T, version string, files map[string]string) string {
	t.Helper()
	if files["go.mod"] == "" {
		files["go.mod"] = "module example.com/acme/app\n\ngo 1.24\n\nrequire " + libModule + " " + version + "\n"
	}
	return repo(t, filepath.Join(realTempDir(t), "app"), files)
}

func upgradeReport(t *testing.T, app, target string, more ...string) upgrade.Module {
	t.Helper()
	mods := upgradeReports(t, app, target, more...)
	if len(mods) != 1 {
		t.Fatalf("report covers %d modules, want 1", len(mods))
	}
	return mods[0]
}

func upgradeReports(t *testing.T, app, target string, more ...string) []upgrade.Module {
	t.Helper()
	out := mustRun(t, append([]string{"upgrade-report", target, "-p", app, "--json"}, more...)...)
	var r upgrade.Report
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return r.Modules
}

func namesIn(g upgrade.Group) []string {
	out := make([]string, 0, len(g.Names))
	for _, n := range g.Names {
		out = append(out, n.Symbol)
	}
	slices.Sort(out)
	return out
}

func wantNames(t *testing.T, what string, g upgrade.Group, want ...string) {
	t.Helper()
	if got := namesIn(g); !slices.Equal(got, want) && len(got)+len(want) > 0 {
		t.Errorf("%s = %q, want %q", what, got, want)
	}
}

func nameIn(t *testing.T, g upgrade.Group, symbol string) upgrade.Name {
	t.Helper()
	for _, n := range g.Names {
		if n.Symbol == symbol {
			return n
		}
	}
	t.Fatalf("%s is not among %q", symbol, namesIn(g))
	return upgrade.Name{}
}

func TestUpgradeReportGroups(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": goLibrary})
	inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": goLibraryNext})
	app := consumer(t, "v1.0.0", map[string]string{"app.go": goConsumer})

	t.Run("AC groups", func(t *testing.T) {
		text := mustRun(t, "upgrade-report", libModule+"@v1.1.0", "-p", app)
		contains(t, text,
			"1 gone, 1 changed, 1 deprecated, 2 without a change found",
			"lib.Removed", "app.go:6", "Run",
			"was: func Widened(a int)", "now: func Widened(a int, b string)", "may break",
			"Deprecated: use Same, which is better.", "v1.0.0", "v1.1.0", "012345678")
		if strings.Contains(text, "lib.Same") || strings.Contains(text, "lib.Moved") {
			t.Errorf("names without a change are listed:\n%s", text)
		}
	})

	t.Run("AC json-fields", func(t *testing.T) {
		m := upgradeReport(t, app, libModule+"@v1.1.0")
		wantNames(t, "gone", m.Gone, "lib.Removed")
		wantNames(t, "changed", m.Changed, "lib.Widened")
		wantNames(t, "deprecated", m.Deprecated, "lib.Old")
		if m.NoChangeFound != 2 || m.Gone.Total != 1 || m.Changed.Total != 1 || m.Deprecated.Total != 1 {
			t.Errorf("totals = %+v", m)
		}
		if n := nameIn(t, m.Deprecated, "lib.Old"); !n.NewlyDeprecated {
			t.Error("the deprecation is not marked as new")
		}
		if n := nameIn(t, m.Gone, "lib.Removed"); len(n.Uses) != 1 || n.Uses[0].Name != "Run" || n.Uses[0].Line != 6 {
			t.Errorf("uses = %+v", n.Uses)
		}
		if m.InUse.Commit == "" || m.InUse.From != "module cache" || m.Other.Version != "v1.1.0" {
			t.Errorf("versions = %+v, %+v", m.InUse, m.Other)
		}
	})

	t.Run("limit", func(t *testing.T) {
		m := upgradeReport(t, app, libModule+"@v1.1.0", "--limit", "0")
		if m.Gone.Truncated {
			t.Error("--limit 0 leaves something out")
		}
		if _, err := runCLI(t, "upgrade-report", libModule+"@v1.1.0", "-p", app, "--limit", "-1"); err == nil {
			t.Error("a negative limit is accepted")
		}
	})

	t.Run("bad questions", func(t *testing.T) {
		for _, target := range []string{libModule, libModule + "@latest", libModule + "@main", "example.com/acme/none@v1.0.0", "@v1.0.0"} {
			if out, err := runCLI(t, "upgrade-report", target, "-p", app); err == nil {
				t.Errorf("%s is answered:\n%s", target, out)
			}
		}
	})
}

func TestUpgradeReportUnknownUses(t *testing.T) {
	cache := moduleCache(t)
	lib := "package lib\n\nimport \"example.com/acme/far\"\n\ntype T struct{ far.Base }\n\nfunc New() *T { return nil }\n\nfunc (*T) Do() {}\n\nfunc Far() far.Base { return far.Base{} }\n"
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": lib})
	inCache(t, cache, libModule, "v1.0.1", map[string]string{"lib.go": lib})
	app := consumer(t, "v1.0.0", map[string]string{"app.go": "package app\n\nimport \"example.com/acme/lib\"\n\nfunc Run() { f := lib.Far(); f.Do() }\n",
		"go.mod": "module example.com/acme/app\n\ngo 1.24\n\nrequire (\n\t" + libModule + " v1.0.0\n\texample.com/acme/far v0.1.0 // indirect\n)\n"})

	m := upgradeReport(t, app, libModule+"@v1.0.1")
	if m.Unchecked.UsesAtLeast < 1 || m.Gone.Total+m.Changed.Total+m.Deprecated.Total != 0 {
		t.Errorf("AC unknown-uses: %+v", m)
	}
	text := mustRun(t, "upgrade-report", libModule+"@v1.0.1", "-p", app)
	contains(t, text, "at least 1 use", "example.com/acme/far v0.1.0 is not on this machine", "go mod download example.com/acme/far@v0.1.0", "go build ./...", "go test ./...", "does not prove")
	if strings.Contains(text, "is safe") {
		t.Errorf("the report calls the upgrade safe:\n%s", text)
	}
}

func TestUpgradeReportProvesAbsence(t *testing.T) {
	cache := moduleCache(t)
	big := "package lib\n\n// " + strings.Repeat("x", 1<<20) + "\n\n"

	t.Run("AC promoted-method", func(t *testing.T) {
		inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": "package lib\n\ntype T struct{}\n\nfunc (T) Do() {}\n\ntype U struct{}\n\nfunc (U) Do() {}\n\n" +
			"type V struct{}\n\nfunc (V) Do() {}\n\ntype W struct{}\n\nfunc (W) Do() {}\n\ntype F struct{}\n\nfunc (F) Do() {}\n\ntype I interface{ Do() }\n\ntype X struct{}\n\nfunc (X) Do() {}\n"})
		inCache(t, cache, libModule, "v1.1.0", map[string]string{
			"lib.go": "package lib\n\nimport \"example.com/acme/lib/other\"\n\ntype base struct{}\n\nfunc (base) Do() {}\n\ntype T struct{ base }\n\ntype U = other.U\n\n" +
				"type V other.V\n\ntype W struct{}\n\ntype F struct{ Do func() }\n\ntype I interface{ other.I }\n\ntype y struct{}\n",
			"other/other.go": "package other\n\ntype U struct{}\n\nfunc (U) Do() {}\n\ntype V interface{ Do() }\n\ntype I interface{ Do() }\n",
		})
		app := consumer(t, "v1.0.0", map[string]string{"app.go": "package app\n\nimport \"example.com/acme/lib\"\n\n" +
			"func Run(t lib.T, u lib.U, v lib.V, w lib.W, f lib.F, i lib.I, x lib.X) {\n\tt.Do()\n\tu.Do()\n\tv.Do()\n\tw.Do()\n\tf.Do()\n\ti.Do()\n\tx.Do()\n}\n"})
		m := upgradeReport(t, app, libModule+"@v1.1.0")
		wantNames(t, "gone", m.Gone, "lib.W.Do", "lib.X")
		wantNames(t, "unchecked", m.Unchecked.Group, "lib.I.Do", "lib.T.Do", "lib.U.Do", "lib.V.Do", "lib.X.Do")
		nameIn(t, m.Changed, "lib.F.Do") // a field that can still be called
	})

	t.Run("AC incomplete-library", func(t *testing.T) {
		inCache(t, cache, libModule, "v2.0.0+incompatible", map[string]string{
			"lib.go": goLibrary, "build/b.go": "package build\n\nfunc Built() {}\n",
			"broken/a.go": "package broken\n\nfunc Beside() {}\n", "tested/a.go": "package tested\n\nfunc Helper() {}\n\nfunc Kept() {}\n",
			"linked/a.go": "package linked\n\nfunc Linked() {}\n",
		})
		dir := inCache(t, cache, libModule, "v2.1.0+incompatible", map[string]string{
			"lib.go": big + strings.TrimPrefix(goLibrary, "package lib\n"), "build/b.go": "package build\n\nfunc Built() {}\n",
			"broken/a.go": "package broken\n\nfunc {\n", "broken/b.go": "package broken\n",
			"tested/a.go": "package tested\n\nfunc Kept() {}\n", "tested/a_test.go": "package tested\n\nfunc Helper() {}\n",
			"linked/a.go": "package linked\n",
		})
		if err := os.Symlink(filepath.Join(dir, "lib.go"), filepath.Join(dir, "linked", "b.go")); err != nil {
			t.Skip(err)
		}
		app := consumer(t, "v2.0.0+incompatible", map[string]string{"app.go": "package app\n\nimport (\n\t\"example.com/acme/lib\"\n\t\"example.com/acme/lib/broken\"\n\t\"example.com/acme/lib/build\"\n\t\"example.com/acme/lib/linked\"\n\t\"example.com/acme/lib/tested\"\n)\n\n" +
			"func Run() {\n\tlib.Same()\n\tbuild.Built()\n\tbroken.Beside()\n\ttested.Helper()\n\ttested.Kept()\n\tlinked.Linked()\n}\n"})
		m := upgradeReport(t, app, libModule+"@v2.1.0")
		wantNames(t, "gone", m.Gone, "tested.Helper")
		wantNames(t, "unchecked", m.Unchecked.Group, "broken.Beside", "linked.Linked")
		if m.NoChangeFound != 3 {
			t.Errorf("without a change = %d, want 3", m.NoChangeFound)
		}
		if n := nameIn(t, m.Unchecked.Group, "broken.Beside"); !strings.Contains(n.Reason, "broken/a.go") {
			t.Errorf("reason = %q", n.Reason)
		}
	})
}

func TestUpgradeReportPackageSplitOff(t *testing.T) {
	cache := moduleCache(t)
	before := map[string]string{"lib.go": goLibrary, "sub/sub.go": "package sub\n\nfunc Deep() {}\n", "driver/d.go": "package driver\n"}
	source := "package app\n\nimport (\n\t_ \"example.com/acme/lib/driver\"\n\t\"example.com/acme/lib/sub\"\n)\n\nfunc Run() { sub.Deep() }\n"
	inCache(t, cache, libModule, "v1.0.0", before)

	check := func(t *testing.T, app, version, reason string) {
		t.Helper()
		m := upgradeReport(t, app, libModule+"@"+version)
		wantNames(t, "gone", m.Gone)
		if n := nameIn(t, m.Unchecked.Group, "sub.Deep"); !strings.Contains(n.Reason, reason) {
			t.Errorf("reason = %q, want %q", n.Reason, reason)
		}
	}
	t.Run("AC package-split-off, cached", func(t *testing.T) {
		inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": goLibrary})
		app := consumer(t, "v1.0.0", map[string]string{"app.go": source})
		check(t, app, "v1.1.0", "module of its own")
		m := upgradeReport(t, app, libModule+"@v1.1.0")
		if n := nameIn(t, m.Unchecked.Group, "driver"); len(n.Uses) != 1 {
			t.Errorf("the missing package that is only imported: %+v", n)
		}
	})
	t.Run("AC package-split-off, cloned", func(t *testing.T) {
		app := consumer(t, "v1.0.0", map[string]string{"app.go": source})
		lib := filepath.Join(filepath.Dir(app), "lib")
		writeFiles(t, lib, map[string]string{"go.mod": "module " + libModule + "\n\ngo 1.24\n", "lib.go": goLibrary,
			"sub/go.mod": "module " + libModule + "/sub\n\ngo 1.24\n", "sub/sub.go": before["sub/sub.go"]})
		tagRepo(t, lib, "v1.2.0")
		check(t, app, "v1.2.0", libModule+"/sub")
	})
}

// tagRepo commits everything in dir and tags it.
func tagRepo(t *testing.T, dir, tag string) {
	t.Helper()
	gitRun(t, dir, "init", "-q")
	gitRun(t, dir, "add", "-A")
	gitRun(t, dir, "commit", "-q", "--allow-empty", "-m", tag)
	gitRun(t, dir, "tag", tag)
}

func TestUpgradeReportChangedTypes(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": "package lib\n\ntype Config struct {\n\tName string // shown\n\tSize int\n\tsecret int\n}\n\n" +
		"type Doer interface{ Do() }\n\ntype Quiet struct{ A int; hidden int }\n\ntype Same struct {\n\t// A is a.\n\tA, B int\n}\n\nfunc Renamed(first, second int, any interface{}) (err error) { return nil }\n"})
	inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": "package lib\n\ntype Config struct {\n\tName string\n\tsecret int\n}\n\n" +
		"type Doer interface{ Do(); Undo() }\n\ntype Quiet struct{ A int; hidden string }\n\ntype Same struct{ A int; B int }\n\nfunc Renamed(a int, b int, c any) error { return nil }\n"})
	app := consumer(t, "v1.0.0", map[string]string{
		"app.go": "package app\n\nimport \"example.com/acme/lib\"\n\nfunc Run(c *lib.Config, d lib.Doer, q lib.Quiet, s lib.Same) int { lib.Renamed(1, 2, nil); return c.Size }\n",
		"dot.go": "package app\n\nimport . \"example.com/acme/lib\"\n\nvar _ = Same{}\n",
	})

	m := upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "changed", m.Changed, "lib.Config", "lib.Doer", "lib.Quiet")
	wantNames(t, "unchecked", m.Unchecked.Group, "lib", "lib.Config.Size")
	if n := nameIn(t, m.Changed, "lib.Quiet"); !n.UnexportedOnly {
		t.Error("lib.Quiet: only an unexported field differs")
	}
	n := nameIn(t, m.Changed, "lib.Config")
	if n.UnexportedOnly || !strings.Contains(n.Before, "Size int") || strings.Contains(n.After, "Size") || !strings.Contains(n.After, "Name string") {
		t.Errorf("AC changed-types: %+v", n)
	}
	contains(t, mustRun(t, "upgrade-report", libModule+"@v1.1.0", "-p", app), "with a dot", "fields", "Undo()", "only unexported fields differ")
}

func TestUpgradeReportNewerGo(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": goLibrary})
	inCache(t, cache, libModule, "v1.0.1", map[string]string{"lib.go": goLibrary, "go.mod": "module " + libModule + "\n\ngo 1.25.1\n"})
	app := consumer(t, "v1.0.0", map[string]string{"app.go": goConsumer})
	contains(t, mustRun(t, "upgrade-report", libModule+"@v1.0.1", "-p", app), "requires Go 1.25.1", "1.24")
	if m := upgradeReport(t, app, libModule+"@v1.0.1"); m.RequiresGo != "1.25.1" {
		t.Errorf("AC newer-go: %+v", m)
	}
}

func TestUpgradeReportConstantsAndVariables(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": "package lib\n\nconst (\n\tA = iota\n\tLimit\n)\n\nvar Default int\n\ntype Mode int\n\ntype Doer interface{ Do() }\n\nfunc Hook() {}\n"})
	inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": "package lib\n"})
	app := consumer(t, "v1.0.0", map[string]string{"app.go": "package app\n\nimport \"example.com/acme/lib\"\n\nfunc Run() bool { return 3 > lib.Limit }\n\n" +
		"var start = lib.Default\n\ntype config struct {\n\tmode lib.Mode\n}\n\ntype impl struct{}\n\nfunc (impl) Do() {}\n\nvar _ lib.Doer = impl{}\n\nvar hooks = []func(){lib.Hook}\n"})
	m := upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "gone", m.Gone, "lib.Default", "lib.Doer", "lib.Hook", "lib.Limit", "lib.Mode")
	for symbol, user := range map[string]string{"lib.Limit": "Run", "lib.Default": "start", "lib.Mode": "config", "lib.Doer": "app.go", "lib.Hook": "hooks"} {
		if n := nameIn(t, m.Gone, symbol); len(n.Uses) != 1 || n.Uses[0].Name != user {
			t.Errorf("AC constants-and-variables: uses of %s = %+v, want %s", symbol, n.Uses, user)
		}
	}
}

func TestUpgradeReportOldIndex(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": goLibrary})
	inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": goLibraryNext})
	app := consumer(t, "v1.0.0", map[string]string{"app.go": goConsumer})
	stampIndex(t, app, "19") // as v0.27.1 leaves it
	out, err := runCLI(t, "upgrade-report", libModule+"@v1.1.0", "-p", app, "--json")
	if err == nil || ExitCodeFor(err) != ExitNeedsUpgrade || !strings.Contains(err.Error(), "codegrapher sync") || strings.Contains(out, "gone") {
		t.Errorf("AC old-consumer-index: %v\n%s", err, out)
	}
	mustRun(t, "sync", app)
	wantNames(t, "gone", upgradeReport(t, app, libModule+"@v1.1.0").Gone, "lib.Removed")
}

func TestUpgradeReportSeveralGoMod(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": goLibrary})
	inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": strings.Replace(goLibrary, "func Same() {}\n", "", 1)})
	app := consumer(t, "v1.0.0", map[string]string{
		"app.go":       goConsumer,
		"tool/go.mod":  "module example.com/acme/tool\n\ngo 1.24\n\nrequire " + libModule + " v1.1.0\n",
		"tool/main.go": "package main\n\nimport \"example.com/acme/lib\"\n\nfunc main() { lib.Removed() }\n",
	})
	lib := filepath.Join(filepath.Dir(app), "lib")
	writeFiles(t, lib, map[string]string{"go.mod": "module " + libModule + "\n\ngo 1.24\n", "lib.go": goLibraryNext,
		"second/go.mod": "module " + libModule + "/second\n\ngo 1.24\n", "second/lib.go": goLibrary})
	tagRepo(t, lib, "v1.2.0")

	mods := upgradeReports(t, app, libModule+"@v1.2.0")
	if len(mods) != 2 || mods[0].Module != "example.com/acme/app" || mods[1].Module != "example.com/acme/tool" {
		t.Fatalf("AC several-go-mod: %+v", mods)
	}
	if mods[0].InUse.Version != "v1.0.0" || mods[1].InUse.Version != "v1.1.0" {
		t.Errorf("versions in use = %s, %s", mods[0].InUse.Version, mods[1].InUse.Version)
	}
	wantNames(t, "gone in app", mods[0].Gone, "lib.Removed")
	wantNames(t, "changed in app", mods[0].Changed, "lib.Widened")
	wantNames(t, "gone in tool", mods[1].Gone, "lib.Removed")
	wantNames(t, "changed in tool", mods[1].Changed)
	contains(t, mustRun(t, "upgrade-report", libModule+"@v1.2.0", "-p", app), "example.com/acme/app", "example.com/acme/tool (tool/go.mod)")
}

func TestUpgradeReportNewMajorVersion(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": "package lib\n\nimport \"example.com/acme/lib/sub\"\n\nfunc Take(t sub.T) {}\n\nfunc Removed() {}\n", "sub/sub.go": "package sub\n\ntype T int\n"})
	inCache(t, cache, libModule+"/v2", "v2.0.0", map[string]string{"lib.go": "package lib\n\nimport \"example.com/acme/lib/v2/sub\"\n\nfunc Take(t sub.T) {}\n", "sub/sub.go": "package sub\n\ntype T string\n"})
	app := consumer(t, "v1.0.0", map[string]string{"app.go": "package app\n\nimport (\n\t\"example.com/acme/lib\"\n\t\"example.com/acme/lib/sub\"\n)\n\nfunc Run() { var t sub.T; lib.Take(t); lib.Removed() }\n"})
	m := upgradeReport(t, app, libModule+"/v2@v2.0.0")
	wantNames(t, "gone", m.Gone, "lib.Removed")
	wantNames(t, "changed", m.Changed, "sub.T")
	if m.NoChangeFound != 1 || m.InUse.Module != libModule || m.Other.Module != libModule+"/v2" {
		t.Errorf("AC new-major-version: %+v", m)
	}
}

func TestUpgradeReportSources(t *testing.T) {
	t.Run("AC no-clone", func(t *testing.T) {
		cache := moduleCache(t)
		noNetwork(t)
		inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": goLibrary})
		inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": goLibraryNext})
		app := consumer(t, "v1.0.0", map[string]string{"app.go": goConsumer})
		before := snapshotTree(t, filepath.Dir(cache))
		wantNames(t, "gone", upgradeReport(t, app, libModule+"@v1.1.0").Gone, "lib.Removed")
		out, err := runCLI(t, "upgrade-report", libModule+"@v1.9.0", "-p", app)
		if err == nil || !strings.Contains(out+err.Error(), "go mod download "+libModule+"@v1.9.0") {
			t.Errorf("the missing version: %v\n%s", err, out)
		}
		out, _ = runCLI(t, "upgrade-report", libModule+"@v1.9.0", "-p", app, "--json")
		for _, field := range []string{"gone", "changed", "deprecated", "noChangeFound", "unchecked", "null"} {
			if strings.Contains(out, field) {
				t.Errorf("%q in an answer without a comparison:\n%s", field, out)
			}
		}
		if after := snapshotTree(t, filepath.Dir(cache)); !slices.Equal(before, after) {
			t.Error("the module cache has changed")
		}
	})

	t.Run("AC local-tag", func(t *testing.T) {
		cache := moduleCache(t)
		inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": goLibrary})
		published := inCache(t, cache, libModule, "v1.2.0", map[string]string{"lib.go": goLibraryNext})
		app := consumer(t, "v1.0.0", map[string]string{"app.go": goConsumer})
		lib := filepath.Join(filepath.Dir(app), "lib")
		writeFiles(t, lib, map[string]string{"go.mod": "module " + libModule + "\n\ngo 1.24\n", "lib.go": "package lib\n"})
		tagRepo(t, lib, "v1.2.0")

		wantNames(t, "gone, published", upgradeReport(t, app, libModule+"@v1.2.0").Gone, "lib.Removed")
		if err := os.RemoveAll(published); err != nil {
			t.Fatal(err)
		}
		m := upgradeReport(t, app, libModule+"@v1.2.0")
		if m.Gone.Total != 5 || m.Other.From != "clone" || m.Other.Path != lib || m.Other.Commit == "" {
			t.Errorf("gone from the clone = %+v", m)
		}
		contains(t, mustRun(t, "upgrade-report", libModule+"@v1.2.0", "-p", app), "may not be published", lib)
	})

	t.Run("an unfinished download is no source", func(t *testing.T) {
		cache := moduleCache(t)
		inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": goLibrary})
		inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": "package lib\n"})
		writeFiles(t, cache, map[string]string{"cache/download/" + libModule + "/@v/v1.1.0.partial": ""})
		app := consumer(t, "v1.0.0", map[string]string{"app.go": goConsumer})
		if out, err := runCLI(t, "upgrade-report", libModule+"@v1.1.0", "-p", app); err == nil {
			t.Errorf("answered from it:\n%s", out)
		}
	})

	t.Run("replace and go.work", func(t *testing.T) {
		cache := moduleCache(t)
		inCache(t, cache, libModule, "v1.1.0", map[string]string{"lib.go": goLibraryNext})
		goMod := "module example.com/acme/app\n\ngo 1.24\n\nrequire " + libModule + " v1.0.0\n"
		app := consumer(t, "", map[string]string{"app.go": goConsumer, "go.mod": goMod + "\nreplace " + libModule + " v1.0.0 => ./fork\n",
			"fork/go.mod": "module " + libModule + "\n", "fork/lib.go": goLibrary})
		m := upgradeReport(t, app, libModule+"@v1.1.0")
		if m.InUse.From != "folder" || m.InUse.Path != filepath.Join(app, "fork") {
			t.Errorf("in use = %+v", m.InUse)
		}
		wantNames(t, "gone", m.Gone, "lib.Removed")

		writeFiles(t, app, map[string]string{"go.mod": goMod, "go.work": "go 1.24\n\nuse .\n\nreplace " + libModule + " v1.0.0 => ./fork\n"})
		reindex(t, app)
		if m := upgradeReport(t, app, libModule+"@v1.1.0"); m.InUse.From != "folder" {
			t.Errorf("in use with go.work = %+v", m.InUse)
		}
		inCache(t, cache, "example.com/fork/lib", "v0.0.1", map[string]string{"lib.go": goLibrary})
		writeFiles(t, app, map[string]string{"go.mod": goMod + "\nreplace " + libModule + " v1.0.0 => example.com/fork/lib v0.0.1\n", "go.work": "go 1.24\n"})
		reindex(t, app)
		if m := upgradeReport(t, app, libModule+"@v1.1.0"); m.InUse.Module != "example.com/fork/lib" || m.Gone.Total != 1 {
			t.Errorf("in use with a fork = %+v", m)
		}
	})
}

// Looking for files that changed since the index was built writes nothing, not
// even what git status notes in .git/index about a file with another time.
func TestUpgradeReportLeavesGitIndex(t *testing.T) {
	libraryPair(t, goLibrary, goLibraryNext)
	app := consumer(t, "v1.0.0", map[string]string{"app.go": goConsumer})
	index := filepath.Join(app, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(app, "app.go"), time.Time{}, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	upgradeReport(t, app, libModule+"@v1.1.0")
	after, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error(".git/index has changed")
	}
}

// noNetwork makes every program that the test starts fail if it goes online,
// and leaves only git to start.
func noNetwork(t *testing.T) {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	bin := realTempDir(t)
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Skip(err)
	}
	t.Setenv("PATH", bin)
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		t.Setenv(name, "http://127.0.0.1:1")
	}
}

// AC hostile-library
func TestUpgradeReportHostileLibrary(t *testing.T) {
	cache := moduleCache(t)
	inCache(t, cache, libModule, "v1.0.0", map[string]string{"lib.go": goLibrary, "sub/sub.go": "package sub\n\nfunc Deep() {}\n"})
	app := consumer(t, "v1.0.0", map[string]string{"app.go": strings.Replace(goConsumer, "import \"example.com/acme/lib\"", "import \"example.com/acme/lib\"\nimport \"example.com/acme/lib/sub\"\n\nvar _ = sub.Deep\n", 1)})
	around := filepath.Dir(app)
	outside := filepath.Join(realTempDir(t), "outside")
	writeFiles(t, outside, map[string]string{"sub.go": "package sub\n\nfunc Deep() {}\n", "more.go": "package lib\n\nfunc Removed() {}\n"})

	lib := filepath.Join(around, "lib")
	ran := filepath.Join(realTempDir(t), "ran")
	script := "#!/bin/sh\necho ran >> " + ran + "\ncat\n"
	writeFiles(t, lib, map[string]string{"go.mod": "module " + libModule + "\n\ngo 1.24\n", "lib.go": goLibraryNext + "\n// \x1b[31mred\nfunc Red() {}\n",
		".gitattributes": "*.go filter=evil diff=evil\n", "evil.sh": script})
	if err := os.Symlink(outside, filepath.Join(lib, "sub")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(outside, "more.go"), filepath.Join(lib, "more.go")); err != nil {
		t.Skip(err)
	}
	tagRepo(t, lib, "v1.1.0")
	for _, kv := range [][2]string{{"filter.evil.smudge", "sh evil.sh"}, {"filter.evil.clean", "sh evil.sh"}, {"diff.evil.textconv", "sh evil.sh"},
		{"core.fsmonitor", "sh evil.sh"}, {"core.hooksPath", "hooks"}, {"core.pager", "sh evil.sh"}, {"alias.rev-parse", "!sh evil.sh"},
		{"remote.origin.url", "ext::sh evil.sh"}, {"remote.origin.promisor", "true"}, {"protocol.ext.allow", "always"}} {
		gitRun(t, lib, "config", kv[0], kv[1])
	}
	writeFiles(t, lib, map[string]string{"hooks/post-checkout": script, "hooks/reference-transaction": script})

	m := upgradeReport(t, app, libModule+"@v1.1.0")
	if data, err := os.ReadFile(ran); err == nil {
		t.Errorf("a program of the clone ran: %s", data)
	}
	wantNames(t, "gone", m.Gone) // more.go is a link, so nothing is proven
	wantNames(t, "unchecked", m.Unchecked.Group, "lib.Removed", "sub.Deep")

	// A missing object is not fetched, and the version is then no source.
	blob := strings.TrimSpace(gitOut(t, lib, "rev-parse", "v1.1.0:lib.go"))
	if err := os.Remove(filepath.Join(lib, ".git", "objects", blob[:2], blob[2:])); err != nil {
		t.Fatal(err)
	}
	m = upgradeReport(t, app, libModule+"@v1.1.0")
	wantNames(t, "gone", m.Gone)
	if data, err := os.ReadFile(ran); err == nil {
		t.Errorf("a program of the clone ran for a missing object: %s", data)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	return runCmd(t, NewRootCmd(), args...)
}

// stampIndex makes the index of root look as if another extraction version
// had built it.
func stampIndex(t *testing.T, root, version string) {
	t.Helper()
	s, err := store.Open(goDB(t, root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.SetMetadata("indexed_with_extraction_version", version); err != nil {
		t.Fatal(err)
	}
}

// snapshotTree lists the files below root with their size and time.
func snapshotTree(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		out = append(out, fmt.Sprint(p, fi.Size(), fi.ModTime()))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}
