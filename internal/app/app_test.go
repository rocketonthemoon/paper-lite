package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rocketonthemoon/weft/internal/components"
	"github.com/rocketonthemoon/weft/internal/designsystem"
	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/projects"
)

func newTestApp(t *testing.T, opts ...func(*Config)) *App {
	t.Helper()
	cfg := Config{
		VerifySnapshots:   true,
		DataDir:           t.TempDir(),
		PersistThrottleMs: -1, // immediate disk writes for deterministic tests
		TabMeasureMs:      80,
		AllowedHosts:      []string{"custom.local"},
	}
	for _, fn := range opts {
		fn(&cfg)
	}
	a, err := New(cfg)
	if err != nil {
		t.Fatalf("New app: %v", err)
	}
	ctx := context.Background()
	if err := a.Start(ctx); err != nil {
		t.Fatalf("Start app: %v", err)
	}
	t.Cleanup(func() {
		_ = a.Shutdown(context.Background())
	})
	return a
}

func TestAppLifecycleHostGuardAndSSEHub(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()

	if !a.HostAllowed("localhost:3000") || !a.HostAllowed("127.0.0.1:4123") || !a.HostAllowed("[::1]:8080") || !a.HostAllowed("custom.local") {
		t.Fatalf("expected default & custom allowed hosts to pass")
	}
	if a.HostAllowed("evil.com") || a.HostAllowed("") || a.HostAllowed("wails.localhost") {
		t.Fatalf("expected untrusted/empty/unconfigured-wails host rejected")
	}
	if ok, bad := a.OriginAllowed("http://localhost:5173"); !ok || bad {
		t.Fatalf("expected localhost origin allowed")
	}
	if ok, bad := a.OriginAllowed("http://evil.com"); ok || bad {
		t.Fatalf("expected evil.com origin rejected cleanly")
	}
	if ok, bad := a.OriginAllowed("wails://wails.localhost"); ok || bad {
		t.Fatalf("expected wails origin rejected unless explicitly configured")
	}
	if ok, bad := a.OriginAllowed("://not a url"); ok || !bad {
		t.Fatalf("expected malformed origin flagged badOrigin=true")
	}

	editor := a.SSE.AddClient(true)
	preview := a.SSE.AddClient(false)
	defer editor.Close()
	defer preview.Close()

	if a.SSE.ClientCount() != 2 || a.SSE.EditorCount() != 1 {
		t.Fatalf("unexpected SSE counts: clients=%d editors=%d", a.SSE.ClientCount(), a.SSE.EditorCount())
	}

	doc := a.StateSnapshot()
	a.SSE.BroadcastState("init", doc)

	msg := <-editor.Messages()
	if msg.Event != "state" {
		t.Fatalf("expected state event, got %s", msg.Event)
	}
	_ = <-preview.Messages()

	// Patch without changing RootCss or Components omits rootCss/components keys.
	a.SSE.BroadcastPatch("api", doc, []string{doc.RootID}, doc.Version)
	pMsg := <-editor.Messages()
	var patchPayload map[string]any
	if err := json.Unmarshal(pMsg.Data, &patchPayload); err != nil {
		t.Fatal(err)
	}
	if _, hasRC := patchPayload["rootCss"]; hasRC {
		t.Fatalf("unchanged rootCss should be omitted from patch")
	}
	if _, hasComp := patchPayload["components"]; hasComp {
		t.Fatalf("unchanged components should be omitted from patch")
	}
	_ = <-preview.Messages()

	// Editor-only event does NOT go to preview listener.
	a.SSE.SendEditorEvent("measure", map[string]any{"id": "m1"})
	select {
	case em := <-editor.Messages():
		if em.Event != "measure" {
			t.Fatalf("expected measure event, got %s", em.Event)
		}
	case <-time.After(time.Second):
		t.Fatalf("timeout waiting for editor measure event")
	}
	select {
	case pm := <-preview.Messages():
		t.Fatalf("preview client should not receive editor-only event, got %s", pm.Event)
	default:
	}

	_ = ctx
}

func TestWailsHostAndOriginAllowance(t *testing.T) {
	a := newTestApp(t, func(c *Config) {
		c.AllowedHosts = []string{"wails.localhost"}
	})
	if !a.HostAllowed("wails.localhost") || !a.HostAllowed("wails.localhost:34115") {
		t.Fatalf("expected wails.localhost host allowed when configured")
	}
	for _, origin := range []string{"wails://wails.localhost", "http://wails.localhost", "https://wails.localhost:34115"} {
		if ok, bad := a.OriginAllowed(origin); !ok || bad {
			t.Fatalf("expected %q origin allowed (ok=%v bad=%v)", origin, ok, bad)
		}
	}
}

func TestAppPagesNodesArtboardsAndWriteHTML(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()

	// Register icon + CSS class first.
	if _, err := a.UpdateRootCss(ctx, designsystem.UpdateRootCssOptions{
		Vars:  map[string]any{"--brand": "#1155ff"},
		Rules: []model.RawRuleInput{{Selector: ".btn", Styles: map[string]any{"padding": "8px 16px", "backgroundColor": "var(--brand)"}}},
	}, "mcp"); err != nil {
		t.Fatalf("UpdateRootCss: %v", err)
	}
	if _, err := a.RegisterIcons(ctx, designsystem.RegisterIconsOptions{
		Icons: []designsystem.IconInput{{
			Name: "star",
			SVG:  `<svg viewBox="0 0 24 24"><path d="M12 2L15 9H22L16 14L18 21L12 17L6 21L8 14L2 9H9Z"/></svg>`,
		}},
	}, "mcp"); err != nil {
		t.Fatalf("RegisterIcons: %v", err)
	}

	// Create second page and verify undo timeline grew, while SwitchPage doesn't push undo step.
	p1ID := a.PublishedState().RootID
	p2, err := a.CreatePage(ctx, "Settings", "api")
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}
	histBefore := a.History.GetHistoryState()
	if _, err := a.SwitchPage(ctx, p1ID, "api"); err != nil {
		t.Fatalf("SwitchPage: %v", err)
	}
	histAfter := a.History.GetHistoryState()
	if histAfter.Cursor != histBefore.Cursor {
		t.Fatalf("SwitchPage should not add history step")
	}
	if _, err := a.UpdatePage(ctx, p2.ID, strPtr("Preferences"), intPtr(0), "api"); err != nil {
		t.Fatalf("UpdatePage: %v", err)
	}
	if snap := a.PublishedState(); snap.Pages[0] != p2.ID || snap.Nodes[p2.ID].Name != "Preferences" {
		t.Fatalf("unexpected page order/name: %+v", snap.Pages)
	}

	// Create Artboard + write_html inside it with <icon> + class + bulk match.
	ab, err := a.CreateArtboard(ctx, CreateArtboardOpts{
		Name:   "Home",
		Width:  390,
		Height: 844,
	}, "mcp")
	if err != nil {
		t.Fatalf("CreateArtboard: %v", err)
	}
	res, err := a.WriteHTML(ctx, WriteHTMLOpts{
		ParentID: ab.ID,
		HTML:     `<section data-name="Hero"><button class="btn">Click</button><icon name="star" size="20" /></section>`,
	}, "mcp")
	if err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	if res.Layers != 4 || len(res.Created) != 1 {
		t.Fatalf("unexpected WriteHTML counts: %+v", res)
	}

	// UpdateNodesMatching updates .btn color.
	bulk, err := a.UpdateNodesMatching(ctx, UpdateNodesMatchingOpts{
		PageID:   p1ID,
		HasClass: ".btn",
		Styles:   map[string]any{"color": "#ffffff"},
	}, "mcp")
	if err != nil || bulk.Updated != 1 {
		t.Fatalf("UpdateNodesMatching failed: %+v err=%v", bulk, err)
	}

	// Outline shows the created hierarchy cleanly.
	outStr, err := a.Outline(ab.ID, 4, 400, 40)
	if err != nil || !strings.Contains(outStr, "Hero") || !strings.Contains(outStr, `<button>`) || !strings.Contains(outStr, `<svg>`) {
		t.Fatalf("unexpected Outline:\n%s\nerr=%v", outStr, err)
	}

	// UpdateNode ancestor cycle & void-tag errors return 400.
	heroID := res.Created[0].ID
	if _, err := a.UpdateNode(ctx, ab.ID, map[string]any{"parentId": heroID}, "api", nil); model.AsHttpError(err) == nil || model.AsHttpError(err).Status != 400 {
		t.Fatalf("expected 400 on moving node inside itself, got %v", err)
	}

	// Delete last page fails when only 1 page remains.
	if _, err := a.DeletePage(ctx, p2.ID, "api"); err != nil {
		t.Fatalf("DeletePage p2: %v", err)
	}
	if _, err := a.DeletePage(ctx, p1ID, "api"); model.AsHttpError(err) == nil || model.AsHttpError(err).Status != 400 {
		t.Fatalf("expected 400 deleting last remaining page, got %v", err)
	}
}

func TestAppLinkedArtboardsSyncAndDetach(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()

	abDesktop, err := a.CreateArtboard(ctx, CreateArtboardOpts{
		Name:   "Desktop",
		Width:  1280,
		Height: 800,
	}, "mcp")
	if err != nil {
		t.Fatal(err)
	}
	child, err := a.CreateNode(ctx, CreateNodeInput{
		ParentID: abDesktop.ID,
		Tag:      "div",
		Name:     "SharedCard",
	}, "mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	abMobile, err := a.CreateArtboard(ctx, CreateArtboardOpts{
		Name:     "Mobile",
		Width:    390,
		Height:   800,
		LinkedTo: abDesktop.ID,
	}, "mcp")
	if err != nil {
		t.Fatal(err)
	}

	// Adding child to mobile routes to canonical linked source and syncs both children lists.
	child2, err := a.CreateNode(ctx, CreateNodeInput{
		ParentID: abMobile.ID,
		Tag:      "p",
		Name:     "Copy",
		Text:     "Hello",
		HasText:  true,
	}, "mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	snap := a.PublishedState()
	if len(snap.Nodes[abDesktop.ID].Children) != 2 || len(snap.Nodes[abMobile.ID].Children) != 2 {
		t.Fatalf("linked siblings children out of sync: desktop=%v mobile=%v", snap.Nodes[abDesktop.ID].Children, snap.Nodes[abMobile.ID].Children)
	}

	// Deleting desktop artboard detaches safely without deleting shared children, and clears linkedGroupId when 1 remains.
	if _, err := a.DeleteNode(ctx, abDesktop.ID, "api"); err != nil {
		t.Fatalf("DeleteNode desktop: %v", err)
	}
	snap2 := a.PublishedState()
	if snap2.Nodes[abDesktop.ID] != nil {
		t.Fatalf("expected desktop removed")
	}
	if snap2.Nodes[child.ID] == nil || snap2.Nodes[child2.ID] == nil {
		t.Fatalf("shared children must survive detaching one linked sibling")
	}
	if snap2.Nodes[abMobile.ID].LinkedGroupID != "" || snap2.Nodes[child.ID].LinkedGroupID != "" {
		t.Fatalf("expected LinkedGroupID cleared when only one sibling remains")
	}

	// DuplicateNode on artboard produces independent non-overlapping copy.
	dup, err := a.DuplicateNode(ctx, abMobile.ID, "api")
	if err != nil || dup.Name != "Mobile copy" || len(dup.Children) != 2 {
		t.Fatalf("DuplicateNode failed: %+v err=%v", dup, err)
	}
}

func TestAppComponentsTabMeasureAndExplainAudit(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()

	// Create project explicitly so DropPlaceholders behavior on real project is also covered.
	if _, err := a.CreateProject(ctx, "Design System", projects.CreateProjectOpts{}); err != nil {
		t.Fatal(err)
	}

	ab, err := a.CreateArtboard(ctx, CreateArtboardOpts{Name: "Board", Width: 400, Height: 400}, "mcp")
	if err != nil {
		t.Fatal(err)
	}
	outer, err := a.CreateNode(ctx, CreateNodeInput{ParentID: ab.ID, Tag: "div", Name: "Outer"}, "mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	inner, err := a.CreateNode(ctx, CreateNodeInput{ParentID: outer.ID, Tag: "p", Name: "TooWide", Text: "Wide", HasText: true}, "mcp", nil)
	if err != nil {
		t.Fatal(err)
	}

	// ExplainAudit attributes outer overflow to inner cause and updates summary.overflows & ok.
	report := map[string]any{
		"ok":           false,
		"artboardId":   ab.ID,
		"brokenImages": []any{},
		"overflows": []any{
			map[string]any{"nodeId": outer.ID, "type": "horizontal-overflow"},
			map[string]any{"nodeId": inner.ID, "type": "horizontal-overflow"},
		},
		"missingFonts":  []any{},
		"missingGlyphs": []any{},
		"tapTargets":    []any{},
		"lowContrast":   []any{},
		"overlaps":      []any{map[string]any{"a": outer.ID, "b": inner.ID, "parentId": ab.ID}},
		"stacking":      []any{},
		"summary": map[string]any{
			"brokenImages":  0,
			"overflows":     2,
			"missingFonts":  0,
			"missingGlyphs": 0,
			"tapTargets":    0,
			"lowContrast":   0,
		},
	}
	explained := a.ExplainAudit(report)
	sum := explained["summary"].(map[string]any)
	if intFromAny(sum["overflows"]) != 1 {
		t.Fatalf("expected causedBy suppression to leave 1 root overflow, got %v", sum["overflows"])
	}
	ovPairs := explained["overlaps"].([]map[string]any)
	if ovPairs[0]["aName"] != "Outer" || ovPairs[0]["bName"] != "TooWide" || ovPairs[0]["parentName"] != "Board" {
		t.Fatalf("expected pair endpoint names populated, got %+v", ovPairs[0])
	}

	// Component create + instantiate + update via App lock wrapper.
	cr, err := a.CreateComponent(ctx, components.CreateOptions{
		Name: "Card",
		HTML: `<div data-name="Card"><p data-slot="title" data-name="Title">Default</p></div>`,
	}, "mcp")
	if err != nil || cr.ID != "Card" {
		t.Fatalf("CreateComponent: %+v err=%v", cr, err)
	}
	inst, err := a.InstantiateComponent(ctx, components.InstantiateOptions{
		Component: "Card",
		ParentID:  ab.ID,
		Overrides: components.Overrides{"title": "Custom"},
	}, "mcp")
	if err != nil || inst.ID == "" {
		t.Fatalf("InstantiateComponent: %+v err=%v", inst, err)
	}

	// Tab measurement coordinator: answers on matching version, times out gracefully otherwise.
	editor := a.SSE.AddClient(true)
	defer editor.Close()

	go func() {
		for msg := range editor.Messages() {
			if msg.Event == "measure" {
				var req struct {
					ID      string `json:"id"`
					Version int    `json:"version"`
				}
				_ = json.Unmarshal(msg.Data, &req)
				a.AnswerTabMeasure(req.ID, req.Version, map[string]any{"box": map[string]any{"width": 100}})
				return
			}
		}
	}()

	measured := a.MeasureInTab(ctx, ab.ID, []string{outer.ID}, []string{"width"})
	if measured == nil || measured["box"] == nil {
		t.Fatalf("expected MeasureInTab result from editor tab, got %v", measured)
	}
}

func TestAppConcurrencyRace(t *testing.T) {
	a := newTestApp(t, func(c *Config) {
		c.PersistThrottleMs = 15 // exercise background flush timer concurrently
	})
	ctx := context.Background()

	editor := a.SSE.AddClient(true)
	defer editor.Close()

	// Drain SSE channel in background.
	doneDrain := make(chan struct{})
	go func() {
		defer close(doneDrain)
		for range editor.Messages() {
		}
	}()

	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			mcpCtx := history.ContextWithMCP(ctx, &history.MCPStore{
				Agent: &history.AgentSession{ID: fmt.Sprintf("agent-%d", idx), Name: "Claude", Color: "#0f766e"},
				Tool:  "create_node",
			})
			for j := 0; j < 10; j++ {
				n, err := a.CreateNode(mcpCtx, CreateNodeInput{
					Tag:  "div",
					Name: fmt.Sprintf("Box-%d-%d", idx, j),
				}, "mcp", nil)
				if err != nil {
					continue
				}
				_, _ = a.UpdateNode(mcpCtx, n.ID, map[string]any{"styles": map[string]any{"padding": "8px"}}, "mcp", nil)
				a.Presence.Touch(mcpCtx, []string{n.ID}, "update_node", n.Name)
				_ = a.Presence.Payload()
				_, _ = a.Outline("", 3, 200, 20)
				_ = a.Projects.ProjectList()
				a.Presence.FinishWorking(mcpCtx, []string{n.ID})
			}
		}(i)
	}
	wg.Wait()
	editor.Close()
	<-doneDrain
}

func TestSSEHubCloseSendRace(t *testing.T) {
	hub := NewSSEHub(nil)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				hub.SendEvent("ping", map[string]any{"seq": j})
			}
		}()
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				c := hub.AddClient(j%2 == 0)
				done := make(chan struct{})
				go func() {
					defer close(done)
					for range c.Messages() {
					}
				}()
				c.Close()
				<-done
			}
		}()
	}
	wg.Wait()
	hub.CloseAll()
}

func strPtr(s string) *string { return &s }
func intPtr(i int) *int       { return &i }
