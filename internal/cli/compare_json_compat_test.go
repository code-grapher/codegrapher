package cli

import (
	legacyjson "encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/specscore/codegrapher/compare"
)

type compareJSONWriter struct {
	data  []byte
	calls int
	short bool
	err   error
}

func (w *compareJSONWriter) Write(data []byte) (int, error) {
	w.calls++
	w.data = append(w.data, data...)
	if w.short {
		return 1, w.err
	}
	return len(data), w.err
}

func TestCoreJSONCompareCommandBytesAndWritesMatchInherited(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("compare output failed")
	results := []compare.Result{
		{},
		{SchemaVersion: 1, Files: []compare.FileChange{}, Symbols: []compare.SymbolChange{}, Relationships: []compare.RelationshipChange{}, Warnings: []string{}},
		{SchemaVersion: 1, Files: []compare.FileChange{{Path: "<>&\u2028\u2029\xff", Status: "added"}}, Symbols: []compare.SymbolChange{{Status: "modified", After: &compare.Symbol{Name: "<>&", QualifiedName: "quoted\"symbol", FilePath: "src/main.go", StartLine: 1, EndLine: 2}}}, Warnings: []string{"line\nbreak", "<>&\u2028\xff"}},
	}
	for _, result := range results {
		for _, mode := range []compareJSONWriter{{}, {short: true}, {err: sentinel}, {short: true, err: sentinel}} {
			old, got := mode, mode
			encoder := legacyjson.NewEncoder(&old)
			encoder.SetIndent("", "  ")
			wantErr := encoder.Encode(result)
			gotErr := writeCompareJSON(&got, result)
			if !reflect.DeepEqual(got, old) || gotErr != wantErr {
				t.Fatalf("writer got %#v %v want %#v %v", got, gotErr, old, wantErr)
			}
		}
	}
}
