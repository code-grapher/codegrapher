package golib

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// library writes a version of a module to disk.
func library(t *testing.T, module string, files map[string]string) *Version {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module " + module + "\n\ngo 1.24\n"
	for name, content := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	v := Folder(dir, module)
	if v == nil {
		t.Fatal("no version")
	}
	return v
}

func TestCompare(t *testing.T) {
	for _, c := range []struct {
		what, before, after, name string
		outcome, reason           string
		unexported                bool
	}{
		{what: "other parameter names", before: "func F(a, b int, c ...string) (n int, err error) { return }", after: "func F(x int, y int, z ...string) (int, error) { return 0, nil }", name: "F"},
		{what: "interface{} and any", before: "func F(a interface{}) {}", after: "func F(a any) {}", name: "F"},
		{what: "another import name", before: "import \"io\"\n\nfunc F(r io.Reader) {}", after: "import stdio \"io\"\n\nfunc F(r stdio.Reader) {}", name: "F"},
		{what: "the library's own path", before: "import \"example.com/lib/sub\"\n\nfunc F(r sub.T) {}", after: "import \"example.com/lib/v2/sub\"\n\nfunc F(r sub.T) {}", name: "F"},
		{what: "another package of the same name", before: "import \"a.example/x\"\n\nfunc F(r x.T) {}", after: "import \"b.example/x\"\n\nfunc F(r x.T) {}", name: "F", outcome: Changed},
		{what: "a type for two parameters", before: "func F(a int, b int) {}", after: "func F(a int) {}", name: "F", outcome: Changed},
		{what: "a variadic parameter", before: "func F(a []int) {}", after: "func F(a ...int) {}", name: "F", outcome: Changed},
		{what: "a type parameter", before: "func F[T any](a T) {}", after: "func F[T comparable](a T) {}", name: "F", outcome: Changed},
		{what: "another receiver", before: "type T struct{}\n\nfunc (T) F() {}", after: "type T struct{}\n\nfunc (*T) F() {}", name: "T.F", outcome: Changed},
		{what: "an unexported field", before: "type T struct{ A int }", after: "type T struct{ A int; b int }", name: "T", outcome: Changed, unexported: true},
		{what: "a field's tag", before: "type T struct{ A int }", after: "type T struct{ A int `json:\"a\"` }", name: "T", outcome: Changed},
		{what: "the order of methods", before: "type T interface{ A(); B() }", after: "type T interface{ B(); A() }", name: "T"},
		{what: "an alias", before: "type T struct{}", after: "type T = struct{}", name: "T", outcome: Changed},
		{what: "a place in an iota group", before: "const (\n\tA = iota\n\tB\n)", after: "const (\n\tA = iota\n\tX\n\tB\n)", name: "B", outcome: Changed},
		{what: "a constant's value", before: "const A = 1", after: "const A = 2", name: "A", outcome: Changed},
		{what: "from function to variable", before: "func F() {}", after: "var F = func() {}", name: "F", outcome: Changed},
		{what: "removed", before: "func F() {}", after: "func G() {}", name: "F", outcome: Gone},
		{what: "a method removed", before: "type T struct{}\n\nfunc (T) F() {}", after: "type T struct{}", name: "T.F", outcome: Gone},
		{what: "a method of a removed type", before: "type T struct{}\n\nfunc (T) F() {}", after: "", name: "T.F", outcome: Gone},
		{what: "a method that an embedded type may have", before: "type T struct{}\n\nfunc (T) F() {}", after: "import \"io\"\n\ntype T struct{ io.Reader }", name: "T.F", outcome: Unchecked, reason: "embeds"},
		{what: "a method of a type of another one", before: "type T struct{}\n\nfunc (T) F() {}", after: "type I interface{ F() }\n\ntype T I", name: "T.F", outcome: Unchecked, reason: "T"},
		{what: "a method in the version in use only by promotion", before: "import \"io\"\n\ntype T struct{ io.Reader }", after: "type T struct{}", name: "T.Read", outcome: Unchecked, reason: "which provides it"},
		{what: "a program in place of the package", before: "func F() {}", after: "MAIN", name: "F", outcome: Gone},
		{what: "a file with errors", before: "func F() {}", after: "func G( {}", name: "F", outcome: Unchecked, reason: "not proven"},
	} {
		t.Run(c.what, func(t *testing.T) {
			before := library(t, "example.com/lib", map[string]string{"lib.go": "package lib\n\n" + c.before})
			next := "package lib\n\n" + c.after
			if c.after == "MAIN" {
				next = "package main\n\nfunc F() {}\n"
			}
			after := library(t, "example.com/lib/v2", map[string]string{"lib.go": next})
			receiver, name, ok := strings.Cut(c.name, ".")
			if !ok {
				receiver, name = "", c.name
			}
			got := Compare(before.Package(""), after.Package(""), receiver, name, 0)
			if got.Outcome != c.outcome || !strings.Contains(got.Reason, c.reason) || got.UnexportedOnly != c.unexported {
				t.Errorf("got %+v", got)
			}
		})
	}
}

func TestCompareBuildConstraints(t *testing.T) {
	files := func(windows string) map[string]string {
		return map[string]string{"a_linux.go": "package lib\n\nfunc F() {}\n", "a_windows.go": "package lib\n\nfunc F(" + windows + ") {}\n"}
	}
	before := library(t, "example.com/lib", files(""))
	if got := Compare(before.Package(""), library(t, "example.com/lib", files("")).Package(""), "", "F", 0); got.Outcome != Same {
		t.Errorf("got %+v", got)
	}
	got := Compare(before.Package(""), library(t, "example.com/lib", files("a int")).Package(""), "", "F", 0)
	if got.Outcome != Changed || got.After != "func F(a int)" {
		t.Errorf("got %+v", got)
	}
}

func TestBrief(t *testing.T) {
	long := strings.Repeat("x int; ", 40)
	before, after := Brief("type T struct{"+long+"Old string}", "type T struct{"+long+"New struct{A int; B int}}")
	if before != "type T struct{Old string; …}" || after != "type T struct{New struct{A int; B int}; …}" {
		t.Errorf("%s\n%s", before, after)
	}
}

// Syntax takes memory by punctuation and lines, not by size.
func TestPackageMarks(t *testing.T) {
	old := maxMarks
	maxMarks = 100
	defer func() { maxMarks = old }()
	dir := t.TempDir()
	for name, text := range map[string]string{
		"a.go": "package p\n\nfunc Small() {}\n",
		"b.go": "package p\n\nvar L = []int{" + strings.Repeat("1,", 100) + "}\n",
		"c.go": "package p\n\n// " + strings.Repeat("x", 1000) + "\nfunc Long() {}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := Folder(dir, "example.com/p").Package("")
	if len(p.Lookup("", "Small")) != 1 || len(p.Lookup("", "Long")) != 1 || len(p.Lookup("", "L")) != 0 || p.Unread != "b.go could not be read" {
		t.Errorf("read = %q, unread %q", slices.Sorted(maps.Keys(p.decls)), p.Unread)
	}
}
