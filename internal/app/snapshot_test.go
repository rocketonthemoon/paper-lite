package app

import (
	"context"
	"testing"

	"github.com/rocketonthemoon/weft/internal/types"
)

// An edit publishes a snapshot that shares every untouched layer with the previous one and carries a fresh
// copy of the edited layer; earlier snapshots are never modified.
func TestEditPublishesIncrementalSnapshot(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	ab, err := a.CreateArtboard(ctx, CreateArtboardOpts{Name: "A", Width: 400, Height: 400}, "api")
	if err != nil {
		t.Fatal(err)
	}
	box, err := a.CreateNode(ctx, CreateNodeInput{ParentID: ab.ID, Tag: "div", Name: "Box"}, "api", nil)
	if err != nil {
		t.Fatal(err)
	}
	before := a.PublishedState()
	if _, err := a.UpdateNode(ctx, box.ID, map[string]any{"styles": map[string]any{"width": "123px"}}, "api", nil); err != nil {
		t.Fatal(err)
	}
	after := a.PublishedState()
	if after == before {
		t.Fatal("no new snapshot was published")
	}
	if after.Nodes[ab.ID] != before.Nodes[ab.ID] {
		t.Error("an untouched layer was re-cloned")
	}
	if after.Nodes[box.ID] == before.Nodes[box.ID] {
		t.Error("the edited layer is shared with the previous snapshot")
	}
	if got := after.Nodes[box.ID].Styles["width"]; got != "123px" {
		t.Errorf("published width = %q, want 123px", got)
	}
	if got := before.Nodes[box.ID].Styles["width"]; got == "123px" {
		t.Error("the previous snapshot was modified")
	}
	a.docMu.Lock()
	live := a.state.Nodes[box.ID]
	a.docMu.Unlock()
	if live == after.Nodes[box.ID] {
		t.Error("the snapshot shares the live layer")
	}
}

// A change that bypasses the history tracker is caught by VerifySnapshots rather than published stale.
func TestVerifySnapshotsCatchesUntrackedChange(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	ab, err := a.CreateArtboard(ctx, CreateArtboardOpts{Name: "A", Width: 400, Height: 400}, "api")
	if err != nil {
		t.Fatal(err)
	}
	a.docMu.Lock()
	defer a.docMu.Unlock()
	a.state.Nodes[ab.ID].Name = "changed behind history's back"
	defer func() {
		if recover() == nil {
			t.Fatal("VerifySnapshots did not catch the untracked change")
		}
	}()
	a.publishPatchLocked(&types.Patch{}) // a step that names no layers
}
