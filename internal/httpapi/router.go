package httpapi

import (
	"io/fs"
	"log"
	"net/http"
	"path"
	"strings"

	"github.com/rocketonthemoon/weft/internal/app"
)

// NewHandler constructs the complete HTTP handler (middleware, static UI, API, SSE, and MCP)
// backed by a without global state. Suitable for both standalone servers and in-process Wails assets.
func NewHandler(a *app.App) http.Handler {
	mux := http.NewServeMux()
	registerSystemRoutes(mux, a)
	registerCanvasRoutes(mux, a)
	registerHistoryRoutes(mux, a)
	registerProjectRoutes(mux, a)

	staticFS := a.StaticFS()
	if staticFS != nil {
		if _, err := fs.Stat(staticFS, "index.html"); err != nil {
			log.Println("[weft] the editor UI isn't built yet (public/index.html is missing): run `npm run build`. The API and MCP work without it.")
		}
		fileServer := http.FileServerFS(staticFS)
		mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
			clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
			if clean == "" {
				clean = "index.html"
			}
			if _, err := fs.Stat(staticFS, clean); err != nil {
				http.NotFound(w, r)
				return
			}
			fileServer.ServeHTTP(w, r)
		})
	} else {
		log.Println("[weft] the editor UI isn't built yet (public/index.html is missing): run `npm run build`. The API and MCP work without it.")
	}

	return hostGuardMiddleware(a, projectGuard(a, mux))
}

func hostGuardMiddleware(a *app.App, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.HostAllowed(r.Host) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": "Host not allowed"})
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != "null" {
			allowed, badOrigin := a.OriginAllowed(origin)
			if badOrigin {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "Bad origin"})
				return
			}
			if !allowed {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "Origin not allowed"})
				return
			}
			// Allow verified WebView origins (e.g. wails://wails.localhost) to connect directly
			// to the loopback server for SSE (/events) while rejecting all untrusted origins above.
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
		}
		if status, msg := CrossSiteStatus(r); status != 0 {
			writeJSON(w, status, map[string]any{"error": msg})
			return
		}
		next.ServeHTTP(w, r)
	})
}
