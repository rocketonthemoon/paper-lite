package httpapi

import (
	"net/http"
	"strings"

	"github.com/rocketonthemoon/weft/internal/app"
)

// ProjectHeader names the project a browser tab made a request for. The server has one open project shared
// by every tab, window and agent, so a request a tab sent just as another window switched projects would
// otherwise land on the new project (an undo there undoes someone else's edit).
const ProjectHeader = "X-Project-Id"

// Routes that don't act on the open document: projects, the font and asset libraries, MCP.
var workspaceRoutes = []string{"/api/projects", "/api/fonts", "/api/assets", "/mcp"}

// ProjectMismatch reports whether r is a state-changing request for a project that is no longer the open one.
// Requests without the header (MCP, scripts, older clients) are not checked.
func ProjectMismatch(a *app.App, r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	want := r.Header.Get(ProjectHeader)
	if want == "" {
		return false
	}
	for _, p := range workspaceRoutes {
		if r.URL.Path == p || strings.HasPrefix(r.URL.Path, p+"/") {
			return false
		}
	}
	doc := a.PublishedState()
	return doc == nil || doc.ID != want
}

// WriteProjectChanged answers a request ProjectMismatch refused.
func WriteProjectChanged(w http.ResponseWriter) {
	writeJSON(w, http.StatusConflict, map[string]any{"error": "This project was switched in another window", "projectChanged": true})
}

// projectGuard refuses requests ProjectMismatch flags; it runs after the host / origin checks.
func projectGuard(a *app.App, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ProjectMismatch(a, r) {
			WriteProjectChanged(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}
