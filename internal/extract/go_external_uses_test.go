package extract

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/model"
)

// Every use of a name of another package is recorded once per declaration that
// uses it, also where the graph has no edge for it.
func TestExternalUses(t *testing.T) {
	src := `package app

import (
	"fmt"

	"example.com/lib"
	"example.com/lib/sub"
)

type Holder struct {
	Client *lib.Client
	Opts   map[string][]sub.Options
}

type Alias = lib.Alias

var Table = map[string]func(){"a": lib.Handler}

var _ = lib.Registered

const Size = lib.Size * 2

func Call(c *lib.Client) {
	lib.Do(lib.Flag, lib.Flag)
	c.Send()
	c.Name = "x"
	c.Port++
	fmt.Println(lib.ErrGone)
}

func Literal() any { return &sub.Options{Deep: true} }

func Unstated() { x := lib.New(); _ = x.Title; x.Close() }

func (h Holder) Method() { if _, ok := any(h).(lib.Iface); ok { lib := h; _ = lib.Client } }
`
	got, err := ExtractFile("app.go", []byte(src), model.LangGo)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, n := range got.Nodes {
		names[n.ID] = n.Name
	}
	var lines []string
	for _, r := range got.ExternalReferences {
		target := r.Name
		if r.Receiver != "" {
			target = r.Receiver + "." + target
		}
		lines = append(lines, fmt.Sprintf("%s %s %s.%s:%d", names[r.FromNodeID], r.Kind, strings.TrimPrefix(r.Package, "example.com/"), target, r.Line))
	}
	want := []string{
		"Holder uses lib.Client:11", "Holder uses lib/sub.Options:12",
		"Alias uses lib.Alias:15",
		"Table uses lib.Handler:17", "app.go uses lib.Registered:19", "Size uses lib.Size:21",
		"Call references lib.Client:23", "Call calls lib.Do:24", "Call uses lib.Flag:24", "Call calls lib.Client.Send:25",
		"Call fields lib.Client:26", "Call uses lib.ErrGone:28",
		"Literal instantiates lib/sub.Options:31", "Literal fields lib/sub.Options:31",
		"Unstated calls lib.New:33", "Unstated fields lib.?:33", "Unstated calls lib.?.Close:33",
		"Method uses lib.Iface:35",
	}
	slices.Sort(lines)
	slices.Sort(want)
	for _, l := range want {
		if !slices.Contains(lines, l) {
			t.Errorf("missing %s", l)
		}
	}
	for _, l := range lines {
		if !slices.Contains(want, l) {
			t.Errorf("unexpected %s", l)
		}
	}
}
