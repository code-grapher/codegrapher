package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/internal/storetest"
	"github.com/specscore/codegrapher/store"
	"github.com/spf13/cobra"
)

// indexReaders gives the arguments with which each command that answers from the
// index runs on the project "ROOT". A command that saves what it reads refuses
// to do so.
var indexReaders = map[string]struct {
	args    []string
	refuses bool
}{
	"status":              {args: []string{"--path", "ROOT"}},
	"query":               {args: []string{"New", "--path", "ROOT"}},
	"node":                {args: []string{"New", "--path", "ROOT"}},
	"path":                {args: []string{"New", "Close", "--path", "ROOT"}},
	"stacktrace":          {args: []string{"ROOT/trace.txt", "--path", "ROOT"}},
	"files":               {args: []string{"--path", "ROOT"}},
	"callers":             {args: []string{"New", "--path", "ROOT"}},
	"callees":             {args: []string{"New", "--path", "ROOT"}},
	"impact":              {args: []string{"New", "--path", "ROOT"}},
	"context":             {args: []string{"New", "--path", "ROOT"}},
	"affected":            {args: []string{"internal/store/store.go", "--path", "ROOT"}},
	"trace":               {args: []string{"feature/none", "--root", "ROOT"}},
	"coverage targets":    {args: []string{"--root", "ROOT"}},
	"intel symbol":        {args: []string{"New", "ROOT"}},
	"intel component":     {args: []string{"internal/store", "ROOT"}},
	"intel architecture":  {args: []string{"ROOT"}},
	"intel impact":        {args: []string{"New", "ROOT"}},
	"intel task":          {args: []string{"store", "ROOT"}},
	"intel expand":        {args: []string{"none", "ROOT"}},
	"intel review-packet": {args: []string{"ROOT", "--target", "New"}},
	"upgrade-report":      {args: []string{"example.com/lib@v1.0.0", "--path", "ROOT"}, refuses: true},
	"usage":               {args: []string{"--path", "ROOT"}, refuses: true},
	"export":              {args: []string{"ROOT", "--out", "ROOT/out"}, refuses: true},
	"coverage":            {args: []string{"ROOT/cover.out", "--root", "ROOT"}, refuses: true},
}

// notIndexReaders lists all other commands and why they need no warning.
var notIndexReaders = map[string]string{
	"serve":             "its MCP tools and HTTP responses are tested in mcp and browserapi",
	"daemon status":     "reports the owner's health, tested in freshness",
	"daemon start":      "waits for an update of the index",
	"daemon restart":    "waits for an update of the index",
	"daemon stop":       "reads no index",
	"daemon _run":       "updates the index",
	"init":              "updates the index",
	"index":             "updates the index",
	"sync":              "updates the index",
	"watch":             "updates the index",
	"import":            "replaces the index",
	"uninit":            "removes the index",
	"unlock":            "reads no index",
	"compare":           "reads Git, not the index",
	"intel cache stats": "reads the cache, which takes no brief from an incomplete index",
	"intel cache clear": "reads no index",
	"install":           "reads no index",
	"upgrade":           "reads no index",
	"self-update":       "reads no index",
	"skills sync":       "reads no index",
	"_read-library":     "part of upgrade-report, which checks the index",
	"version":           "reads no index",
}

func runnableCommands(cmd *cobra.Command, path string) []string {
	var out []string
	if cmd.Runnable() && path != "" {
		out = append(out, path)
	}
	for _, sub := range cmd.Commands() {
		out = append(out, runnableCommands(sub, strings.TrimSpace(path+" "+sub.Name()))...)
	}
	return out
}

// Every command must be listed above, so that a new one cannot forget the warning.
func TestEveryCommandWarnsAboutIncompleteIndex(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	commands := runnableCommands(NewRootCmd(), "")
	for _, name := range commands {
		if _, reads := indexReaders[name]; !reads && notIndexReaders[name] == "" {
			t.Errorf("%q is neither in indexReaders nor in notIndexReaders", name)
		}
	}
	listed := slices.AppendSeq(slices.Collect(maps.Keys(indexReaders)), maps.Keys(notIndexReaders))
	for _, name := range listed {
		if !slices.Contains(commands, name) {
			t.Errorf("no command %q", name)
		}
	}

	fixture := func(t *testing.T) string {
		root := indexedFixture(t)
		for name, content := range map[string]string{
			"trace.txt": "\tat New (internal/store/store.go:10:1)\n",
			"cover.out": "mode: set\n",
		} {
			if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	mark := func(t *testing.T, root string) {
		idx, err := indexer.Open(root, indexer.Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = idx.Close() }()
		// What a rebuild that is killed right after its first step leaves.
		for _, s := range idx.Stores() {
			if err := s.SetMetadata("update_incomplete", "1"); err != nil {
				t.Fatal(err)
			}
		}
		if err := idx.ClearAll(); err != nil {
			t.Fatal(err)
		}
	}
	type state struct {
		name  string
		want  indexer.ReadState
		text  string
		setup func(t *testing.T, root string)
	}
	states := []state{
		{"interrupted", indexer.ReadInterrupted, "was interrupted", mark},
		{"updating", indexer.ReadUpdating, "is being updated", func(t *testing.T, root string) {
			mark(t, root)
			lock := filepath.Join(indexer.GetCodeGraphDir(root), "codegraph.lock")
			if err := os.WriteFile(lock, []byte(strconv.Itoa(os.Getppid())), 0o644); err != nil {
				t.Fatal(err)
			}
		}},
		{"after open", indexer.ReadInterrupted, "was interrupted", func(t *testing.T, root string) {
			afterOpenAnswer = func(*indexer.Indexer) { mark(t, root) }
			t.Cleanup(func() { afterOpenAnswer = nil })
		}},
	}
	// Reading other repositories too must not hide the state of this one.
	readers := maps.Clone(indexReaders)
	for name, reader := range indexReaders {
		if cmd, _, err := NewRootCmd().Find(strings.Fields(name)); err != nil {
			t.Fatal(err)
		} else if cmd.Flags().Lookup(acrossReposFlag) != nil {
			reader.args = append(slices.Clone(reader.args), "--"+acrossReposFlag)
			readers[name+" --"+acrossReposFlag] = reader
		}
	}
	if len(readers) != len(indexReaders)+4 {
		t.Errorf("%d commands accept --%s, want 4", len(readers)-len(indexReaders), acrossReposFlag)
	}
	for name, reader := range readers {
		for _, st := range states {
			if reader.refuses && st.name == "after open" {
				continue
			}
			for _, format := range []string{"text", "json"} {
				if reader.refuses && format == "json" {
					continue
				}
				t.Run(name+"/"+st.name+"/"+format, func(t *testing.T) {
					root := fixture(t)
					st.setup(t, root)
					args := strings.Fields(strings.TrimSuffix(name, " --"+acrossReposFlag))
					for _, arg := range reader.args {
						args = append(args, strings.ReplaceAll(arg, "ROOT", root))
					}
					if format == "json" {
						args = append(args, "--json")
					}
					cmd := NewRootCmd()
					cmd.SetArgs(args)
					var err error
					stdout, stderr := captureOutput(t, func() { err = cmd.Execute() })
					switch {
					case reader.refuses:
						if err == nil || !strings.Contains(err.Error(), st.text) || !strings.Contains(err.Error(), "codegrapher sync") {
							t.Errorf("not refused: %v", err)
						}
					case format == "text":
						if !strings.Contains(stdout, st.text) || !strings.Contains(stdout, "codegrapher sync") || strings.Contains(stdout, "up to date") {
							t.Errorf("no warning in the text (%v):\n%s", err, stdout)
						}
					case stdout == "":
						if err == nil || !strings.Contains(stderr, st.text) {
							t.Errorf("no answer and no warning: %v\n%s", err, stderr)
						}
					default:
						var got struct {
							IndexWarning indexer.ReadWarning
						}
						if err := json.Unmarshal([]byte(stdout), &got); err != nil {
							t.Fatalf("%v:\n%s", err, stdout)
						}
						if got.IndexWarning.State != st.want || got.IndexWarning.Command != "codegrapher sync" || !strings.Contains(got.IndexWarning.Message, st.text) {
							t.Errorf("warning in the JSON: %+v\n%s", got.IndexWarning, stdout)
						}
					}
				})
			}
		}
	}
}

func TestReadsOfCompleteIndexDoNotWarn(t *testing.T) {
	root := indexedFixture(t)
	for _, args := range [][]string{{"callers", "New", "--path", root}, {"query", "New", "--path", root, "--json"}, {"status", "--path", root}} {
		cmd := NewRootCmd()
		cmd.SetArgs(args)
		stdout, stderr := captureOutput(t, func() {
			if err := cmd.Execute(); err != nil {
				t.Error(err)
			}
		})
		if out := stdout + stderr; strings.Contains(out, "incomplete") || strings.Contains(out, "indexWarning") {
			t.Errorf("%v:\n%s", args, out)
		}
	}
}

// A read-only handle cannot undo what a killed writer left. The raw SQLite text
// may also surface from a query, long after the open.
func TestKilledWriterGetsRepairAdvice(t *testing.T) {
	interrupted := &store.InterruptedError{Path: "x.db", Err: errors.New("attempt to write a readonly database (776)")}
	raw := errors.New("callers: attempt to write a readonly database (776)")
	for _, err := range []error{interrupted, raw} {
		var buf bytes.Buffer
		if code := ReportAndExitCode(err, &buf); code != ExitNeedsUpgrade || !strings.Contains(buf.String(), "codegrapher sync") {
			t.Errorf("code %d, printed %q", code, buf.String())
		}
		_, stderr := captureOutput(t, func() { printError(err.Error()) })
		if strings.Count(stderr, "codegrapher sync") != 1 {
			t.Errorf("printError: %q", stderr)
		}
	}
}

// With a damaged table, a command must either give the same answer as before or
// say that the index is corrupt. It must never find less without a word.
func TestEveryCommandReportsDamagedTables(t *testing.T) {
	t.Setenv("WB_CCI_DIR", t.TempDir())
	root, err := filepath.EvalSymlinks(indexedFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	cache := moduleCache(t)
	for _, version := range []string{"v1.0.0", "v1.1.0"} {
		inCache(t, cache, "example.com/lib", version, map[string]string{"lib.go": "package lib\n\nfunc Do() {}\n"})
	}
	for name, content := range map[string]string{
		"tool/go.mod":  "module example.com/tool\n\ngo 1.24\n\nrequire example.com/lib v1.0.0\n",
		"tool/tool.go": "package tool\n\nimport \"example.com/lib\"\n\nfunc Tool() { lib.Do() }\n",
		"trace.txt":    "\tat New (internal/store/store.go:10:1)\n",
		"cover.out":    "mode: set\nexample.com/go-small/internal/store/store.go:1.1,40.2 1 0\n",
		".gitignore":   "/out/\n",
		"spec/features/shop/README.md": "---\nformat: https://specscore.org/feature-specification\nstatus: Implementing\n---\n\n" +
			"# Feature: Shop\n\n**Status:** Implementing\n\n## Behavior\n\n#### REQ: totals\n\nThe total is calculated.\n",
		"shop/shop.go": "package shop\n\n// specscore:" + "implements feature/shop#REQ:totals\nfunc Total() {}\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "x"}} {
		gitOutput(t, root, args...)
	}
	mustRun(t, "index", root)
	mustRun(t, "coverage", filepath.Join(root, "cover.out"), "--root", root)
	node := goNodeID(t, root, "New")

	// More telling arguments than those of indexReaders, which suit any index.
	args := map[string][]string{
		"path":                {"main", "New", "--path", "ROOT"},
		"upgrade-report":      {"example.com/lib@v1.1.0", "--path", "ROOT"},
		"trace":               {"feature/shop#REQ:totals", "--root", "ROOT"},
		"intel expand":        {node, "ROOT"},
		"intel review-packet": {"ROOT", "--target", "New", "--base", "HEAD"},
	}
	run := func(name, format string) (answer, report string, failed bool) {
		line := strings.Fields(name)
		own := args[name]
		if own == nil {
			own = indexReaders[name].args
		}
		for _, arg := range own {
			line = append(line, strings.ReplaceAll(arg, "ROOT", root))
		}
		if format == "json" {
			line = append(line, "--json")
		}
		return runToExit(t, line...)
	}
	formats := func(name string) []string {
		if indexReaders[name].refuses {
			return []string{"text"}
		}
		return []string{"text", "json"}
	}
	healthy := map[string]string{}
	databases := map[string][]byte{}
	for _, path := range scopeDBs(t, root) {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		databases[path] = data
	}
	restore := func() {
		for path, data := range databases {
			if err := os.WriteFile(path, data, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name := range indexReaders {
		for _, format := range formats(name) {
			answer, report, failed := run(name, format)
			if failed {
				t.Fatalf("%s: %s%s", name, answer, report)
			}
			healthy[name+format] = answer
			restore()
		}
	}
	reported := map[string]bool{}
	for _, table := range storetest.Tables {
		for name := range indexReaders {
			for _, format := range formats(name) {
				restore()
				storetest.DamageTable(t, table, slices.Collect(maps.Keys(databases))...)
				answer, report, failed := run(name, format)
				switch {
				case failed && strings.Count(report, store.RebuildAdvice) == 1:
					reported[name] = true
				case failed || answer != healthy[name+format]:
					t.Errorf("%s (%s) hides the damage of %s:\n%s%s\ninstead of\n%s", name, format, table, answer, report, healthy[name+format])
				}
			}
		}
	}
	for name := range indexReaders {
		if !reported[name] {
			t.Errorf("%s reads none of the damaged tables", name)
		}
	}
}

// changing matches what differs from one run to the next.
var changing = regexp.MustCompile(`"(compiledAtMs|byteSize|tokenEstimate|cacheHit)": \w+|CacheHit: +\w+`)

// runToExit runs a command like main does, also if it ends the process.
func runToExit(t *testing.T, args ...string) (stdout, stderr string, failed bool) {
	t.Helper()
	old := exitProcess
	defer func() { exitProcess = old }()
	type exited struct{ code int }
	exitProcess = func(code int) { panic(exited{code}) }
	var reported bytes.Buffer
	stdout, stderr = captureOutput(t, func() {
		defer func() {
			if r := recover(); r != nil {
				exit, ok := r.(exited)
				if !ok {
					panic(r)
				}
				failed = exit.code != 0
			}
		}()
		cmd := NewRootCmd()
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			failed = ReportAndExitCode(err, &reported) != 0
		}
	})
	// status lists kinds with the same number of nodes in any order.
	lines := strings.Split(changing.ReplaceAllString(stdout, ""), "\n")
	slices.Sort(lines)
	return strings.Join(lines, "\n"), stderr + reported.String(), failed
}

func goNodeID(t *testing.T, root, name string) string {
	t.Helper()
	s, err := store.OpenReadOnly(goDB(t, root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	nodes, err := s.GetNodesByName(name)
	if err != nil || len(nodes) == 0 {
		t.Fatalf("no node %s: %v", name, err)
	}
	return nodes[0].ID
}
