package daemon

import (
	"bytes"
	"context"
	legacyjson "encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type jsonTransport func(*http.Request) (*http.Response, error)

func (f jsonTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// jsonBody returns data and its terminal I/O error in the same Read as well as
// on subsequent reads. Wrapped EOF must remain an I/O error, not become EOF.
type jsonBody struct {
	data     []byte
	terminal error
	chunk    int
}

func (r *jsonBody) Read(p []byte) (int, error) {
	if r.chunk > 0 && len(p) > r.chunk {
		p = p[:r.chunk]
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	if len(r.data) == 0 {
		return n, r.terminal
	}
	return n, nil
}

func TestCoreJSONControlReaderMatchesLegacy(t *testing.T) {
	t.Parallel()
	for _, data := range []string{"", " \n", `{`, `{"pid":`, `{"pid":4}`, ` {"PID":1,"pid":2,"lifecycle":"ready"} true`, `{"pid":"bad","lifecycle":"ready"}`, `{"pid":4,}`, `[]`} {
		for _, terminal := range []error{io.EOF, io.ErrUnexpectedEOF, fmt.Errorf("wrapped EOF: %w", io.EOF), fmt.Errorf("wrapped unexpected EOF: %w", io.ErrUnexpectedEOF), errors.New("reader failed"), errors.New("unexpected end of JSON input")} {
			for _, chunk := range []int{1, 512} {
				newBody := func() io.Reader { return &jsonBody{data: []byte(data), terminal: terminal, chunk: chunk} }
				want := Status{PID: 99}
				wantErr := legacyjson.NewDecoder(newBody()).Decode(&want)
				m := &Manager{HTTPClient: &http.Client{Transport: jsonTransport(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(newBody())}, nil
				})}}
				got := Status{PID: 99}
				gotErr := m.controlRequest(t.Context(), diskState{Status: Status{Endpoint: "http://127.0.0.1:1"}}, http.MethodGet, "/control/v1/status", &got)
				if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(errors.Unwrap(gotErr), wantErr) {
					t.Fatalf("body=%q terminal=%v chunk=%d: got %+v / %v; want %+v / %v", data, terminal, chunk, got, gotErr, want, wantErr)
				}
				if wantErr == terminal && !errors.Is(gotErr, terminal) {
					t.Fatal("reader error identity lost")
				}
			}
		}
	}
}

func TestCoreJSONBrowserReaderRetainsFirstValueAndLimit(t *testing.T) {
	t.Parallel()
	const valid = `{"repositories":[{"id":"repo_example","revision":"rev_example"}]}`
	for _, data := range []string{valid, valid + ` true`, `{`, `{"repositories":[`, strings.Repeat(" ", 1<<20) + valid} {
		for _, terminal := range []error{io.EOF, fmt.Errorf("browser wrapped EOF: %w", io.EOF)} {
			dir := t.TempDir()
			if err := writeState(dir, diskState{BrowserToken: "fixture-browser-token", Status: Status{Endpoint: "http://127.0.0.1:1"}}); err != nil {
				t.Fatal(err)
			}
			m := &Manager{StateDir: dir, Executable: "unused", HTTPClient: &http.Client{Transport: jsonTransport(func(r *http.Request) (*http.Response, error) {
				body := io.Reader(&jsonBody{data: []byte(data), terminal: terminal, chunk: 512})
				if r.URL.Path == "/control/v1/status" {
					body = strings.NewReader(`{"browserEndpoint":"http://127.0.0.1:1"}`)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(body)}, nil
			})}}
			var expected struct {
				Repositories []struct {
					ID       string `json:"id"`
					Revision string `json:"revision"`
				} `json:"repositories"`
			}
			wantErr := legacyjson.NewDecoder(io.LimitReader(&jsonBody{data: []byte(data), terminal: terminal, chunk: 512}, 1<<20)).Decode(&expected)
			link, err := m.BrowserLink(context.Background())
			if wantErr != nil {
				if !reflect.DeepEqual(errors.Unwrap(err), wantErr) {
					t.Fatalf("browser error got %v, want %v", err, wantErr)
				}
			} else if err != nil || !strings.Contains(link, "/repos/repo_example/revisions/rev_example/tree#secret=") {
				t.Fatalf("browser link %q, %v", link, err)
			}
		}
	}
}

func TestCoreJSONDaemonDiskBytesMatchLegacy(t *testing.T) {
	t.Parallel()
	stamp := time.Date(2026, 12, 2, 1, 2, 3, 4, time.FixedZone("offset", 3600))
	state := diskState{Status: Status{Lifecycle: LifecycleReady, ProjectPath: "<>&\u2028\xff", StartedAt: stamp}, Token: "fixture-control", Nonce: "fixture-nonce"}
	for _, value := range []diskState{{}, state} {
		dir := t.TempDir()
		if err := writeState(dir, value); err != nil {
			t.Fatal(err)
		}
		value.SchemaVersion, value.ControlAPIVersion = stateSchemaVersion, controlAPIVersion
		want, err := legacyjson.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(dir, stateFileName))
		if err != nil || !bytes.Equal(got, append(want, '\n')) {
			t.Fatalf("state disk bytes %q, %v; want %q", got, err, want)
		}
		var decoded diskState
		if err := legacyjson.Unmarshal(got, &decoded); err != nil {
			t.Fatal(err)
		}
		loaded, err := readState(dir)
		if err != nil || !reflect.DeepEqual(loaded, decoded) {
			t.Fatalf("state read got %+v, %v; want %+v", loaded, err, decoded)
		}
	}
}
