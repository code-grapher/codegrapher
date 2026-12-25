package golib

import (
	"os"
	"path/filepath"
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
		{what: "a program in place of the package", before: "func F() {}", after: "MAIN", name: "F", outcome: Gone},
		{what: "a file with errors", before: "func F() {}", after: "func G( {}", name: "F", outcome: Unchecked, reason: "missing, but lib.go does not parse"},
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

// A method that is missing is gone only if its type is plainly the same one.
func TestCompareMissingMethod(t *testing.T) {
	const with = "type T struct{}\n\nfunc (T) F() {}\n"
	for _, c := range []struct{ what, before, after, reason string }{
		{"a struct", with, "type T struct{ a int }", ""},
		{"a type parameter", "type T[A any] struct{}\n\nfunc (*T[A]) F() {}", "type T[A any] struct{}", ""},
		{"made from a basic type", "type T int\n\nfunc (T) F() {}", "type T int", ""},
		{"an interface", "type T interface{ F(); G() }", "type T interface{ G() }", ""},
		{"a method of other types", with, "type T struct{}\n\ntype U T\n\nfunc (U) F() {}\n\ntype I interface{ F() }\n\nfunc F() {}", ""},
		{"the type is gone", with, "", reasonTypeGone},
		{"another name", with, "type T = U\n\ntype U struct{}", reasonAlias},
		{"another name for a pointer", with, "type T = *U\n\ntype U struct{}\n\nfunc (U) F() {}", reasonAlias},
		{"names for each other", with, "type T = U\n\ntype U = T", reasonAlias},
		{"another name for a struct", with, "type T = struct{}", reasonAlias},
		{"made from an interface", with, "type I interface{ F() }\n\ntype T I", reasonThrough},
		{"made from a pointer", with, "type T *U\n\ntype U struct{ F func() }", reasonThrough},
		{"made from a type named string", with, "type T string\n\ntype string interface{ F() }", reasonThrough},
		{"embeds", with, "type T struct{ U }\n\ntype U struct{}", reasonEmbeds},
		{"embeds a pointer", with, "import \"sync\"\n\ntype T struct{ *sync.WaitGroup }", reasonEmbeds},
		{"an interface that embeds", "type T interface{ F() }", "type T interface{ error }", reasonEmbeds},
		{"declared twice", with, "type T struct{}\n\ntype T struct{ A int }", reasonTwice},
		{"a method on another name", with, "type T struct{}\n\ntype U = T\n\nfunc (*U) F() {}", reasonReceiver},
		{"a method on a name for a name", with, "type T struct{}\n\ntype U = T\n\ntype V = U\n\nfunc (v *(V)) F() {}", reasonReceiver},
		{"a method on an unknown name", with, "type T struct{}\n\nfunc (U) F() {}", reasonReceiver},
		{"promoted in the version in use", "type T struct{ U }\n\ntype U struct{}\n\nfunc (U) F() {}", "type T struct{}", reasonPromoted},
		{"promoted in both", "type T struct{ U }\n\ntype U struct{}\n\nfunc (U) F() {}", "type T struct{ U }\n\ntype U struct{}\n\nfunc (U) F() {}", reasonPromoted},
	} {
		t.Run(c.what, func(t *testing.T) {
			before := library(t, "example.com/lib", map[string]string{"lib.go": "package lib\n\n" + c.before})
			after := library(t, "example.com/lib", map[string]string{"lib.go": "package lib\n\n" + c.after})
			got := Compare(before.Package(""), after.Package(""), "T", "F", 0)
			if (got.Outcome == Gone) != (c.reason == "") || got.Reason != c.reason {
				t.Errorf("got %+v, want %q", got, c.reason)
			}
		})
	}
	before := library(t, "example.com/lib", map[string]string{"lib.go": "package lib\n\n" + with})
	for name, reason := range map[string]string{
		"t.go": "", "linux.go": "", "t_linux.go": reasonConstrained, "t_amd64.go": reasonConstrained,
		"build !plan9": reasonConstrained, "+build !plan9": reasonConstrained, "build go1.21": reasonConstrained,
	} {
		files := map[string]string{name: "package lib\n\ntype T struct{}\n"}
		if strings.Contains(name, "build") {
			comment := "//go:" + name
			if name[0] == '+' {
				comment = "// " + name
			}
			files = map[string]string{"t.go": comment + "\n\npackage lib\n\ntype T struct{}\n"}
		}
		if got := Compare(before.Package(""), library(t, "example.com/lib", files).Package(""), "T", "F", 0); (got.Outcome == Gone) != (reason == "") || got.Reason != reason {
			t.Errorf("%s: got %+v", name, got)
		}
	}
	// SWIG writes declarations when the package is built.
	after := library(t, "example.com/lib", map[string]string{"lib.go": "package lib\n\ntype T struct{}\n", "x.swigcxx": ""})
	if got := Compare(before.Package(""), after.Package(""), "T", "F", 0); got.Outcome != Unchecked {
		t.Errorf("SWIG: got %+v", got)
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
