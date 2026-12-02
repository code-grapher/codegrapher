package mcp

import (
	"bytes"
	legacyjson "encoding/json"
	"strings"
	"testing"
)

func TestCoreJSONMCPRawIDsAndNewlineFramesMatchLegacy(t *testing.T) {
	t.Parallel()
	s := NewServer(nil) // initialize and ping require no graph backend
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","method":"ping"}`,
		`{"jsonrpc":"2.0","id":9007199254740993,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":null,"method":"initialize"}`,
		`{"jsonrpc":"2.0","id":"<>&\u2028","method":"ping"}`,
		`{"jsonrpc":"2.0","ID":1,"id":2,"method":"unknown"}`,
		`{"id":3,"method":"ping"} true`, `{`,
	}, "\n") + "\n"
	var want bytes.Buffer
	for _, line := range strings.Split(input, "\n") {
		var req jsonRPCRequest
		if legacyjson.Unmarshal([]byte(line), &req) != nil || req.ID == nil {
			continue
		}
		response, err := legacyjson.Marshal(s.handle(&req))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = want.Write(response)
		_ = want.WriteByte('\n')
	}
	var got bytes.Buffer
	if err := s.Serve(t.Context(), strings.NewReader(input), &got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), want.Bytes()) {
		t.Fatalf("MCP frames got %q, want %q", got.Bytes(), want.Bytes())
	}
}
