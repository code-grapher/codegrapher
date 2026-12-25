package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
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
		consumer, from, to string
		gone               int
	}{
		{"github.com/charmbracelet/glow@v1.5.1", "github.com/charmbracelet/glamour", "github.com/charmbracelet/glamour@v1.0.0", 1},
		{"github.com/jesseduffield/lazydocker@v0.23.1", "github.com/docker/docker", "github.com/docker/docker@v28.5.2+incompatible", 10},
		{"github.com/git-chglog/git-chglog@v0.15.4", "github.com/urfave/cli/v2", "github.com/urfave/cli/v3@v3.6.0", 8},
	} {
		t.Run(c.from, func(t *testing.T) {
			var consumer struct{ Dir string }
			if err := json.Unmarshal([]byte(goRun(t, t.TempDir(), "mod", "download", "-json", c.consumer)), &consumer); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(realTempDir(t), "consumer")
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
			if err := os.RemoveAll(filepath.Join(root, "vendor")); err != nil {
				t.Fatal(err)
			}
			inUse := strings.TrimSpace(goRun(t, root, "list", "-m", "-f", "{{.Path}}@{{.Version}}", c.from))
			goRun(t, root, "mod", "download", inUse, c.to)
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

			gone := map[string]bool{}
			for _, n := range report.Gone.Names {
				gone[n.Package+"."+n.Name] = true
			}
			announced := map[string]bool{}
			for _, n := range report.Gone.Names {
				for _, u := range n.Uses {
					at := fmt.Sprintf("%s:%d", u.FilePath, u.Line)
					announced[at] = true
					// The compiler does not repeat itself on a value whose type is gone.
					if after[at] == nil && (n.Receiver == "" || !gone[n.Package+"."+n.Receiver]) {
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
			for _, at := range slices.Sorted(maps.Keys(after)) {
				if !announced[at] {
					t.Logf("not announced at this line: %s: %s", at, strings.Join(after[at], "; "))
				}
			}
		})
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
