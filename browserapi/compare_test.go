package browserapi

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/specscore/codegrapher/compare"
)

func TestCompareGitStates(t *testing.T) {
	root, api := newTestAPI(t, nil)
	url := BasePath + "/repositories/" + api.RepositoryID() + "/compare"
	assertError(t, request(t, api, http.MethodGet, url, "", ""), 401, "unauthorized")
	assertError(t, request(t, api, http.MethodGet, url, testToken, ""), 422, "not_git_worktree")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s (%v)", args, out, err)
		}
	}
	git("init", "-b", "main")
	git("add", "main.go", "helper.go")
	git("commit", "-m", "fixture")
	if err := os.WriteFile(filepath.Join(root, "helper.go"), []byte("package sample\nfunc Cost() int {return 2}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var status StatusResponse
	decodeResponse(t, request(t, api, http.MethodGet, BasePath+"/status", testToken, ""), &status)
	if !slices.Contains(status.Capabilities, "compare") {
		t.Fatal(status.Capabilities)
	}
	result := request(t, api, http.MethodGet, url+"?base=main&head=WORKTREE", testToken, "https://codegrapher.dev")
	var diff compare.Result
	decodeResponse(t, result, &diff)
	assertNoInternalPath(t, result, root)
	if len(diff.Files) != 1 || diff.Files[0].Path != "helper.go" || len(diff.Symbols) != 2 {
		t.Fatalf("%+v", diff)
	}
	assertError(t, request(t, api, http.MethodGet, url+"?base=missing", testToken, ""), 400, "invalid_revision")
	assertError(t, request(t, api, http.MethodGet, BasePath+"/repositories/missing/compare", testToken, ""), 404, "repository_not_found")
	api.compareSlot <- struct{}{}
	assertError(t, request(t, api, http.MethodGet, url, testToken, ""), 503, "compare_busy")
	<-api.compareSlot
}
