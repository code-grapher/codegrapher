package resolve_test

import (
	"slices"
	"strings"
	"testing"
)

// A replace directive decides what the module containing it imports.
func TestGoWorkspaceReplace(t *testing.T) {
	const archive = `-- lib/go.mod --
module example.com/lib

go 1.26
-- lib/db/db.go --
package db

func Open() {}
-- fork/go.mod --
module example.com/lib

go 1.26
-- fork/db/db.go --
package db

func Open() {}
-- renamed/go.mod --
module example.net/renamed

go 1.26
-- renamed/db/db.go --
package db

func Open() {}
-- app/main.go --
package app

import "example.com/lib/db"

func Run() { db.Open() }
-- app/go.mod --
module example.com/app

go 1.26

require example.com/lib v1.2.3

`
	for _, tt := range []struct {
		replace string
		want    string // file of the linked function; "" for no link
	}{
		{"", ""}, // two modules declare example.com/lib
		{"replace example.com/lib => ../fork", "fork/db/db.go"},
		{"replace example.com/lib => ../lib", "lib/db/db.go"},
		{"replace example.com/lib => ../renamed", "renamed/db/db.go"},
		{"replace example.com/lib => ../missing", ""},
		{"replace example.com/lib => ../fork/db", ""},
		{"replace example.com/lib => ../../fork", ""},
		{"replace example.com/lib v1.2.3 => ../fork", "fork/db/db.go"},
		{"replace example.com/lib v1.0.0 => ../fork", ""},
		{"replace example.com/lib => example.net/renamed v1.0.0", "renamed/db/db.go"},
		{"replace example.com/lib => example.net/unknown v1.0.0", ""},
		{"replace example.com/other => ../fork", ""},
	} {
		t.Run(tt.replace, func(t *testing.T) {
			got, _ := resolveGoFixture(t, archive+tt.replace+"\n")
			var want []string
			if tt.want != "" {
				want = []string{"Run calls " + tt.want + ":Open"}
			}
			if !slices.Equal(got, want) {
				t.Errorf("edges = %v, want %v", got, want)
			}
		})
	}
	// With one candidate module the import would link without the directive.
	single := strings.Replace(archive, "-- fork/go.mod --\nmodule example.com/lib", "-- fork/go.mod --\nmodule example.com/fork", 1)
	for replace, want := range map[string][]string{
		"": {"Run calls lib/db/db.go:Open"},
		"replace example.com/lib => example.com/lib v1.2.4": {"Run calls lib/db/db.go:Open"},
		"replace example.com/lib => ../fork":                {"Run calls fork/db/db.go:Open"},
		"replace example.com/lib => ../missing":             {},
		"replace example.com/lib => /elsewhere/lib":         {},
	} {
		if got, _ := resolveGoFixture(t, single+replace+"\n"); !slices.Equal(got, want) {
			t.Errorf("%q: edges = %v, want %v", replace, got, want)
		}
	}
}
