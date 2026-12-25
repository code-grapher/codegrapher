// Package across answers graph questions over several cloned repositories. Each
// repository keeps its own index; they are linked by Go module path when a
// question is asked, and nothing is copied between them.
//
// Neighbouring repositories are untrusted input: their go.mod files and indexes
// are only read, paths from them must stay inside the repository, and nothing
// in them is executed.
package across

import (
	"cmp"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"

	xmodule "golang.org/x/mod/module"

	"github.com/specscore/codegrapher/gomod"
	"github.com/specscore/codegrapher/indexer"
)

// EnvRepos lists folders to search first, separated like PATH: repositories, or
// folders that hold repositories.
const EnvRepos = "CODEGRAPHER_REPOS"

// mod is one go.mod of a repository.
type mod struct {
	repo *Repo
	dir  string // slash path below the repository root; "" is the root
	path string // module path
	file *gomod.File
}

// requires returns the version of modulePath that m asks for.
func (m *mod) requires(modulePath string) (version string, ok bool) {
	for _, r := range m.file.Requires {
		if r.Path == modulePath {
			return r.Version, true
		}
	}
	return "", false
}

// neighborPlaces returns the folders that may hold clones, nearest first.
func neighborPlaces(root string) []string {
	var places []string
	add := func(dir string) {
		if dir = realPath(dir); dir != "" && !slices.Contains(places, dir) {
			places = append(places, dir)
		}
	}
	for _, dir := range filepath.SplitList(os.Getenv(EnvRepos)) {
		if dir != "" {
			add(dir)
		}
	}
	bases := []string{root}
	if worktree, canonical, ok := indexer.LinkedWorktree(root); ok {
		bases = append(bases, worktree, canonical)
	}
	for _, base := range bases {
		add(filepath.Dir(base))
	}
	for _, base := range bases {
		for _, owner := range hostedOwners(base) {
			add(owner)
		}
	}
	return places
}

// hostedOwners returns the owner folders around a repository that lies in a
// <host>/<owner>/<repo> layout.
func hostedOwners(root string) []string {
	host := filepath.Dir(filepath.Dir(root))
	if !isHostName(filepath.Base(host)) {
		return nil
	}
	var owners []string
	for _, h := range subfolders(filepath.Dir(host)) {
		if isHostName(filepath.Base(h)) {
			owners = append(owners, subfolders(h)...)
		}
	}
	return owners
}

func isHostName(name string) bool {
	return strings.Contains(strings.Trim(name, "."), ".") && !strings.HasPrefix(name, ".")
}

// subfolders lists the visible folders in dir, links to folders included.
func subfolders(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || (!e.IsDir() && e.Type()&os.ModeSymlink == 0) {
			continue
		}
		out = append(out, filepath.Join(dir, e.Name()))
	}
	return out
}

// realPath resolves links, so that one clone is one path. "" when dir is not a
// folder.
func realPath(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	if abs, err = filepath.EvalSymlinks(abs); err != nil {
		return ""
	}
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
		return ""
	}
	return abs
}

// findNeighbors returns the clones that hold a Go module, nearest first.
func findNeighbors(root string) []*Repo {
	root = realPath(root)
	seen := map[string]bool{root: true}
	var out []*Repo
	for _, place := range neighborPlaces(root) {
		candidates := []string{place}
		if !hasIndex(place) {
			candidates = append(candidates, subfolders(place)...)
		}
		repos := make([]*Repo, len(candidates))
		inParallel(len(candidates), func(i int) {
			dir := realPath(candidates[i])
			// A folder around this repository is not a neighbour of it.
			if dir == "" || !printable(dir) || strings.HasPrefix(root+string(filepath.Separator), dir+string(filepath.Separator)) {
				return
			}
			r := &Repo{Name: filepath.Base(dir), Root: dir, indexed: hasIndex(dir)}
			if r.modules = findModules(r); len(r.modules) > 0 {
				repos[i] = r
			}
		})
		repos = slices.DeleteFunc(repos, func(r *Repo) bool {
			if r == nil || seen[r.Root] {
				return true
			}
			seen[r.Root] = true
			return false
		})
		// Inside one place, a clone goes before a worktree of it and before a
		// copy in a folder with another name.
		slices.SortStableFunc(repos, func(a, b *Repo) int {
			return cmp.Or(cmp.Compare(a.oddness(), b.oddness()), strings.Compare(a.Root, b.Root))
		})
		out = append(out, repos...)
	}
	return out
}

// oddness is 0 for a repository whose folder is named after its module.
func (r *Repo) oddness() int {
	n := 0
	if fi, err := os.Lstat(filepath.Join(r.Root, ".git")); err == nil && !fi.IsDir() {
		n += 2 // a linked worktree
	}
	m := r.modules[0]
	name := strings.TrimSuffix(majorVersion.ReplaceAllString(m.path, ""), "/"+m.dir)
	if path.Base(name) != r.Name {
		n++
	}
	return n
}

var majorVersion = regexp.MustCompile(`/v[0-9]+$`)

func hasIndex(root string) bool {
	fi, err := os.Lstat(indexer.GetCodeGraphDir(root))
	return err == nil && fi.IsDir() && indexer.IsInitialized(root)
}

// moduleSearchDepth is how many folders below a repository's root its go.mod
// files are looked for. The index of a repository knows them all, but is not
// opened before a module of it is needed.
const moduleSearchDepth = 2

func findModules(r *Repo) []*mod {
	var out []*mod
	var visit func(dir string, depth int)
	visit = func(dir string, depth int) {
		if m := readModule(r, dir); m != nil {
			out = append(out, m)
		}
		if depth == moduleSearchDepth {
			return
		}
		entries, _ := os.ReadDir(filepath.Join(r.Root, filepath.FromSlash(dir)))
		for _, e := range entries {
			name := e.Name()
			if !e.IsDir() || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
				name == "vendor" || name == "testdata" || name == "node_modules" {
				continue
			}
			visit(path.Join(dir, name), depth+1)
		}
	}
	visit("", 0)
	return out
}

// readModule reads the go.mod in dir, a slash path below r's root. It returns
// nil when there is none that names a module.
func readModule(r *Repo, dir string) *mod {
	data := readRegularFile(r.Root, path.Join(dir, "go.mod"))
	if data == nil {
		return nil
	}
	f, err := gomod.Parse(path.Join(dir, "go.mod"), data)
	if err != nil || xmodule.CheckImportPath(f.Module) != nil {
		return nil
	}
	return &mod{repo: r, dir: dir, path: f.Module, file: f}
}

// maxTextFile bounds what is read from another repository's text files.
const maxTextFile = 4 << 20

// readRegularFile reads a file below root, or returns nil when the path leaves
// root, or it is a link, or it is too large.
func readRegularFile(root, name string) []byte {
	if !filepath.IsLocal(filepath.FromSlash(name)) {
		return nil
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil
	}
	defer func() { _ = dir.Close() }()
	if fi, err := dir.Lstat(filepath.FromSlash(name)); err != nil || !fi.Mode().IsRegular() || fi.Size() > maxTextFile {
		return nil
	}
	f, err := dir.Open(filepath.FromSlash(name))
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxTextFile))
	if err != nil {
		return nil
	}
	return data
}

// inParallel calls fn(0) … fn(n-1), a few at a time.
func inParallel(n int, fn func(int)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4*runtime.GOMAXPROCS(0))
	for i := range n {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			fn(i)
		}()
	}
	wg.Wait()
}
