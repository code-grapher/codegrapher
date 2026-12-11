package gitexec

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestBindEnvRelease(t *testing.T) {
	root := t.TempDir()
	if Env(root) != nil {
		t.Fatal("unbound root has env")
	}
	release, err := Bind(root, []string{"A=1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := Env(filepath.Join(root, "sub", "dir")); len(got) != 1 || got[0] != "A=1" {
		t.Fatalf("Env(sub) = %v", got)
	}
	if got := Env(root); len(got) != 1 {
		t.Fatalf("Env(root) = %v", got)
	}
	if Env(root+"-sibling") != nil {
		t.Fatal("sibling with shared prefix matched")
	}
	if _, err := Bind(root, nil); !errors.Is(err, ErrAlreadyBound) {
		t.Fatalf("second Bind err = %v", err)
	}
	release()
	release() // idempotent
	if Env(root) != nil {
		t.Fatal("env survives release")
	}
}

func TestDeepestBindingWins(t *testing.T) {
	outer := t.TempDir()
	inner := filepath.Join(outer, "work", "job1")
	r1, err := Bind(outer, []string{"WHO=outer"})
	if err != nil {
		t.Fatal(err)
	}
	defer r1()
	r2, err := Bind(inner, []string{"WHO=inner"})
	if err != nil {
		t.Fatal(err)
	}
	defer r2()
	if got := Env(filepath.Join(inner, "x")); got[0] != "WHO=inner" {
		t.Fatalf("got %v", got)
	}
	if got := Env(filepath.Join(outer, "work", "job2")); got[0] != "WHO=outer" {
		t.Fatalf("got %v", got)
	}
}

func TestRootSeparatorSuffix(t *testing.T) {
	if !within("/a/b", "/") || within("/ab", "/a") || !within("/a/b", "/a") {
		t.Fatal("within")
	}
}

func TestAbsErrors(t *testing.T) {
	old := absPath
	absPath = func(string) (string, error) { return "", errors.New("boom") }
	defer func() { absPath = old }()
	if _, err := Bind("x", nil); err == nil {
		t.Fatal("Bind accepted abs error")
	}
	if Env("x") != nil {
		t.Fatal("Env with abs error")
	}
}

func TestWithEnvStripsTracingAndOverrides(t *testing.T) {
	base := []string{"PATH=/bin", "GIT_TRACE=1", "GIT_TRACE_CURL=1", "GIT_CURL_VERBOSE=1", "GIT_CONFIG_COUNT=9", "GIT_CONFIG_KEY_0=x", "A=old", "NOEQ"}
	got := WithEnv(base, []string{"A=new"})
	want := []string{"PATH=/bin", "NOEQ", "A=new"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestCommandWithoutBindingInheritsEnv(t *testing.T) {
	cmd := Command(t.TempDir(), "version")
	if cmd.Env != nil {
		t.Fatal("unbound command got an explicit env")
	}
	if cmd.Args[1] != "-C" || cmd.Args[3] != "version" {
		t.Fatalf("args %v", cmd.Args)
	}
}

// TestCredentialReachesGitProcessOnly proves a real git child sees the bound
// header through GIT_CONFIG_COUNT, while the host environment and the
// repository config stay free of it.
func TestCredentialReachesGitProcessOnly(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	header := BasicAuthHeader("x-access-token", "ghs_secret")
	t.Setenv("GIT_TRACE", "1")
	release, err := Bind(root, ExtraHeaderEnv("https://github.com/", header))
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	out, err := CommandContext(context.Background(), root, "config", "--get", "http.https://github.com/.extraheader").Output()
	if err != nil {
		t.Fatalf("git config: %v", err)
	}
	if strings.TrimSpace(string(out)) != header {
		t.Fatalf("git saw %q", out)
	}
	helper, _ := Command(root, "config", "--get", "credential.helper").Output()
	if strings.TrimSpace(string(helper)) != "" {
		t.Fatalf("credential helper not disabled: %q", helper)
	}
	if os.Getenv("GIT_CONFIG_COUNT") != "" {
		t.Fatal("host environment modified")
	}
	cfg, err := os.ReadFile(filepath.Join(root, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), "ghs_secret") || strings.Contains(string(cfg), "extraheader") {
		t.Fatal("credential written to config")
	}
}

func TestExtraHeaderEnvShape(t *testing.T) {
	env := ExtraHeaderEnv("https://github.com/", "H")
	want := []string{
		"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=http.https://github.com/.extraheader", "GIT_CONFIG_VALUE_0=H",
		"GIT_CONFIG_KEY_1=credential.helper", "GIT_CONFIG_VALUE_1=",
	}
	if strings.Join(env, "|") != strings.Join(want, "|") {
		t.Fatalf("got %v", env)
	}
	if BasicAuthHeader("u", "p") != "Authorization: Basic dTpw" {
		t.Fatal(BasicAuthHeader("u", "p"))
	}
}

// TestEveryEngineGitCallGoesThroughTheSeam fails when a library file starts
// git with os/exec directly, which would bypass the job's credential.
func TestEveryEngineGitCallGoesThroughTheSeam(t *testing.T) {
	moduleRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	var offenders []string
	err = filepath.WalkDir(moduleRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(moduleRoot, path)
		if d.IsDir() {
			switch d.Name() {
			case "benchmarks", "testdata", "vendor", "node_modules", ".git":
				return filepath.SkipDir
			}
			if rel == "gitexec" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Command" && sel.Sel.Name != "CommandContext") {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "exec" {
				return true
			}
			for _, a := range call.Args {
				if lit, ok := a.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if v, _ := strconv.Unquote(lit.Value); v == "git" {
						offenders = append(offenders, rel)
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Fatalf("git started outside gitexec in: %v", offenders)
	}
}
