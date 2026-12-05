// Package mcp implements weft's 67-tool Model Context Protocol server using
// github.com/modelcontextprotocol/go-sdk/mcp.
package mcp

import (
	"encoding/json"
	"math"
	"regexp"
	"strconv"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rocketonthemoon/weft/internal/app"
)

var reLeadingFloat = regexp.MustCompile(`^[+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?`)

// NewServer constructs a configured MCP Server with all 67 weft tools registered.
// Safe to call per-session or pooled; carries no package-global state.
func NewServer(a *app.App) *sdkmcp.Server {
	version := a.Config().Version
	if version == "" {
		version = "0.3.0"
	}
	srv := sdkmcp.NewServer(&sdkmcp.Implementation{
		Name:    "weft",
		Version: version,
	}, &sdkmcp.ServerOptions{
		Instructions: ServerInstructions,
	})

	registerReadTools(srv, a)
	registerDesignAndWriteTools(srv, a)
	registerWorkspaceTools(srv, a)
	return srv
}

func textResult(val any) (*sdkmcp.CallToolResult, error) {
	var s string
	switch v := val.(type) {
	case string:
		s = v
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return errResult(err)
		}
		s = string(b)
	}
	return &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: s}},
	}, nil
}

func errResult(err error) (*sdkmcp.CallToolResult, error) {
	msg := "unknown error"
	if err != nil {
		msg = err.Error()
	}
	return &sdkmcp.CallToolResult{
		IsError: true,
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: msg}},
	}, nil
}

func errMsgResult(msg string) (*sdkmcp.CallToolResult, error) {
	return &sdkmcp.CallToolResult{
		IsError: true,
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: msg}},
	}, nil
}

// withHistoryID converts val to a JSON object map and ensures "historyId" is present
// (nil marshals as JSON null, matching TypeScript writeResult).
func withHistoryID(val any, historyID *string) map[string]any {
	out := map[string]any{}
	if val != nil {
		if m, ok := val.(map[string]any); ok {
			for k, v := range m {
				out[k] = v
			}
		} else if b, err := json.Marshal(val); err == nil {
			_ = json.Unmarshal(b, &out)
		}
	}
	if historyID == nil {
		out["historyId"] = nil
	} else {
		out["historyId"] = *historyID
	}
	return out
}

func writeResult(a *app.App, val any) (*sdkmcp.CallToolResult, error) {
	return textResult(withHistoryID(val, a.LastHistoryID()))
}

func writeNullHistory(val any) (*sdkmcp.CallToolResult, error) {
	return textResult(withHistoryID(val, nil))
}

func registerTool(srv *sdkmcp.Server, name, desc string, schema map[string]any, ann *sdkmcp.ToolAnnotations, fn sdkmcp.ToolHandler) {
	srv.AddTool(&sdkmcp.Tool{
		Name:        name,
		Description: desc,
		InputSchema: schema,
		Annotations: ann,
	}, fn)
}

func emptySchema() map[string]any {
	return objSchema(nil)
}

func floatStrPx(raw string) float64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	m := reLeadingFloat.FindString(s)
	if m == "" {
		return 0
	}
	f, err := strconv.ParseFloat(m, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}
