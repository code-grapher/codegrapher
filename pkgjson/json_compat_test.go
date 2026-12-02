package pkgjson

import (
	legacyjson "encoding/json"
	"reflect"
	"testing"
)

func TestCoreJSONPackageParserMatchesLegacy(t *testing.T) {
	t.Parallel()
	for _, data := range []string{`null`, `{}`, `{"NAME":"first","name":"last","dependencies":{}}`, `{"dependencies":{"a":"1"},"dependencies":{"b":"2"},"unknown":1}`, `{"name":"\ud800"}`, "{\"name\":\"\xff\"}", `{"name":3}`, `{"dependencies":{"a":3}}`, `{`, `{} true`, `[]`} {
		var want File
		wantErr := legacyjson.Unmarshal([]byte(data), &want)
		got, gotErr := Parse([]byte(data))
		if !reflect.DeepEqual(gotErr, wantErr) || (wantErr == nil && !reflect.DeepEqual(got, &want)) {
			t.Fatalf("%q got %+v / %v; want %+v / %v", data, got, gotErr, want, wantErr)
		}
	}
}
