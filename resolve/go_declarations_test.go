package resolve_test

import (
	"testing"

	"github.com/specscore/codegrapher/resolve"
)

func TestGoDeclarationsHash(t *testing.T) {
	const src = "package p\n\nimport \"x\"\n\nvar V = func() int { return 1 }()\n\nfunc F(a int) x.T { return x.New() }\n\nfunc G() {}\n"
	for _, tt := range []struct {
		name, file, src string
		same            bool
	}{
		{"body", "p.go", "package p\n\nimport \"x\"\n\nvar V = func() int { return 1 }()\n\nfunc F(a int) x.T { if a > 0 { return x.T{} }; return x.New() }\n\nfunc G() {}\n", true},
		{"comments and layout", "p.go", "// Package p.\npackage p\n\nimport \"x\"\n// V.\nvar V = func() int { return 1 }()\n\n// F.\nfunc F(a int) x.T {\n\treturn x.New()\n}\n\nfunc G() {\n}\n", true},
		{"signature", "p.go", "package p\n\nimport \"x\"\n\nvar V = func() int { return 1 }()\n\nfunc F(a int) *x.T { return x.New() }\n\nfunc G() {}\n", false},
		{"initial value", "p.go", "package p\n\nimport \"x\"\n\nvar V = func() int { return 2 }()\n\nfunc F(a int) x.T { return x.New() }\n\nfunc G() {}\n", false},
		{"import", "p.go", "package p\n\nimport \"y\"\n\nvar V = func() int { return 1 }()\n\nfunc F(a int) x.T { return x.New() }\n\nfunc G() {}\n", false},
		{"order", "p.go", "package p\n\nimport \"x\"\n\nvar V = func() int { return 1 }()\n\nfunc G() {}\n\nfunc F(a int) x.T { return x.New() }\n", false},
		{"declaration after the last body", "p.go", src + "\ntype T int\n", false},
		{"build constraint", "p.go", "//go:build !linux\n\n" + src, false},
		{"build constraint in the name", "p_windows.go", src, false},
		{"syntax error in a body", "p.go", "package p\n\nimport \"x\"\n\nvar V = func() int { return 1 }()\n\nfunc F(a int) x.T { return x.New( }\n\nfunc G() {}\n", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolve.GoDeclarationsHash("p.go", []byte(src)) == resolve.GoDeclarationsHash(tt.file, []byte(tt.src)); got != tt.same {
				t.Errorf("same hash = %v, want %v", got, tt.same)
			}
		})
	}
}
