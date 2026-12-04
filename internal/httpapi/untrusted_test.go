package httpapi

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
)

func TestUploadedAssetsCannotRunScriptOnEditorOrigin(t *testing.T) {
	_, ts := setupTestServer(t)

	upload := func(name, mime, body string) string {
		t.Helper()
		code, res, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/assets", map[string]any{
			"fileName":   name,
			"dataBase64": base64.StdEncoding.EncodeToString([]byte(body)),
			"mime":       mime,
		})
		if code != http.StatusOK {
			t.Fatalf("upload %s: status=%d body=%v", name, code, res)
		}
		file, _ := res["file"].(string)
		return file
	}
	get := func(file string) http.Header {
		t.Helper()
		resp, err := http.Get(ts.URL + "/api/assets/" + file)
		if err != nil {
			t.Fatalf("GET %s: %v", file, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d", file, resp.StatusCode)
		}
		return resp.Header
	}

	// An HTML page uploaded with a text/html type must not render as a page on this origin.
	h := get(upload("evil.html", "text/html", `<script>fetch("/api/projects",{method:"DELETE"})</script>`))
	if ct := h.Get("Content-Type"); strings.Contains(ct, "html") {
		t.Errorf("html upload served as %q", ct)
	}
	if !strings.HasPrefix(h.Get("Content-Disposition"), "attachment") {
		t.Errorf("html upload Content-Disposition=%q, want attachment", h.Get("Content-Disposition"))
	}
	if h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("html upload missing nosniff")
	}

	// Same for a caller-supplied JavaScript type.
	h = get(upload("x.js", "text/javascript", `alert(1)`))
	if ct := h.Get("Content-Type"); ct != "application/octet-stream" {
		t.Errorf("js upload served as %q", ct)
	}

	// SVG stays inline (it's used in <img>) but opening it directly gets a script-free sandbox.
	h = get(upload("icon.svg", "image/svg+xml", `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
	if ct := h.Get("Content-Type"); ct != "image/svg+xml" {
		t.Errorf("svg served as %q", ct)
	}
	if csp := h.Get("Content-Security-Policy"); !strings.HasPrefix(csp, "sandbox") {
		t.Errorf("svg CSP=%q, want sandbox", csp)
	}
	if h.Get("Content-Disposition") != "" {
		t.Errorf("svg should be inline, got Content-Disposition=%q", h.Get("Content-Disposition"))
	}
	if h.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("svg missing nosniff")
	}
}
