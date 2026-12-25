package browserapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/specscore/codegrapher/freshness"
)

// The watcher reports a current index here: it does not see that another process
// left it incomplete.
func TestResponsesWarnAboutIncompleteIndex(t *testing.T) {
	_, api := newTestAPI(t, func() freshness.Status { return freshness.Status{IndexCurrent: true} })
	for _, incomplete := range []bool{false, true} {
		if incomplete {
			for _, s := range api.idx.Stores() {
				if err := s.SetMetadata("update_incomplete", "1"); err != nil {
					t.Fatal(err)
				}
			}
		}
		revision, err := api.Revision()
		if err != nil {
			t.Fatal(err)
		}
		repository := BasePath + "/repositories/" + api.RepositoryID()
		base := repository + "/revisions/" + revision
		var found SearchResponse
		decodeResponse(t, request(t, api, http.MethodGet, base+"/search?query=Alpha", testToken, ""), &found)
		for _, path := range []string{
			BasePath + "/status", BasePath + "/repositories", repository,
			base + "/tree", base + "/files?path=main.go", base + "/search?query=Nothing",
			base + "/symbols/" + found.Results[0].Symbol.ID, base + "/symbols/" + found.Results[0].Symbol.ID + "/graph",
			base + "/symbols/none",
		} {
			body := request(t, api, http.MethodGet, path, testToken, "").Body.String()
			if warned := strings.Contains(body, "was interrupted") && strings.Contains(body, "codegrapher sync"); warned != incomplete {
				t.Errorf("incomplete %t, %s: %s", incomplete, path, body)
			}
			if incomplete && strings.Contains(body, `"state":"ready"`) {
				t.Errorf("%s calls an incomplete index ready: %s", path, body)
			}
		}
	}
}
