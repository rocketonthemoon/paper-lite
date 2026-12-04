package httpapi

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rocketonthemoon/weft/internal/app"
	"github.com/rocketonthemoon/weft/internal/history"
	weftmcp "github.com/rocketonthemoon/weft/internal/mcp"
	"github.com/rocketonthemoon/weft/internal/presence"
	"github.com/rocketonthemoon/weft/internal/types"
)

type rpcEnvelope struct {
	Method string `json:"method"`
	Params struct {
		Name       string         `json:"name"`
		Arguments  map[string]any `json:"arguments"`
		ClientInfo struct {
			Name string `json:"name"`
		} `json:"clientInfo"`
	} `json:"params"`
}

func randomUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%016x-%016x", time.Now().UnixNano(), time.Now().UnixMicro())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func mcpToolDetail(toolName string, args map[string]any) string {
	if args == nil {
		return ""
	}
	switch toolName {
	case "update_styles":
		updates, _ := args["updates"].([]any)
		if len(updates) == 0 {
			return ""
		}
		seen := map[string]bool{}
		var keys []string
		for _, item := range updates {
			u, _ := item.(map[string]any)
			st, _ := u["styles"].(map[string]any)
			for k := range st {
				if !seen[k] {
					seen[k] = true
					keys = append(keys, k)
					if len(keys) == 3 {
						return strings.Join(keys, ", ")
					}
				}
			}
		}
		return strings.Join(keys, ", ")
	case "update_node":
		st, _ := args["styles"].(map[string]any)
		if len(st) == 0 {
			return ""
		}
		var keys []string
		for k := range st {
			keys = append(keys, k)
			if len(keys) == 3 {
				break
			}
		}
		return strings.Join(keys, ", ")
	case "write_html":
		if mode, _ := args["mode"].(string); mode == "replace" {
			return "replace"
		}
	case "create_artboard", "create_project":
		if name, _ := args["name"].(string); name != "" {
			if len(name) > 28 {
				return name[:28]
			}
			return name
		}
	case "get_screenshot":
		if scale, ok := args["scale"]; ok && scale != nil {
			return fmt.Sprintf("%vx", scale)
		}
	case "audit_artboard":
		if width, ok := args["width"]; ok && width != nil {
			return fmt.Sprintf("%vpx", width)
		}
	case "get_jsx":
		if f, _ := args["format"].(string); f != "" {
			return f
		}
	}
	return ""
}

func writeSSE(w io.Writer, event string, data any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, payload)
	return err
}

func registerSystemRoutes(mux *http.ServeMux, a *app.App) {
	cfg := a.Config()
	publicURL := strings.TrimRight(cfg.PublicURL, "/")
	mux.HandleFunc("GET /api/runtime", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		return map[string]any{
			"publicUrl": publicURL,
			"mcpUrl":    publicURL + "/mcp",
			"version":   cfg.Version,
		}, nil
	}))

	mux.HandleFunc("GET /events", func(w http.ResponseWriter, r *http.Request) {
		_, ok := w.(http.Flusher)
		if !ok {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "Streaming unsupported"})
			return
		}
		rc := http.NewResponseController(w)

		// Subscribe before taking the initial snapshot: an event fired while the snapshot is being built and
		// written is then queued for this client instead of lost. comments, history, projects, fonts,
		// presence and activity are whole-state pushes that never resync on their own, so losing one left
		// the tab stale until the next change of that kind. A queued event that the snapshot already
		// includes is harmless (patches at or below the snapshot's version are ignored by the editor).
		isEditor := r.URL.Query().Get("role") == "editor"
		client := a.SSE.AddClient(isEditor)
		defer client.Close()

		doc := a.StateSnapshot()
		commentsList := []types.Comment{}
		if doc != nil && doc.Comments != nil {
			commentsList = doc.Comments
		}
		sessions := a.AllActivitySessions()
		if sessions == nil {
			sessions = []types.ActivitySession{}
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)

		// A stalled peer (half-open TCP, a suspended laptop) must not pin this goroutine forever: every
		// write gets a deadline, refreshed before each frame.
		const frameDeadline = 30 * time.Second
		_ = rc.SetWriteDeadline(time.Now().Add(frameDeadline))
		// If the server ends the stream (a lagging client is dropped, see SSEHub.dispatch), reconnect soon.
		_, _ = io.WriteString(w, "retry: 1000\n\n")
		_ = writeSSE(w, "state", map[string]any{"source": "init", "state": doc})
		_ = writeSSE(w, "projects", map[string]any{"projects": a.Projects.ProjectList()})
		_ = writeSSE(w, "fonts", map[string]any{"fonts": a.Fonts.List(), "v": 0, "rev": a.FontsRev()})
		_ = writeSSE(w, "presence", a.Presence.Payload())
		_ = writeSSE(w, "history", a.HistoryPayload())
		_ = writeSSE(w, "comments", map[string]any{"comments": commentsList})
		_ = writeSSE(w, "activity", map[string]any{"sessions": sessions})
		if err := rc.Flush(); err != nil {
			return
		}

		ping := time.NewTicker(25 * time.Second)
		defer ping.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case msg, open := <-client.Messages():
				if !open {
					return // dropped (fell too far behind) or server shutdown: the browser reconnects and resyncs
				}
				_ = rc.SetWriteDeadline(time.Now().Add(frameDeadline))
				if _, err := w.Write(msg.FormatFrame()); err != nil {
					return
				}
				if err := rc.Flush(); err != nil {
					return
				}
			case <-ping.C:
				_ = rc.SetWriteDeadline(time.Now().Add(frameDeadline))
				if _, err := w.Write([]byte(": ping\n\n")); err != nil {
					return
				}
				if err := rc.Flush(); err != nil {
					return
				}
			}
		}
	})

	// Maintain a lazy single *sdkmcp.Server instance; StreamableHTTPHandler in Stateless mode
	// creates an isolated ephemeral session per HTTP request cleanly and concurrently.
	var (
		srvOnce sync.Once
		srvInst *sdkmcp.Server
	)
	streamHandler := sdkmcp.NewStreamableHTTPHandler(func(_ *http.Request) *sdkmcp.Server {
		srvOnce.Do(func() {
			srvInst = weftmcp.NewServer(a)
		})
		return srvInst
	}, &sdkmcp.StreamableHTTPOptions{
		Stateless:                  true,
		DisableLocalhostProtection: true, // Host/Origin checking is enforced uniformly by router middleware.
	})

	methodNotAllowed := func(w http.ResponseWriter) {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{
			"jsonrpc": "2.0",
			"error": map[string]any{
				"code":    -32000,
				"message": "Method not allowed (stateless server)",
			},
			"id": nil,
		})
	}

	mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, _ *http.Request) {
		methodNotAllowed(w)
	})

	mux.HandleFunc("DELETE /mcp", func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
		if !strings.HasPrefix(key, "weft-") || !a.Presence.DeleteSession(key) {
			methodNotAllowed(w)
			return
		}
		w.WriteHeader(http.StatusOK)
	})

	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		rawBody, err := readLimitedBody(r, maxJSONBodyBytes, "Request entity too large")
		if err != nil {
			writeError(w, err)
			return
		}

		var msgs []rpcEnvelope
		trimmed := bytes.TrimSpace(rawBody)
		if len(trimmed) > 0 {
			if trimmed[0] == '[' {
				_ = json.Unmarshal(trimmed, &msgs)
			} else {
				var single rpcEnvelope
				if json.Unmarshal(trimmed, &single) == nil {
					msgs = []rpcEnvelope{single}
				}
			}
		}

		var (
			initClientName string
			hasInit        bool
			tool           string
			detail         string
		)
		for _, m := range msgs {
			if m.Method == "initialize" && !hasInit {
				hasInit = true
				initClientName = m.Params.ClientInfo.Name
			}
			if m.Method == "tools/call" && tool == "" {
				tool = m.Params.Name
				detail = mcpToolDetail(tool, m.Params.Arguments)
			}
		}

		weftClient := r.Header.Get("X-Weft-Client")
		mcpSessionID := r.Header.Get("Mcp-Session-Id")
		var issuedKey string
		if hasInit && weftClient == "" && mcpSessionID == "" {
			issuedKey = "weft-" + randomUUID()
			w.Header().Set("Mcp-Session-Id", issuedKey)
		}

		agent := a.Presence.AgentFromHeaders(presence.RequestHeaders{
			WeftClient:     weftClient,
			WeftClientName: r.Header.Get("X-Weft-Client-Name"),
			MCPSessionID:   mcpSessionID,
			UserAgent:      r.Header.Get("User-Agent"),
		}, firstNonEmpty(initClientName, r.Header.Get("X-Weft-Client-Name")), issuedKey)

		store := &history.MCPStore{
			Agent: &history.AgentSession{
				ID:    agent.ID,
				Name:  agent.Name,
				Color: agent.Color,
			},
			Tool:   tool,
			Detail: detail,
		}
		ctx := history.ContextWithMCP(r.Context(), store)
		if tool != "" {
			a.Presence.NoteMCPActivity(ctx, tool, detail)
		}

		rCopy := r.Clone(ctx)
		rCopy.Body = io.NopCloser(bytes.NewReader(rawBody))
		rCopy.ContentLength = int64(len(rawBody))

		// Catch panics defensively so HTTP callers get a clean JSON-RPC 500 rather than dropped connection.
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[weft] MCP panic: %v", rec)
				writeJSON(w, http.StatusInternalServerError, map[string]any{
					"jsonrpc": "2.0",
					"error": map[string]any{
						"code":    -32603,
						"message": "Internal server error",
					},
					"id": nil,
				})
			}
		}()
		streamHandler.ServeHTTP(w, rCopy)
	})
}
