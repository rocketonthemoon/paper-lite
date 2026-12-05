package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rocketonthemoon/weft/internal/app"
	weftmcp "github.com/rocketonthemoon/weft/internal/mcp"
)

func TestRelayEndToEnd(t *testing.T) {
	a, err := app.New(app.Config{
		VerifySnapshots:   true,
		DataDir:           t.TempDir(),
		PersistThrottleMs: -1,
		TabMeasureMs:      -1,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	defer func() { _ = a.Shutdown(context.Background()) }()

	srv := weftmcp.NewServer(a)
	var seenClientHeaders []string
	var seenSessions []string
	mcpHandler := sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server {
		return srv
	}, &sdkmcp.StreamableHTTPOptions{JSONResponse: true})

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenClientHeaders = append(seenClientHeaders, r.Header.Get("x-weft-client"))
		seenSessions = append(seenSessions, r.Header.Get("Mcp-Session-Id"))
		mcpHandler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	inputLines := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"relay-test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"register_icons","arguments":{"name":"relay-dot","svg":"<svg viewBox=\"0 0 24 24\" fill='none'><circle cx=\"12\" cy=\"12\" r=\"4\" stroke=\"#000\"/></svg>"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"update_root_css","arguments":{"css":".relay-q { font-family: \"Geist\", 'Geist Mono', sans-serif; }"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"create_project","arguments":{"name":"{\"a\":1} it's \"quoted\""}}}`,
	}
	var out, errBuf bytes.Buffer
	if err := runRelay(strings.NewReader(strings.Join(inputLines, "\n")+"\n"), &out, &errBuf, ts.URL, "stdio-deadbeef", ts.Client()); err != nil {
		t.Fatalf("runRelay: %v (stderr=%s)", err, errBuf.String())
	}

	rawLines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(rawLines) != 5 {
		t.Fatalf("expected 5 JSON-RPC replies, got %d:\n%s", len(rawLines), out.String())
	}

	byID := map[float64]map[string]any{}
	for _, line := range rawLines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid JSON line %q: %v", line, err)
		}
		id, ok := m["id"].(float64)
		if !ok {
			t.Fatalf("missing numeric id in %v", m)
		}
		byID[id] = m
	}

	if initRes, _ := byID[1]["result"].(map[string]any); initRes == nil {
		t.Fatalf("missing init result: %v", byID[1])
	} else if info, _ := initRes["serverInfo"].(map[string]any); info["name"] != "weft" {
		t.Fatalf("unexpected serverInfo: %v", info)
	}

	toolsRes, _ := byID[2]["result"].(map[string]any)
	tools, _ := toolsRes["tools"].([]any)
	if len(tools) != 67 {
		t.Fatalf("expected 67 tools, got %d", len(tools))
	}

	parseToolJSON := func(id float64) map[string]any {
		res, _ := byID[id]["result"].(map[string]any)
		if isErr, _ := res["isError"].(bool); isErr {
			t.Fatalf("tool %v returned error: %v", id, res)
		}
		content, _ := res["content"].([]any)
		first, _ := content[0].(map[string]any)
		txt, _ := first["text"].(string)
		var out map[string]any
		if err := json.Unmarshal([]byte(txt), &out); err != nil {
			t.Fatalf("tool %v text not JSON (%q): %v", id, txt, err)
		}
		return out
	}

	if reg := parseToolJSON(3); len(reg["registered"].([]any)) != 1 || reg["registered"].([]any)[0] != "relay-dot" {
		t.Fatalf("register_icons unexpected: %v", reg)
	}
	if css := parseToolJSON(4); len(css["addedClasses"].([]any)) == 0 {
		t.Fatalf("update_root_css unexpected: %v", css)
	}
	if proj := parseToolJSON(5); proj["name"] != `{"a":1} it's "quoted"` {
		t.Fatalf("create_project name mismatch: %v", proj["name"])
	}

	for i, h := range seenClientHeaders {
		if h != "stdio-deadbeef" {
			t.Fatalf("req %d x-weft-client=%q", i, h)
		}
	}
	if seenSessions[1] == "" {
		t.Fatalf("expected Mcp-Session-Id to be tracked after initialize, got %v", seenSessions)
	}
}

func TestRelaySSEModeAndOfflineError(t *testing.T) {
	a, err := app.New(app.Config{
		VerifySnapshots:   true,
		DataDir:           t.TempDir(),
		PersistThrottleMs: -1,
		TabMeasureMs:      -1,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	defer func() { _ = a.Shutdown(context.Background()) }()

	srv := weftmcp.NewServer(a)
	ts := httptest.NewServer(sdkmcp.NewStreamableHTTPHandler(func(*http.Request) *sdkmcp.Server {
		return srv
	}, &sdkmcp.StreamableHTTPOptions{JSONResponse: false}))
	defer ts.Close()

	in := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"sse-test","version":"1"}}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n"
	var out, errBuf bytes.Buffer
	if err := runRelay(strings.NewReader(in), &out, &errBuf, ts.URL, "stdio-sse1234", ts.Client()); err != nil {
		t.Fatalf("runRelay SSE: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 SSE replies, got %d:\n%s", len(lines), out.String())
	}

	// Offline server must emit JSON-RPC -32000 unreachable error.
	ts.Close()
	out.Reset()
	errBuf.Reset()
	if err := runRelay(strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`+"\n"), &out, &errBuf, ts.URL, "stdio-offline", &http.Client{Timeout: 2 * time.Second}); err != nil {
		t.Fatalf("runRelay offline: %v", err)
	}
	var errResp struct {
		ID    int `json:"id"`
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &errResp); err != nil {
		t.Fatalf("offline response not JSON (%q): %v", out.String(), err)
	}
	if errResp.ID != 7 || errResp.Error.Code != -32000 || !strings.Contains(errResp.Error.Message, "unreachable") {
		t.Fatalf("unexpected offline response: %+v", errResp)
	}
}

func TestBinaryBuildsAndReportsUnreachable(t *testing.T) {
	bin := t.TempDir() + "/weft-stdio"
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}
	cmd := exec.Command(bin)
	cmd.Env = append(cmd.Environ(), "WEFT_URL=http://127.0.0.1:1/mcp")
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":9,"method":"tools/list"}` + "\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("binary run failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"unreachable`) && !strings.Contains(string(out), `unreachable`) {
		t.Fatalf("expected unreachable error in output, got: %s", out)
	}
}
