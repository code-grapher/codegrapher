package cli

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"strings"
	"testing"
)

func runUsage(t *testing.T, args ...string) UsageResult {
	t.Helper()
	out := mustRun(t, append(append([]string{"usage"}, args...), "--json")...)
	var r UsageResult
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return r
}

func TestUsage(t *testing.T) {
	dir := realTempDir(t)
	t.Setenv("CODEGRAPHER_REPOS", "")
	core := repo(t, filepath.Join(dir, "core"), map[string]string{"go.mod": coreMod, "core.go": coreSrc + "\ntype Options struct{ Name string }\n\nvar Default int\n\nfunc Unused() {}\n",
		"internal/x/x.go": "package x\n\nfunc Hidden() {}\n", "cmd/tool/main.go": "package main\n\nfunc Main() {}\n",
		"core_test.go": "package core\n\nfunc Helper() {}\n"})
	appRepo(t, filepath.Join(dir, "app"))
	repo(t, filepath.Join(dir, "tool"), map[string]string{"go.mod": requireCore("example.com/acme/tool", "v1.3.0"),
		"tool.go": "package tool\n\nimport \"example.com/acme/core\"\n\nfunc Use() { core.Greet() }\n\nfunc Name(o core.Options) (string, int) { return o.Name, core.Default }\n\n" +
			"func Far() string { c := core.New(); return c.Title }\n",
		"tool_test.go": "package tool\n\nimport \"example.com/acme/core\"\n\nfunc check() { core.Greet() }\n"})
	repo(t, filepath.Join(dir, "third"), map[string]string{"go.mod": requireCore("example.com/acme/third", "v1.3.0"), "third.go": "package third\n"})
	bare := filepath.Join(dir, "bare")
	writeFiles(t, bare, map[string]string{"go.mod": requireCore("example.com/acme/bare", "v1.0.0"), "bare.go": appSrc})
	gitRun(t, bare, "init", "-q")

	t.Run("AC author-sees-versions", func(t *testing.T) {
		r := runUsage(t, "Greet", "-p", core)
		if len(r.Used.Names) != 1 {
			t.Fatalf("answer = %+v", r)
		}
		n := r.Used.Names[0]
		wantRefs(t, n.Users, "app:app.go:5:Run", "tool:tool.go:5:Use", "tool:tool_test.go:5:check")
		if r.FieldUses != 0 {
			t.Errorf("a function has no fields, but %d uses of some may be missing", r.FieldUses)
		}
		if n.Uses != 3 || n.TestUses != 1 || n.Repositories != 2 || r.Asked != 3 {
			t.Errorf("counts = %+v, asked %d", n, r.Asked)
		}
		versions := map[string]string{}
		for _, repo := range r.Repositories {
			for _, q := range repo.Requires {
				versions[repo.Name] = q.Version
			}
		}
		if versions["app"] != "v1.0.0" || versions["tool"] != "v1.3.0" || versions["third"] != "v1.3.0" || len(r.Repositories) != 3 {
			t.Errorf("versions = %v", versions)
		}
		if len(r.Skipped) != 1 || r.Skipped[0].Path != bare {
			t.Errorf("skipped = %+v", r.Skipped)
		}
		contains(t, mustRun(t, "usage", "Greet", "-p", core), "requires example.com/acme/core v1.3.0", "Skipped "+bare, "tool.go:5", "3 users, 1 of them in tests in 2 of them")
	})

	t.Run("AC no-use-found", func(t *testing.T) {
		out := mustRun(t, "usage", "Unused", "-p", core)
		contains(t, out, "No use found in 3 repositories that require this module: core.Unused")
		if strings.Contains(strings.ToLower(out), "is unused") {
			t.Errorf("called unused:\n%s", out)
		}
	})

	t.Run("all names", func(t *testing.T) {
		r := runUsage(t, "-p", core)
		uses := map[string]int{}
		for _, n := range append(r.Used.Names, r.Unused.Names...) {
			uses[n.Symbol] = n.Uses
		}
		want := map[string]int{"core.Greet": 3, "core.New": 2, "core.Client": 1, "core.Client.Send": 1, "core.Options": 1, "core.Default": 1, "core.Unused": 0}
		for name, n := range want {
			if got, ok := uses[name]; !ok || got != n {
				t.Errorf("%s has %d uses, want %d", name, got, n)
			}
		}
		if len(uses) != len(want) || r.Used.Names[0].Symbol != "core.Greet" || r.Used.Names[0].Users != nil {
			t.Errorf("names = %v, first %+v", uses, r.Used.Names[0])
		}
		if r.UnlinkedCalls == nil || *r.UnlinkedCalls != 1 || r.FieldUses != 1 {
			t.Errorf("unlinked = %v, fields = %d", r.UnlinkedCalls, r.FieldUses)
		}
		if r := runUsage(t, "-p", core, "--limit", "2"); len(r.Used.Names) != 2 || !r.Used.Truncated || r.Used.Total != 6 {
			t.Errorf("limited = %+v", r.Used)
		}
		contains(t, mustRun(t, "usage", "-p", core, "--limit", "2"), "6 of 7", "first 2 shown, --limit 0 shows all")
	})

	t.Run("names", func(t *testing.T) {
		for _, name := range []string{"Send", "Client.Send", "Client::Send", "core.Client.Send", "example.com/acme/core.Client.Send"} {
			if r := runUsage(t, name, "-p", core); r.Used.Total != 1 {
				t.Errorf("%s: %+v", name, r.Used)
			}
		}
		for _, name := range []string{"Hidden", "Main", "Helper", "inner", "Nothing", "end"} {
			if out, err := runCLI(t, "usage", name, "-p", core); err == nil {
				t.Errorf("%s is answered:\n%s", name, out)
			}
		}
	})
}

// AC nested-replace: Go ignores a directive for a module that nothing requires.
func TestUsageNestedReplace(t *testing.T) {
	const nested = libModule + "/sub"
	const sub = "package sub\n\nfunc F() {}\n"
	const users = "app:app.go:5:Run"
	fork := map[string]string{"x/go.mod": "module " + nested + "\n", "x/sub.go": sub}
	for _, c := range []struct {
		what, more string
		app, lib   map[string]string // more files
		want       string            // the user of F in the library; "" for none
	}{
		{"no directive", "", nil, nil, users},
		{"no directive, a clone of the module", "", fork, nil, users},
		{"a folder", "replace " + nested + " => ./x\n", fork, nil, users},
		{"a folder that is not there", "replace " + nested + " => ../gone\n", nil, nil, users},
		{"a folder for a version", "replace " + nested + " v0.1.0 => ./x\n", fork, nil, users},
		{"a module", "replace " + nested + " => example.com/acme/fork v0.1.0\n", nil, nil, users},
		{"required", "require " + nested + " v0.1.0\n\nreplace " + nested + " => ./x\n", fork, nil, ""},
		// Go would not build this without a go.work, which can require it.
		{"a module of its own in the library", "", nil, map[string]string{"sub/go.mod": "module " + nested + "\n"}, users},
		{"a module of its own, replaced", "replace " + nested + " => ./x\n", fork, map[string]string{"sub/go.mod": "module " + nested + "\n"}, ""},
	} {
		t.Run(c.what, func(t *testing.T) {
			dir := realTempDir(t)
			t.Setenv("CODEGRAPHER_REPOS", "")
			libFiles := map[string]string{"go.mod": "module " + libModule + "\n\ngo 1.24\n", "lib.go": "package lib\n", "sub/sub.go": sub}
			maps.Copy(libFiles, c.lib)
			lib := repo(t, filepath.Join(dir, "lib"), libFiles)
			appFiles := map[string]string{"go.mod": "module example.com/acme/app\n\ngo 1.24\n\nrequire " + libModule + " v1.0.0\n\n" + c.more,
				"app.go": "package app\n\nimport \"" + nested + "\"\n\nfunc Run() { sub.F() }\n"}
			maps.Copy(appFiles, c.app)
			repo(t, filepath.Join(dir, "app"), appFiles)
			r := runUsage(t, "sub.F", "-p", lib)
			var got []string
			for _, n := range r.Used.Names {
				got = append(got, refStrings(n.Users)...)
			}
			if strings.Join(got, " ") != c.want {
				t.Errorf("users = %q, want %q", got, c.want)
			}
			if len(r.Skipped) != 0 {
				t.Errorf("skipped = %+v", r.Skipped)
			}
		})
	}
}
