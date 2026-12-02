package store

import (
	"database/sql"
	legacyjson "encoding/json"
	"reflect"
	"testing"
)

func TestCoreJSONSQLiteMetadataBytesAndNullsMatchLegacy(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	for i, metadata := range []map[string]any{nil, {}, {"z": []any{nil, []string{}, map[string]any{}}, "a<&>": "\u2028\u2029\xff", "number": legacyjson.Number("9007199254740993"), "raw": legacyjson.RawMessage(`{"x":null}`)}} {
		n := testNode(string(rune('a'+i)), "Node", "main.go", 1)
		n.Metadata = metadata
		if err := s.InsertNode(n); err != nil {
			t.Fatal(err)
		}
		var got sql.NullString
		if err := s.db.QueryRow("SELECT metadata FROM nodes WHERE id = ?", n.ID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		var want sql.NullString
		if len(metadata) != 0 {
			b, err := legacyjson.Marshal(metadata)
			if err != nil {
				t.Fatal(err)
			}
			want = sql.NullString{String: string(b), Valid: true}
		}
		if got != want {
			t.Fatalf("SQL bytes got %+v, want %+v", got, want)
		}
		var decoded map[string]any
		if want.Valid {
			if err := legacyjson.Unmarshal([]byte(want.String), &decoded); err != nil {
				t.Fatal(err)
			}
		}
		if value := parseJSONMap(got); !reflect.DeepEqual(value, decoded) {
			t.Fatalf("read metadata %#v, want %#v", value, decoded)
		}
	}
	if jsonOrNull(nil) != nil {
		t.Fatal("nil slice stopped being SQL NULL")
	}
	if got := jsonOrNull([]string{}); got != "[]" {
		t.Fatalf("empty slice got %#v", got)
	}
	for _, value := range []sql.NullString{{}, {Valid: true, String: "null"}, {Valid: true, String: "{}"}, {Valid: true, String: "{bad"}, {Valid: true, String: "{} true"}} {
		var want map[string]any
		if err := legacyjson.Unmarshal([]byte(value.String), &want); err != nil {
			want = nil
		}
		if got := parseJSONMap(value); !reflect.DeepEqual(got, want) {
			t.Fatalf("map parse %+v got %#v, want %#v", value, got, want)
		}
	}
}
