package cli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"

	"github.com/specscore/codegrapher/internal/golib"
	"github.com/specscore/codegrapher/internal/upgrade"
)

// TestUpgradeReportGoneIsTrue is AC gone-is-true: real upgrades of public
// libraries, each checked against Go's own type checker. It needs the network
// for go mod download, and so runs only with CODEGRAPH_EXTERNAL_CORPUS=1. It
// logs the errors that the report did not announce.
func TestUpgradeReportGoneIsTrue(t *testing.T) {
	if os.Getenv("CODEGRAPH_EXTERNAL_CORPUS") != "1" {
		t.Skip("needs network; set CODEGRAPH_EXTERNAL_CORPUS=1 to run")
	}
	for _, c := range []struct {
		consumer string // a module, or else Go code that uses the version from
		from, to string
		gone     int
	}{
		{"github.com/charmbracelet/glow@v1.5.1", "github.com/charmbracelet/glamour", "github.com/charmbracelet/glamour@v1.0.0", 1},
		{"github.com/jesseduffield/lazydocker@v0.23.1", "github.com/docker/docker", "github.com/docker/docker@v28.5.2+incompatible", 10},
		{"github.com/git-chglog/git-chglog@v0.15.4", "github.com/urfave/cli/v2", "github.com/urfave/cli/v3@v3.6.0", 4},
		// Chosen for methods that were removed, moved or declared in another way.
		{cueConsumer, "cuelang.org/go@v0.3.2", "cuelang.org/go@v0.4.0", 0},
		{"github.com/open-policy-agent/conftest@v0.25.0", "github.com/open-policy-agent/opa", "github.com/open-policy-agent/opa@v0.44.0", 0},
		{"github.com/opencontainers/umoci@v0.4.7", "github.com/urfave/cli", "github.com/urfave/cli/v2@v2.25.7", 0},
		{"github.com/charmbracelet/glow@v1.4.0", "github.com/charmbracelet/bubbles", "github.com/charmbracelet/bubbles@v0.18.0", 3},
		{"github.com/caddyserver/caddy/v2@v2.3.0", "github.com/caddyserver/certmagic", "github.com/caddyserver/certmagic@v0.17.0", 3},
		{"github.com/derailed/k9s@v0.24.0", "github.com/derailed/tview", "github.com/derailed/tview@v0.8.5", 0},
		{"github.com/georgysavva/scany@v1.2.1", "github.com/jackc/pgx/v4", "github.com/jackc/pgx/v5@v5.5.0", 1},
		{"github.com/spf13/viper@v1.8.1", "github.com/pelletier/go-toml", "github.com/pelletier/go-toml/v2@v2.0.6", 2},
	} {
		t.Run(c.from, func(t *testing.T) {
			root := filepath.Join(realTempDir(t), "consumer")
			if from, version, ok := strings.Cut(c.from, "@"); ok {
				writeFiles(t, root, map[string]string{"main.go": c.consumer, "go.mod": "module example.com/consumer\n\ngo 1.21\n\nrequire " + from + " " + version + "\n"})
				goRun(t, root, "mod", "tidy")
				c.from = from
			} else {
				copyModule(t, root, c.consumer)
			}
			if err := os.RemoveAll(filepath.Join(root, "vendor")); err != nil {
				t.Fatal(err)
			}
			inUse := strings.TrimSpace(goRun(t, root, "list", "-m", "-f", "{{.Path}}@{{.Version}}", c.from))
			goRun(t, root, "mod", "download", inUse, c.to)
			goRun(t, root, "mod", "download") // or the types from there are not known
			mustRun(t, "init", root)
			t.Setenv("GOMODCACHE", strings.TrimSpace(goRun(t, root, "env", "GOMODCACHE")))
			report := upgradeReport(t, root, c.to, "--limit", "0")
			if report.Missing != nil {
				t.Fatalf("no report: %+v", report.Missing)
			}
			if report.Gone.Total != c.gone {
				t.Errorf("%d names gone, want %d: %v", report.Gone.Total, c.gone, namesIn(report.Gone))
			}

			before := compileErrors(t, root)
			if len(before) > 0 {
				t.Fatalf("does not compile before the upgrade: %v", before)
			}
			module, _, _ := strings.Cut(c.to, "@")
			if module != c.from {
				changeImports(t, root, c.from, module)
			}
			goRun(t, root, "get", c.to)
			goRun(t, root, "mod", "tidy", "-e")
			after := compileErrors(t, root)

			// The compiler does not repeat itself on a value whose type is gone.
			target, version, _ := strings.Cut(c.to, "@")
			library := golib.Cached(golib.CacheDir(), target, version)
			typeGone := func(n upgrade.Name) bool {
				return n.Receiver != "" && len(library.Package(strings.Trim(strings.TrimPrefix(n.Package, report.Requires), "/")).Lookup("", n.Receiver)) == 0
			}
			announced := map[string]bool{}
			for _, n := range report.Gone.Names {
				for _, u := range n.Uses {
					at := fmt.Sprintf("%s:%d", u.FilePath, u.Line)
					announced[at] = true
					if after[at] == nil && !typeGone(n) {
						t.Errorf("%s is said to be gone, but compiles at %s", n.Symbol, at)
					}
				}
			}
			for _, n := range report.Changed.Names {
				for _, u := range n.Uses {
					announced[fmt.Sprintf("%s:%d", u.FilePath, u.Line)] = true
				}
			}
			t.Logf("%s: %d gone, %d changed, at least %d uses unchecked; the compiler complains about %d lines",
				inUse, report.Gone.Total, report.Changed.Total, report.Unchecked.UsesAtLeast, len(after))
			// What the compiler does not find must not pass for unchanged.
			listed := map[string]bool{}
			for _, n := range slices.Concat(report.Gone.Names, report.Changed.Names, report.Unchecked.Names) {
				for _, name := range append(n.ChangedFields, n.Name) {
					listed[name] = true
				}
			}
			for _, at := range slices.Sorted(maps.Keys(after)) {
				for _, message := range after[at] {
					if m := notFound.FindStringSubmatch(message); m != nil && !listed[cmp.Or(m[1], m[2], m[3])] {
						t.Errorf("not in the report: %s: %s", at, message)
					}
				}
				if !announced[at] {
					t.Logf("not announced at this line: %s: %s", at, strings.Join(after[at], "; "))
				}
			}
		})
	}
}

// notFound matches the errors about a name that does not exist.
var notFound = regexp.MustCompile(`(\w+) undefined \(type|^undefined: \w+\.(\w+)|^unknown field (\w+) in struct literal`)

// cueConsumer uses methods that v0.4.0 declares on another name for the type.
const cueConsumer = `package main

import (
	"fmt"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/build"
)

func main() {
	var r cue.Runtime
	inst, err := r.Compile("a.cue", "a: b: 1")
	if err != nil {
		panic(err)
	}
	fmt.Println(inst.Lookup("a", "b"), inst.LookupDef("c"), inst.Value().Lookup("a"), inst.Doc())
	fmt.Println(cue.Build([]*build.Instance{})[0].Err)
}
`

func copyModule(t *testing.T, root, version string) {
	t.Helper()
	var consumer struct{ Dir string }
	if err := json.Unmarshal([]byte(goRun(t, t.TempDir(), "mod", "download", "-json", version)), &consumer); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(root, os.DirFS(consumer.Dir)); err != nil {
		t.Fatal(err)
	}
	if err := filepath.WalkDir(root, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Chmod(p, 0o755)
	}); err != nil {
		t.Fatal(err)
	}
}

// goRun runs the real go command; private modules never reach a public service.
func goRun(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "PWD="+dir)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return string(out)
}

// compileErrors returns what the type checker says about the module's own code,
// tests included, by file:line. Unlike go build it goes on after an error.
func compileErrors(t *testing.T, root string) map[string][]string {
	t.Helper()
	pkgs, err := packages.Load(&packages.Config{Dir: root, Tests: true,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedImports | packages.NeedDeps |
			packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedTypesSizes,
		Env: append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off", "PWD="+root)}, "./...")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	add := func(file string, line int, message string) {
		if rel, err := filepath.Rel(root, file); err == nil {
			file = filepath.ToSlash(rel)
		}
		at := fmt.Sprintf("%s:%d", file, line)
		if !slices.Contains(out[at], message) {
			out[at] = append(out[at], message)
		}
	}
	for _, p := range pkgs {
		for _, e := range p.TypeErrors {
			at := e.Fset.Position(e.Pos)
			add(at.Filename, at.Line, e.Msg)
		}
		for _, e := range p.Errors {
			if e.Kind != packages.TypeError {
				add(p.PkgPath, 0, e.Error())
			}
		}
	}
	return out
}

func changeImports(t *testing.T, root, from, to string) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".go" {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(p, bytes.ReplaceAll(data, []byte(`"`+from), []byte(`"`+to)), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}
