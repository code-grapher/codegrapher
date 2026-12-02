package browserapi

import (
	"bytes"
	legacyjson "encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestCoreJSONBrowserHTTPAndIdentityBytes(t *testing.T) {
	t.Parallel()
	for _, value := range []any{StatusResponse{}, StatusResponse{APIVersion: "<>&\u2028\xff", Capabilities: []string{}}, map[string]any{"nil": nil, "empty": []string{}}} {
		var want bytes.Buffer
		if err := legacyjson.NewEncoder(&want).Encode(value); err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		(&Server{}).writeJSON(response, 201, value)
		if response.Code != 201 || response.Header().Get("Content-Type") != "application/json" || response.Header().Get("Cache-Control") != "no-store" || !bytes.Equal(response.Body.Bytes(), want.Bytes()) {
			t.Fatalf("response: %#v %q want %q", response, response.Body.Bytes(), want.Bytes())
		}
	}
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".codegraph"), 0700); err != nil {
		t.Fatal(err)
	}
	id, err := loadOrCreateRepositoryID(root)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(root, ".codegraph", repositoryIdentityFile))
	if err != nil {
		t.Fatal(err)
	}
	want, err := legacyjson.Marshal(repositoryIdentity{ID: id})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, append(want, '\n')) {
		t.Fatalf("identity got %q want %q", raw, want)
	}
	for _, data := range []string{`{"ID":"` + id + `","id":"` + id + `"}`, `{"id":"` + id + `"} true`, `{`, `null`} {
		if err := os.WriteFile(filepath.Join(root, ".codegraph", repositoryIdentityFile), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		var old repositoryIdentity
		oldErr := legacyjson.Unmarshal([]byte(data), &old)
		got, err := loadOrCreateRepositoryID(root)
		valid := oldErr == nil && validRepositoryID(old.ID)
		if (err == nil) != valid || valid && got != old.ID {
			t.Fatalf("identity %q: got %q %v", data, got, err)
		}
	}
}
