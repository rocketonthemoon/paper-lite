package history

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/rocketonthemoon/weft/internal/checkpoint"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

type testHarness struct {
	t        *testing.T
	dir      string
	doc      *types.Doc
	mgr      *Manager
	repos    map[string]*checkpoint.Repo
	reposMu  sync.Mutex
	sessions map[string][]types.ActivitySession
	sessMu   sync.Mutex
	events   []string
	evMu     sync.Mutex
	persists int
	cursors  map[string][]string
}

func newTestHarness(t *testing.T) *testHarness {
	t.Helper()
	dir := t.TempDir()
	doc := model.EmptyProject("proj0001", "Test Project")
	h := &testHarness{
		t:        t,
		dir:      dir,
		doc:      &doc,
		repos:    map[string]*checkpoint.Repo{},
		sessions: map[string][]types.ActivitySession{},
		cursors:  map[string][]string{},
	}

	h.mgr = NewManager(Deps{
		GetState: func() *types.Doc { return h.doc },
		GetWorkspaceProjects: func() []types.ProjectMeta {
			return []types.ProjectMeta{{
				ID:          h.doc.ID,
				Name:        h.doc.Name,
				AccentColor: "#9ad6a4",
			}}
		},
		ProjectColors: []string{"#9ad6a4", "#7aa7ff"},
		IsPage: func(id string) bool {
			return slices.Contains(h.doc.Pages, id)
		},
		SafePageOf: func(id string) string {
			if len(h.doc.Pages) > 0 {
				return h.doc.Pages[0]
			}
			return ""
		},
		DeleteAgentCursor: func(agentID string) bool {
			h.evMu.Lock()
			defer h.evMu.Unlock()
			_, ok := h.cursors[agentID]
			delete(h.cursors, agentID)
			return ok
		},
		EmitPresence: func(includeNodes bool) {
			h.recordEvent("presence")
		},
		TouchPresence: func(ids []string, verb, label string) {
			h.evMu.Lock()
			h.cursors[verb] = slices.Clone(ids)
			h.evMu.Unlock()
		},
		RepoOf: h.repoOf,
		HistoryLogFile: func(id string) string {
			return filepath.Join(dir, id+".history.jsonl")
		},
		LegacyCheckpointFile: func(id string) string {
			return filepath.Join(dir, id+".checkpoints.json")
		},
		PersistThrottleMs: 0,
		SessionsOf: func(id string) ([]types.ActivitySession, error) {
			if h.doc != nil && h.doc.ID == id {
				return h.mgr.GetProjectSessions(), nil
			}
			h.sessMu.Lock()
			defer h.sessMu.Unlock()
			return slices.Clone(h.sessions[id]), nil
		},
		SortedSessionsOf: func(id string) ([]types.ActivitySession, error) {
			if h.doc != nil && h.doc.ID == id {
				return h.mgr.GetProjectSessions(), nil
			}
			h.sessMu.Lock()
			defer h.sessMu.Unlock()
			return slices.Clone(h.sessions[id]), nil
		},
		StoredSessions: func(id string) ([]types.ActivitySession, error) {
			h.sessMu.Lock()
			defer h.sessMu.Unlock()
			return slices.Clone(h.sessions[id]), nil
		},
		SaveSessions: func(id string, list []types.ActivitySession) {
			h.sessMu.Lock()
			h.sessions[id] = slices.Clone(list)
			h.sessMu.Unlock()
		},
		ScheduleLogAppend: func(id string, entry map[string]any) {
			b, _ := json.Marshal(entry)
			p := filepath.Join(dir, id+".history.jsonl")
			f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err == nil {
				_, _ = f.WriteString(string(b) + "\n")
				_ = f.Close()
			}
		},
		QueueDisk: func(job func() error) error { return job() },
		WriteAtomic: func(file string, data []byte) error {
			return os.WriteFile(file, data, 0o644)
		},
		FlushWrites: func() error { return nil },
		LayerCountOf: func(d *types.Doc) int {
			if d == nil {
				return 0
			}
			c := len(d.Nodes) - len(d.Pages)
			if c < 0 {
				return 0
			}
			return c
		},
		Persist: func(touchUpdatedAt bool) {
			h.evMu.Lock()
			h.persists++
			h.evMu.Unlock()
		},
		BroadcastPatch: func(source string, ids []string, baseVersion int) {
			h.recordEvent("patch:" + source)
		},
		SendEvent: func(event string, data any) {
			h.recordEvent(event)
		},
	})
	initCp := h.mgr.MakeCheckpointEntry("Project created", true, "init", h.doc, nil)
	ch := h.mgr.CommitCheckpoint(h.doc.ID, &initCp, h.doc)
	<-ch
	load := h.mgr.PrepareProjectHistory(h.doc.ID, h.doc)
	load()
	t.Cleanup(func() {
		h.mgr.Close()
	})
	return h
}

func (h *testHarness) repoOf(id string) *checkpoint.Repo {
	h.reposMu.Lock()
	defer h.reposMu.Unlock()
	if r := h.repos[id]; r != nil {
		return r
	}
	r := checkpoint.NewRepo(filepath.Join(h.dir, id+".git"), filepath.Join(h.dir, id+".remote.json"))
	h.repos[id] = r
	return r
}

func (h *testHarness) recordEvent(ev string) {
	h.evMu.Lock()
	h.events = append(h.events, ev)
	h.evMu.Unlock()
}

func docSignature(t *testing.T, d *types.Doc) string {
	t.Helper()
	b, err := json.Marshal(struct {
		Pages   []string                `json:"pages"`
		Nodes   map[string]*types.Layer `json:"nodes"`
		RootCss types.RootCss           `json:"rootCss"`
	}{
		Pages:   d.Pages,
		Nodes:   d.Nodes,
		RootCss: d.RootCss,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func addLayer(m *Manager, doc *types.Doc, id, parentID, tag, name, text string, styles types.StyleMap) {
	m.TouchNode(parentID)
	m.TouchNode(id)
	p := doc.Nodes[parentID]
	p.Children = append(p.Children, id)
	pid := parentID
	if styles == nil {
		styles = types.StyleMap{}
	}
	doc.Nodes[id] = &types.Layer{
		ID:       id,
		Tag:      tag,
		Name:     name,
		ParentID: &pid,
		Children: []string{},
		Styles:   styles,
		Attrs:    types.StyleMap{},
		Text:     text,
		Classes:  []string{},
	}
}

func TestHistoryJumpUndoRedoAndErrorRollback(t *testing.T) {
	h := newTestHarness(t)
	ctx := context.Background()
	page1 := h.doc.RootID

	snapshots := []string{docSignature(t, h.doc)}
	step := func(meta *EditMeta, fn func(*types.Doc) error) {
		t.Helper()
		if err := h.mgr.Mutate(ctx, "you", fn, meta); err != nil {
			t.Fatalf("Mutate failed: %v", err)
		}
		snapshots = append(snapshots, docSignature(t, h.doc))
	}

	step(&EditMeta{Tool: "Add", NodeIDs: []string{"board"}}, func(d *types.Doc) error {
		addLayer(h.mgr, d, "board", page1, "div", "Board", "", nil)
		return nil
	})
	step(&EditMeta{Tool: "Add", NodeIDs: []string{"card"}}, func(d *types.Doc) error {
		addLayer(h.mgr, d, "card", "board", "div", "Card", "", types.StyleMap{"padding": "8px"})
		return nil
	})
	step(&EditMeta{Tool: "Add", NodeIDs: []string{"label"}}, func(d *types.Doc) error {
		addLayer(h.mgr, d, "label", "card", "p", "Label", "Hi", nil)
		return nil
	})
	step(&EditMeta{Tool: "Update", NodeIDs: []string{"label"}}, func(d *types.Doc) error {
		h.mgr.TouchNode("label")
		d.Nodes["label"].Text = "Hello"
		d.Nodes["label"].Styles["color"] = "#333"
		return nil
	})
	step(&EditMeta{Tool: "RootCss"}, func(d *types.Doc) error {
		h.mgr.TouchRootCss()
		d.RootCss.Vars["--accent"] = "#f60"
		d.RootCss.Rules = append(d.RootCss.Rules, types.RootCssRule{Selector: ".pill", Styles: map[string]string{"borderRadius": "999px"}})
		return nil
	})
	step(&EditMeta{Tool: "BatchStyle", NodeIDs: []string{"card"}}, func(d *types.Doc) error {
		h.mgr.TouchNode("card")
		d.Nodes["card"].Classes = append(d.Nodes["card"].Classes, "pill")
		d.Nodes["card"].Name = "Pill card"
		return nil
	})
	step(&EditMeta{Tool: "Delete", NodeIDs: []string{"card"}}, func(d *types.Doc) error {
		h.mgr.TouchNode("board")
		h.mgr.TouchNode("card")
		h.mgr.TouchNode("label")
		d.Nodes["board"].Children = []string{}
		delete(d.Nodes, "card")
		delete(d.Nodes, "label")
		return nil
	})

	payload := h.mgr.HistoryPayload()
	if len(payload.Entries) != len(snapshots)-1 {
		t.Fatalf("entries len = %d, want %d", len(payload.Entries), len(snapshots)-1)
	}

	// Out-of-order jumps in both directions.
	order := []int{-1, 5, 2, len(payload.Entries) - 1, 0, 4, 3, -1, len(payload.Entries) - 1}
	for _, idx := range order {
		if _, err := h.mgr.JumpHistory("you", idx); err != nil {
			t.Fatalf("JumpHistory(%d): %v", idx, err)
		}
		if got := docSignature(t, h.doc); got != snapshots[idx+1] {
			t.Fatalf("snapshot mismatch at cursor %d:\ngot:  %s\nwant: %s", idx, got, snapshots[idx+1])
		}
	}

	// Invalid jump returns 400.
	if _, err := h.mgr.JumpHistory("you", -2); statusOf(err) != 400 {
		t.Fatalf("JumpHistory(-2) status = %d, want 400", statusOf(err))
	}
	if _, err := h.mgr.JumpHistory("you", len(payload.Entries)); statusOf(err) != 400 {
		t.Fatalf("JumpHistory(len) status = %d, want 400", statusOf(err))
	}

	// Single-step undo all the way to -1, then redo all the way forward.
	for i := len(payload.Entries) - 1; i >= 0; i-- {
		if !h.mgr.StepHistory("you", "undo") {
			t.Fatalf("StepHistory undo failed at %d", i)
		}
		if got := docSignature(t, h.doc); got != snapshots[i] {
			t.Fatalf("undo mismatch at step %d", i)
		}
	}
	if h.mgr.StepHistory("you", "undo") {
		t.Fatal("expected StepHistory undo at -1 to return false")
	}
	for i := 1; i < len(snapshots); i++ {
		if !h.mgr.StepHistory("you", "redo") {
			t.Fatalf("StepHistory redo failed at %d", i)
		}
		if got := docSignature(t, h.doc); got != snapshots[i] {
			t.Fatalf("redo mismatch at step %d", i)
		}
	}

	// Rejected edit leaves document and history untouched.
	beforeErr := docSignature(t, h.doc)
	beforeLen := len(h.mgr.HistoryPayload().Entries)
	err := h.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		h.mgr.TouchNode("board")
		d.Nodes["board"].Name = "Should rollback"
		return model.NewHttpError(400, "bad parent")
	}, nil)
	if statusOf(err) != 400 {
		t.Fatalf("expected 400 error, got %v", err)
	}
	if docSignature(t, h.doc) != beforeErr {
		t.Fatal("document changed after failed Mutate")
	}
	if len(h.mgr.HistoryPayload().Entries) != beforeLen {
		t.Fatal("history length changed after failed Mutate")
	}
}

func TestBatchNestedAndRollback(t *testing.T) {
	h := newTestHarness(t)
	ctx := context.Background()
	page1 := h.doc.RootID

	err := h.mgr.Batch(ctx, "you", func() error {
		if err := h.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
			addLayer(h.mgr, d, "a", page1, "div", "A", "", nil)
			return nil
		}, nil); err != nil {
			return err
		}
		return h.mgr.Batch(ctx, "you", func() error {
			return h.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
				addLayer(h.mgr, d, "b", page1, "div", "B", "", nil)
				return nil
			}, nil)
		}, nil)
	}, &EditMeta{Tool: "BatchBuild", Label: "Build pair"})
	if err != nil {
		t.Fatalf("Batch failed: %v", err)
	}
	if len(h.mgr.HistoryPayload().Entries) != 1 {
		t.Fatalf("expected 1 batched history entry, got %d", len(h.mgr.HistoryPayload().Entries))
	}
	if h.doc.Nodes["a"] == nil || h.doc.Nodes["b"] == nil {
		t.Fatal("expected both batched nodes to exist")
	}

	// Failed batch rolls back all nested mutations.
	err = h.mgr.Batch(ctx, "you", func() error {
		_ = h.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
			addLayer(h.mgr, d, "c", page1, "div", "C", "", nil)
			return nil
		}, nil)
		return model.NewHttpError(422, "abort batch")
	}, nil)
	if statusOf(err) != 422 {
		t.Fatalf("expected 422 error, got %v", err)
	}
	if h.doc.Nodes["c"] != nil {
		t.Fatal("failed batch did not rollback node c")
	}
	if len(h.mgr.HistoryPayload().Entries) != 1 {
		t.Fatalf("history len changed after failed batch: %d", len(h.mgr.HistoryPayload().Entries))
	}
}

func TestAgentSelectiveUndoRedoAndLastRun(t *testing.T) {
	h := newTestHarness(t)
	page1 := h.doc.RootID
	mcpA := ContextWithMCP(context.Background(), &MCPStore{
		Agent: &AgentSession{ID: "agent-a", Name: "Claude"},
		Tool:  "create_node",
	})
	mcpB := ContextWithMCP(context.Background(), &MCPStore{
		Agent: &AgentSession{ID: "agent-b", Name: "Codex"},
		Tool:  "update_node",
	})

	// Agent A creates hero with red background and text "Hello"
	if err := h.mgr.Mutate(mcpA, "mcp", func(d *types.Doc) error {
		addLayer(h.mgr, d, "hero", page1, "div", "Hero", "Hello", types.StyleMap{"backgroundColor": "red"})
		return nil
	}, &EditMeta{Tool: "create_node", NodeIDs: []string{"hero"}}); err != nil {
		t.Fatal(err)
	}
	// User later edits hero's text, while background stays "red".
	if err := h.mgr.Mutate(context.Background(), "you", func(d *types.Doc) error {
		h.mgr.TouchNode("hero")
		d.Nodes["hero"].Text = "Edited by user"
		return nil
	}, &EditMeta{Tool: "Edit text", NodeIDs: []string{"hero"}}); err != nil {
		t.Fatal(err)
	}
	// Agent A changes background from red -> blue.
	if err := h.mgr.Mutate(mcpA, "mcp", func(d *types.Doc) error {
		h.mgr.TouchNode("hero")
		d.Nodes["hero"].Styles["backgroundColor"] = "blue"
		return nil
	}, &EditMeta{Tool: "update_styles", NodeIDs: []string{"hero"}}); err != nil {
		t.Fatal(err)
	}
	// User adds a padding style on the same layer afterward.
	if err := h.mgr.Mutate(context.Background(), "you", func(d *types.Doc) error {
		h.mgr.TouchNode("hero")
		d.Nodes["hero"].Styles["padding"] = "16px"
		return nil
	}, &EditMeta{Tool: "Edit padding", NodeIDs: []string{"hero"}}); err != nil {
		t.Fatal(err)
	}

	// Agent A attempts undo WITHOUT includeUserEdits -> selectively reverts backgroundColor -> "red" while keeping user's padding and text.
	res, err := h.mgr.AgentHistoryStep(mcpA, "undo", false, false)
	if err != nil {
		t.Fatalf("AgentHistoryStep undo: %v", err)
	}
	if res.Undone == nil || !*res.Undone || res.Mode != "selective" {
		t.Fatalf("unexpected undo result: %+v", res)
	}
	if h.doc.Nodes["hero"].Styles["backgroundColor"] != "red" {
		t.Fatalf("backgroundColor = %q, want red", h.doc.Nodes["hero"].Styles["backgroundColor"])
	}
	if h.doc.Nodes["hero"].Styles["padding"] != "16px" {
		t.Fatalf("user padding lost: %v", h.doc.Nodes["hero"].Styles)
	}
	if h.doc.Nodes["hero"].Text != "Edited by user" {
		t.Fatalf("user text lost: %q", h.doc.Nodes["hero"].Text)
	}

	// Agent A selectively redoes -> backgroundColor becomes "blue" again, user's padding kept.
	redoRes, err := h.mgr.AgentHistoryStep(mcpA, "redo", false, false)
	if err != nil {
		t.Fatalf("AgentHistoryStep redo: %v", err)
	}
	if redoRes.Redone == nil || !*redoRes.Redone || redoRes.Mode != "selective" {
		t.Fatalf("unexpected redo result: %+v", redoRes)
	}
	if h.doc.Nodes["hero"].Styles["backgroundColor"] != "blue" {
		t.Fatalf("backgroundColor after redo = %q, want blue", h.doc.Nodes["hero"].Styles["backgroundColor"])
	}

	// Agent B edits a field that Agent A didn't touch yet, then Agent A touches and Agent B overwrites it -> 409 if everything overwritten.
	if err := h.mgr.Mutate(mcpA, "mcp", func(d *types.Doc) error {
		h.mgr.TouchNode("hero")
		d.Nodes["hero"].Styles["margin"] = "4px"
		return nil
	}, &EditMeta{Tool: "update_styles", NodeIDs: []string{"hero"}}); err != nil {
		t.Fatal(err)
	}
	if err := h.mgr.Mutate(mcpB, "mcp", func(d *types.Doc) error {
		h.mgr.TouchNode("hero")
		d.Nodes["hero"].Styles["margin"] = "12px"
		return nil
	}, &EditMeta{Tool: "update_styles", NodeIDs: []string{"hero"}}); err != nil {
		t.Fatal(err)
	}
	_, err = h.mgr.AgentHistoryStep(mcpA, "undo", false, false)
	if statusOf(err) != 409 {
		t.Fatalf("expected 409 conflict when Agent B overwrote margin, got %v", err)
	}

	// With includeOtherAgentsEdits=true, top belongs to Agent B so Agent A steps history back 1.
	resTop, err := h.mgr.AgentHistoryStep(mcpA, "undo", false, true)
	if err != nil {
		t.Fatalf("includeOtherAgentsEdits undo failed: %v", err)
	}
	if resTop.Mode != "history" || h.doc.Nodes["hero"].Styles["margin"] != "4px" {
		t.Fatalf("expected history mode undo of agent-b edit, got %+v margin=%q", resTop, h.doc.Nodes["hero"].Styles["margin"])
	}

	// UndoLastAgentRun only rolls back contiguous top MCP steps by same agent.
	if err := h.mgr.Mutate(mcpA, "mcp", func(d *types.Doc) error {
		addLayer(h.mgr, d, "btn", "hero", "button", "CTA", "Go", nil)
		return nil
	}, &EditMeta{Tool: "create_node", NodeIDs: []string{"btn"}}); err != nil {
		t.Fatal(err)
	}
	lastRun := h.mgr.UndoLastAgentRun("api")
	if !lastRun.OK || lastRun.Undone < 2 {
		t.Fatalf("expected UndoLastAgentRun to undo >=2 contiguous steps, got %+v", lastRun)
	}
	if h.doc.Nodes["btn"] != nil {
		t.Fatal("expected btn removed by UndoLastAgentRun")
	}
}

func TestCheckpointsLegacyMigrationAndRestoreForMCP(t *testing.T) {
	h := newTestHarness(t)
	ctx := context.Background()
	page1 := h.doc.RootID

	if err := h.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		addLayer(h.mgr, d, "card", page1, "div", "Card", "v1", types.StyleMap{"color": "#111"})
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	cp1 := h.mgr.CreateCheckpoint("With card", false, "manual")
	h.mgr.WaitForPendingCommits()

	// Edit afterward with another agent and a user edit
	mcpB := ContextWithMCP(ctx, &MCPStore{Agent: &AgentSession{ID: "b", Name: "Beta"}})
	if err := h.mgr.Mutate(mcpB, "mcp", func(d *types.Doc) error {
		h.mgr.TouchNode("card")
		d.Nodes["card"].Text = "v2-beta"
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Agent A tries RestoreCheckpointForMCP -> blocked by 409 because Beta edited later.
	mcpA := ContextWithMCP(ctx, &MCPStore{Agent: &AgentSession{ID: "a", Name: "Alpha"}})
	_, err := h.mgr.RestoreCheckpointForMCP(mcpA, cp1.ID, false)
	if statusOf(err) != 409 {
		t.Fatalf("expected 409 without force, got %v", err)
	}
	// With force=true -> restores cleanly as one undoable step.
	ref, err := h.mgr.RestoreCheckpointForMCP(mcpA, cp1.ID, true)
	if err != nil {
		t.Fatalf("RestoreCheckpointForMCP(force=true): %v", err)
	}
	if ref.ID != cp1.ID || h.doc.Nodes["card"].Text != "v1" {
		t.Fatalf("restore failed: ref=%+v text=%q", ref, h.doc.Nodes["card"].Text)
	}

	// Test PublicCheckpoints filtering
	all := h.mgr.PublicCheckpoints(CheckpointFilter{Limit: 10})
	if len(all) != 3 || all[1].ID != cp1.ID || all[0].Kind != "agent-start" || all[2].Kind != "init" {
		t.Fatalf("expected newest-first [agent-start, cp1, init], got %+v", all)
	}
	manuals := h.mgr.PublicCheckpoints(CheckpointFilter{Kind: "manual"})
	if len(manuals) != 1 || manuals[0].ID != cp1.ID {
		t.Fatalf("Kind filter failed: %+v", manuals)
	}

	// Test legacy <id>.checkpoints.json migration
	migID := "migr0001"
	migDoc := model.EmptyProject(migID, "Mig")
	pid := migDoc.RootID
	migDoc.Nodes[pid].Children = append(migDoc.Nodes[pid].Children, "old1")
	migDoc.Nodes["old1"] = &types.Layer{
		ID:       "old1",
		Tag:      "p",
		Name:     "Old Layer",
		ParentID: &pid,
		Children: []string{},
		Styles:   types.StyleMap{},
		Text:     "Legacy text",
		Classes:  []string{},
	}
	legacyBytes, _ := json.Marshal([]map[string]any{
		{
			"id":         "leg00001",
			"name":       "Legacy Snap",
			"auto":       false,
			"kind":       "manual",
			"at":         "2026-01-02T00:00:00.000Z",
			"historyId":  nil,
			"layerCount": 1,
			"snapshot":   migDoc,
		},
	})
	legFile := filepath.Join(h.dir, migID+".checkpoints.json")
	if err := os.WriteFile(legFile, legacyBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	h.doc = &migDoc
	h.mgr.PrepareProjectHistory(migID, h.doc)()
	if _, err := os.Stat(legFile + ".migrated"); err != nil {
		t.Fatalf("expected .migrated file, got %v", err)
	}
	if _, err := os.Stat(legFile); !os.IsNotExist(err) {
		t.Fatalf("expected original legacy file removed")
	}
	cps := h.mgr.PublicCheckpoints(CheckpointFilter{})
	if len(cps) != 1 || cps[0].ID != "leg00001" || cps[0].Commit == nil {
		t.Fatalf("unexpected migrated checkpoints: %+v", cps)
	}
}

func TestSearchHistoryFiltersAndErrors(t *testing.T) {
	h := newTestHarness(t)
	ctx := context.Background()
	page1 := h.doc.RootID

	if err := h.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		addLayer(h.mgr, d, "a", page1, "div", "Layer A", "", nil)
		return nil
	}, &EditMeta{NodeIDs: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Millisecond)
	mid := nowISO()
	time.Sleep(15 * time.Millisecond)

	mcpCtx := ContextWithMCP(ctx, &MCPStore{Agent: &AgentSession{ID: "ag1", Name: "Agent1"}, Tool: "create_node"})
	if err := h.mgr.Mutate(mcpCtx, "mcp", func(d *types.Doc) error {
		addLayer(h.mgr, d, "b", page1, "div", "Layer B", "", nil)
		return nil
	}, &EditMeta{NodeIDs: []string{"b"}}); err != nil {
		t.Fatal(err)
	}
	if err := h.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		h.mgr.TouchNode("a")
		d.Nodes["a"].Name = "Layer A2"
		return nil
	}, &EditMeta{NodeIDs: []string{"a"}}); err != nil {
		t.Fatal(err)
	}

	res, err := h.mgr.SearchHistory(SearchHistoryOpts{NodeID: "a"})
	if err != nil {
		t.Fatalf("SearchHistory: %v", err)
	}
	if res.Count != 2 || !res.Entries[0].InUndoHistory || res.Entries[0].At < res.Entries[1].At {
		t.Fatalf("unexpected nodeId search result: %+v", res)
	}
	resAfter, err := h.mgr.SearchHistory(SearchHistoryOpts{After: mid, Source: "mcp"})
	if err != nil || resAfter.Count != 1 || resAfter.Entries[0].AgentID != "ag1" {
		t.Fatalf("unexpected after+source search result: err=%v res=%+v", err, resAfter)
	}
	resLim, err := h.mgr.SearchHistory(SearchHistoryOpts{Limit: 1})
	if err != nil || resLim.Count != 1 {
		t.Fatalf("unexpected limit search result: err=%v res=%+v", err, resLim)
	}
	if _, err := h.mgr.SearchHistory(SearchHistoryOpts{After: "not-a-date"}); statusOf(err) != 400 {
		t.Fatalf("expected 400 for invalid date, got %v", err)
	}
	if _, err := h.mgr.SearchHistory(SearchHistoryOpts{Source: "bad"}); statusOf(err) != 400 {
		t.Fatalf("expected 400 for invalid source, got %v", err)
	}
}

func TestActivitySessionTitleAndRevert(t *testing.T) {
	h := newTestHarness(t)
	page1 := h.doc.RootID
	mcpCtx := ContextWithMCP(context.Background(), &MCPStore{
		Agent: &AgentSession{ID: "ag1", Name: "Designer"},
		Tool:  "create_node",
	})

	// SetSessionTitle before any edit -> pending, then applied on first MCP write.
	pendingRes, err := h.mgr.SetSessionTitle(mcpCtx, "Build Header")
	if err != nil || !pendingRes.Pending || pendingRes.Title != "Build Header" {
		t.Fatalf("unexpected pending SetSessionTitle: err=%v res=%+v", err, pendingRes)
	}
	if err := h.mgr.Mutate(mcpCtx, "mcp", func(d *types.Doc) error {
		addLayer(h.mgr, d, "hdr", page1, "header", "Header", "", types.StyleMap{"height": "64px"})
		return nil
	}, &EditMeta{NodeIDs: []string{"hdr"}}); err != nil {
		t.Fatal(err)
	}
	sessions := h.mgr.AllActivitySessions()
	if len(sessions) != 1 || sessions[0].Title == nil || *sessions[0].Title != "Build Header" {
		t.Fatalf("expected titled session, got %+v", sessions)
	}
	sid := sessions[0].ID

	// Update title on live session.
	updRes, err := h.mgr.SetSessionTitle(mcpCtx, "Hero Header")
	if err != nil || updRes.Pending || updRes.SessionID != sid {
		t.Fatalf("unexpected active SetSessionTitle: err=%v res=%+v", err, updRes)
	}

	// User adds a sibling afterward so session revert uses selective revert and preserves user edit.
	if err := h.mgr.Mutate(context.Background(), "you", func(d *types.Doc) error {
		addLayer(h.mgr, d, "ftr", page1, "footer", "Footer", "", nil)
		return nil
	}, &EditMeta{NodeIDs: []string{"ftr"}}); err != nil {
		t.Fatal(err)
	}

	rev, err := h.mgr.RevertActivitySession(context.Background(), sid, "own", false, "ui")
	if err != nil {
		t.Fatalf("RevertActivitySession: %v", err)
	}
	if !rev.OK || rev.Mode != "own" {
		t.Fatalf("unexpected revert result: %+v", rev)
	}
	if h.doc.Nodes["hdr"] != nil {
		t.Fatal("expected hdr reverted")
	}
	if h.doc.Nodes["ftr"] == nil {
		t.Fatal("expected user's ftr kept")
	}
	sessionsAfter := h.mgr.GetProjectSessions()
	if !sessionsAfter[0].Reverted || sessionsAfter[0].Live {
		t.Fatalf("expected session marked reverted and not live: %+v", sessionsAfter[0])
	}
}

func TestManagerGitRemoteSync(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary not installed")
	}
	tok := "mgr-secret-tok"; token := tok
	tmp := t.TempDir()
	remoteBare := filepath.Join(tmp, "origin.git")
	if out, err := exec.Command("git", "init", "--bare", "-q", "-b", "main", remoteBare).CombinedOutput(); err != nil {
		t.Fatalf("git init remote: %v\n%s", err, out)
	}
	_ = exec.Command("git", "--git-dir", remoteBare, "config", "http.receivepack", "true").Run()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pass, ok := r.BasicAuth()
		if !ok || pass != token {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		(&cgi.Handler{
			Path: gitBin,
			Args: []string{"http-backend"},
			Env: []string{
				"GIT_PROJECT_ROOT=" + tmp,
				"GIT_HTTP_EXPORT_ALL=1",
				"REMOTE_USER=git",
				"REMOTE_ADDR=127.0.0.1",
			},
		}).ServeHTTP(w, r)
	}))
	defer srv.Close()

	h := newTestHarness(t)
	ctx := context.Background()
	remoteURL := srv.URL + "/origin.git"

	st, err := h.mgr.GitStatus()
	if err != nil || st.Remote.Connected || st.Branch != "main" || st.Checkpoints != 1 {
		t.Fatalf("unexpected initial GitStatus: err=%v st=%+v", err, st)
	}
	conn, err := h.mgr.GitConnect(checkpoint.SetRemoteParams{URL: &remoteURL, Token: &tok})
	if err != nil || !conn.Connected || !conn.HasToken {
		t.Fatalf("GitConnect failed: err=%v conn=%+v", err, conn)
	}
	if _, err := h.mgr.GitPush(ctx); err != nil {
		t.Fatalf("GitPush failed: %v", err)
	}
	// Disconnect cleans remote.
	disc, err := h.mgr.GitDisconnect()
	if err != nil || disc.Connected {
		t.Fatalf("GitDisconnect failed: err=%v disc=%+v", err, disc)
	}
	// Reconnect and pull from a second harness/repo
	h2 := newTestHarness(t)
	if _, err := h2.mgr.GitConnect(checkpoint.SetRemoteParams{URL: &remoteURL, Token: &tok}); err != nil {
		t.Fatal(err)
	}
	pulled, err := h2.mgr.GitPull(ctx)
	if err != nil {
		t.Fatalf("GitPull failed: %v", err)
	}
	if !pulled.Pulled || pulled.Mode != "merged" || len(pulled.Added) == 0 {
		t.Fatalf("unexpected GitPull response: %+v", pulled)
	}
}

func TestManagerConcurrencyRace(t *testing.T) {
	h := newTestHarness(t)
	ctx := context.Background()
	page1 := h.doc.RootID

	// Exercise concurrent SendActivity, PublicCheckpoints, HistoryPayload, AllActivitySessions, and background CommitCheckpoint.
	h.mgr.CreateCheckpoint("Concurrent CP", false, "manual")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			h.mgr.SendActivity(i%2 == 0)
			_ = h.mgr.PublicCheckpoints(CheckpointFilter{Limit: 5})
			_ = h.mgr.HistoryPayload()
			_ = h.mgr.AllActivitySessions()
		}(i)
	}
	wg.Wait()

	// Serialized document mutation as App will serialize document mutations
	if err := h.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		addLayer(h.mgr, d, "race1", page1, "div", "Race", "", nil)
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(h.doc.Nodes["race1"].Name, "Race") {
		t.Fatal("missing node race1")
	}
	h.mgr.WaitForPendingCommits()
}


func TestAgentSelectiveUndoRedoRestoredNode(t *testing.T) {
	h := newTestHarness(t)
	ctx := context.Background()
	page1 := h.doc.RootID
	mcpA := ContextWithMCP(context.Background(), &MCPStore{Agent: &AgentSession{ID: "agentA", Name: "Agent"}, Tool: "write_html"})

	// Setup: artboard ab with children x and u
	if err := h.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		addLayer(h.mgr, d, "ab", page1, "div", "Artboard", "", nil)
		addLayer(h.mgr, d, "x", "ab", "p", "Target", "old", nil)
		addLayer(h.mgr, d, "u", "ab", "p", "Sibling", "sib", nil)
		return nil
	}, nil); err != nil {
		t.Fatal(err)
	}

	// Agent A replaces x with r
	if err := h.mgr.Mutate(mcpA, "mcp", func(d *types.Doc) error {
		h.mgr.TouchNode("x")
		h.mgr.TouchNode("ab")
		delete(d.Nodes, "x")
		p := d.Nodes["ab"]
		p.Children = slices.DeleteFunc(p.Children, func(id string) bool { return id == "x" })
		addLayer(h.mgr, d, "r", "ab", "section", "r", "", nil)
		return nil
	}, &EditMeta{Tool: "write_html", Target: "r"}); err != nil {
		t.Fatal(err)
	}

	// User edits u so Agent A step is no longer at the top of the timeline
	if err := h.mgr.Mutate(ctx, "you", func(d *types.Doc) error {
		h.mgr.TouchNode("u")
		d.Nodes["u"].Styles["color"] = "green"
		return nil
	}, &EditMeta{Tool: "Edit styles", Target: "Sibling"}); err != nil {
		t.Fatal(err)
	}

	// Agent A selective undo restores x and removes r
	undoRes, err := h.mgr.AgentHistoryStep(mcpA, "undo", false, false)
	if err != nil || undoRes.Mode != "selective" {
		t.Fatalf("expected selective undo, got res=%+v err=%v", undoRes, err)
	}
	if h.doc.Nodes["x"] == nil || h.doc.Nodes["r"] != nil {
		t.Fatalf("expected x restored and r removed after undo, nodes[x]=%v nodes[r]=%v", h.doc.Nodes["x"], h.doc.Nodes["r"])
	}
	if !slices.Contains(h.doc.Nodes["ab"].Children, "x") {
		t.Fatalf("expected ab.Children to contain x after undo: %v", h.doc.Nodes["ab"].Children)
	}

	// Agent A selective redo removes x cleanly and restores r without orphaning x
	redoRes, err := h.mgr.AgentHistoryStep(mcpA, "redo", false, false)
	if err != nil || redoRes.Mode != "selective" {
		t.Fatalf("expected selective redo, got res=%+v err=%v", redoRes, err)
	}
	if h.doc.Nodes["x"] != nil || h.doc.Nodes["r"] == nil {
		t.Fatalf("expected x deleted and r restored after redo, nodes[x]=%v nodes[r]=%v", h.doc.Nodes["x"], h.doc.Nodes["r"])
	}
	if slices.Contains(h.doc.Nodes["ab"].Children, "x") || !slices.Contains(h.doc.Nodes["ab"].Children, "r") {
		t.Fatalf("unexpected ab.Children after redo: %v", h.doc.Nodes["ab"].Children)
	}
}

func statusOf(err error) int {
	if err == nil { return 0 }
	return model.AsHttpError(err).Status
}

// Git endpoints with no project open answer with an error instead of dereferencing a nil document.
func TestGitEndpointsWithoutOpenProject(t *testing.T) {
	m := NewManager(Deps{
		GetState: func() *types.Doc { return nil },
		RepoOf:   func(string) *checkpoint.Repo { return nil },
	})
	defer m.Close()
	if _, err := m.GitStatus(); err == nil {
		t.Error("GitStatus: want error with no project open")
	}
	if _, err := m.GitConnect(checkpoint.SetRemoteParams{}); err == nil {
		t.Error("GitConnect: want error with no project open")
	}
	if _, err := m.GitDisconnect(); err == nil {
		t.Error("GitDisconnect: want error with no project open")
	}
	if _, err := m.GitPush(context.Background()); err == nil {
		t.Error("GitPush: want error with no project open")
	}
	if _, err := m.GitPull(context.Background()); err == nil {
		t.Error("GitPull: want error with no project open")
	}
}
