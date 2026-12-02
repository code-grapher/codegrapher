package snapshot

import (
	"bytes"
	legacyjson "encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCoreJSONScopedManifestBytesAndNumberIdentity(t *testing.T) {
	t.Parallel()
	for _, scopes := range [][]ManifestScope{nil, {}, {{Language: "<>&\u2028\xff", Version: "v1", Key: "go-v1"}}} {
		m := Manifest{Ref: "main", Scopes: scopes}
		dir := t.TempDir()
		if err := writeManifest(dir, m); err != nil {
			t.Fatal(err)
		}
		want, err := legacyjson.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil || !bytes.Equal(got, want) || bytes.HasSuffix(got, []byte("\n")) {
			t.Fatalf("manifest bytes %q, %v; want %q", got, err, want)
		}
	}
	if got := int64Val(legacyjson.Number("9007199254740993")); got != 9007199254740993 {
		t.Fatalf("standard Number identity lost: %d", got)
	}
	if got := intVal(legacyjson.Number("73")); got != 73 {
		t.Fatalf("standard Number int value: %d", got)
	}
}
