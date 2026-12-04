package httpapi

import (
	"mime"
	"net/http"
	"strings"
)

// CrossSiteStatus decides whether a state-changing request may come from a web page on another site.
// It returns 0 when the request is allowed, otherwise the HTTP status and message to reject it with.
//
// The Host and Origin allow-lists run first (hostGuardMiddleware); this covers what they let through:
//   - "Origin: null" (sandboxed iframes, data: URLs, some cross-site redirects) is never trusted for writes;
//   - without an Origin header, Sec-Fetch-Site must say the request came from this site or from the user
//     (address bar, bookmark); clients that send neither header (curl, MCP relays, tests) are allowed;
//   - the "simple" body types a cross-site form can send without a CORS preflight (text/plain,
//     application/x-www-form-urlencoded) are refused, and multipart only reaches the asset upload route.
//
// Safe methods (GET, HEAD, OPTIONS) are not checked.
func CrossSiteStatus(r *http.Request) (int, string) {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return 0, ""
	}
	origin := r.Header.Get("Origin")
	if origin == "null" {
		return http.StatusForbidden, "Origin not allowed"
	}
	if origin == "" {
		switch strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))) {
		case "", "same-origin", "none":
		default:
			return http.StatusForbidden, "Cross-site request not allowed"
		}
	}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		mt, _, err := mime.ParseMediaType(ct)
		if err != nil {
			return http.StatusUnsupportedMediaType, "Unsupported Content-Type"
		}
		switch mt {
		case "text/plain", "application/x-www-form-urlencoded":
			return http.StatusUnsupportedMediaType, "Unsupported Content-Type: send application/json"
		case "multipart/form-data":
			if r.URL.Path != "/api/assets" {
				return http.StatusUnsupportedMediaType, "Unsupported Content-Type: multipart is only accepted by POST /api/assets"
			}
		}
	}
	return 0, ""
}
