package upgrade

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/specscore/codegrapher/gomod"
	"github.com/specscore/codegrapher/internal/across"
	"github.com/specscore/codegrapher/internal/golib"
	"github.com/specscore/codegrapher/model"
)

// AC hostile-library: a type checker that does not end is left behind. What
// the index knows still counts, and no method is called gone.
func TestMembersInTime(t *testing.T) {
	old := maxTime
	maxTime = 0
	defer func() { maxTime = old }()
	const lib = "example.com/acme/lib"
	root := t.TempDir()
	f := newFinder(root)
	uses := []across.Use{
		{Module: lib, ExternalReference: model.ExternalReference{Package: lib, Name: "F", Kind: model.EdgeCalls}},
		{Module: "example.com/other", ExternalReference: model.ExternalReference{Package: "example.com/other", Name: "G", Kind: model.EdgeCalls}},
	}
	m := across.Module{Path: "example.com/acme/app", File: &gomod.File{}, Uses: uses, Files: map[string]string{}}
	empty := golib.Folder(root, lib)
	for range 100 { // the checker may win when there is nothing to do
		found := f.members(m, lib, empty, empty)
		if !found.timedOut {
			continue
		}
		if len(found.uses) != 1 || !found.stillThere("", "T", "M") || found.stillThere("", "", "F") {
			t.Errorf("after the time: %+v", found)
		}
		time.Sleep(10 * time.Millisecond) // for the race detector
		return
	}
	t.Error("never out of time")
}

// A name is only gone when the type checker does not find it either.
func TestStillThere(t *testing.T) {
	const lib = "example.com/acme/lib"
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "lib.go"), []byte("package lib\n\ntype T struct{}\n\nfunc (T) M() {}\n\nfunc F() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := newFinder(root)
	v := golib.Folder(root, lib)
	found := f.members(across.Module{Path: "example.com/acme/app", File: &gomod.File{}, Files: map[string]string{}}, lib, v, v)
	for _, name := range [][3]string{{"T", "M", "yes"}, {"", "F", "yes"}, {"T", "N", ""}, {"U", "M", ""}, {"", "G", ""}} {
		if got := found.stillThere("", name[0], name[1]); got != (name[2] != "") {
			t.Errorf("%s.%s: %v", name[0], name[1], got)
		}
	}
}
