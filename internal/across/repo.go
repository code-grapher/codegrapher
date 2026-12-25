package across

import (
	"errors"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/specscore/codegrapher/indexer"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/query"
	"github.com/specscore/codegrapher/store"
)

// Repo is one repository of a Set.
type Repo struct {
	Name string // "" for the repository the question is asked in
	Root string

	indexed bool
	modules []*mod

	// Set once the index is open.
	opened  bool
	failure *Skipped
	cause   error // of the failure, if an error led to it
	stores  []*store.Store
	check   *indexer.ReadCheck // of a neighbour
	bounds  map[string]*mod    // folder of each tracked go.mod
	clauses map[string]string  // folder → package clause

	commit string
	dirty  bool
}

// Skipped is a repository that could have held a part of the answer.
type Skipped struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	Fix    string `json:"fix"`
}

// neighborBusyTimeout keeps one locked neighbour from delaying the answer.
const neighborBusyTimeout = 250 * time.Millisecond

// open opens the Go part of a neighbour's index read-only. It never waits for,
// upgrades or locks the index; a problem is kept in r.failure.
func (r *Repo) open() bool {
	if r.opened || r.failure != nil {
		return r.failure == nil
	}
	quoted := shellQuote(r.Root)
	if fi, err := os.Lstat(indexer.GetCodeGraphDir(r.Root)); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return r.fail("its index is a link, which is not followed", "replace the link "+shellQuote(indexer.GetCodeGraphDir(r.Root))+" by the folder it leads to")
	}
	if !r.indexed {
		return r.fail("it has no index", "codegrapher init "+quoted)
	}
	if r.beingWritten() {
		return r.busy()
	}
	dbs, err := filepath.Glob(filepath.Join(indexer.GetCodeGraphDir(r.Root), "codegraph-go-*.db"))
	if err != nil || len(dbs) == 0 {
		return r.fail("its index holds no Go code", "codegrapher sync "+quoted)
	}
	for _, db := range dbs {
		if fi, err := os.Lstat(db); err != nil || !fi.Mode().IsRegular() {
			return r.fail("its index is not a regular file", "codegrapher init "+quoted)
		}
		s, err := store.OpenReadOnly(db, store.WithBusyTimeout(neighborBusyTimeout))
		if err != nil {
			return r.failWith(err)
		}
		r.stores = append(r.stores, s)
		built, err := s.GetMetadata("indexed_with_extraction_version")
		if err != nil {
			return r.failWith(err)
		}
		if built != strconv.Itoa(indexer.ExtractionVersion) {
			return r.fail("its index has another format version", "codegrapher sync "+quoted)
		}
	}
	r.check = indexer.StartRead(r.Root, r.stores)
	if !r.complete() {
		return false
	}
	return r.loadState()
}

func (r *Repo) fail(reason, fix string) bool {
	if r.Name != "" { // the caller owns the stores of its own repository
		r.close()
	}
	r.failure = &Skipped{Path: r.Root, Reason: reason, Fix: fix}
	return false
}

// beingWritten reports whether a process holds the lock of r's index.
func (r *Repo) beingWritten() bool {
	fi, err := os.Lstat(filepath.Join(indexer.GetCodeGraphDir(r.Root), "codegraph.lock"))
	return err == nil && fi.Mode().IsRegular() && indexer.WriterActive(r.Root)
}

// complete reports whether r's index has been complete, and the same, since it
// was opened. Otherwise r fails.
func (r *Repo) complete() bool {
	warning := r.check.Warning()
	if warning == nil {
		return true
	}
	switch warning.State {
	case indexer.ReadInterrupted:
		return r.interrupted()
	case indexer.ReadUpdating:
		return r.busy()
	case indexer.ReadChanged:
		return r.fail("its index was updated while it was read", "ask again")
	}
	return r.failWith(errors.New(warning.Message))
}

func (r *Repo) interrupted() bool {
	return r.fail("its index is incomplete, because an update was interrupted", "codegrapher sync "+shellQuote(r.Root))
}

func (r *Repo) busy() bool {
	return r.fail("its index is being written", "wait until that ends; if nothing is indexing, codegrapher unlock "+shellQuote(r.Root))
}

// Fail records that r's index could not be read.
func (r *Repo) Fail(err error) { r.failWith(err) }

func (r *Repo) failWith(err error) bool {
	r.cause = err
	quoted := shellQuote(r.Root)
	switch {
	case errors.Is(err, store.ErrNeedsUpgrade):
		return r.fail("its index has another format version", "codegrapher sync "+quoted)
	case errors.Is(store.AsCorrupt(err), store.ErrInterrupted):
		return r.interrupted()
	case store.IsBusy(err):
		return r.fail("its index is locked", "wait until indexing completes")
	}
	return r.fail("its index is damaged (the fix also deletes coverage ingested into it)", "codegrapher uninit --force "+quoted+" && codegrapher init "+quoted)
}

func (r *Repo) close() {
	for _, s := range r.stores {
		_ = s.Close()
	}
	r.stores = nil
}

// loadState reads what the open stores say about the repository.
func (r *Repo) loadState() bool {
	r.bounds, r.clauses = map[string]*mod{}, map[string]string{}
	for _, s := range r.stores {
		files, err := s.FilePathsNamed("go.mod")
		if err != nil {
			return r.failWith(err)
		}
		for _, f := range files {
			dir := dirOf(f)
			// The module of a go.mod that cannot be read is unknown, but its
			// folder still does not belong to the module around it.
			r.bounds[dir] = nil
			if i := slices.IndexFunc(r.modules, func(m *mod) bool { return m.dir == dir }); i >= 0 {
				r.bounds[dir] = r.modules[i]
			} else if m := readModule(r, dir); m != nil {
				r.bounds[dir] = m
			}
		}
	}
	if len(r.stores) > 0 {
		var err error
		if r.commit, r.dirty, err = indexer.IndexedRevision(r.stores[0]); err != nil {
			return r.failWith(err)
		}
		if strings.ContainsFunc(r.commit, func(c rune) bool { return !strings.ContainsRune("0123456789abcdef", c) }) {
			r.commit = ""
		}
	}
	r.opened = true
	return true
}

// owner returns the module holding the files of a folder, or nil.
func (r *Repo) owner(dir string) *mod {
	for {
		if m, ok := r.bounds[dir]; ok || dir == "" {
			return m
		}
		dir = dirOf(dir)
	}
}

// HasFile reports whether name is a regular file inside r, reached without
// leaving r through a link.
func (r *Repo) HasFile(name string) bool { return readRegularFile(r.Root, name) != nil }

// importable reports whether any module can import the package.
func importable(pkg string) bool {
	return !strings.Contains("/"+pkg+"/", "/internal/")
}

func dirOf(p string) string {
	if dir := path.Dir(p); dir != "." {
		return dir
	}
	return ""
}

// symbol identifies a declaration across repositories.
type symbol struct {
	pkg      string // import path
	receiver string // "" for a package-level declaration
	name     string
}

// symbolOf returns the identity of n, a node of r, and the module holding it.
// Only declarations that another module can use have one.
func (r *Repo) symbolOf(n model.Node) (symbol, *mod) {
	switch n.Kind {
	case model.KindFunction, model.KindMethod, model.KindStruct, model.KindInterface,
		model.KindTypeAlias, model.KindVariable, model.KindConstant:
	default:
		return symbol{}, nil
	}
	if n.Language != model.LangGo || !token.IsExported(n.Name) || strings.HasSuffix(n.FilePath, "_test.go") {
		return symbol{}, nil
	}
	receiver := ""
	if n.Kind == model.KindMethod {
		var ok bool
		if receiver, _, ok = strings.Cut(n.QualifiedName, "::"); !ok || !token.IsExported(receiver) {
			return symbol{}, nil
		}
	}
	dir := dirOf(n.FilePath)
	m := r.owner(dir)
	if m == nil {
		return symbol{}, nil
	}
	return symbol{path.Join(m.path, strings.TrimPrefix(dir, m.dir)), receiver, n.Name}, m
}

// packageClause returns the package name declared in a file of r, "" when it
// cannot be read.
func (r *Repo) packageClause(file string) string {
	dir := dirOf(file)
	name, known := r.clauses[dir]
	if !known {
		if src := readRegularFile(r.Root, file); src != nil {
			if f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.PackageClauseOnly); err == nil {
				name = f.Name.Name
			}
		}
		r.clauses[dir] = name
	}
	return name
}

// declares reports whether node n of r is what ref denotes, given that their
// identities agree: a package must also go by the name the reference uses.
func (r *Repo) declares(n model.Node, ref model.ExternalReference) bool {
	return ref.PackageName == "" || ref.PackageName == r.packageClause(n.FilePath)
}

// ref is n as a result of r. ok is false for a node that no honest index holds.
func (r *Repo) ref(n model.Node) (query.SymbolRef, bool) {
	if r.Name != "" && (!filepath.IsLocal(filepath.FromSlash(n.FilePath)) ||
		!printable(n.FilePath+n.Name+n.QualifiedName+n.Signature+string(n.Kind))) {
		return query.SymbolRef{}, false
	}
	return query.SymbolRef{Name: n.Name, Kind: n.Kind, FilePath: n.FilePath, StartLine: n.StartLine, Repo: r.Name}, true
}

// printable reports whether s can be shown without steering a terminal.
func printable(s string) bool {
	return !strings.ContainsFunc(s, func(c rune) bool { return !unicode.IsPrint(c) && c != '\n' && c != '\t' })
}

var shellSafe = func(c rune) bool {
	return c < unicode.MaxASCII && (unicode.IsLetter(c) || unicode.IsDigit(c) || strings.ContainsRune("/._-+:@", c))
}

func shellQuote(s string) string {
	if !strings.ContainsFunc(s, func(c rune) bool { return !shellSafe(c) }) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// staleness says why r's index does not match its files, or "". It runs no
// configurable Git feature (hooks, filters, fsmonitor) in the repository.
func (r *Repo) staleness() string {
	head := gitLine(r.Root, "rev-parse", "HEAD")
	if head != "" && r.commit != "" && head != r.commit {
		return "its files are at " + short(head)
	}
	known := map[string]bool{}
	for _, s := range r.stores {
		files, err := s.GetAllFiles()
		if err != nil {
			return "its files could not be compared"
		}
		for _, f := range files {
			known[f.Path] = true
			if !filepath.IsLocal(filepath.FromSlash(f.Path)) || path.Ext(f.Path) != ".go" && path.Base(f.Path) != "go.mod" {
				continue
			}
			fi, err := os.Lstat(filepath.Join(r.Root, filepath.FromSlash(f.Path)))
			if err != nil {
				return "a file was removed since"
			}
			if fi.Size() != f.Size {
				return "a file changed since"
			}
			if fi.ModTime().UnixMilli() != f.ModifiedAt {
				if data := readRegularFile(r.Root, f.Path); data != nil && indexer.HashContent(data) != f.ContentHash {
					return "a file changed since"
				}
			}
		}
	}
	added := gitLine(r.Root, "ls-files", "-z", "--others", "--exclude-standard", "--", "*.go")
	for name := range strings.SplitSeq(added, "\x00") {
		if name != "" && !known[name] {
			return "a file was added since"
		}
	}
	return ""
}

func short(commit string) string {
	return commit[:min(len(commit), 9)]
}
