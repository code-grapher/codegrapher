// Package compare compares Git states without switching branches or modifying an index.
package compare

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/specscore/codegrapher/gitexec"
)

const Worktree = "WORKTREE"
const maxPaths = 512
const maxFileBytes = 1 << 20
const maxInputBytes = 32 << 20

var ErrLimit = errors.New("comparison exceeds its size limit")
var ErrRef = errors.New("invalid or unavailable Git revision")
var ErrRepository = errors.New("comparison requires the root of a Git worktree")
var ErrChanged = errors.New("local Git state changed while comparing; retry")

// Branch names, hexadecimal commits, and first-parent/ancestor expressions. Do not
// interpret Git's object paths, reflog searches, or revision-set expressions.
var ancestorSuffix = regexp.MustCompile(`^([~^][0-9]*)*$`)

type State struct {
	Ref    string `json:"ref"`
	Commit string `json:"commit"`
}
type gitFile struct{ mode, oid string }
type filePair struct {
	path          string
	before, after gitFile
}

func git(ctx context.Context, root string, limit int, args ...string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := gitexec.CommandContext(ctx, root, append([]string{"--no-optional-locks", "--literal-pathspecs"}, args...)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(stdout, int64(limit)+1))
	if err != nil || len(data) > limit {
		cancel()
	}
	wait := cmd.Wait()
	if len(data) > limit {
		return nil, ErrLimit
	}
	if err != nil {
		return nil, err
	}
	if wait != nil {
		return nil, wait
	}
	return data, nil
}

func resolve(ctx context.Context, root, ref string) (State, error) {
	s := State{Ref: ref}
	if ref == Worktree {
		ref = "HEAD"
	}
	if ref == "" || len(ref) > 256 || strings.HasPrefix(ref, "-") {
		return s, ErrRef
	}
	name := ref
	if i := strings.IndexAny(ref, "^~"); i >= 0 {
		if !ancestorSuffix.MatchString(ref[i:]) {
			return s, ErrRef
		}
		name = ref[:i]
	}
	if _, err := git(ctx, root, 256, "check-ref-format", "--allow-onelevel", name); err != nil {
		return s, ErrRef
	}
	out, err := git(ctx, root, 128, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return s, fmt.Errorf("%w: %q", ErrRef, s.Ref)
	}
	s.Commit = strings.TrimSpace(string(out))
	return s, nil
}

func candidates(ctx context.Context, root string, left, right State) ([]filePair, error) {
	reverse := left.Ref == Worktree
	if reverse {
		left, right = right, left
	}
	args := []string{"diff", "--raw", "-z", "--no-renames", "--abbrev=64", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", left.Commit}
	if right.Ref != Worktree {
		args = append(args, right.Commit)
	}
	raw, err := git(ctx, root, 2<<20, append(args, "--")...)
	if err != nil {
		return nil, fmt.Errorf("read Git differences: %w", err)
	}
	byPath := map[string]filePair{}
	for len(raw) > 0 {
		header, more, ok := bytes.Cut(raw, []byte{0})
		if !ok {
			return nil, errors.New("invalid Git diff header")
		}
		name, rest, ok := bytes.Cut(more, []byte{0})
		if !ok {
			return nil, errors.New("invalid Git diff path")
		}
		raw = rest
		fields := strings.Fields(strings.TrimPrefix(string(header), ":"))
		if len(fields) != 5 {
			return nil, errors.New("invalid Git diff entry")
		}
		p := string(name)
		byPath[p] = filePair{p, gitFile{fields[0], fields[2]}, gitFile{fields[1], fields[3]}}
	}
	if right.Ref == Worktree {
		out, err := git(ctx, root, 2<<20, "ls-files", "--others", "--exclude-standard", "-z", "--")
		if err != nil {
			return nil, fmt.Errorf("list untracked files: %w", err)
		}
		for _, p := range strings.Split(string(out), "\x00") {
			// Git lists a nested repository as one directory entry.
			if p == "" || strings.HasSuffix(p, "/") {
				continue
			}
			f := byPath[p]
			f.path = p
			f.after = gitFile{"worktree", ""}
			byPath[p] = f
		}
	}
	var pairs []filePair
	for _, f := range byPath {
		if !filepath.IsLocal(f.path) || !fs.ValidPath(f.path) || strings.Contains(f.path, `\`) {
			return nil, errors.New("unsupported Git filename")
		}
		excluded := false
		for _, s := range strings.Split(f.path, "/") {
			if strings.EqualFold(s, ".git") || strings.EqualFold(s, ".codegraph") {
				excluded = true
				break
			}
		}
		if excluded {
			continue
		}
		if reverse {
			f.before, f.after = f.after, f.before
		}
		pairs = append(pairs, f)
	}
	if len(pairs) > maxPaths {
		return nil, fmt.Errorf("%w: maximum %d changed paths", ErrLimit, maxPaths)
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].path < pairs[j].path })
	return pairs, nil
}

func (f gitFile) exists() bool { return f.mode != "" && f.mode != "000000" }
func (f gitFile) regular() bool {
	return f.mode == "100644" || f.mode == "100755" || f.mode == "worktree"
}

func worktreeContent(root *os.Root, p string) ([]byte, bool, error) {
	// Disallow symlinks in every component. os.Root also confines the open if a
	// directory is concurrently replaced while the file is being inspected.
	for part := p; part != "."; part = filepath.Dir(part) {
		info, err := root.Lstat(part)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, ErrChanged
		}
		if err != nil {
			return nil, false, err
		}
		if info.Mode()&os.ModeSymlink != 0 || (part == p && !info.Mode().IsRegular()) {
			return nil, false, nil
		}
	}
	file, err := root.Open(p)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if len(data) > maxFileBytes {
		return nil, false, ErrLimit
	}
	return data, true, err
}

func content(ctx context.Context, root *os.Root, s State, f gitFile, p string) ([]byte, bool, error) {
	if !f.regular() {
		return nil, false, nil
	}
	if s.Ref == Worktree {
		return worktreeContent(root, p)
	}
	b, err := git(ctx, root.Name(), maxFileBytes, "cat-file", "blob", f.oid)
	return b, err == nil, err
}
