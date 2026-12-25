package resolve_test

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/internal/extract"
	"github.com/specscore/codegrapher/model"
	"github.com/specscore/codegrapher/resolve"
	"github.com/specscore/codegrapher/store"
)

// resolveGoFixture writes the files of a txtar-style archive ("-- name --"
// headers), extracts and resolves them, and returns every resolved edge as
// "source kind target-file:target", heuristic edges prefixed with "~".
func resolveGoFixture(t *testing.T, archive string) ([]string, resolve.Stats) {
	t.Helper()
	root := t.TempDir()
	s, err := store.Initialize(filepath.Join(t.TempDir(), store.DatabaseFilename))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	var goMods []string
	for _, section := range strings.Split("\n"+archive, "\n-- ")[1:] {
		name, content, ok := strings.Cut(section, " --\n")
		if !ok {
			t.Fatalf("bad fixture header in %q", section)
		}
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if path.Base(name) == "go.mod" {
			goMods = append(goMods, name)
			continue
		}
		res, err := extract.ExtractFile(name, []byte(content), model.LangGo)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.UpsertFile(model.FileRecord{Path: name, Language: model.LangGo, ContentHash: name}); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertNodes(res.Nodes); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertEdges(res.Edges); err != nil {
			t.Fatal(err)
		}
		if err := s.InsertUnresolvedRefs(res.UnresolvedReferences); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := resolve.ResolveWithOptions(s, root, resolve.Options{GoModFiles: goMods})
	if err != nil {
		t.Fatal(err)
	}
	return resolvedGoEdges(t, s), stats
}

func resolvedGoEdges(t *testing.T, s *store.Store) []string {
	t.Helper()
	edges, err := s.AllEdges()
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, e := range edges {
		if e.Kind == model.EdgeContains || e.Kind == model.EdgeImports {
			continue
		}
		from, err := s.GetNodeByID(e.Source)
		if err != nil || from == nil {
			t.Fatalf("source of %+v: %v", e, err)
		}
		to, err := s.GetNodeByID(e.Target)
		if err != nil || to == nil {
			t.Fatalf("target of %+v: %v", e, err)
		}
		line := from.QualifiedName + " " + string(e.Kind) + " " + to.FilePath + ":" + to.QualifiedName
		if e.Provenance == "heuristic" {
			line = "~" + line
		}
		out = append(out, line)
	}
	slices.Sort(out)
	return out
}

func times(n int, edge string) []string { return slices.Repeat([]string{edge}, n) }

const goModLib = `-- lib/go.mod --
module example.com/lib

go 1.26
-- app/go.mod --
module example.com/app

go 1.26
`

func TestGoWorkspaceReferences(t *testing.T) {
	tests := []struct {
		name    string
		archive string
		want    []string
	}{
		{"function call and in-module call", goModLib + `-- lib/db/db.go --
package db

func Open() {}
-- app/util/util.go --
package util

func Help() {}
-- app/main.go --
package app

import (
	"example.com/app/util"
	"example.com/lib/db"
)

func Run() {
	db.Open()
	util.Help()
}
`, []string{
			"Run calls app/util/util.go:Help",
			"Run calls lib/db/db.go:Open",
		}},
		{"aliased and dot imports", goModLib + `-- lib/db/db.go --
package db

func Open() {}
-- lib/dot/dot.go --
package dot

func Dotted() {}
-- app/main.go --
package app

import (
	store "example.com/lib/db"
	. "example.com/lib/dot"
)

func Run() {
	store.Open()
	Dotted()
}
`, []string{
			"Run calls lib/db/db.go:Open",
			"Run calls lib/dot/dot.go:Dotted",
		}},
		{"package name differs from the path", goModLib + `-- lib/go-db/db.go --
package database

func Open() {}
-- app/main.go --
package app

import "example.com/lib/go-db"

func Run() { database.Open() }
`, []string{"Run calls lib/go-db/db.go:Open"}},
		{"methods on imported types", goModLib + `-- lib/db/db.go --
package db

type Base struct{}

func (Base) Ping() {}

type DB struct {
	Base
	Log Logger
}

type Logger interface{ Print(s string) }

func Open() (*DB, error) { return nil, nil }

func (d *DB) Close() {}
func (d *DB) Self() *DB { return d }
-- app/main.go --
package app

import "example.com/lib/db"

type holder struct{ conn *db.DB }

func result() {
	d, err := db.Open()
	_ = err
	d.Close()
	d.Ping()
	d.Log.Print("x")
	d.Self().Self().Close()
}

func (h holder) field() { h.conn.Close() }

func param(ds []*db.DB, m map[string]db.DB) {
	for _, d := range ds {
		d.Close()
	}
	m["a"].Ping()
}

func literal() {
	d := &db.DB{}
	d.Close()
}
`, []string{
			"DB::Self references lib/db/db.go:DB",
			"Open references lib/db/db.go:DB",
			"holder::field calls lib/db/db.go:DB::Close",
			"literal calls lib/db/db.go:DB::Close",
			"literal instantiates lib/db/db.go:DB",
			"param calls lib/db/db.go:Base::Ping",
			"param calls lib/db/db.go:DB::Close",
			"param references lib/db/db.go:DB",
			"param references lib/db/db.go:DB",
			"result calls lib/db/db.go:Base::Ping",
			"result calls lib/db/db.go:DB::Close",
			"result calls lib/db/db.go:DB::Close",
			"result calls lib/db/db.go:DB::Self",
			"result calls lib/db/db.go:DB::Self",
			"result calls lib/db/db.go:Logger::Print",
			"result calls lib/db/db.go:Open",
		}},
		{"generics", goModLib + `-- lib/rec/rec.go --
package rec

type Rec[T any] struct{ Data T }

func New[T any](v T) Rec[T] { return Rec[T]{} }

type Alias = Rec[*User]

type User struct{}

func (*User) Name() string { return "" }
-- app/main.go --
package app

import "example.com/lib/rec"

func aliased(a rec.Alias) { a.Data.Name() }

func inferred() {
	r := rec.New(&rec.User{})
	r.Data.Name()
}
`, []string{
			"New references lib/rec/rec.go:Rec",
			"aliased calls lib/rec/rec.go:User::Name",
			"aliased references lib/rec/rec.go:Alias",
			"inferred calls lib/rec/rec.go:New",
			"inferred calls lib/rec/rec.go:User::Name",
			"inferred instantiates lib/rec/rec.go:User",
		}},
		{"receivers through statements and expressions", goModLib + `-- lib/t/t.go --
package t

type T struct {
	Next *T
	List []T
	ByID map[string]*T
	Ch   chan T
	Fn   func() T
}

func (T) M() {}

type U struct{}

func (U) M() {}

type Both interface {
	Mer
	N()
}

type Mer interface{ M() }

type Same = T

type Box[K comparable, V any] struct{ Vals map[K]V }

func (b Box[K, V]) Get(k K) V { return b.Vals[k] }

type Emb struct {
	*Box[string, T]
}

var Global = New()

var Typed T

func New() *T { return &T{} }

func Pair() (T, U) { return T{}, U{} }

func Pick[V any](vs []V, f func(V) bool) V { return vs[0] }

func Keep[V any](v *V) *V { return v }
-- app/main.go --
package app

import "example.com/lib/t"

func vars() {
	var a t.T
	a.M()
	var b, c = t.Pair()
	b.M()
	c.M()
	const k = 1
	type local struct{ in t.U }
	var l local
	l.in.M()
	t.Global.M()
	t.Typed.M()
}

func flow(x any, v t.T) {
	if n := v.Next; n != nil {
		n.M()
	} else {
		n.M()
	}
	for i := v.Next; i != nil; i = i.Next {
		i.M()
	}
	switch n := v.List[0]; {
	case true:
		n.M()
	default:
		n.M()
	}
	switch y := x.(type) {
	case t.T:
		y.M()
	case *t.U:
		y.M()
	case t.Mer, t.Both:
		y.M()
	}
	select {
	case r := <-v.Ch:
		r.M()
	case <-v.Ch:
	}
	{
		v := t.U{}
		v.M()
	}
	v.M()
label:
	for _, e := range v.ByID {
		e.M()
		break label
	}
	for e := range v.Ch {
		e.M()
	}
	for i, r := range "s" {
		_, _ = i, r
	}
}

func exprs(v t.T, x any, both t.Both) {
	(&v).M()
	(*v.Next).M()
	x.(t.U).M()
	v.Fn().M()
	v.List[1:][0].M()
	v.ByID["a"].M()
	func(u t.U) { u.M() }(t.U{})
	defer v.M()
	go v.M()
	both.M()
	new(t.T).M()
	t.Same(v).M()
	append(v.List, v)[0].M()
	make([]t.T, 1)[0].M()
	m, ok := v.ByID["a"]
	_ = ok
	m.M()
	p, _ := x.(*t.T)
	p.M()
}

func generic(e t.Emb, b t.Box[int, *t.U]) {
	e.Get("a").M()
	b.Get(1).M()
	t.Pick(e.Vals2(), nil).M()
	t.Pick([]t.U{}, nil).M()
	t.Keep(&t.T{}).M()
}
`, slices.Concat(
			times(1, "Global calls lib/t/t.go:New"),
			times(1, "New instantiates lib/t/t.go:T"),
			times(1, "New references lib/t/t.go:T"),
			times(1, "Pair instantiates lib/t/t.go:T"),
			times(1, "Pair instantiates lib/t/t.go:U"),
			times(1, "Pair references lib/t/t.go:T"),
			times(1, "Pair references lib/t/t.go:U"),
			times(1, "exprs calls lib/t/t.go:Mer::M"),
			times(1, "exprs calls lib/t/t.go:Same"),
			times(13, "exprs calls lib/t/t.go:T::M"),
			times(2, "exprs calls lib/t/t.go:U::M"),
			times(1, "exprs instantiates lib/t/t.go:U"),
			times(1, "exprs references lib/t/t.go:Both"),
			times(1, "exprs references lib/t/t.go:T"),
			times(10, "flow calls lib/t/t.go:T::M"),
			times(2, "flow calls lib/t/t.go:U::M"),
			times(1, "flow instantiates lib/t/t.go:U"),
			times(1, "flow references lib/t/t.go:T"),
			times(2, "generic calls lib/t/t.go:Box::Get"),
			times(1, "generic calls lib/t/t.go:Keep"),
			times(2, "generic calls lib/t/t.go:Pick"),
			times(2, "generic calls lib/t/t.go:T::M"),
			times(1, "generic calls lib/t/t.go:U::M"),
			times(1, "generic instantiates lib/t/t.go:T"),
			times(1, "generic references lib/t/t.go:Box"),
			times(1, "generic references lib/t/t.go:Emb"),
			times(1, "generic references lib/t/t.go:U"),
			times(1, "vars calls lib/t/t.go:Pair"),
			times(4, "vars calls lib/t/t.go:T::M"),
			times(2, "vars calls lib/t/t.go:U::M"),
			times(1, "~Mer::M calls lib/t/t.go:T::M"),
			times(1, "~Mer::M calls lib/t/t.go:U::M"),
			times(1, "~T implements lib/t/t.go:Mer"),
			times(1, "~U implements lib/t/t.go:Mer"),
		)},
		{"nested module owns its subtree", goModLib + `-- lib/sub/go.mod --
module example.com/lib/sub

go 1.26
-- lib/sub/pkg/a.go --
package pkg

func Nested() {}
-- lib/other/go.mod --
module example.net/elsewhere

go 1.26
-- lib/other/b.go --
package other

func Cut() {}
-- app/main.go --
package app

import (
	"example.com/lib/other"
	"example.com/lib/sub/pkg"
	"example.net/elsewhere"
)

func Run() {
	pkg.Nested()
	other.Cut()
}
`, []string{"Run calls lib/sub/pkg/a.go:Nested"}},
		{"major version suffix", `-- v1/go.mod --
module example.com/lib

go 1.26
-- v1/api/a.go --
package api

func Call() {}
-- v2/go.mod --
module example.com/lib/v2

go 1.26
-- v2/lib.go --
package lib

func Root() {}
-- v2/api/a.go --
package api

func Call() {}
-- app/go.mod --
module example.com/app

go 1.26
-- app/old.go --
package app

import "example.com/lib/api"

func old() { api.Call() }
-- app/new.go --
package app

import (
	"example.com/lib/v2"
	"example.com/lib/v2/api"
)

func new_() {
	api.Call()
	lib.Root()
}
`, []string{
			"new_ calls v2/api/a.go:Call",
			"new_ calls v2/lib.go:Root",
			"old calls v1/api/a.go:Call",
		}},
		{"same names in unrelated modules stay unlinked", goModLib + `-- lib/db/db.go --
package db

type Conn struct{}

func Open() *Conn { return nil }
func (*Conn) Flush() {}
-- app/main.go --
package app

import (
	"example.com/library/db"
	"other.org/lib/db2"
)

func param(c *db.Conn, d db2.Conn) {
	db.Open()
	c.Flush()
	d.Flush()
	Open()
	_ = db.Conn{}
}

func unknown(x interface{ Do() }) { x.Do().Flush() }
`, []string{"Open references lib/db/db.go:Conn"}},
		{"local names shadow the import", goModLib + `-- lib/db/db.go --
package db

func Open() {}
-- app/main.go --
package app

import "example.com/lib/db"

type local struct{}

func (local) Open() {}

func shadow(db local) { db.Open() }

func after() {
	db.Open()
	db := local{}
	db.Open()
}
`, []string{
			"after calls app/main.go:local::Open",
			"after calls lib/db/db.go:Open",
			"after instantiates app/main.go:local",
			"shadow calls app/main.go:local::Open",
			"shadow references app/main.go:local",
		}},
		{"test files are invisible to importers", goModLib + `-- lib/db/db_test.go --
package db

func Helper() {}
-- lib/db/db.go --
package db

func Open() {}
-- lib/db/ext_test.go --
package db_test

import "example.com/lib/db"

func external() { db.Open() }
-- app/main.go --
package app

import "example.com/lib/db"

func Run() { db.Helper() }
`, []string{"external calls lib/db/db.go:Open"}},
		{"test files see test declarations of the package under test", `-- go.mod --
module example.com/root

go 1.26
-- tools/go.mod --
module example.com/root/tools

go 1.26
-- b/b.go --
package b

type T struct{ In }

type In struct{}

func (In) Name() {}
-- b/export_test.go --
package b

func Hid() {}

func (T) Name() {}
-- b/in_test.go --
package b

func inside(t T) { t.Name() }
-- b/b_test.go --
package b_test

import "example.com/root/b"

func external(t b.T) {
	b.Hid()
	t.Name()
}
-- a/a.go --
package a

import "example.com/root/b"

func use(t b.T) {
	b.Hid()
	t.Name()
}
`, []string{
			"external calls b/export_test.go:Hid",
			"external calls b/export_test.go:T::Name",
			"external references b/b.go:T",
			"inside calls b/export_test.go:T::Name",
			"inside references b/b.go:T",
			"use calls b/b.go:In::Name",
			"use references b/b.go:T",
		}},
		{"files that build win over those that do not", goModLib + `-- lib/db/a.go --
//go:build ignore

package db

func Open() {}
-- lib/db/b_windows.go --
package db

func Open() {}
-- lib/db/c.go --
//go:build !windows

package db

func Open() {}
-- lib/db/only_windows.go --
package db

func OnlyWindows() {}
-- app/main.go --
package app

import "example.com/lib/db"

func Run() {
	db.Open()
	db.OnlyWindows()
}
`, []string{
			"Run calls lib/db/c.go:Open",
			"Run calls lib/db/only_windows.go:OnlyWindows",
		}},
		{"unparseable go.mod still bounds its files", goModLib + `-- lib/tmpl/go.mod --
module {{path}}
-- lib/tmpl/t.go --
package tmpl

func Generated() {}
-- app/main.go --
package app

import "example.com/lib/tmpl"

func Run() { tmpl.Generated() }
`, []string{}},
		{"implements compares types, not spelling", goModLib + `-- lib/port/port.go --
package port

import (
	"context"
	"io"
)

type Key struct{}

type KeyAlias = Key

type List[T any] []T

type All interface {
	Closer
	A(ctx context.Context, k *Key, bs ...byte) (map[string][]Key, error)
	B(f func(Key) error, in <-chan Key, out chan<- Key, both chan Key)
	C(x interface{}, s struct{}, r io.Reader, a [4]rune)
	D(l List[Key]) any
}

type Closer interface{ Close() error }

type Sealed interface{ seal() }

type Num interface{ ~int | ~string }
-- app/a.go --
package app

import (
	ctx "context"
	stdio "io"

	p "example.com/lib/port"
)

type closing struct{}

func (*closing) Close() (err error) { return nil }

type Impl struct{ *closing }

func (Impl) A(c ctx.Context, k *p.KeyAlias, bs ...uint8) (map[string][]p.Key, error) { return nil, nil }
func (Impl) B(f func(k p.Key) error, in <-chan p.Key, out chan<- p.Key, both chan p.Key) {}
func (Impl) C(x any, s struct{}, r stdio.Reader, a [4]int32) {}
func (Impl) D(l p.List[p.Key]) interface{} { return nil }

type Wrong struct{ closing }

func (Wrong) A(c ctx.Context, k *p.Key, bs []byte) (map[string][]p.Key, error) { return nil, nil }
func (Wrong) B(f func(k p.Key) error, in, out, both chan p.Key) {}
func (Wrong) C(x any, s struct{}, r stdio.Writer, a [5]rune) {}
func (Wrong) D(l p.List[string]) interface{} { return nil }

type sealer struct{}

func (sealer) seal() {}
`, slices.Concat(
			times(1, "Impl::A references lib/port/port.go:Key"),
			times(1, "Impl::A references lib/port/port.go:KeyAlias"),
			times(4, "Impl::B references lib/port/port.go:Key"),
			times(1, "Impl::D references lib/port/port.go:Key"),
			times(1, "Impl::D references lib/port/port.go:List"),
			times(2, "Wrong::A references lib/port/port.go:Key"),
			times(2, "Wrong::B references lib/port/port.go:Key"),
			times(1, "Wrong::D references lib/port/port.go:List"),
			times(1, "~All::A calls app/a.go:Impl::A"),
			times(1, "~All::B calls app/a.go:Impl::B"),
			times(1, "~All::C calls app/a.go:Impl::C"),
			times(1, "~All::D calls app/a.go:Impl::D"),
			times(1, "~Closer::Close calls app/a.go:closing::Close"),
			times(1, "~Impl implements lib/port/port.go:All"),
			times(1, "~Impl implements lib/port/port.go:Closer"),
			times(1, "~Wrong implements lib/port/port.go:Closer"),
			times(1, "~closing implements lib/port/port.go:Closer"),
		)},
		{"implements needs the import and the exact signature", goModLib + `-- lib/port/port.go --
package port

type Key struct{}

type Store interface{ Get(k Key) error }
-- app/a.go --
package app

import "example.com/lib/port"

type Good struct{}

func (Good) Get(port.Key) error { return nil }

type OtherKey struct{}

func (OtherKey) Get(string) error { return nil }
-- app/unrelated/u.go --
package unrelated

type Key struct{}

type Lonely struct{}

func (Lonely) Get(Key) error { return nil }
`, []string{
			"Good::Get references lib/port/port.go:Key",
			"Lonely::Get references app/unrelated/u.go:Key",
			"~Good implements lib/port/port.go:Store",
			"~Store::Get calls app/a.go:Good::Get",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, stats := resolveGoFixture(t, tt.archive)
			slices.Sort(tt.want)
			if !slices.Equal(got, tt.want) {
				t.Errorf("edges:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(tt.want, "\n  "))
			}
			if len(stats.Warnings) != 0 {
				t.Errorf("unexpected warnings: %+v", stats.Warnings)
			}
		})
	}
}

func TestGoWorkspaceDuplicateModulePath(t *testing.T) {
	got, stats := resolveGoFixture(t, `-- one/go.mod --
module example.com/lib

go 1.26
-- one/db/db.go --
package db

func Open() {}
-- one/use.go --
package lib

import "example.com/lib/db"

func Own() { db.Open() }
-- two/go.mod --
module example.com/lib

go 1.26
-- two/db/db.go --
package db

func Open() {}
-- app/go.mod --
module example.com/app

go 1.26
-- app/main.go --
package app

import "example.com/lib/db"

func Run() { db.Open() }
`)
	if want := []string{"Own calls one/db/db.go:Open"}; !slices.Equal(got, want) {
		t.Errorf("edges = %v, want %v", got, want)
	}
	if len(stats.Warnings) != 1 {
		t.Fatalf("warnings = %+v, want one", stats.Warnings)
	}
	w := stats.Warnings[0]
	if w.Code != "ambiguous_go_module" || w.Severity != "warning" || w.FilePath != "one/go.mod" ||
		!strings.Contains(w.Message, "example.com/lib") || !strings.Contains(w.Message, "two/go.mod") {
		t.Errorf("warning = %+v", w)
	}
}

// A module path that is a string prefix of an import, but not a segment
// prefix, does not own it.
func TestGoModulesImportDir(t *testing.T) {
	root := t.TempDir()
	mods := map[string]string{"lib/go.mod": "example.com/lib", "root/go.mod": "example.com/x", "root/nested/go.mod": "example.com/x/nested"}
	var files []string
	for file, module := range mods {
		abs := filepath.Join(root, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(abs, []byte("module "+module+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	modules := resolve.NewGoModules(root, files)
	for importPath, want := range map[string]string{
		"example.com/lib":          "lib",
		"example.com/lib/a/b":      "lib/a/b",
		"example.com/x/nested/pkg": "root/nested/pkg",
		"example.com/x/nest":       "root/nest",
		"example.com/library":      "",
		"example.com":              "",
		"fmt":                      "",
	} {
		if dir, ok := modules.ImportDir("lib/a.go", importPath); dir != want || ok != (want != "") {
			t.Errorf("ImportDir(%q) = %q, %v; want %q", importPath, dir, ok, want)
		}
	}
	if resolve.NewGoModules(root, nil) != nil {
		t.Error("GoModules of an index without modules is not nil")
	}
}
