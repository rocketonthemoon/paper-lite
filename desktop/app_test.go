package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/rocketonthemoon/weft/internal/wslock"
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
		SettingsPath:  filepath.Join(t.TempDir(), "desktop-settings.json"),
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
	if info.NeedsWorkspace {
		t.Fatal("expected NeedsWorkspace=false when DataDir provided")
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
	if rt["publicUrl"] != info.PublicURL || rt["mcpUrl"] != info.MCPURL || rt["needsWorkspace"] != false {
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

func TestDesktopAppStartupPickerHotSwapAndAutoOpen(t *testing.T) {
	t.Setenv("WEFT_DATA_DIR", "")
	t.Setenv("DATA_DIR", "")

	staticFS := fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><title>weft</title>")},
	}
	settingsPath := filepath.Join(t.TempDir(), "desktop-settings.json")
	ws1 := filepath.Join(t.TempDir(), "workspace-one")
	ws2 := filepath.Join(t.TempDir(), "workspace-two")
	defDir := filepath.Join(t.TempDir(), "default-weft")

	d := NewDesktopApp(staticFS)
	portZero := 0
	if err := d.InitWithOptions(BackendOptions{
		SettingsPath:  settingsPath,
		PreferredPort: &portZero,
	}); err != nil {
		t.Fatalf("InitWithOptions without workspace: %v", err)
	}
	defer d.Shutdown(t.Context())

	info := d.GetServerInfo()
	if !info.NeedsWorkspace || info.DataDir != "" || info.Port <= 0 {
		t.Fatalf("expected NeedsWorkspace=true with running loopback server, got %+v", info)
	}
	if _, err := d.GetSyncSnapshot(); err == nil {
		t.Fatal("expected GetSyncSnapshot to return an error before workspace selection")
	}

	// Before selecting a workspace: /api/runtime reports needsWorkspace=true,
	// static UI serves 200, and /api/state returns 503.
	rtResp, err := http.Get(info.PublicURL + "/api/runtime")
	if err != nil {
		t.Fatalf("GET /api/runtime: %v", err)
	}
	var rt map[string]any
	_ = json.NewDecoder(rtResp.Body).Decode(&rt)
	rtResp.Body.Close()
	if rt["needsWorkspace"] != true {
		t.Fatalf("expected needsWorkspace=true, got %v", rt)
	}

	indexResp, err := http.Get(info.PublicURL + "/")
	if err != nil {
		t.Fatalf("GET /: %v", err)
	}
	indexResp.Body.Close()
	if indexResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for index.html while waiting for workspace, got %d", indexResp.StatusCode)
	}

	stateResp, err := http.Get(info.PublicURL + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state: %v", err)
	}
	stateResp.Body.Close()
	if stateResp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 for /api/state before workspace selection, got %d", stateResp.StatusCode)
	}

	// Mount workspace 1.
	info1, err := d.SelectWorkspace(ws1)
	if err != nil {
		t.Fatalf("SelectWorkspace(ws1): %v", err)
	}
	if info1.NeedsWorkspace || info1.DataDir != ws1 || info1.Port != info.Port {
		t.Fatalf("unexpected info after SelectWorkspace(ws1): %+v", info1)
	}
	if d.CurrentProjectID() == "" {
		t.Fatal("expected active project in ws1")
	}

	// Hot-swap to workspace 2 on the exact same port.
	info2, err := d.SelectWorkspace(ws2)
	if err != nil {
		t.Fatalf("SelectWorkspace(ws2): %v", err)
	}
	if info2.NeedsWorkspace || info2.DataDir != ws2 || info2.Port != info.Port {
		t.Fatalf("unexpected info after SelectWorkspace(ws2): %+v", info2)
	}
	stateResp2, err := http.Get(info.PublicURL + "/api/state")
	if err != nil {
		t.Fatalf("GET /api/state after switch: %v", err)
	}
	stateResp2.Body.Close()
	if stateResp2.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for /api/state after workspace selection, got %d", stateResp2.StatusCode)
	}

	// Verify settings recent history and UpdateDesktopSettings persistence.
	updated, err := d.UpdateDesktopSettings(DesktopSettings{
		DefaultWorkspaceDir: defDir,
		AutoOpenDefault:     true,
	})
	if err != nil {
		t.Fatalf("UpdateDesktopSettings: %v", err)
	}
	if updated.DefaultWorkspaceDir != defDir || !updated.AutoOpenDefault {
		t.Fatalf("unexpected updated settings: %+v", updated)
	}
	if len(updated.RecentWorkspaces) < 2 || updated.RecentWorkspaces[0] != ws2 || updated.RecentWorkspaces[1] != ws1 {
		t.Fatalf("expected recent workspaces [ws2, ws1], got %v", updated.RecentWorkspaces)
	}

	d.Shutdown(t.Context())

	// Re-launch with same settingsPath: AutoOpenDefault should mount defDir automatically.
	d2 := NewDesktopApp(staticFS)
	portZero2 := 0
	if err := d2.InitWithOptions(BackendOptions{
		SettingsPath:  settingsPath,
		PreferredPort: &portZero2,
	}); err != nil {
		t.Fatalf("second InitWithOptions: %v", err)
	}
	defer d2.Shutdown(t.Context())
	autoInfo := d2.GetServerInfo()
	if autoInfo.NeedsWorkspace || autoInfo.DataDir != defDir {
		t.Fatalf("expected AutoOpenDefault to mount %q, got %+v", defDir, autoInfo)
	}
}

func TestDesktopAppGetSyncSnapshotLoadsMultiProjectWorkspace(t *testing.T) {
	t.Setenv("WEFT_DATA_DIR", "")
	t.Setenv("DATA_DIR", "")

	staticFS := fstest.MapFS{
		"index.html": {Data: []byte("<!doctype html><title>weft</title>")},
	}
	workspaceDir := filepath.Join(t.TempDir(), "existing-data")

	// Seed a workspace with two real projects via HTTP API, then shut it down.
	seed := NewDesktopApp(staticFS)
	portZero := 0
	if err := seed.InitWithOptions(BackendOptions{
		DataDir:       workspaceDir,
		SettingsPath:  filepath.Join(t.TempDir(), "seed-settings.json"),
		PreferredPort: &portZero,
	}); err != nil {
		t.Fatalf("seed InitWithOptions: %v", err)
	}
	seedInfo := seed.GetServerInfo()
	for _, name := range []string{"Alpha Landing", "Beta Portfolio"} {
		resp, err := http.Post(
			seedInfo.PublicURL+"/api/projects",
			"application/json",
			bytes.NewBufferString(`{"name":"`+name+`"}`),
		)
		if err != nil {
			t.Fatalf("POST /api/projects (%s): %v", name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST /api/projects (%s) status=%d", name, resp.StatusCode)
		}
	}
	seed.Shutdown(t.Context())

	// Launch fresh DesktopApp without workspace, then select the pre-populated workspaceDir.
	d := NewDesktopApp(staticFS)
	portZero2 := 0
	if err := d.InitWithOptions(BackendOptions{
		SettingsPath:  filepath.Join(t.TempDir(), "desktop-settings.json"),
		PreferredPort: &portZero2,
	}); err != nil {
		t.Fatalf("InitWithOptions: %v", err)
	}
	defer d.Shutdown(t.Context())

	if _, err := d.GetSyncSnapshot(); err == nil {
		t.Fatal("expected GetSyncSnapshot error before selecting workspace")
	}

	info, err := d.SelectWorkspace(workspaceDir)
	if err != nil {
		t.Fatalf("SelectWorkspace: %v", err)
	}
	if info.NeedsWorkspace || info.DataDir != workspaceDir {
		t.Fatalf("unexpected ServerInfo after SelectWorkspace: %+v", info)
	}

	rawSnap, err := d.GetSyncSnapshot()
	if err != nil {
		t.Fatalf("GetSyncSnapshot after SelectWorkspace: %v", err)
	}

	// Round-trip through JSON to verify exact payload delivered over Wails IPC.
	encoded, err := json.Marshal(rawSnap)
	if err != nil {
		t.Fatalf("json.Marshal(snapshot): %v", err)
	}
	var snap map[string]any
	if err := json.Unmarshal(encoded, &snap); err != nil {
		t.Fatalf("json.Unmarshal(snapshot): %v", err)
	}

	for _, key := range []string{"state", "projects", "fonts", "presence", "history", "comments", "activity"} {
		if _, ok := snap[key]; !ok || snap[key] == nil {
			t.Fatalf("snapshot missing non-nil %q key: %v", key, snap)
		}
	}

	stateEnv, _ := snap["state"].(map[string]any)
	if stateEnv["source"] != "init" {
		t.Fatalf("expected state.source=\"init\", got %v", stateEnv["source"])
	}
	doc, _ := stateEnv["state"].(map[string]any)
	if doc["id"] != d.CurrentProjectID() {
		t.Fatalf("expected state.state.id=%q, got %v", d.CurrentProjectID(), doc["id"])
	}

	projectsEnv, _ := snap["projects"].(map[string]any)
	projList, _ := projectsEnv["projects"].([]any)
	if len(projList) < 2 {
		t.Fatalf("expected at least 2 projects in snapshot, got %d (%v)", len(projList), projList)
	}
	var names []string
	for _, item := range projList {
		if m, ok := item.(map[string]any); ok {
			if n, ok := m["name"].(string); ok {
				names = append(names, n)
			}
		}
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "Alpha Landing") || !strings.Contains(joined, "Beta Portfolio") {
		t.Fatalf("expected both seeded projects in snapshot, got %v", names)
	}
}

// A switch to a folder that can't be opened (another weft window has it, or it's full of other files) leaves the
// open workspace open and working, instead of closing it first and ending up with none.
func TestFailedWorkspaceSwitchKeepsTheOpenOne(t *testing.T) {
	staticFS := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<!doctype html><title>weft</title>")}}
	ws1 := filepath.Join(t.TempDir(), "ws1")
	ws2 := filepath.Join(t.TempDir(), "ws2")
	busy := t.TempDir()
	if err := os.WriteFile(filepath.Join(busy, "report.docx"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	d := NewDesktopApp(staticFS)
	port := 0
	if err := d.InitWithOptions(BackendOptions{SettingsPath: filepath.Join(t.TempDir(), "s.json"), PreferredPort: &port}); err != nil {
		t.Fatal(err)
	}
	defer d.Shutdown(t.Context())
	info, err := d.SelectWorkspace(ws1)
	if err != nil {
		t.Fatalf("SelectWorkspace(ws1): %v", err)
	}
	stillOnWS1 := func(when string) {
		t.Helper()
		if got := d.GetServerInfo(); got.NeedsWorkspace || got.DataDir != ws1 {
			t.Fatalf("%s: workspace = %+v, want ws1 still open", when, got)
		}
		resp, err := http.Get(info.PublicURL + "/api/state")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: GET /api/state = %d", when, resp.StatusCode)
		}
	}

	// ws2 is open in another weft process.
	if err := os.MkdirAll(ws2, 0o755); err != nil {
		t.Fatal(err)
	}
	other, err := wslock.Acquire(ws2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.SelectWorkspace(ws2); err == nil || !strings.Contains(err.Error(), "another weft window") {
		t.Fatalf("switch to a workspace open elsewhere: err = %v", err)
	}
	stillOnWS1("after a locked folder")
	other.Release()

	if _, err := d.SelectWorkspace(busy); err == nil || !strings.Contains(err.Error(), "other files") {
		t.Fatalf("switch to a folder full of other files: err = %v", err)
	}
	stillOnWS1("after a folder with other files")

	// The same process can't open ws1 a second time either (two desktop windows on one folder).
	if _, err := wslock.Acquire(ws1); err == nil {
		t.Fatal("the open workspace isn't locked")
	}
	if _, err := d.SelectWorkspace(ws2); err != nil {
		t.Fatalf("switch to ws2 once it's free: %v", err)
	}
	if l, err := wslock.Acquire(ws1); err != nil {
		t.Fatalf("ws1 still locked after switching away: %v", err)
	} else {
		l.Release()
	}
}
