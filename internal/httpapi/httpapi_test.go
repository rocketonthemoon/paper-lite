package httpapi

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/rocketonthemoon/weft/internal/app"
)

func setupTestServer(t *testing.T) (*app.App, *httptest.Server) {
	t.Helper()
	staticFS := fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><html><body>weft-ui</body></html>")},
	}
	a, err := app.New(app.Config{
		VerifySnapshots:   true,
		DataDir:           t.TempDir(),
		Host:              "127.0.0.1",
		Port:              3000,
		PersistThrottleMs: -1,
		TabMeasureMs:      -1,
		StaticFS:          staticFS,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	t.Cleanup(func() {
		_ = a.Shutdown(context.Background())
	})
	ts := httptest.NewServer(NewHandler(a))
	t.Cleanup(ts.Close)
	return a, ts
}

func doJSONReq(t *testing.T, method, url string, body any) (int, map[string]any, http.Header) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			reader = strings.NewReader(v)
		case []byte:
			reader = bytes.NewReader(v)
		default:
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatalf("marshal request body: %v", err)
			}
			reader = bytes.NewReader(b)
		}
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do(%s %s): %v", method, url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	if len(bytes.TrimSpace(raw)) > 0 && raw[0] == '{' {
		_ = json.Unmarshal(raw, &m)
	}
	return resp.StatusCode, m, resp.Header
}

func TestHostAndOriginGuardAndStatic(t *testing.T) {
	_, ts := setupTestServer(t)

	// Valid static index.html
	resp, err := http.Get(ts.URL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "weft-ui") {
		t.Fatalf("unexpected static response: status=%d body=%q", resp.StatusCode, string(body))
	}

	// Missing static asset -> 404
	resp, err = http.Get(ts.URL + "/missing.js")
	if err != nil {
		t.Fatalf("GET /missing.js: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for missing static file, got %d", resp.StatusCode)
	}

	// Disallowed Host -> 403
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/state", nil)
	req.Host = "evil.example.com"
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("disallowed host req: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed Host, got %d", resp.StatusCode)
	}

	// Disallowed Origin -> 403
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/state", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("disallowed origin req: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed Origin, got %d", resp.StatusCode)
	}

	// Malformed Origin -> 403
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/state", nil)
	req.Header.Set("Origin", "http://[::1")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("bad origin req: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bad Origin, got %d", resp.StatusCode)
	}
}

func TestNodesRootCSSStyleOrderAndExportZIP(t *testing.T) {
	_, ts := setupTestServer(t)

	// Fetch initial state to get rootId
	code, state, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/state", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/state status=%d", code)
	}
	rootID, _ := state["rootId"].(string)
	if rootID == "" {
		t.Fatalf("missing rootId in state: %v", state)
	}

	// Create an artboard via POST /api/nodes
	code, ab, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/nodes", map[string]any{
		"parentId": rootID,
		"tag":      "div",
		"name":     "Home",
		"styles":   map[string]any{"width": "390px", "height": "844px"},
	})
	if code != http.StatusOK {
		t.Fatalf("POST /api/nodes artboard status=%d body=%v", code, ab)
	}
	abID, _ := ab["id"].(string)

	// Create a card with explicit key order, then patch additional keys
	code, card, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/nodes",
		`{"parentId":"`+abID+`","tag":"div","name":"Card","styles":{"position":"absolute","left":"20px","top":"40px","width":"100px","height":"50px"}}`,
	)
	if code != http.StatusOK {
		t.Fatalf("POST /api/nodes card status=%d body=%v", code, card)
	}
	cardID, _ := card["id"].(string)

	code, _, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/nodes/"+cardID, `{"styles":{"display":"flex","opacity":0.9}}`)
	if code != http.StatusOK {
		t.Fatalf("PATCH /api/nodes/{id} status=%d", code)
	}

	// Batch update adding padding & backgroundColor
	code, batchRes, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/nodes/batch",
		`{"ops":[{"op":"update","id":"`+cardID+`","patch":{"styles":{"padding":"16px","backgroundColor":"#ffffff"}}}]}`,
	)
	if code != http.StatusOK || batchRes["results"] == nil {
		t.Fatalf("POST /api/nodes/batch status=%d body=%v", code, batchRes)
	}

	// Update Root CSS preserving var & class insertion order
	code, _, _ = doJSONReq(t, http.MethodPatch, ts.URL+"/api/root-css",
		`{"vars":{"--bg":"#fff","--ink":"#111"},"classes":{"statCard":{"padding":"16px","background":"#f8fafc"}}}`,
	)
	if code != http.StatusOK {
		t.Fatalf("PATCH /api/root-css status=%d", code)
	}

	// Check /api/root-css output key order
	resp, err := http.Get(ts.URL + "/api/root-css")
	if err != nil {
		t.Fatalf("GET /api/root-css: %v", err)
	}
	rcRaw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	rcStr := string(rcRaw)
	if strings.Index(rcStr, `"--bg"`) > strings.Index(rcStr, `"--ink"`) {
		t.Fatalf("expected --bg before --ink in GET /api/root-css, got %s", rcStr)
	}

	// Check JSX export style order
	resp, err = http.Get(ts.URL + "/api/export?format=jsx&nodeId=" + abID)
	if err != nil {
		t.Fatalf("GET /api/export?format=jsx: %v", err)
	}
	jsxRaw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/export jsx status=%d", resp.StatusCode)
	}
	jsxStr := string(jsxRaw)
	wantSub := `position: "absolute", left: "20px", top: "40px", width: "100px", height: "50px", display: "flex", opacity: "0.9", padding: "16px", backgroundColor: "#ffffff"`
	if !strings.Contains(jsxStr, wantSub) {
		t.Fatalf("expected preserved style order %q in JSX export, got:\n%s", wantSub, jsxStr)
	}

	// Check ZIP export validity & absence of PKZIP data-descriptor flag (bit 3)
	code, stateAfter, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/state", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/state status=%d", code)
	}
	projID, _ := stateAfter["id"].(string)
	resp, err = http.Get(ts.URL + "/api/export/zip?projectId=" + projID + "&format=both")
	if err != nil {
		t.Fatalf("GET /api/export/zip: %v", err)
	}
	zipBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("unexpected ZIP response: status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if len(zipBytes) < 30 || binary.LittleEndian.Uint32(zipBytes[:4]) != 0x04034b50 {
		t.Fatalf("invalid PKZIP header")
	}
	flags := binary.LittleEndian.Uint16(zipBytes[6:8])
	if flags&0x08 != 0 {
		t.Fatalf("unexpected PKZIP data-descriptor bit set in flags=0x%x", flags)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil || len(zr.File) == 0 {
		t.Fatalf("zip.NewReader failed: err=%v files=%d", err, len(zr.File))
	}
}

func TestProjectsAssetsSSEAndMCP(t *testing.T) {
	_, ts := setupTestServer(t)

	// Projects lifecycle
	code, createdProj, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/projects", map[string]any{"name": "HTTP Test Project"})
	if code != http.StatusOK {
		t.Fatalf("POST /api/projects status=%d body=%v", code, createdProj)
	}
	pid, _ := createdProj["id"].(string)
	if pid == "" {
		t.Fatalf("missing project id: %v", createdProj)
	}

	code, opened, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/projects/"+pid+"/open", nil)
	if code != http.StatusOK || opened["id"] != pid {
		t.Fatalf("POST /api/projects/{id}/open failed: status=%d body=%v", code, opened)
	}

	// Assets upload + fetch + delete
	tinyPNG, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=")
	code, assetRes, _ := doJSONReq(t, http.MethodPost, ts.URL+"/api/assets", map[string]any{
		"fileName":   "dot.png",
		"dataBase64": base64.StdEncoding.EncodeToString(tinyPNG),
		"mime":       "image/png",
	})
	if code != http.StatusOK {
		t.Fatalf("POST /api/assets status=%d body=%v", code, assetRes)
	}
	assetID, _ := assetRes["id"].(string)
	assetFile, _ := assetRes["file"].(string)
	resp, err := http.Get(ts.URL + "/api/assets/" + assetFile)
	if err != nil {
		t.Fatalf("GET /api/assets/%s: %v", assetFile, err)
	}
	gotAssetBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(gotAssetBytes, tinyPNG) {
		t.Fatalf("asset bytes mismatch: status=%d len=%d", resp.StatusCode, len(gotAssetBytes))
	}
	code, _, _ = doJSONReq(t, http.MethodDelete, ts.URL+"/api/assets/"+assetID, nil)
	if code != http.StatusOK {
		t.Fatalf("DELETE /api/assets/{id} status=%d", code)
	}

	// A raw-body upload (what the editor sends): an SVG opened directly must not be able to run script.
	svg := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`
	rawReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/assets?fileName=x.svg", strings.NewReader(svg))
	rawReq.Header.Set("Content-Type", "image/svg+xml")
	rawResp, err := http.DefaultClient.Do(rawReq)
	if err != nil {
		t.Fatal(err)
	}
	var svgAsset struct{ File string }
	_ = json.NewDecoder(rawResp.Body).Decode(&svgAsset)
	rawResp.Body.Close()
	if rawResp.StatusCode != http.StatusOK || svgAsset.File == "" {
		t.Fatalf("raw SVG upload status=%d file=%q", rawResp.StatusCode, svgAsset.File)
	}
	svgResp, err := http.Get(ts.URL + "/api/assets/" + svgAsset.File)
	if err != nil {
		t.Fatal(err)
	}
	svgResp.Body.Close()
	if csp := svgResp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "sandbox") || !strings.Contains(csp, "default-src 'none'") {
		t.Fatalf("SVG asset CSP = %q, want a sandboxing policy", csp)
	}
	if svgResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("SVG asset served without nosniff")
	}

	// SSE /events initial frames
	sseCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, ts.URL+"/events?role=editor", nil)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("GET /events: %v", err)
	}
	defer sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.HasPrefix(sseResp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("unexpected SSE headers: status=%d ct=%q", sseResp.StatusCode, sseResp.Header.Get("Content-Type"))
	}
	sc := bufio.NewScanner(sseResp.Body)
	var seenEvents []string
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event: ") {
			seenEvents = append(seenEvents, strings.TrimPrefix(line, "event: "))
			if len(seenEvents) >= 7 {
				break
			}
		}
	}
	cancel()
	joined := strings.Join(seenEvents, ",")
	for _, want := range []string{"state", "projects", "fonts", "presence", "history", "comments", "activity"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected SSE initial event %q, saw %v", want, seenEvents)
		}
	}

	// MCP Streamable HTTP: POST initialize -> POST tools/call -> DELETE /mcp -> GET /mcp (405)
	initReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"httpapi-test","version":"1.0"}}}`))
	initReq.Header.Set("Content-Type", "application/json")
	initReq.Header.Set("Accept", "application/json, text/event-stream")
	initResp, err := http.DefaultClient.Do(initReq)
	if err != nil {
		t.Fatalf("POST /mcp initialize: %v", err)
	}
	initBody, _ := io.ReadAll(initResp.Body)
	initResp.Body.Close()
	if initResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp init status=%d body=%s", initResp.StatusCode, string(initBody))
	}
	sessionID := initResp.Header.Get("Mcp-Session-Id")
	if !strings.HasPrefix(sessionID, "weft-") {
		t.Fatalf("expected Mcp-Session-Id with weft- prefix, got %q", sessionID)
	}

	callReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_basic_info","arguments":{}}}`))
	callReq.Header.Set("Content-Type", "application/json")
	callReq.Header.Set("Accept", "application/json, text/event-stream")
	callReq.Header.Set("Mcp-Session-Id", sessionID)
	callResp, err := http.DefaultClient.Do(callReq)
	if err != nil {
		t.Fatalf("POST /mcp tools/call: %v", err)
	}
	callBody, _ := io.ReadAll(callResp.Body)
	callResp.Body.Close()
	if callResp.StatusCode != http.StatusOK || !strings.Contains(string(callBody), "HTTP Test Project") {
		t.Fatalf("unexpected tools/call response: status=%d body=%s", callResp.StatusCode, string(callBody))
	}

	// DELETE /mcp closes issued weft-* session
	delReq, _ := http.NewRequest(http.MethodDelete, ts.URL+"/mcp", nil)
	delReq.Header.Set("Mcp-Session-Id", sessionID)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatalf("DELETE /mcp: %v", err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on DELETE /mcp, got %d", delResp.StatusCode)
	}

	// GET /mcp returns 405 Method Not Allowed
	getMCP, err := http.Get(ts.URL + "/mcp")
	if err != nil {
		t.Fatalf("GET /mcp: %v", err)
	}
	getMCP.Body.Close()
	if getMCP.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 on GET /mcp, got %d", getMCP.StatusCode)
	}
}

func TestRuntimeEndpoint(t *testing.T) {
	a, ts := setupTestServer(t)
	code, info, _ := doJSONReq(t, http.MethodGet, ts.URL+"/api/runtime", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/runtime status=%d", code)
	}
	cfg := a.Config()
	if info["publicUrl"] != cfg.PublicURL {
		t.Fatalf("publicUrl=%v want %q", info["publicUrl"], cfg.PublicURL)
	}
	if info["mcpUrl"] != cfg.PublicURL+"/mcp" {
		t.Fatalf("mcpUrl=%v want %q", info["mcpUrl"], cfg.PublicURL+"/mcp")
	}
	if info["version"] != cfg.Version {
		t.Fatalf("version=%v want %q", info["version"], cfg.Version)
	}
}

func TestCORSHeaderForAllowedOrigin(t *testing.T) {
	a, err := app.New(app.Config{
		VerifySnapshots: true,
		DataDir:         t.TempDir(),
		AllowedHosts:    []string{"wails.localhost"},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := a.Start(ctx); err != nil {
		t.Fatalf("a.Start: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		_ = a.Shutdown(context.Background())
	})
	ts := httptest.NewServer(NewHandler(a))
	t.Cleanup(ts.Close)

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/runtime", nil)
	req.Header.Set("Origin", "wails://wails.localhost")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /api/runtime: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for allowed Wails origin, got %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "wails://wails.localhost" {
		t.Fatalf("Access-Control-Allow-Origin=%q, want wails://wails.localhost", got)
	}

	badReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/runtime", nil)
	badReq.Header.Set("Origin", "https://evil.example")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatalf("GET /api/runtime bad origin: %v", err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed origin, got %d", badResp.StatusCode)
	}
	if got := badResp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unexpected Access-Control-Allow-Origin %q on rejected request", got)
	}
}
