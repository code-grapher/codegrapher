package cli

import (
	"bytes"
	legacyjson "encoding/json"
	"testing"
)

func TestCoreJSONNodeFooterFramesMatchLegacy(t *testing.T) {
	t.Parallel()
	for _, results := range [][]NodeResult{nil, {}, {{Requested: "<>&\u2028\xff"}}, {{Requested: "a"}, {Requested: "b"}}} {
		metadata := make([]NodeResult, len(results))
		copy(metadata, results)
		for i := range metadata {
			metadata[i].Source = ""
			metadata[i].SourceRange = ""
		}
		var value any = metadata
		if len(metadata) == 1 {
			value = metadata[0]
		}
		data, err := legacyjson.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		want := "```json\n" + string(data) + "\n```\n\n## Sources\n"
		var got bytes.Buffer
		if err := printNodeFooter(&got, results); err != nil {
			t.Fatal(err)
		}
		if got.String() != want {
			t.Fatalf("got %q want %q", got.String(), want)
		}
	}
}
