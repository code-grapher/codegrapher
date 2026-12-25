package upgrade

import (
	"encoding/gob"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/specscore/codegrapher/gomod"
	"github.com/specscore/codegrapher/internal/across"
	"github.com/specscore/codegrapher/model"
)

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == ReaderCommand {
		if Read(os.Stdin, os.Stdout) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// ofLibrary asks about a library with these declarations in both versions.
func ofLibrary(t *testing.T, declarations string) *question {
	t.Helper()
	root := t.TempDir()
	write := func(name, content string) {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("GOMODCACHE", filepath.Join(root, "cache"))
	for _, v := range []string{"v1.0.0", "v1.1.0"} {
		write("cache/example.com/lib@"+v+"/lib.go", "package lib\n\nfunc F() {}\n\n"+declarations)
		write("cache/cache/download/example.com/lib/@v/"+v+".mod", "module example.com/lib\n")
		write("cache/cache/download/example.com/lib/@v/"+v+".ziphash", "h1:x")
	}
	goMod := "module example.com/app\n\ngo 1.24\n\nrequire example.com/lib v1.0.0\n"
	write("app/go.mod", goMod)
	write("app/app.go", "package app\n\nimport \"example.com/lib\"\n\nfunc Run() { lib.F() }\n")
	file, err := gomod.Parse("go.mod", []byte(goMod))
	if err != nil {
		t.Fatal(err)
	}
	return &question{Root: filepath.Join(root, "app"), Library: "example.com/lib", Version: "v1.1.0", Mods: []across.Module{{
		Path: "example.com/app", File: file, Files: map[string]string{"app.go": ""},
		Uses: []across.Use{{Module: "example.com/lib", Node: model.Node{Name: "Run", Kind: model.KindFunction, FilePath: "app.go", StartLine: 5},
			ExternalReference: model.ExternalReference{Package: "example.com/lib", Name: "F", Kind: model.EdgeCalls, Line: 5}}},
	}}}
}

// doubling is a type of which go/types writes a name that takes 2^39 bytes.
func doubling() string {
	var s strings.Builder
	s.WriteString("type P[A, B any] struct{ a A; b B }\n\ntype X0 = int\n")
	for i := range 39 {
		fmt.Fprintf(&s, "type X%d = P[X%d, X%d]\n", i+1, i, i)
	}
	return s.String()
}

// AC hostile-library: whatever the sources do, there is an answer.
func TestReaderLimits(t *testing.T) {
	timeWas, memoryWas := maxTime, maxMemory
	t.Cleanup(func() { maxTime, maxMemory = timeWas, memoryWas })
	for _, c := range []struct {
		what, declarations, unread string
		time                       time.Duration
		memory                     uint64
	}{
		{"nothing special", "", "", time.Minute, 256 << 20},
		{"memory", doubling(), "took more than 256 MiB of memory", time.Minute, 256 << 20},
		{"time", doubling(), "took more than 300ms", 300 * time.Millisecond, 8 << 30},
		{"stack", "type T interface{ " + strings.Repeat("~a|", 1<<20) + "~a }\n", "failed", time.Minute, 256 << 20},
	} {
		t.Run(c.what, func(t *testing.T) {
			q := ofLibrary(t, c.declarations)
			maxTime, maxMemory = c.time, c.memory
			start := time.Now()
			r := q.ask()
			if (r.Unread == "") != (c.unread == "") || !strings.Contains(r.Unread, c.unread) {
				t.Errorf("unread = %q after %v, want %q", r.Unread, time.Since(start), c.unread)
			}
			m := r.Modules[0]
			unchecked := 1
			if c.unread == "" {
				unchecked = 0
			}
			if m.InUse.Version != "v1.0.0" || m.Prove == "" || m.Unchecked.UsesAtLeast != unchecked || m.NoChangeFound != 1-unchecked {
				t.Errorf("report = %+v", m)
			}
		})
	}
}

// The reader ends with the process that asked, even if that was killed.
func TestReaderEndsWithItsInput(t *testing.T) {
	cmd := exec.Command(os.Args[0], ReaderCommand)
	q := ofLibrary(t, doubling())
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	encoder := gob.NewEncoder(in)
	if err := encoder.Encode(uint64(8 << 30)); err != nil {
		t.Fatal(err)
	}
	if err := encoder.Encode(q); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	select {
	case err := <-ended:
		t.Fatalf("ended before its input: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	_ = in.Close()
	select {
	case err := <-ended:
		t.Logf("the reader ended with: %v", err)
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Error("still running")
	}
}
