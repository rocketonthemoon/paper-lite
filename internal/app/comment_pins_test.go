package app

import (
	"context"
	"errors"
	"testing"

	"github.com/rocketonthemoon/weft/internal/comments"
)

// Threads pinned to layers an agent rebuilds or deletes stay on the canvas, and undo/redo moves them back.
func TestCommentsFollowLayersAgentsRebuildOrDelete(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()

	ab, err := a.CreateArtboard(ctx, CreateArtboardOpts{Name: "Home", Width: 390, Height: 844}, "mcp")
	if err != nil {
		t.Fatalf("CreateArtboard: %v", err)
	}
	res, err := a.WriteHTML(ctx, WriteHTMLOpts{
		ParentID: ab.ID,
		HTML:     `<section data-name="Hero"><h1 data-name="Title">Hi</h1><button data-name="CTA">Go</button></section>`,
	}, "mcp")
	if err != nil {
		t.Fatalf("WriteHTML: %v", err)
	}
	hero := res.Created[0].ID
	snap := a.PublishedState()
	title, cta := snap.Nodes[hero].Children[0], snap.Nodes[hero].Children[1]

	onHero, err := a.AddComment(comments.AddCommentOptions{NodeID: hero, Text: "tighten spacing"})
	if err != nil {
		t.Fatalf("AddComment: %v", err)
	}
	onTitle, _ := a.AddComment(comments.AddCommentOptions{NodeID: title, Text: "bigger title"})
	onCTA, _ := a.AddComment(comments.AddCommentOptions{NodeID: cta, Text: "make it blue"})

	pinOf := func(id string) (string, *int) {
		t.Helper()
		for _, c := range a.ListComments(comments.ListOptions{}) {
			if c.ID == id {
				return c.NodeID, c.DeletedInStep
			}
		}
		t.Fatalf("comment %s gone", id)
		return "", nil
	}
	exists := func(id string) bool { return a.PublishedState().Nodes[id] != nil }

	// The agent rebuilds the hero: every thread moves to the new layers instead of showing "Layer deleted".
	rebuilt, err := a.WriteHTML(ctx, WriteHTMLOpts{
		TargetNodeID: hero, Mode: "replace",
		HTML: `<section data-name="Hero"><h1 data-name="Title">Hello</h1><p data-name="Sub">x</p></section>`,
	}, "mcp")
	if err != nil {
		t.Fatalf("WriteHTML replace: %v", err)
	}
	newHero := rebuilt.Created[0].ID
	newTitle := a.PublishedState().Nodes[newHero].Children[0]
	for _, want := range []struct{ id, node string }{{onHero.ID, newHero}, {onTitle.ID, newTitle}, {onCTA.ID, newHero}} {
		if got, del := pinOf(want.id); got != want.node || del != nil {
			t.Fatalf("after replace: thread %s on %s (deleted %v), want %s", want.id, got, del, want.node)
		}
	}

	// Undo brings back the user's layers and the threads with them; redo moves them forward again.
	if !a.StepHistory(ctx, "api", "undo") {
		t.Fatal("undo failed")
	}
	for _, want := range []struct{ id, node string }{{onHero.ID, hero}, {onTitle.ID, title}, {onCTA.ID, cta}} {
		if got, del := pinOf(want.id); got != want.node || del != nil || !exists(got) {
			t.Fatalf("after undo: thread %s on %s (deleted %v), want %s", want.id, got, del, want.node)
		}
	}
	if !a.StepHistory(ctx, "api", "redo") {
		t.Fatal("redo failed")
	}
	if got, del := pinOf(onTitle.ID); got != newTitle || del != nil {
		t.Fatalf("after redo: title thread on %s (deleted %v), want %s", got, del, newTitle)
	}

	// The agent deletes a commented layer: its thread moves to the parent; undo puts it back.
	if _, err := a.DeleteNodes(ctx, []string{newTitle}, "mcp"); err != nil {
		t.Fatalf("DeleteNodes: %v", err)
	}
	if got, del := pinOf(onTitle.ID); got != newHero || del != nil {
		t.Fatalf("after agent delete: title thread on %s (deleted %v), want parent %s", got, del, newHero)
	}
	a.StepHistory(ctx, "api", "undo")
	if got, _ := pinOf(onTitle.ID); got != newTitle {
		t.Fatalf("after undoing delete: title thread on %s, want %s", got, newTitle)
	}

	// A failed agent batch leaves the threads where they were.
	a.docMu.Lock()
	err = a.runBatchLocked(ctx, "mcp", func() error {
		if _, err := a.deleteNodeLocked(ctx, newTitle, "mcp"); err != nil {
			return err
		}
		return errors.New("boom")
	}, nil)
	a.docMu.Unlock()
	if err == nil {
		t.Fatal("expected the batch to fail")
	}
	if got, _ := pinOf(onTitle.ID); got != newTitle || !exists(newTitle) {
		t.Fatalf("after failed batch: title thread on %s, want %s", got, newTitle)
	}

	// The user deleting a layer themselves still leaves the thread marked as on a deleted layer.
	if _, err := a.DeleteNode(ctx, newTitle, "api"); err != nil {
		t.Fatalf("DeleteNode: %v", err)
	}
	if got, del := pinOf(onTitle.ID); got != newTitle || del == nil {
		t.Fatalf("after user delete: title thread on %s (deleted %v), want orphaned on %s", got, del, newTitle)
	}
}
