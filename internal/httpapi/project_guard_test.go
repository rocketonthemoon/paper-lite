package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

// A request a tab made for the project it was showing is refused once another window has opened a different
// project, instead of landing on (and, for undo, undoing an edit in) that other project.
func TestRequestsForAnotherProjectAreRefused(t *testing.T) {
	a, ts := setupTestServer(t)
	shown := a.PublishedState().ID

	send := func(method, path, project, body string) int {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if project != "" {
			req.Header.Set(ProjectHeader, project)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}

	if got := send("POST", "/api/undo", shown, "{}"); got != 200 {
		t.Fatalf("undo for the open project: %d", got)
	}
	// Another window creates and opens project B.
	if got := send("POST", "/api/projects", "", `{"name":"B","open":true}`); got/100 != 2 {
		t.Fatalf("create B: %d", got)
	}
	if a.PublishedState().ID == shown {
		t.Fatal("B was not opened")
	}
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/api/undo", "{}"},
		{"POST", "/api/redo", "{}"},
		{"POST", "/api/nodes", `{"parentId":"x","tag":"div"}`},
		{"PATCH", "/api/root-css", "{}"},
	} {
		if got := send(c.method, c.path, shown, c.body); got != http.StatusConflict {
			t.Errorf("%s %s for the old project: %d, want 409", c.method, c.path, got)
		}
	}
	// Workspace routes and requests that don't name a project are unaffected.
	if got := send("POST", "/api/undo", "", "{}"); got != 200 {
		t.Errorf("undo without the header: %d", got)
	}
	if got := send("POST", "/api/projects/"+a.PublishedState().ID+"/open", shown, "{}"); got/100 != 2 {
		t.Errorf("opening a project from a tab showing another: %d", got)
	}
	if got := send("GET", "/api/state", "someone-else", ""); got != 200 {
		t.Errorf("reads are never refused: %d", got)
	}
}
