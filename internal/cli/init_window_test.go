package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/specscore/codegrapher/freshness"
	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/internal/storetest"
	"github.com/specscore/codegrapher/mcp"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/store"
)

const (
	initHelperRoot = "CODEGRAPHER_TEST_INIT_ROOT"
	initWindowEnd  = "CODEGRAPHER_TEST_INIT_END"    // see TestInitWindowLeavesNoProcess
	initWindowPIDs = "CODEGRAPHER_TEST_INIT_SCRIPT" // the file for the process ids of the script and of init
)

// TestInitHelperProcess is the `init` that TestInitIsIncompleteUntilFilled kills.
func TestInitHelperProcess(t *testing.T) {
	root := os.Getenv(initHelperRoot)
	if root == "" {
		t.Skip("runs only as a helper process")
	}
	cmd := NewRootCmd()
	cmd.SetArgs([]string{"init", root})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
}

// The first init asks Git about the repository when its index exists but is
// still empty. Readers must learn that, also if init dies there.
func TestInitIsIncompleteUntilFilled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the slow git is a shell script")
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := repo(t, filepath.Join(dir, "app"), map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.26\n",
		"main.go": "package main\n\nfunc main() { Run() }\n\nfunc Run() {}\n",
	})
	if err := os.RemoveAll(filepath.Join(root, ".codegraph")); err != nil {
		t.Fatal(err)
	}
	bin, waiting := filepath.Join(dir, "bin"), filepath.Join(dir, "waiting")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// This git waits once the index has a store, until the test removes its
	// folder or is gone itself.
	script := `#!/bin/sh
if [ -n "$(find '` + root + `/.codegraph' -name '*.db' 2>/dev/null)" ]; then
	: >'` + waiting + `'
	[ -z "$` + initWindowPIDs + `" ] || echo $$ $PPID >>"$` + initWindowPIDs + `"
	while [ -e "$0" ] && kill -0 ` + strconv.Itoa(os.Getpid()) + ` 2>/dev/null; do sleep 0.05; done
	exit 1
fi
exec '` + git + `' "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	writer := exec.Command(os.Args[0], "-test.run=^TestInitHelperProcess$")
	writer.Env = append(os.Environ(), initHelperRoot+"="+root, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := writer.Start(); err != nil {
		t.Fatal(err)
	}
	killed := false
	kill := func() {
		if !killed {
			killed = true
			_ = writer.Process.Kill()
			_ = writer.Wait()
		}
	}
	defer kill()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(waiting); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("init never asked git with a store in place")
		}
	}

	switch os.Getenv(initWindowEnd) {
	case "failure":
		t.Fatal("as asked")
	case "killed":
		time.Sleep(time.Minute)
	}

	check := func(state indexer.ReadState, text string) {
		t.Helper()
		var got struct {
			IndexWarning *indexer.ReadWarning
			Callers      []json.RawMessage
		}
		out := mustRun(t, "callers", "Run", "-p", root, "--json")
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("%v:\n%s", err, out)
		}
		if got.IndexWarning == nil || got.IndexWarning.State != state || len(got.Callers) != 0 {
			t.Errorf("want an empty answer with the warning %q:\n%s", state, out)
		}
		if out := callTool(t, root, "codegraph_callers", `{"symbol":"Run"}`); !strings.Contains(out, text) {
			t.Errorf("the MCP server does not say %q:\n%s", text, out)
		}
	}
	check(indexer.ReadUpdating, "is being updated")
	kill()
	check(indexer.ReadInterrupted, "was interrupted")

	mustRun(t, "sync", root)
	if out := mustRun(t, "callers", "Run", "-p", root, "--json"); strings.Contains(out, "indexWarning") || !strings.Contains(out, `"main"`) {
		t.Errorf("sync did not repair the index:\n%s", out)
	}
}

// However the test above ends, the git that waits in it ends too, and so does
// init, which would otherwise still write while the folder is removed.
func TestInitWindowLeavesNoProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the slow git is a shell script")
	}
	for _, name := range []string{"git", "ps"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip("needs " + name)
		}
	}
	for _, end := range []string{"pass", "failure", "killed"} {
		t.Run(end, func(t *testing.T) {
			pids := filepath.Join(t.TempDir(), "pids")
			inner := exec.Command(os.Args[0], "-test.run=^TestInitIsIncompleteUntilFilled$")
			inner.Env = append(os.Environ(), initWindowEnd+"="+end, initWindowPIDs+"="+pids, "TMPDIR="+t.TempDir())
			if err := inner.Start(); err != nil {
				t.Fatal(err)
			}
			started := func() bool {
				data, _ := os.ReadFile(pids)
				return bytes.HasSuffix(data, []byte("\n"))
			}
			if end == "killed" {
				eventually(t, "the script to start", started)
				_ = inner.Process.Kill()
			}
			if err := inner.Wait(); (err == nil) != (end == "pass") {
				t.Errorf("the test ended with %v", err)
			}
			if !started() {
				t.Fatal("the script never waited")
			}
			data, err := os.ReadFile(pids)
			if err != nil {
				t.Fatal(err)
			}
			for _, pid := range strings.Fields(string(data)) {
				eventually(t, "the script and init to end", func() bool {
					stat, _ := exec.Command("ps", "-o", "stat=", "-p", pid).Output()
					return len(bytes.TrimSpace(stat)) == 0 || stat[0] == 'Z' // ended, but nobody asked
				})
			}
		})
	}
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !done(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain for %s", what)
		}
	}
}

// callTool asks a read-only MCP server for the index of root.
func callTool(t *testing.T, root, tool, args string) string {
	t.Helper()
	idx, err := indexer.OpenReadOnly(root, indexer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + args + "}}\n")
	var out bytes.Buffer
	if err := mcp.NewServer(mcp.NewMultiBackend(idx.Stores(), root)).Serve(t.Context(), in, &out); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	return out.String()
}

// Whatever finds that a database is damaged names the way to recover and what
// that deletes.
func TestCorruptIndexAdviceNamesLostCoverage(t *testing.T) {
	if !strings.Contains(store.RebuildAdvice, "uninit also deletes ingested coverage") {
		t.Errorf("advice = %q", store.RebuildAdvice)
	}
	root, err := filepath.EvalSymlinks(indexedFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(goDB(t, root), []byte(strings.Repeat("not a database ", 1000)), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"status", "--path", root}, {"node", "New", "--path", root}, {"context", "New", "--path", root},
		{"watch", root}, {"export", root}, {"serve", "--mcp", "--path", root},
	} {
		cmd := NewRootCmd()
		cmd.SetArgs(args)
		var err error
		stdout, stderr := captureOutput(t, func() { err = cmd.Execute() })
		var reported bytes.Buffer
		if err != nil {
			ReportAndExitCode(err, &reported)
		}
		if out := stdout + stderr + reported.String(); err == nil || strings.Count(out, store.RebuildAdvice) != 1 {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
}

// An agent has no terminal: uninit must not look done when it did nothing, and
// the advice must work as it stands.
func TestUninitWithoutAnswer(t *testing.T) {
	root, err := filepath.EvalSymlinks(indexedFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	uninit := func(input string, args ...string) (stdout, stderr string, failed bool) {
		t.Helper()
		stdin := filepath.Join(t.TempDir(), "stdin")
		if err := os.WriteFile(stdin, []byte(input), 0o644); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(stdin)
		if err != nil {
			t.Fatal(err)
		}
		old := os.Stdin
		os.Stdin = f
		defer func() {
			os.Stdin = old
			_ = f.Close()
		}()
		return runToExit(t, append([]string{"uninit", root}, args...)...)
	}
	if out, report, failed := uninit(""); !failed || !strings.Contains(report, "--force") || strings.Contains(out, "Cancelled") || !indexer.IsInitialized(root) {
		t.Errorf("without input: failed %v\n%s%s", failed, out, report)
	}
	if out, report, failed := uninit("n\n"); failed || !strings.Contains(out, "Cancelled") || !indexer.IsInitialized(root) {
		t.Errorf("answer n: failed %v\n%s%s", failed, out, report)
	}
	if out, report, failed := uninit("y"); failed || indexer.IsInitialized(root) {
		t.Errorf("answer y: failed %v\n%s%s", failed, out, report)
	}

	mustRun(t, "init", root)
	storetest.DamageTable(t, "nodes", goDB(t, root))
	if _, report, failed := runToExit(t, "callers", "New", "-p", root); !failed || !strings.Contains(report, "`codegrapher uninit --force` then `codegrapher init`") {
		t.Fatalf("callers on a damaged index: failed %v\n%s", failed, report)
	}
	if out, report, failed := uninit("", "--force"); failed {
		t.Fatalf("uninit --force: %s%s", out, report)
	}
	mustRun(t, "init", root)
	if out := mustRun(t, "callers", "New", "-p", root); !strings.Contains(out, "NewCache") {
		t.Errorf("the advice did not repair the index:\n%s", out)
	}
}

// SQLite may find the damage only while an update runs.
func TestCorruptionDuringUpdateGetsRebuildAdvice(t *testing.T) {
	damage := model.ExtractionError{Message: "database disk image is malformed (11)", Severity: "error"}
	result := indexer.IndexResult{FilesIndexed: 1, FilesErrored: 1, Errors: []model.ExtractionError{{Message: "parse error", Severity: "error"}, damage}}
	stdout, stderr := captureOutput(t, func() { printIndexResult(result, "") })
	if strings.Count(stderr, store.RebuildAdvice) != 1 || strings.Contains(stdout, "fully usable") {
		t.Errorf("printed:\n%s%s", stdout, stderr)
	}

	_, err := freshness.MapSyncResult(indexer.SyncResult{Errors: []model.ExtractionError{damage}})
	if err == nil || strings.Count(err.Error(), store.RebuildAdvice) != 1 {
		t.Fatalf("a watcher reports %v", err)
	}
	var again bytes.Buffer // e.g. a daemon's error, which the client only has as text
	ReportAndExitCode(errors.New("daemon failed: "+err.Error()), &again)
	if strings.Count(again.String(), store.RebuildAdvice) != 1 {
		t.Errorf("printed %q", again.String())
	}
}
