package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestResolveDataDirPriority(t *testing.T) {
	t.Setenv("WEFT_DATA_DIR", "/tmp/custom-weft-env")
	t.Setenv("DATA_DIR", "/tmp/fallback-data-env")
	if got := resolveDataDir(); got != "/tmp/custom-weft-env" {
		t.Fatalf("resolveDataDir()=%q, want WEFT_DATA_DIR", got)
	}

	t.Setenv("WEFT_DATA_DIR", "")
	if got := resolveDataDir(); got != "/tmp/fallback-data-env" {
		t.Fatalf("resolveDataDir()=%q, want DATA_DIR", got)
	}

	t.Setenv("DATA_DIR", "")
	got := resolveDataDir()
	if !strings.HasSuffix(got, filepath.Join("weft")) && got != "data" {
		t.Fatalf("unexpected default resolveDataDir()=%q", got)
	}
}

func TestListenLoopbackFallbackWhenPreferredBusy(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen busy: %v", err)
	}
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port

	ln, actualPort, err := listenLoopback("127.0.0.1", busyPort)
	if err != nil {
		t.Fatalf("listenLoopback fallback failed: %v", err)
	}
	defer ln.Close()

	if actualPort == 0 || actualPort == busyPort {
		t.Fatalf("expected fallback ephemeral port != %d, got %d", busyPort, actualPort)
	}
}

func TestDesktopAppLifecycleDualEndpointsAndBindings(t *testing.T) {
	staticFS := fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><title>weft</title>")},
	}
	d := NewDesktopApp(staticFS)
	portZero := 0
	dataDir := t.TempDir()

	if err := d.InitWithOptions(BackendOptions{
		DataDir:       dataDir,
		PreferredPort: &portZero,
	}); err != nil {
		t.Fatalf("InitWithOptions: %v", err)
	}
	t.Cleanup(func() {
		d.Shutdown(t.Context())
	})

	info := d.GetServerInfo()
	if info.Port <= 0 {
		t.Fatalf("expected positive ephemeral port, got %d", info.Port)
	}
	wantPublic := "http://127.0.0.1:" + strings.Split(info.PublicURL, ":")[2]
	if info.PublicURL != wantPublic {
		t.Fatalf("unexpected PublicURL=%q", info.PublicURL)
	}
	if info.MCPURL != info.PublicURL+"/mcp" {
		t.Fatalf("MCPURL=%q want %q", info.MCPURL, info.PublicURL+"/mcp")
	}
	if info.DataDir != dataDir {
		t.Fatalf("DataDir=%q want %q", info.DataDir, dataDir)
	}

	// Verify AssetServer.Handler path accepts wails.localhost host & wails://wails.localhost origin.
	req := httptest.NewRequest(http.MethodGet, "/api/runtime", nil)
	req.Host = "wails.localhost"
	req.Header.Set("Origin", "wails://wails.localhost")
	rec := httptest.NewRecorder()
	d.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("AssetServer handler /api/runtime status=%d body=%s", rec.Code, rec.Body.String())
	}
	var rt map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &rt); err != nil {
		t.Fatalf("unmarshal /api/runtime: %v", err)
	}
	if rt["publicUrl"] != info.PublicURL || rt["mcpUrl"] != info.MCPURL {
		t.Fatalf("unexpected /api/runtime payload: %v", rt)
	}

	// Verify loopback HTTP server handles /events CORS for wails://wails.localhost and /mcp initializes cleanly.
	evReq, _ := http.NewRequest(http.MethodGet, info.PublicURL+"/api/runtime", nil)
	evReq.Header.Set("Origin", "wails://wails.localhost")
	evResp, err := http.DefaultClient.Do(evReq)
	if err != nil {
		t.Fatalf("loopback GET /api/runtime: %v", err)
	}
	evResp.Body.Close()
	if evResp.StatusCode != http.StatusOK {
		t.Fatalf("loopback GET /api/runtime status=%d", evResp.StatusCode)
	}
	if got := evResp.Header.Get("Access-Control-Allow-Origin"); got != "wails://wails.localhost" {
		t.Fatalf("Access-Control-Allow-Origin=%q, want wails://wails.localhost", got)
	}

	mcpReq, _ := http.NewRequest(
		http.MethodPost,
		info.MCPURL,
		bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"desktop-test","version":"1.0.0"}}}`),
	)
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpReq.Header.Set("Accept", "application/json, text/event-stream")
	mcpResp, err := http.DefaultClient.Do(mcpReq)
	if err != nil {
		t.Fatalf("POST /mcp initialize: %v", err)
	}
	mcpBody, _ := io.ReadAll(mcpResp.Body)
	mcpResp.Body.Close()
	if mcpResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp status=%d body=%s", mcpResp.StatusCode, string(mcpBody))
	}

	cmd, err := d.CopyMCPCommand()
	if err != nil {
		t.Fatalf("CopyMCPCommand: %v", err)
	}
	if cmd != "claude mcp add --transport http weft "+info.MCPURL {
		t.Fatalf("CopyMCPCommand()=%q", cmd)
	}

	chrome := d.DetectChromeStatus()
	if chrome.Available && chrome.Path == "" {
		t.Fatalf("DetectChromeStatus reported Available=true with empty Path")
	}

	if pid := d.CurrentProjectID(); pid == "" {
		t.Fatalf("expected non-empty CurrentProjectID after Init")
	}
	if m := buildDesktopMenu(d); m == nil || len(m.Items) < 2 {
		t.Fatalf("expected populated native desktop menu")
	}

	// Clean shutdown stops the loopback listener.
	d.Shutdown(t.Context())
	if _, err := http.Get(info.PublicURL + "/api/runtime"); err == nil {
		t.Fatalf("expected loopback server to be closed after Shutdown")
	}
}
