package mcp_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rocketonthemoon/weft/internal/app"
	"github.com/rocketonthemoon/weft/internal/comments"
	"github.com/rocketonthemoon/weft/internal/history"
	weftmcp "github.com/rocketonthemoon/weft/internal/mcp"
	"github.com/rocketonthemoon/weft/internal/presence"
)

var expectedTools = []string{
	"add_font", "audit_artboard", "create_artboard", "create_component", "create_node", "create_page", "create_project", "delete_artboard", "delete_component", "delete_icon", "delete_nodes", "delete_page",
	"delete_project", "duplicate_nodes", "duplicate_project", "export_design_tokens", "find_nodes", "finish_working_on_nodes", "get_basic_info", "get_children", "get_comments", "get_computed_styles",
	"get_guide", "get_jsx", "get_last_step", "get_node_info", "get_root_css", "get_screenshot", "get_selection", "get_tree_summary", "git_pull", "git_push", "git_status",
	"import_design_tokens", "import_root_css", "instantiate_component", "list_assets", "list_checkpoints", "list_components", "list_fonts", "list_history", "list_icons", "list_projects", "move_nodes", "open_project",
	"redo", "register_icons", "remove_asset", "remove_font", "rename_nodes", "rename_project", "reply_to_comment", "restore_checkpoint", "save_checkpoint", "set_selection",
	"set_session_title", "set_text_content", "start_section", "switch_page", "undo", "update_component", "update_node", "update_nodes_matching", "update_page", "update_root_css", "update_styles", "upload_asset", "write_html",
}

func newTestApp(t *testing.T, opts ...func(*app.Config)) *app.App {
	t.Helper()
	cfg := app.Config{
		VerifySnapshots:   true,
		DataDir:           t.TempDir(),
		PersistThrottleMs: -1,
		TabMeasureMs:      -1,
		PublicURL:         "http://127.0.0.1:3000",
	}
	for _, fn := range opts {
		fn(&cfg)
	}
	a, err := app.New(cfg)
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := a.Start(context.Background()); err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	t.Cleanup(func() {
		_ = a.Shutdown(context.Background())
	})
	return a
}

func connectInMemory(t *testing.T, a *app.App) *sdkmcp.ClientSession {
	t.Helper()
	srv := weftmcp.NewServer(a)
	t1, t2 := sdkmcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	agentCtx := history.ContextWithMCP(ctx, &history.MCPStore{
		Agent: &history.AgentSession{ID: "agent-mem", Name: "TestAgent", Color: "#4c7dff"},
	})
	go func() {
		_ = srv.Run(agentCtx, t1)
	}()

	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	cs, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func callToolRaw(t *testing.T, cs *sdkmcp.ClientSession, name string, args any) (*sdkmcp.CallToolResult, string) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res, err := cs.CallTool(context.Background(), &sdkmcp.CallToolParams{
		Name:      name,
		Arguments: args,
	})
	if err != nil {
		t.Fatalf("CallTool(%s) transport error: %v", name, err)
	}
	var text strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*sdkmcp.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}
	return res, text.String()
}

func callToolJSON(t *testing.T, cs *sdkmcp.ClientSession, name string, args any) map[string]any {
	t.Helper()
	res, txt := callToolRaw(t, cs, name, args)
	if res.IsError {
		t.Fatalf("CallTool(%s) returned error: %s", name, txt)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(txt), &out); err != nil {
		t.Fatalf("CallTool(%s) non-JSON output %q: %v", name, txt, err)
	}
	return out
}

func callToolJSONArray(t *testing.T, cs *sdkmcp.ClientSession, name string, args any) []map[string]any {
	t.Helper()
	res, txt := callToolRaw(t, cs, name, args)
	if res.IsError {
		t.Fatalf("CallTool(%s) returned error: %s", name, txt)
	}
	var out []map[string]any
	if err := json.Unmarshal([]byte(txt), &out); err != nil {
		t.Fatalf("CallTool(%s) non-JSON array %q: %v", name, txt, err)
	}
	return out
}

func callToolErr(t *testing.T, cs *sdkmcp.ClientSession, name string, args any, substr string) {
	t.Helper()
	res, txt := callToolRaw(t, cs, name, args)
	if !res.IsError {
		t.Fatalf("CallTool(%s) succeeded (%s), expected error containing %q", name, txt, substr)
	}
	if substr != "" && !strings.Contains(txt, substr) {
		t.Fatalf("CallTool(%s) error %q does not contain %q", name, txt, substr)
	}
}

func TestToolsListMetadataAndStrictValidation(t *testing.T) {
	a := newTestApp(t)
	cs := connectInMemory(t, a)

	initRes := cs.InitializeResult()
	if initRes == nil || initRes.ServerInfo == nil || initRes.ServerInfo.Name != "weft" {
		t.Fatalf("unexpected serverInfo: %+v", initRes)
	}
	if !strings.Contains(initRes.Instructions, "weft") {
		t.Fatalf("expected non-empty instructions")
	}

	listRes, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	gotNames := make([]string, 0, len(listRes.Tools))
	byName := make(map[string]*sdkmcp.Tool, len(listRes.Tools))
	for _, tool := range listRes.Tools {
		gotNames = append(gotNames, tool.Name)
		byName[tool.Name] = tool
		if tool.Description == "" {
			t.Fatalf("tool %s missing description", tool.Name)
		}
		if tool.Annotations == nil {
			t.Fatalf("tool %s missing annotations", tool.Name)
		}
		schemaBytes, _ := json.Marshal(tool.InputSchema)
		var schemaMap map[string]any
		if err := json.Unmarshal(schemaBytes, &schemaMap); err != nil {
			t.Fatalf("tool %s invalid inputSchema: %v", tool.Name, err)
		}
		if schemaMap["type"] != "object" {
			t.Fatalf("tool %s schema type=%v, want object", tool.Name, schemaMap["type"])
		}
	}
	slices.Sort(gotNames)
	if !reflect.DeepEqual(gotNames, expectedTools) {
		t.Fatalf("tool list mismatch:\ngot:  %v\nwant: %v", gotNames, expectedTools)
	}

	if !byName["get_basic_info"].Annotations.ReadOnlyHint {
		t.Fatalf("get_basic_info should be ReadOnlyHint=true")
	}
	if byName["delete_nodes"].Annotations.DestructiveHint == nil || !*byName["delete_nodes"].Annotations.DestructiveHint {
		t.Fatalf("delete_nodes should be DestructiveHint=true")
	}

	// Guide topics
	_, guideAll := callToolRaw(t, cs, "get_guide", nil)
	if !strings.Contains(guideAll, "write_html") {
		t.Fatalf("get_guide missing write_html content")
	}
	// The guide teaches building a screen section by section; "few-calls", the section's old name, still works.
	for _, topic := range []string{"sections", "few-calls"} {
		if _, sec := callToolRaw(t, cs, "get_guide", map[string]any{"topic": topic}); !strings.Contains(sec, "## Build section by section") {
			t.Fatalf("get_guide(%s) = %s", topic, sec)
		}
	}
	if strings.Contains(guideAll, "whole section or screen per") || strings.Contains(guideAll, "get_screenshot each section") {
		t.Fatalf("get_guide still tells agents to write whole screens per call")
	}
	_, guideTopic := callToolRaw(t, cs, "get_guide", map[string]any{"topic": "html-rules"})
	if !strings.Contains(guideTopic, "register_icons") {
		t.Fatalf("get_guide(html-rules) missing register_icons")
	}

	// Strict validation + suggestions
	ab := callToolJSON(t, cs, "create_artboard", map[string]any{"name": "Main", "width": 400, "height": 400})
	abID := ab["id"].(string)

	callToolErr(t, cs, "update_node", map[string]any{"nodeId": abID, "style": map[string]any{"color": "red"}}, `Unknown argument "style" (did you mean "styles"?)`)
	callToolErr(t, cs, "update_styles", map[string]any{"updates": []map[string]any{{"nodeIds": []string{abID}, "styles": map[string]any{}, "lint": false}}}, `Unknown argument "lint"`)
	callToolErr(t, cs, "update_node", map[string]any{"nodeId": abID}, `Nothing to update`)
	callToolErr(t, cs, "update_node", map[string]any{"nodeId": abID, "updates": []map[string]any{{"nodeId": abID, "name": "X"}}}, `not both`)

	callToolJSON(t, cs, "create_component", map[string]any{
		"name": "chip",
		"html": `<div data-name="Chip"><span data-slot="label">Default</span></div>`,
	})
	callToolErr(t, cs, "update_component", map[string]any{"component": "chip"}, `Nothing to update`)
	callToolErr(t, cs, "update_component", map[string]any{
		"component": "chip",
		"patch":     map[string]any{"label": map[string]any{"styles": map[string]any{"color": "red"}}},
	}, `Unknown argument "label"`)
	callToolErr(t, cs, "update_component", map[string]any{
		"component":  "chip",
		"appendHtml": map[string]any{"slot": "label", "html": "<b>x</b>"},
	}, `Unknown argument "slot"`)
}

func TestDesignWriteComponentsIconsAndReadTools(t *testing.T) {
	a := newTestApp(t)
	cs := connectInMemory(t, a)

	// Artboard validation + creation
	for _, badW := range []any{-5, 0, "0px", 1e9} {
		callToolErr(t, cs, "create_artboard", map[string]any{"width": badW}, "between 1 and")
	}
	fluid := callToolJSON(t, cs, "create_artboard", map[string]any{"name": "Fluid", "width": "100%", "height": "fit-content"})
	callToolJSON(t, cs, "delete_artboard", map[string]any{"nodeId": fluid["id"]})

	abA := callToolJSON(t, cs, "create_artboard", map[string]any{"name": "A", "width": 400, "height": 400, "x": 0, "y": 0})
	abAID := abA["id"].(string)
	abB := callToolJSON(t, cs, "create_artboard", map[string]any{"name": "B", "width": 400, "height": 400, "x": 480, "y": 0})
	abBID := abB["id"].(string)

	// Root CSS + Design Tokens
	callToolErr(t, cs, "update_root_css", map[string]any{"css": `@import url(https://example.com/x.css);`}, `@import isn't supported`)
	rcUpd := callToolJSON(t, cs, "update_root_css", map[string]any{
		"css":     `:root { --brand: #4c7dff; } .card { background: var(--brand); padding: 12px; }`,
		"verbose": true,
	})
	if rcUpd["historyId"] == nil {
		t.Fatalf("expected non-null historyId")
	}
	rcSum := callToolJSON(t, cs, "get_root_css", map[string]any{"format": "names"})
	if len(rcSum["definedClasses"].([]any)) < 1 || rcSum["rulesCount"].(float64) < 1 {
		t.Fatalf("expected definedClasses and rulesCount >= 1, got %v", rcSum)
	}
	origProjID := a.PublishedState().ID
	donor := callToolJSON(t, cs, "create_project", map[string]any{"name": "Donor"})
	donorID := donor["id"].(string)
	callToolJSON(t, cs, "update_root_css", map[string]any{"css": `.pill { border-radius: 999px; }`})
	callToolJSON(t, cs, "open_project", map[string]any{"projectId": origProjID})
	callToolJSON(t, cs, "import_root_css", map[string]any{
		"sourceProjectId": donorID,
		"mode":            "merge",
	})
	callToolJSON(t, cs, "delete_project", map[string]any{"projectId": donorID})

	tokensRes := callToolJSON(t, cs, "export_design_tokens", nil)
	if tokensRes["brand"] == nil {
		t.Fatalf("expected brand token in export_design_tokens, got %v", tokensRes)
	}
	callToolJSON(t, cs, "import_design_tokens", map[string]any{
		"tokens": map[string]any{
			"color": map[string]any{
				"accent": map[string]any{"$type": "color", "$value": "#ff5500"},
			},
		},
	})

	// Icons
	reg := callToolJSON(t, cs, "register_icons", map[string]any{
		"icons": []map[string]any{
			{"name": "star", "svg": `<svg viewBox="0 0 24 24"><path d="M12 2L15 9H22L16 14L18 21L12 17L6 21L8 14L2 9H9Z"/></svg>`},
		},
	})
	if len(reg["registered"].([]any)) != 1 {
		t.Fatalf("expected 1 registered icon, got %v", reg)
	}
	icons := callToolJSONArray(t, cs, "list_icons", nil)
	if len(icons) != 1 {
		t.Fatalf("expected 1 icon, got %d", len(icons))
	}

	// Nodes, write_html, edge cases
	callToolErr(t, cs, "create_node", map[string]any{"parentId": abAID, "tag": "img", "text": "x"}, "can't hold text")
	n := callToolJSON(t, cs, "create_node", map[string]any{
		"parentId": abAID,
		"name":     "Typo",
		"styles":   map[string]any{"width": "120", "colour": "red"},
	})
	nID := n["id"].(string)
	doc := a.PublishedState()
	if doc.Nodes[nID].Styles["width"] != "120px" {
		t.Fatalf("expected width=120px, got %q", doc.Nodes[nID].Styles["width"])
	}
	if _, ok := n["hints"]; !ok {
		t.Fatalf("expected CSS typo hint in response: %v", n)
	}

	callToolJSON(t, cs, "update_styles", map[string]any{
		"updates": []map[string]any{{"nodeIds": []string{nID}, "styles": map[string]any{"color": "#ffffff"}}},
	})
	callToolJSON(t, cs, "update_node", map[string]any{
		"updates": []map[string]any{{"nodeId": nID, "name": "RenamedBox"}},
	})
	callToolJSON(t, cs, "set_text_content", map[string]any{"updates": []map[string]any{{"nodeId": nID, "text": "Hello"}}})
	callToolJSON(t, cs, "rename_nodes", map[string]any{"updates": []map[string]any{{"nodeId": nID, "name": "BoxRenamed"}}})
	callToolJSON(t, cs, "update_nodes_matching", map[string]any{
		"artboardIds": []string{abAID},
		"styles":      map[string]any{"padding": "16px"},
	})

	callToolErr(t, cs, "delete_nodes", map[string]any{"nodeIds": []string{nID, "nope"}}, "nothing was deleted")
	callToolJSON(t, cs, "delete_nodes", map[string]any{"nodeIds": []string{nID}})

	// start_section shows a placeholder for the next section only; the write_html that follows replaces it.
	callToolErr(t, cs, "start_section", map[string]any{"parentId": "nope", "name": "Hero"}, "not found")
	callToolErr(t, cs, "start_section", map[string]any{"parentId": abAID, "name": "  "}, "name is required")
	callToolErr(t, cs, "start_section", map[string]any{"parentId": a.StateSnapshot().Pages[0], "name": "Hero"}, "create_artboard first")
	lastStep := a.LastHistoryID()
	ss := callToolJSON(t, cs, "start_section", map[string]any{"parentId": abAID, "name": "Hero", "height": 420})
	if !strings.Contains(fmt.Sprint(ss["next"]), "write_html") {
		t.Fatalf("start_section result: %v", ss)
	}
	if p := a.Presence.Payload().Pending; len(p) != 1 || p[0].Label != "Hero" || p[0].ParentID != abAID || p[0].Height != 420 {
		t.Fatalf("pending after start_section: %+v", p)
	}
	if now := a.LastHistoryID(); (now == nil) != (lastStep == nil) || (now != nil && *now != *lastStep) {
		t.Fatalf("start_section must not add an undo step")
	}
	callToolJSON(t, cs, "write_html", map[string]any{"parentId": abAID, "html": `<section data-name="Hero"><h1>Hi</h1></section>`})
	if p := a.Presence.Payload().Pending; len(p) != 0 {
		t.Fatalf("write_html should replace the placeholder: %+v", p)
	}

	// 120 children cap & pagination
	box := callToolJSON(t, cs, "create_node", map[string]any{"parentId": abAID, "name": "Box"})
	boxID := box["id"].(string)
	var sb strings.Builder
	for i := 0; i < 120; i++ {
		sb.WriteString("<span>r")
		sb.WriteString(jsonInt(i))
		sb.WriteString("</span>")
	}
	wh := callToolJSON(t, cs, "write_html", map[string]any{"parentId": boxID, "html": sb.String()})
	if len(wh["created"].([]any)) != 50 || wh["createdTotal"].(float64) != 120 {
		t.Fatalf("unexpected write_html capping: %v", wh)
	}
	// A write that big comes back asking the agent to work in sections; a section-sized one doesn't.
	if ws := fmt.Sprint(wh["warnings"]); !strings.Contains(ws, "created 120 layers") || !strings.Contains(ws, "one section per write_html") {
		t.Fatalf("big write_html should warn about sections: %v", wh["warnings"])
	}
	kids := callToolJSON(t, cs, "get_children", map[string]any{"nodeId": boxID, "limit": 100})
	if kids["total"].(float64) != 120 || kids["nextOffset"].(float64) != 100 {
		t.Fatalf("unexpected get_children page 1: %v", kids)
	}
	rest := callToolJSON(t, cs, "get_children", map[string]any{"nodeId": boxID, "offset": 100})
	if len(rest["children"].([]any)) != 20 || rest["nextOffset"] != nil {
		t.Fatalf("unexpected get_children page 2: %v", rest)
	}
	_, tree := callToolRaw(t, cs, "get_tree_summary", map[string]any{"nodeId": boxID})
	if !strings.Contains(tree, "more children of Box") {
		t.Fatalf("expected truncated tree summary, got: %s", tree)
	}
	small := callToolJSON(t, cs, "write_html", map[string]any{"parentId": boxID, "html": "<section><h2>Title</h2><p>Body</p></section>"})
	if strings.Contains(fmt.Sprint(small["warnings"]), "one section per write_html") {
		t.Fatalf("small write_html shouldn't warn: %v", small["warnings"])
	}
	found := callToolJSON(t, cs, "find_nodes", map[string]any{"query": "r1", "limit": 5})
	if found["more"] != true {
		t.Fatalf("expected find_nodes more=true")
	}

	// Move & duplicate
	kid := callToolJSON(t, cs, "create_node", map[string]any{"parentId": abAID, "name": "Kid"})
	callToolJSON(t, cs, "move_nodes", map[string]any{"nodeIds": []string{kid["id"].(string)}, "parentId": abBID})
	dups := callToolJSONArray(t, cs, "duplicate_nodes", map[string]any{"nodeIds": []string{abAID}})
	if len(dups) != 1 {
		t.Fatalf("expected 1 duplicated artboard, got %v", dups)
	}

	// Components lifecycle
	comp := callToolJSON(t, cs, "create_component", map[string]any{
		"name": "chip",
		"html": `<div data-name="Chip" class="card"><span data-slot="label">Default</span></div>`,
	})
	if comp["name"] != "chip" {
		t.Fatalf("unexpected create_component result: %v", comp)
	}
	inst := callToolJSON(t, cs, "instantiate_component", map[string]any{
		"component": "chip",
		"parentId":  abBID,
		"overrides": map[string]any{"label": "Mine", "nope": "x"},
	})
	if inst["warnings"] == nil {
		t.Fatalf("expected missing slot warning, got %v", inst)
	}
	callToolJSON(t, cs, "update_component", map[string]any{
		"component": "chip",
		"slot":      "root",
		"patch":     map[string]any{"styles": map[string]any{"padding": "6px"}},
	})
	comps := callToolJSONArray(t, cs, "list_components", nil)
	if len(comps) != 1 {
		t.Fatalf("expected 1 component, got %d", len(comps))
	}

	// Computed styles synthetic fallback & JSX export & History inspection
	csOut := callToolJSON(t, cs, "get_computed_styles", map[string]any{
		"nodeIds":    []string{abAID},
		"properties": []string{"backgroundColor", "width"},
	})
	abStyles := csOut[abAID].(map[string]any)
	if abStyles["source"] != "synthetic" {
		t.Fatalf("expected synthetic source, got %v", abStyles)
	}
	_, jsxCode := callToolRaw(t, cs, "get_jsx", map[string]any{"nodeId": abBID, "format": "jsx"})
	if !strings.Contains(jsxCode, "function ") && !strings.Contains(jsxCode, "const ") && !strings.Contains(jsxCode, "<") {
		t.Fatalf("unexpected JSX output: %s", jsxCode)
	}

	histList := callToolJSONArray(t, cs, "list_history", map[string]any{"limit": 10})
	if len(histList) == 0 {
		t.Fatalf("expected history entries")
	}
	firstHistID := histList[0]["id"].(string)
	step := callToolJSON(t, cs, "get_last_step", map[string]any{"historyId": firstHistID})
	if step["id"] != firstHistID {
		t.Fatalf("expected step id %s, got %v", firstHistID, step["id"])
	}

	// Cleanup component & icon
	callToolJSON(t, cs, "delete_component", map[string]any{"component": "chip"})
	callToolJSON(t, cs, "delete_icon", map[string]any{"name": "star"})
	basic := callToolJSON(t, cs, "get_basic_info", map[string]any{"include": []string{"project", "fonts", "artboards", "openComments"}})
	if basic["project"] == nil {
		t.Fatalf("expected project metadata in get_basic_info")
	}
}

func TestArtboardAutoPlacementAndAttrOrderRoundTrip(t *testing.T) {
	a := newTestApp(t)
	cs := connectInMemory(t, a)

	ab1 := callToolJSON(t, cs, "create_artboard", map[string]any{"name": "First", "width": 800, "height": 600})
	ab2 := callToolJSON(t, cs, "create_artboard", map[string]any{"name": "Second", "width": 400, "height": 600})
	ab1ID := ab1["id"].(string)
	ab2ID := ab2["id"].(string)
	if ab1["width"] != "800px" {
		t.Fatalf("expected ab1 width 800px, got %v", ab1["width"])
	}
	doc := a.PublishedState()
	if got := doc.Nodes[ab1ID].Styles["left"]; got != "0px" {
		t.Fatalf("expected ab1 left=0px, got %q", got)
	}
	if got := doc.Nodes[ab2ID].Styles["left"]; got != "880px" {
		t.Fatalf("expected ab2 left=880px (auto-placed to right of 800px ab1), got %q", got)
	}

	rawArgs := json.RawMessage(`{"parentId":` + string(mustJSON(ab1ID)) + `,"tag":"button","name":"Toggle","text":"Theme","attrs":{"type":"button","role":"switch","aria-pressed":"false"}}`)
	created := callToolJSON(t, cs, "create_node", rawArgs)
	btnID := created["id"].(string)

	// Update preserving existing attribute order and appending aria-label
	updArgs := json.RawMessage(`{"nodeId":` + string(mustJSON(btnID)) + `,"attrs":{"aria-pressed":"true","aria-label":"Dark mode"}}`)
	callToolJSON(t, cs, "update_node", updArgs)

	htmlOut, err := a.ExportCode("html", ab1ID)
	if err != nil {
		t.Fatalf("ExportCode html: %v", err)
	}
	pType := strings.Index(htmlOut, `type="button"`)
	pRole := strings.Index(htmlOut, `role="switch"`)
	pPressed := strings.Index(htmlOut, `aria-pressed="true"`)
	pAria := strings.Index(htmlOut, `aria-label="Dark mode"`)
	if pType < 0 || pRole < 0 || pPressed < 0 || pAria < 0 {
		t.Fatalf("missing expected attributes in HTML:\n%s", htmlOut)
	}
	if !(pType < pRole && pRole < pPressed && pPressed < pAria) {
		t.Fatalf("expected attribute order type < role < aria-pressed < aria-label in:\n%s", htmlOut)
	}
}

func TestWorkspacePagesProjectsCommentsCheckpointsAndUndo(t *testing.T) {
	a := newTestApp(t)
	cs := connectInMemory(t, a)

	// Pages
	p2 := callToolJSON(t, cs, "create_page", map[string]any{"name": "Mobile"})
	p2ID := p2["id"].(string)
	callToolJSON(t, cs, "update_page", map[string]any{"pageId": p2ID, "name": "Mobile 2"})
	callToolJSON(t, cs, "switch_page", map[string]any{"pageId": p2ID})
	callToolJSON(t, cs, "delete_page", map[string]any{"pageId": p2ID})

	// Projects
	proj := callToolJSON(t, cs, "create_project", map[string]any{"name": "Alt Project"})
	projID := proj["id"].(string)
	projs := callToolJSONArray(t, cs, "list_projects", nil)
	if len(projs) < 2 {
		t.Fatalf("expected >= 2 projects, got %d", len(projs))
	}
	callToolJSON(t, cs, "rename_project", map[string]any{"projectId": projID, "name": "Alt Renamed"})
	dupProj := callToolJSON(t, cs, "duplicate_project", map[string]any{"projectId": projID, "name": "Alt Copy"})
	callToolJSON(t, cs, "open_project", map[string]any{"projectId": projID})
	callToolJSON(t, cs, "delete_project", map[string]any{"projectId": dupProj["id"]})

	// Checkpoints & Git status
	callToolJSON(t, cs, "set_session_title", map[string]any{"title": "Build hero"})
	cp := callToolJSON(t, cs, "save_checkpoint", map[string]any{"name": "v1"})
	cps := callToolJSONArray(t, cs, "list_checkpoints", nil)
	if len(cps) == 0 {
		t.Fatalf("expected checkpoints")
	}
	ab := callToolJSON(t, cs, "create_artboard", map[string]any{"name": "Temp"})
	abID := ab["id"].(string)
	callToolJSON(t, cs, "restore_checkpoint", map[string]any{"id": cp["id"]})
	if a.PublishedState().Nodes[abID] != nil {
		t.Fatalf("expected Temp artboard gone after restoring v1")
	}
	gs := callToolJSON(t, cs, "git_status", nil)
	if _, ok := gs["branch"]; !ok {
		t.Fatalf("unexpected git_status response: %v", gs)
	}

	// Comments (visible vs hidden from agent)
	ab2 := callToolJSON(t, cs, "create_artboard", map[string]any{"name": "Comments"})
	ab2ID := ab2["id"].(string)
	visible, err := a.AddComment(comments.AddCommentOptions{NodeID: ab2ID, Text: "Fix contrast"})
	if err != nil {
		t.Fatalf("AddComment: %v", err)
	}
	hidden := false
	if _, err := a.AddComment(comments.AddCommentOptions{NodeID: ab2ID, Text: "Secret", AgentsCanSee: &hidden}); err != nil {
		t.Fatalf("AddComment hidden: %v", err)
	}
	commentList := callToolJSONArray(t, cs, "get_comments", map[string]any{"nodeId": ab2ID})
	if len(commentList) != 1 || commentList[0]["id"] != visible.ID {
		t.Fatalf("unexpected comments: %v", commentList)
	}
	callToolJSON(t, cs, "reply_to_comment", map[string]any{"commentId": visible.ID, "text": "Fixed!"})

	// Selection & finish working
	setSel := callToolJSON(t, cs, "set_selection", map[string]any{"nodeIds": []string{ab2ID}, "zoom": false})
	if len(setSel["selected"].([]any)) != 1 {
		t.Fatalf("expected 1 selected node, got %v", setSel)
	}
	a.Presence.SetUISelection([]string{ab2ID})
	sel := callToolJSON(t, cs, "get_selection", nil)
	if len(sel["nodes"].([]any)) != 1 {
		t.Fatalf("expected 1 selected node in get_selection, got %v", sel)
	}
	callToolJSON(t, cs, "finish_working_on_nodes", map[string]any{"nodeIds": []string{ab2ID}})

	// Fonts & Assets (including 4KB base64 rejection)
	_ = callToolJSONArray(t, cs, "list_fonts", nil)
	bigB64 := base64.StdEncoding.EncodeToString(make([]byte, 5000))
	callToolErr(t, cs, "upload_asset", map[string]any{"fileName": "big.png", "dataBase64": bigB64}, "4096 byte MCP cap")

	// Tiny 1x1 PNG upload, list, remove
	tinyPNG := "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	up := callToolJSON(t, cs, "upload_asset", map[string]any{"fileName": "pixel.png", "dataBase64": tinyPNG})
	assetID := up["id"].(string)
	assetsList := callToolJSONArray(t, cs, "list_assets", nil)
	if len(assetsList) != 1 {
		t.Fatalf("expected 1 asset, got %d", len(assetsList))
	}
	callToolJSON(t, cs, "remove_asset", map[string]any{"assetId": assetID})

	// Multi-agent selective undo & redo (preserving user edit on color)
	box := callToolJSON(t, cs, "create_artboard", map[string]any{"name": "UndoBox", "width": 40})
	boxID := box["id"].(string)
	callToolJSON(t, cs, "update_styles", map[string]any{
		"updates": []map[string]any{{"nodeIds": []string{boxID}, "styles": map[string]any{"width": "80px", "color": "red"}}},
	})
	// Simulate UI user edit directly (non-MCP context)
	if _, err := a.UpdateNode(context.Background(), boxID, map[string]any{"styles": map[string]any{"color": "green"}}, "user", nil); err != nil {
		t.Fatalf("user edit: %v", err)
	}
	// Agent undo refuses by default if user step is latest? No, agent undo skips user step and undoes agent step keeping user's color!
	callToolJSON(t, cs, "undo", nil)
	docAfterUndo := a.PublishedState()
	if docAfterUndo.Nodes[boxID].Styles["width"] != "40px" {
		t.Fatalf("expected width reverted to 40px, got %q", docAfterUndo.Nodes[boxID].Styles["width"])
	}
	if docAfterUndo.Nodes[boxID].Styles["color"] != "green" {
		t.Fatalf("expected user's color=green preserved, got %q", docAfterUndo.Nodes[boxID].Styles["color"])
	}
	callToolJSON(t, cs, "redo", nil)
	if a.PublishedState().Nodes[boxID].Styles["width"] != "80px" {
		t.Fatalf("expected width redone to 80px")
	}
}

func TestStreamableHTTPPoolConcurrentAgentsAndRaceSafety(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()

	var mu sync.Mutex
	pool := make([]*sdkmcp.Server, 0, 4)
	getServer := func(_ *http.Request) *sdkmcp.Server {
		mu.Lock()
		defer mu.Unlock()
		return weftmcp.NewServer(a)
	}
	_ = pool

	handler := sdkmcp.NewStreamableHTTPHandler(getServer, &sdkmcp.StreamableHTTPOptions{
		JSONResponse: true,
	})
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent := a.Presence.AgentFromHeaders(presence.RequestHeaders{WeftClient: r.Header.Get("x-weft-client")}, "", "")
		store := &history.MCPStore{Agent: &history.AgentSession{ID: agent.ID, Name: agent.Name, Color: agent.Color}}
		r = r.WithContext(history.ContextWithMCP(r.Context(), store))
		handler.ServeHTTP(w, r)
	})

	ts := httptest.NewServer(wrapped)
	defer ts.Close()

	// Helper to invoke MCP tool over Streamable HTTP with agent header
	callHTTP := func(agentID string, tool string, args map[string]any) (map[string]any, error) {
		transport := &sdkmcp.StreamableClientTransport{
			Endpoint: ts.URL,
			HTTPClient: &http.Client{
				Transport: headerRoundTripper{
					base:  http.DefaultTransport,
					agent: agentID,
				},
			},
		}
		cli := sdkmcp.NewClient(&sdkmcp.Implementation{Name: agentID, Version: "1.0.0"}, nil)
		sess, err := cli.Connect(ctx, transport, nil)
		if err != nil {
			return nil, err
		}
		defer sess.Close()
		res, err := sess.CallTool(ctx, &sdkmcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil {
			return nil, err
		}
		if res.IsError {
			return nil, context.DeadlineExceeded
		}
		var out map[string]any
		_ = json.Unmarshal([]byte(res.Content[0].(*sdkmcp.TextContent).Text), &out)
		return out, nil
	}

	board, err := callHTTP("agent-0", "create_artboard", map[string]any{"name": "Pool"})
	if err != nil {
		t.Fatalf("create_artboard: %v", err)
	}
	boardID := board["id"].(string)

	// Trigger an error in one request and verify subsequent requests succeed
	if _, err := callHTTP("agent-0", "get_node_info", map[string]any{"nodeIds": []string{"missing"}}); err == nil {
		t.Fatalf("expected error on missing node")
	}

	// 24 concurrent edits across 2 distinct agents
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			agent := "agent-0"
			if idx%2 == 1 {
				agent = "agent-1"
			}
			_, err := callHTTP(agent, "rename_nodes", map[string]any{
				"updates": []map[string]any{{"nodeId": boardID, "name": "Agent " + jsonInt(idx)}},
			})
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent rename_nodes failed: %v", err)
	}

	entries := a.History.GetHistoryState().Timeline
	if len(entries) != 25 {
		t.Fatalf("expected 25 history entries (1 + 24), got %d", len(entries))
	}
}

type headerRoundTripper struct {
	base  http.RoundTripper
	agent string
}

func (h headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.Header.Set("x-weft-client", h.agent)
	return h.base.RoundTrip(clone)
}

func jsonInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
