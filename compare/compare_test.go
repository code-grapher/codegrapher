package compare

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func runGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s (%v)", args, out, err)
	}
	return strings.TrimSpace(string(out))
}
func put(t *testing.T, root, name string, data []byte) {
	t.Helper()
	err := os.WriteFile(filepath.Join(root, name), data, 0600)
	if err != nil {
		t.Fatal(err)
	}
}
func fixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	before, err := os.ReadFile("testdata/before.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "price.go", before)
	put(t, dir, ".gitignore", []byte("ignored.go\n"))
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "basic pricing")
	base := runGit(t, dir, "rev-parse", "HEAD")
	runGit(t, dir, "checkout", "-b", "feature/service-fee")
	after, err := os.ReadFile("testdata/after.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "price.go", after)
	runGit(t, dir, "add", "price.go")
	runGit(t, dir, "commit", "-m", "compute service fee")
	return dir, base
}

func TestCommitBranchWorktree(t *testing.T) {
	dir, sha := fixture(t)
	ctx := context.Background()
	r, err := Repository(ctx, dir, sha, "feature/service-fee")
	if err != nil {
		t.Fatal(err)
	}
	if r.Base.Commit != sha || r.Head.Commit != runGit(t, dir, "rev-parse", "HEAD") || !reflect.DeepEqual(r.Files, []FileChange{{"price.go", "modified"}}) {
		t.Fatalf("%+v", r)
	}
	changes := map[string]string{}
	for _, s := range r.Symbols {
		if s.After != nil {
			changes[s.After.Name] = s.Status
		}
	}
	if changes["Total"] != "modified" || changes["serviceFee"] != "added" || changes["subtotal"] != "added" {
		t.Fatalf("symbols: %+v", changes)
	}
	if !slices.ContainsFunc(r.Relationships, func(e RelationshipChange) bool {
		return e.Kind == "calls" && e.Source == "Total" && e.Target == "serviceFee" && e.Evidence == "reference"
	}) {
		t.Fatalf("relationships: %+v", r.Relationships)
	}
	repeat, err := Repository(ctx, dir, "main", "HEAD")
	if err != nil || !reflect.DeepEqual(repeat.Symbols, r.Symbols) || !reflect.DeepEqual(repeat.Relationships, r.Relationships) {
		t.Fatal("unstable comparison", err)
	}
	// External consumers depend on the machine-readable example and its
	// classification, while fixture commits carry independent test identities.
	example, err := os.ReadFile("../docs/examples/order-pricing-comparison.json")
	if err != nil {
		t.Fatal(err)
	}
	var expected Result
	if err := json.Unmarshal(example, &expected); err != nil {
		t.Fatal(err)
	}
	expected.Base, expected.Head = r.Base, r.Head
	if !reflect.DeepEqual(expected, r) {
		t.Fatalf("published example differs: %+v", r)
	}
	backward, err := Repository(ctx, dir, "HEAD", "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(backward.Relationships, func(e RelationshipChange) bool {
		return e.Status == "removed" && e.Kind == "calls" && e.Target == "serviceFee"
	}) {
		t.Fatalf("missing removed call: %+v", backward.Relationships)
	}

	clean, err := Repository(ctx, dir, "", "")
	if err != nil || len(clean.Files) != 0 {
		t.Fatal("clean", clean, err)
	}
	put(t, dir, "ignored.go", []byte("package orders\nfunc Ignore(){}"))
	put(t, dir, "new file.go", []byte("package orders\nfunc Added() {}\n"))
	runGit(t, dir, "rm", "price.go")
	before := runGit(t, dir, "status", "--porcelain")
	dirty, err := Repository(ctx, dir, "HEAD", Worktree)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(dirty.Files, []FileChange{{"new file.go", "added"}, {"price.go", "removed"}}) {
		t.Fatal(dirty.Files)
	}
	reverse, err := Repository(ctx, dir, Worktree, "HEAD")
	if err != nil || reverse.Files[0].Status != "removed" || reverse.Files[1].Status != "added" {
		t.Fatal(reverse, err)
	}
	if runGit(t, dir, "status", "--porcelain") != before || runGit(t, dir, "branch", "--show-current") != "feature/service-fee" {
		t.Fatal("comparison mutated worktree")
	}
	if _, err := os.Stat(filepath.Join(dir, ".codegraph")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created index")
	}
}

func TestPositionsAndLimits(t *testing.T) {
	dir, _ := fixture(t)
	src, err := os.ReadFile(filepath.Join(dir, "price.go"))
	if err != nil {
		t.Fatal(err)
	}
	put(t, dir, "price.go", append([]byte("\n\n"), src...))
	r, err := Repository(context.Background(), dir, "HEAD", Worktree)
	if err != nil || len(r.Symbols) != 0 || len(r.Relationships) != 0 {
		t.Fatalf("line shift generated changes: %+v %v", r, err)
	}
	put(t, dir, "big.go", make([]byte, maxFileBytes+1))
	r, err = Repository(context.Background(), dir, "HEAD", Worktree)
	if err != nil || len(r.Warnings) != 1 {
		t.Fatal(r.Warnings, err)
	}
	for _, bad := range []string{"-X", "abc..main", "HEAD:price.go", "main-missing"} {
		if _, err = Repository(context.Background(), dir, bad, Worktree); !errors.Is(err, ErrRef) {
			t.Fatalf("%s: %v", bad, err)
		}
	}
	if err = os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err = Repository(context.Background(), filepath.Join(dir, "sub"), "main", "HEAD"); !errors.Is(err, ErrRepository) {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(r)
	if strings.Contains(string(encoded), dir) {
		t.Fatal("absolute path leaked")
	}
}

func TestSymlinkIsNotRead(t *testing.T) {
	dir, _ := fixture(t)
	outside := t.TempDir()
	put(t, outside, "private.go", []byte("package secret\nfunc Private(){}"))
	if err := os.Symlink(filepath.Join(outside, "private.go"), filepath.Join(dir, "linked.go")); err != nil {
		t.Skip(err)
	}
	r, err := Repository(context.Background(), dir, "HEAD", Worktree)
	if err != nil || len(r.Symbols) != 0 || len(r.Warnings) != 1 {
		t.Fatal(r, err)
	}
}
