package presence

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/types"
)

func makeTestDoc(ids ...string) *types.Doc {
	nodes := make(map[string]*types.Layer, len(ids)+1)
	nodes["page1"] = &types.Layer{ID: "page1", Tag: "div", Name: "Page 1"}
	for _, id := range ids {
		nodes[id] = &types.Layer{ID: id, Tag: "div", Name: id}
	}
	return &types.Doc{
		ID:    "proj1",
		Pages: []string{"page1"},
		Nodes: nodes,
	}
}

type recordedEvent struct {
	name string
	data any
}

func TestAgentFromHeadersIdentityAndCollisions(t *testing.T) {
	mgr := New(Deps{})

	// First Claude Code session -> "Claude" and first color.
	s1 := mgr.AgentFromHeaders(RequestHeaders{
		UserAgent:    "claude-code/1.2",
		MCPSessionID: "sess-1",
	}, "claude_code", "")
	if s1.Name != "Claude" {
		t.Fatalf("expected Claude, got %q", s1.Name)
	}
	if s1.Color != AgentColors[0] {
		t.Fatalf("expected color %s, got %s", AgentColors[0], s1.Color)
	}

	// Second concurrent Claude session -> "Claude 2" and second color.
	s2 := mgr.AgentFromHeaders(RequestHeaders{
		UserAgent:    "claude-code/1.2",
		MCPSessionID: "sess-2",
	}, "claude-desktop", "")
	if s2.Name != "Claude 2" {
		t.Fatalf("expected Claude 2, got %q", s2.Name)
	}
	if s2.Color != AgentColors[1] {
		t.Fatalf("expected color %s, got %s", AgentColors[1], s2.Color)
	}

	// Reusing sess-1 returns the exact same ID, name, color.
	s1Again := mgr.AgentFromHeaders(RequestHeaders{
		MCPSessionID: "sess-1",
	}, "", "")
	if s1Again.ID != s1.ID || s1Again.Name != "Claude" || s1Again.Color != AgentColors[0] {
		t.Fatalf("expected same session for sess-1, got %+v vs %+v", s1Again, s1)
	}

	// Explicit client name upgrade when previously inferred from UA.
	s3 := mgr.AgentFromHeaders(RequestHeaders{
		UserAgent:    "Antigravity/1.0",
		MCPSessionID: "sess-3",
	}, "", "")
	if s3.Name != "Antigravity" {
		t.Fatalf("expected Antigravity from UA, got %q", s3.Name)
	}
	s3Upgraded := mgr.AgentFromHeaders(RequestHeaders{
		MCPSessionID: "sess-3",
	}, "Cursor", "")
	if s3Upgraded.Name != "Cursor" {
		t.Fatalf("expected Cursor after upgrade, got %q", s3Upgraded.Name)
	}

	// Non-generic UA remembers initClientName even when explicit name omitted later.
	_ = mgr.AgentFromHeaders(RequestHeaders{
		UserAgent:    "CustomMCPClient/2.0",
		MCPSessionID: "sess-4",
	}, "Windsurf", "")
	s5 := mgr.AgentFromHeaders(RequestHeaders{
		UserAgent:    "CustomMCPClient/2.0",
		MCPSessionID: "sess-5",
	}, "", "")
	if s5.Name != "Windsurf 2" {
		t.Fatalf("expected cached UA client name Windsurf 2, got %q", s5.Name)
	}

	// Generic UA does NOT cache client name across sessions.
	_ = mgr.AgentFromHeaders(RequestHeaders{
		UserAgent:    "node-fetch/3.0",
		MCPSessionID: "sess-6",
	}, "Gemini", "")
	s7 := mgr.AgentFromHeaders(RequestHeaders{
		UserAgent:    "node-fetch/3.0",
		MCPSessionID: "sess-7",
	}, "", "")
	if s7.Name != "Agent" {
		t.Fatalf("expected Agent for uncached generic UA, got %q", s7.Name)
	}
}

func TestTouchLookFinishWorkingAndMultiAgentIsolation(t *testing.T) {
	doc := makeTestDoc("ab1", "n1", "n2")
	var mu sync.Mutex
	var events []recordedEvent
	clearedLive := 0

	mgr := New(Deps{
		GetState:    func() *types.Doc { return doc },
		IsPage:      func(id string) bool { return id == "page1" },
		ProjectList: func() any { return []string{"proj1"} },
		ClearLiveMCPSessions: func() {
			mu.Lock()
			clearedLive++
			mu.Unlock()
		},
		SendEvent: func(event string, data any) {
			mu.Lock()
			events = append(events, recordedEvent{name: event, data: data})
			mu.Unlock()
		},
	})

	sessA := mgr.AgentFromHeaders(RequestHeaders{MCPSessionID: "a"}, "Claude", "")
	sessB := mgr.AgentFromHeaders(RequestHeaders{MCPSessionID: "b"}, "Cursor", "")

	ctxA := history.ContextWithMCP(context.Background(), &history.MCPStore{
		Agent:  &history.AgentSession{ID: sessA.ID, Name: sessA.Name, Color: sessA.Color},
		Tool:   "write_html",
		Detail: "Hero",
	})
	ctxB := history.ContextWithMCP(context.Background(), &history.MCPStore{
		Agent:  &history.AgentSession{ID: sessB.ID, Name: sessB.Name, Color: sessB.Color},
		Tool:   "update_styles",
		Detail: "Card",
	})

	// Pre-layer activity ignores finish_working_on_nodes & set_selection.
	mgr.NoteMCPActivity(ctxA, "finish_working_on_nodes", "")
	mgr.NoteMCPActivity(ctxA, "set_selection", "")
	if len(mgr.Payload().Active) != 0 {
		t.Fatalf("expected 0 active agents for ignored tools")
	}

	// NoteMCPActivity records plan mode activity.
	mgr.NoteMCPActivity(ctxA, "get_guide", "")
	p0 := mgr.Payload()
	if len(p0.Active) != 1 || p0.Active[0].Mode != ModePlan || p0.Active[0].Phase != "Reading guide" {
		t.Fatalf("unexpected pre-layer activity: %+v", p0.Active)
	}

	// Agent A touches page1 (ignored) and n1.
	mgr.Touch(ctxA, []string{"page1", "n1"}, "", "")
	p1 := mgr.Payload()
	if len(p1.Nodes) != 1 || p1.Nodes[0].ID != "n1" {
		t.Fatalf("expected only n1 outlined (not page1), got %+v", p1.Nodes)
	}
	if len(p1.Agents) != 1 || p1.Agents[0].Mode != "edit" {
		t.Fatalf("expected 1 edit cursor, got %+v", p1.Agents)
	}

	// Agent B looks at ab1 (cursor in look mode, does NOT outline ab1), then touches n2.
	mgr.Look(ctxB, []string{"ab1"}, "get_screenshot", "ab1")
	p2 := mgr.Payload()
	if len(p2.Nodes) != 1 {
		t.Fatalf("look should not add outline, got %d outlines", len(p2.Nodes))
	}
	foundLook := false
	for _, c := range p2.Agents {
		if c.ID == sessB.ID && c.Mode == "look" {
			foundLook = true
		}
	}
	if !foundLook {
		t.Fatalf("expected look cursor for agent B, got %+v", p2.Agents)
	}

	mgr.Touch(ctxB, []string{"n2"}, "", "")
	if mgr.PresenceCount() != 2 {
		t.Fatalf("expected 2 outlines, got %d", mgr.PresenceCount())
	}

	// Agent A finishes working: only A's outline/cursor/active are removed; B stays.
	mgr.FinishWorking(ctxA, nil)
	if clearedLive != 0 {
		t.Fatalf("should not clear live MCP sessions while B is still working")
	}
	p3 := mgr.Payload()
	if len(p3.Nodes) != 1 || p3.Nodes[0].ID != "n2" {
		t.Fatalf("expected n2 to remain outlined for B, got %+v", p3.Nodes)
	}
	if len(p3.Active) != 1 || p3.Active[0].ID != sessB.ID {
		t.Fatalf("expected only B active, got %+v", p3.Active)
	}

	// Deleting node from doc drops stale outline automatically.
	mgr.Touch(ctxA, []string{"n1"}, "", "")
	delete(doc.Nodes, "n1")
	if got := mgr.PresenceList(); len(got) != 1 || got[0].ID != "n2" {
		t.Fatalf("expected deleted n1 pruned from presenceList, got %+v", got)
	}

	// Finishing B empties all outlines -> ClearLiveMCPSessions + projects event fired.
	mgr.FinishWorking(ctxB, []string{"n2"})
	if clearedLive != 1 {
		t.Fatalf("expected ClearLiveMCPSessions called once, got %d", clearedLive)
	}
	mu.Lock()
	defer mu.Unlock()
	sawProjects := false
	for _, ev := range events {
		if ev.name == "projects" {
			sawProjects = true
		}
	}
	if !sawProjects {
		t.Fatalf("expected projects SSE event when presence transitions non-empty -> empty")
	}
}

func TestSweepExpiredAndUISelection(t *testing.T) {
	doc := makeTestDoc("n1", "n2")
	var mu sync.Mutex
	var events []recordedEvent

	mgr := New(Deps{
		GetState:    func() *types.Doc { return doc },
		ProjectList: func() any { return []string{"p"} },
		SendEvent: func(event string, data any) {
			mu.Lock()
			events = append(events, recordedEvent{name: event, data: data})
			mu.Unlock()
		},
	})

	mgr.SetUISelection([]string{"n1", "n2"})
	sel := mgr.GetUISelection()
	if len(sel.IDs) != 2 || sel.At == 0 {
		t.Fatalf("unexpected UI selection: %+v", sel)
	}
	// Returned slice must be a defensive copy.
	sel.IDs[0] = "mutated"
	if mgr.GetUISelection().IDs[0] != "n1" {
		t.Fatalf("GetUISelection did not clone IDs")
	}

	// Manually inject expired outline/cursor/activity to test sweepExpired deterministically.
	oldAt := time.Now().Add(-2 * PresenceTTL).UnixMilli()
	mgr.mu.Lock()
	mgr.presence["n1"] = Outline{Label: "Claude", Color: AgentColors[0], At: oldAt}
	mgr.agentCursors["a1"] = Cursor{ID: "a1", NodeIDs: []string{"n1"}, At: oldAt}
	mgr.activeAgents["a1"] = AgentActivity{ID: "a1", At: oldAt}
	mgr.mu.Unlock()

	mgr.sweepExpired()
	p := mgr.Payload()
	if len(p.Nodes) != 0 || len(p.Agents) != 0 || len(p.Active) != 0 {
		t.Fatalf("expected all expired entries swept, got %+v", p)
	}
	mu.Lock()
	hasPresence, hasProjects := false, false
	for _, ev := range events {
		if ev.name == "presence" {
			hasPresence = true
		}
		if ev.name == "projects" {
			hasProjects = true
		}
	}
	mu.Unlock()
	if !hasPresence || !hasProjects {
		t.Fatalf("expected both presence and projects events on empty sweep, got presence=%v projects=%v", hasPresence, hasProjects)
	}

	// ClearOnProjectSwitch retains activeAgents only when hasMCPContext=true.
	mgr.mu.Lock()
	mgr.presence["n1"] = Outline{Label: "A", At: time.Now().UnixMilli()}
	mgr.activeAgents["a1"] = AgentActivity{ID: "a1", At: time.Now().UnixMilli()}
	mgr.mu.Unlock()

	mgr.ClearOnProjectSwitch(true)
	if len(mgr.Payload().Nodes) != 0 || len(mgr.Payload().Active) != 1 || len(mgr.GetUISelection().IDs) != 0 {
		t.Fatalf("unexpected state after ClearOnProjectSwitch(true): %+v sel=%+v", mgr.Payload(), mgr.GetUISelection())
	}
	mgr.ClearOnProjectSwitch(false)
	if len(mgr.Payload().Active) != 0 {
		t.Fatalf("expected activeAgents cleared when hasMCPContext=false")
	}
}

func TestManagerLifecycleAndConcurrencyRace(t *testing.T) {
	doc := makeTestDoc("n1", "n2", "n3")
	mgr := New(Deps{
		GetState:  func() *types.Doc { return doc },
		SendEvent: func(string, any) {},
	})
	mgr.Start()
	defer mgr.Close()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			sess := mgr.AgentFromHeaders(RequestHeaders{
				MCPSessionID: fmt.Sprintf("sess-%d", idx),
			}, "Claude", "")
			ctx := history.ContextWithMCP(context.Background(), &history.MCPStore{
				Agent:  &history.AgentSession{ID: sess.ID, Name: sess.Name, Color: sess.Color},
				Tool:   "update_styles",
				Detail: "Box",
			})
			for j := 0; j < 20; j++ {
				mgr.NoteMCPActivity(ctx, "write_html", "Section")
				mgr.Touch(ctx, []string{"n1", "n2"}, "", "")
				mgr.Look(ctx, []string{"n3"}, "", "")
				_ = mgr.Payload()
				mgr.SetUISelection([]string{"n1"})
				_ = mgr.GetUISelection()
				mgr.FinishWorking(ctx, nil)
			}
		}(i)
	}
	wg.Wait()
	_ = mgr.SnapshotSessions()
}

func TestStartSectionPlaceholderPerAgent(t *testing.T) {
	doc := makeTestDoc("ab1", "ab2")
	var mu sync.Mutex
	var last Payload
	mgr := New(Deps{
		GetState: func() *types.Doc { return doc },
		IsPage:   func(id string) bool { return id == "page1" },
		SendEvent: func(event string, data any) {
			if event == "presence" {
				mu.Lock()
				last = data.(Payload)
				mu.Unlock()
			}
		},
	})
	sessA := mgr.AgentFromHeaders(RequestHeaders{MCPSessionID: "a"}, "Claude", "")
	sessB := mgr.AgentFromHeaders(RequestHeaders{MCPSessionID: "b"}, "Cursor", "")
	ctxA := history.ContextWithMCP(context.Background(), &history.MCPStore{Agent: &history.AgentSession{ID: sessA.ID, Name: sessA.Name, Color: sessA.Color}})
	ctxB := history.ContextWithMCP(context.Background(), &history.MCPStore{Agent: &history.AgentSession{ID: sessB.ID, Name: sessB.Name, Color: sessB.Color}})
	pending := func() []PendingSection {
		mu.Lock()
		defer mu.Unlock()
		return last.Pending
	}

	// Each agent has at most one placeholder: the section it is about to write.
	mgr.StartSection(ctxA, "ab1", nil, "Nav", 80)
	mgr.StartSection(ctxA, "ab1", nil, "Hero", 560)
	idx := 0
	mgr.StartSection(ctxB, "ab2", &idx, "Header", 120)
	got := pending()
	if len(got) != 2 {
		t.Fatalf("want one placeholder per agent, got %+v", got)
	}
	byAgent := map[string]PendingSection{}
	for _, p := range got {
		byAgent[p.ID] = p
	}
	if a := byAgent[sessA.ID]; a.Label != "Hero" || a.ParentID != "ab1" || a.Height != 560 || a.Index != nil || a.Color != sessA.Color || a.Agent != "Claude" {
		t.Fatalf("agent A placeholder = %+v", a)
	}
	if b := byAgent[sessB.ID]; b.Label != "Header" || b.Index == nil || *b.Index != 0 {
		t.Fatalf("agent B placeholder = %+v", b)
	}
	// The chip reads "Starting Hero" while the agent composes it.
	if act := mgr.Payload().Active; len(act) == 0 {
		t.Fatalf("start_section should record activity")
	} else {
		for _, a := range act {
			if a.ID == sessA.ID && a.Phase != "Starting Hero" {
				t.Fatalf("phase = %q", a.Phase)
			}
		}
	}

	// Writing clears only that agent's placeholder.
	mgr.ClearPending(ctxA)
	if got := pending(); len(got) != 1 || got[0].ID != sessB.ID {
		t.Fatalf("after A wrote: %+v", got)
	}
	// finish_working_on_nodes clears it too.
	mgr.FinishWorking(ctxB, nil)
	if got := pending(); len(got) != 0 {
		t.Fatalf("after B finished: %+v", got)
	}

	// A placeholder whose parent is deleted, or that outlives PendingTTL, goes away.
	mgr.StartSection(ctxA, "ab1", nil, "Footer", 96)
	delete(doc.Nodes, "ab1")
	if got := mgr.Payload().Pending; len(got) != 0 {
		t.Fatalf("placeholder under a deleted parent: %+v", got)
	}
	mgr.StartSection(ctxB, "ab2", nil, "Body", 300)
	mgr.mu.Lock()
	p := mgr.pending[sessB.ID]
	p.At -= PendingTTL.Milliseconds() + 1
	mgr.pending[sessB.ID] = p
	mgr.mu.Unlock()
	mgr.sweepExpired()
	if got := pending(); len(got) != 0 {
		t.Fatalf("expired placeholder still listed: %+v", got)
	}
}
