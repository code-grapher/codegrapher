package indexer

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Another process may repair the index between two updates of a watcher.
func TestUpdateAfterForeignRepairIsMarked(t *testing.T) {
	root := t.TempDir()
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("package main\n")
	watcher, _, err := Init(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = watcher.Close() }()
	other, err := Open(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()

	// The watcher's update fails after its first change.
	if err := watcher.acquireLock(); err != nil {
		t.Fatal(err)
	}
	if err := watcher.beginUpdate(); err != nil {
		t.Fatal(err)
	}
	watcher.lock.Release()
	if res := other.Sync(Options{}); !res.FullReindex || other.updateIncomplete() {
		t.Fatalf("the other process did not repair the index: %+v", res)
	}

	write("package main\n\nfunc main() {}\n")
	var states []ReadState
	res := watcher.SyncFiles([]string{"main.go"}, Options{OnProgress: func(p IndexProgress) {
		if warning := other.StartRead().Warning(); warning != nil {
			states = append(states, warning.State)
		} else if p.Phase != PhaseScanning {
			t.Errorf("no warning in phase %s", p.Phase)
		}
	}})
	if len(res.Errors) != 0 || !slices.Contains(states, ReadUpdating) {
		t.Errorf("states %v, %+v", states, res)
	}
	if warning := other.StartRead().Warning(); warning != nil {
		t.Errorf("after the update: %+v", warning)
	}
}

// A projection is part of the index: until a rebuild has built it again, reads
// must be warned.
func TestRebuildIsIncompleteUntilProjectionsAreBuilt(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	idx, _, err := Init(root, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	for sc, s := range idx.Registry().Stores() {
		if sc.Language != "trace" {
			continue
		}
		if err := s.Close(); err != nil { // building the trace projection fails
			t.Fatal(err)
		}
		delete(idx.reg.stores, sc)
		if err := os.WriteFile(ScopedDatabasePath(root, sc), []byte("not a database, but longer than its header......................................."), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if result := idx.IndexAll(Options{}); result.Success {
		t.Fatal("the trace projection was built")
	}
	if warning := idx.StartRead().Warning(); warning == nil || warning.State != ReadInterrupted {
		t.Errorf("warning = %+v", warning)
	}
}

func TestReadWarningAddTo(t *testing.T) {
	warning := newReadWarning(ReadInterrupted, nil)
	for value, want := range map[string]string{
		`{}`: "", `{"a":1}`: "a", `[1]`: "results", `[]`: "results", `null`: "results",
	} {
		added, err := warning.AddTo(json.RawMessage(value))
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(added)
		if err != nil {
			t.Fatalf("%s: %v", value, err)
		}
		var got map[string]any
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("%s: %v", data, err)
		}
		if _, ok := got[want]; got["indexWarning"] == nil || (want != "" && !ok) {
			t.Errorf("%s became %s", value, data)
		}
	}
	if same, err := (*ReadWarning)(nil).AddTo(7); err != nil || same != 7 {
		t.Errorf("without a warning: %v, %v", same, err)
	}
	if !strings.Contains(warning.Message, warning.Command) {
		t.Errorf("message %q lacks the command", warning.Message)
	}
}
