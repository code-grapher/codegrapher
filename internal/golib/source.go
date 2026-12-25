// Package golib reads the exported declarations of Go libraries from what is on
// this machine: the go command's module cache, clones and folders. Libraries are
// untrusted input. Nothing is downloaded, checked out or run, links are not
// followed, and Git objects are read without the filters a clone configures.
package golib

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/specscore/codegrapher/gomod"
)

// The values of Version.From.
const (
	FromCache  = "module cache"
	FromClone  = "clone"
	FromFolder = "folder"
)

// Version is one version of a module, found on this machine.
type Version struct {
	Module  string `json:"module"`
	Version string `json:"version,omitempty"` // "" for a folder
	Commit  string `json:"commit,omitempty"`  // "" when unknown
	From    string `json:"from,omitempty"`
	Path    string `json:"path,omitempty"` // of the clone or folder

	// GoMod is the module's go.mod, nil if it has none that can be read.
	GoMod *gomod.File `json:"-"`

	tree     tree
	mu       sync.Mutex
	packages map[string]*Package
}

// tree holds the files of one module. Names are slash paths below its root.
type tree interface {
	// list returns the entries of a folder; ok is false when there is no such
	// folder that is reached without a link.
	list(dir string) (entries []entry, ok bool)
	// read returns the contents of files that list returned, nil for those that
	// cannot be read.
	read(names []string) [][]byte
}

type entry struct {
	name    string
	dir     bool
	regular bool
}

// maxFile bounds a file and maxPackage a package. They only guard against
// input made to exhaust memory; what is beyond them counts as not read.
const (
	maxFile    = 32 << 20
	maxPackage = 64 << 20
)

// NotRead stands for a version whose sources are not read.
func NotRead(m module.Version) *Version {
	return (&Version{Module: m.Path, Version: m.Version}).load(noTree{})
}

type noTree struct{}

func (noTree) list(string) ([]entry, bool)  { return nil, false }
func (noTree) read(names []string) [][]byte { return make([][]byte, len(names)) }

// path is the module path that the files of a version use for their own
// packages. A fork can keep the one of the original.
func (v *Version) path() string {
	if v.GoMod != nil && v.GoMod.Module != "" {
		return v.GoMod.Module
	}
	return v.Module
}

func (v *Version) load(t tree) *Version {
	v.tree, v.packages = t, map[string]*Package{}
	if data := t.read([]string{"go.mod"})[0]; data != nil {
		if f, err := gomod.Parse("go.mod", data); err == nil {
			v.GoMod = f
		}
	}
	return v
}

// --- the module cache ---------------------------------------------------------

// CacheDir returns the go command's module cache, found the way it does,
// without running it.
func CacheDir() string {
	if dir := Setting("GOMODCACHE"); dir != "" {
		return dir
	}
	if list := filepath.SplitList(Setting("GOPATH")); len(list) > 0 && list[0] != "" {
		return filepath.Join(list[0], "pkg", "mod")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "go", "pkg", "mod")
}

// Setting returns a setting of the go command, from the environment or from the
// file that `go env -w` writes.
func Setting(name string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	file := os.Getenv("GOENV")
	if file == "off" {
		return ""
	}
	if file == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return ""
		}
		file = filepath.Join(dir, "go", "env")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(data)) {
		if key, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok && key == name {
			return value
		}
	}
	return ""
}

// Cached returns a version from the module cache, or nil.
func Cached(cache, modulePath, version string) *Version {
	p, err := module.EscapePath(modulePath)
	if err != nil || cache == "" {
		return nil
	}
	v, err := module.EscapeVersion(version)
	if err != nil {
		return nil
	}
	download := filepath.Join(cache, "cache", "download", filepath.FromSlash(p), "@v", v)
	// The go command keeps this file while it unpacks a version.
	if _, err := os.Lstat(download + ".partial"); err == nil {
		return nil
	}
	dir := filepath.Join(cache, filepath.FromSlash(p)+"@"+v)
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return nil
	}
	out := &Version{Module: modulePath, Version: version, From: FromCache}
	if data, err := os.ReadFile(download + ".info"); err == nil {
		var info struct{ Origin struct{ Hash string } }
		if json.Unmarshal(data, &info) == nil && isHex(info.Origin.Hash) {
			out.Commit = info.Origin.Hash
		}
	}
	if out.Commit == "" && module.IsPseudoVersion(version) {
		out.Commit, _ = module.PseudoVersionRev(version)
	}
	return out.load(diskTree(dir))
}

// CachedGoMod returns the go.mod of a version from the module cache, or nil. It
// is there for more versions than the sources are.
func CachedGoMod(cache string, m module.Version) *gomod.File {
	p, err := module.EscapePath(m.Path)
	if err != nil || cache == "" {
		return nil
	}
	v, err := module.EscapeVersion(m.Version)
	if err != nil {
		return nil
	}
	name := filepath.Join(cache, "cache", "download", filepath.FromSlash(p), "@v", v+".mod")
	if fi, err := os.Lstat(name); err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
		return nil
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return nil
	}
	f, err := gomod.Parse("go.mod", data)
	if err != nil {
		return nil
	}
	return f
}

// Folder returns the module in a folder, as a replace directive names it.
func Folder(dir, modulePath string) *Version {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil
	}
	return (&Version{Module: modulePath, From: FromFolder, Path: dir}).load(diskTree(dir))
}

// diskTree is the tree in a folder.
type diskTree string

func (t diskTree) list(dir string) ([]entry, bool) {
	if dir != "" && !filepath.IsLocal(filepath.FromSlash(dir)) {
		return nil, false
	}
	root, err := os.OpenRoot(string(t))
	if err != nil {
		return nil, false
	}
	defer func() { _ = root.Close() }()
	for part := dir; part != "" && part != "."; part = path.Dir(part) {
		if fi, err := root.Lstat(filepath.FromSlash(part)); err != nil || !fi.IsDir() {
			return nil, false
		}
	}
	files, err := fs.ReadDir(root.FS(), pathOr(dir, "."))
	if err != nil {
		return nil, false
	}
	out := make([]entry, len(files))
	for i, f := range files {
		out[i] = entry{f.Name(), f.IsDir(), f.Type().IsRegular()}
	}
	return out, true
}

func (t diskTree) read(names []string) [][]byte {
	out := make([][]byte, len(names))
	root, err := os.OpenRoot(string(t))
	if err != nil {
		return out
	}
	defer func() { _ = root.Close() }()
	left := int64(maxPackage)
	for i, name := range names {
		if fi, err := root.Lstat(filepath.FromSlash(name)); err != nil || !fi.Mode().IsRegular() || fi.Size() > min(maxFile, left) {
			continue
		}
		f, err := root.Open(filepath.FromSlash(name))
		if err != nil {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
		_ = f.Close()
		if err != nil || len(data) > maxFile {
			continue
		}
		left -= int64(len(data))
		out[i] = data
		if data == nil {
			out[i] = []byte{}
		}
	}
	return out
}

// --- clones -------------------------------------------------------------------

// Clone is a module in the working tree of a clone. Only the clone's Git
// objects are read.
type Clone struct {
	Root   string // of the repository
	Dir    string // slash path of the module's folder below Root; "" is Root
	Module string // its path in the working tree
}

// Holds reports whether the clone can hold versions of modulePath: a new major
// version is the same library under another path.
func (c Clone) Holds(modulePath string) bool { return SameLibrary(c.Module, modulePath) }

// SameLibrary reports whether two module paths differ at most in their major
// version.
func SameLibrary(a, b string) bool { return withoutMajor(a) == withoutMajor(b) }

func withoutMajor(modulePath string) string {
	if prefix, _, ok := module.SplitPathVersion(modulePath); ok {
		return prefix
	}
	return modulePath
}

// Version returns a version of modulePath from the clone's objects, or the
// reason why the clone does not hold it.
func (c Clone) Version(modulePath, version string) (*Version, error) {
	base := c.Dir
	if _, major, ok := module.SplitPathVersion(c.Module); ok && major != "" && path.Base(c.Dir) == strings.TrimPrefix(major, "/") {
		base = strings.TrimPrefix(path.Dir(c.Dir), ".")
	}
	commit := ""
	if module.IsPseudoVersion(version) {
		rev, err := module.PseudoVersionRev(version)
		if err != nil || !isHex(rev) {
			return nil, errors.New("the version names no commit")
		}
		commit = c.line("rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	} else {
		tag := path.Join(base, strings.TrimSuffix(version, "+incompatible"))
		commit = c.line("rev-parse", "--verify", "--quiet", "--end-of-options", "refs/tags/"+tag+"^{commit}")
	}
	if !isHex(commit) {
		return nil, fmt.Errorf("it holds no commit for %s", version)
	}
	dirs := []string{base}
	if m := semver.Major(version); m != "v0" && m != "v1" {
		dirs = []string{path.Join(base, m), base}
	}
	found := &Version{Module: modulePath, Version: version, Commit: commit, From: FromClone, Path: c.Root}
	for _, dir := range dirs {
		t := &gitTree{clone: c, commit: commit, dir: dir, folders: map[string][]gitEntry{}}
		entries, ok := t.list("")
		if !ok {
			continue
		}
		v := found.load(t)
		declared := ""
		if v.GoMod != nil {
			declared = v.GoMod.Module
		} else if !slices.ContainsFunc(entries, func(e entry) bool { return e.name == "go.mod" }) {
			declared = withoutMajor(modulePath) // from before Go modules
		}
		if declared == modulePath {
			return v, nil
		}
	}
	return nil, fmt.Errorf("its commit for %s does not hold %s, or lacks objects", version, modulePath)
}

func isHex(s string) bool {
	return len(s) >= 7 && !strings.ContainsFunc(s, func(c rune) bool { return !strings.ContainsRune("0123456789abcdef", c) })
}

// git prepares a Git command that only reads local objects: it takes no locks,
// runs nothing that the clone configures and uses no transport.
func (c Clone) git(args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"--no-optional-locks", "--literal-pathspecs", "-C", c.Root,
		"-c", "core.fsmonitor=false", "-c", "core.hooksPath=" + os.DevNull, "-c", "protocol.allow=never"}, args...)...)
	env := slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GIT_") })
	cmd.Env = append(env, "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=none", "GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1")
	return cmd
}

func (c Clone) line(args ...string) string {
	out, err := c.git(args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// gitTree is the tree in a folder of a commit.
type gitTree struct {
	clone   Clone
	commit  string
	dir     string
	folders map[string][]gitEntry
}

type gitEntry struct {
	entry
	object string
}

func (t *gitTree) folder(dir string) []gitEntry {
	if known, ok := t.folders[dir]; ok {
		return known
	}
	var out []gitEntry
	if full := path.Join(t.dir, dir); full == "" || fs.ValidPath(full) {
		data, err := t.clone.git("ls-tree", "-z", "--end-of-options", t.commit+":"+full).Output()
		if err == nil {
			out = []gitEntry{}
			for line := range strings.SplitSeq(string(data), "\x00") {
				meta, name, ok := strings.Cut(line, "\t")
				if fields := strings.Fields(meta); ok && len(fields) == 3 {
					out = append(out, gitEntry{entry{name, fields[1] == "tree", fields[0] == "100644" || fields[0] == "100755"}, fields[2]})
				}
			}
		}
	}
	t.folders[dir] = out
	return out
}

func (t *gitTree) list(dir string) ([]entry, bool) {
	found := t.folder(dir)
	out := make([]entry, len(found))
	for i, e := range found {
		out[i] = e.entry
	}
	return out, found != nil
}

func (t *gitTree) read(names []string) [][]byte {
	out := make([][]byte, len(names))
	var ask bytes.Buffer
	var asked []int
	for i, name := range names {
		dir, base := path.Split(name)
		for _, e := range t.folder(strings.TrimSuffix(dir, "/")) {
			if e.name == base && e.regular {
				ask.WriteString(e.object + "\n")
				asked = append(asked, i)
			}
		}
	}
	if len(asked) == 0 {
		return out
	}
	cmd := t.clone.git("cat-file", "--batch", "--buffer")
	cmd.Stdin = &ask
	pipe, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return out
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	r := bufio.NewReader(pipe)
	left := maxPackage
	for _, i := range asked {
		header, err := r.ReadString('\n')
		if err != nil {
			return out
		}
		fields := strings.Fields(header)
		if len(fields) != 3 { // "<object> missing"
			continue
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 {
			return out
		}
		if size > min(maxFile, left) {
			if _, err := io.CopyN(io.Discard, r, int64(size)+1); err != nil {
				return out
			}
			continue
		}
		data := make([]byte, size)
		if _, err := io.ReadFull(r, data); err != nil {
			return out
		}
		if _, err := r.Discard(1); err != nil {
			return out
		}
		left -= size
		out[i] = data
	}
	return out
}

func pathOr(p, empty string) string {
	if p == "" {
		return empty
	}
	return p
}
