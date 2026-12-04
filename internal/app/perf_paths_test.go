package app

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rocketonthemoon/weft/internal/comments"
)

// The ZIP export and project previews don't wait for the document lock, so a long export no longer stalls
// edits (and an edit doesn't stall the export).
func TestExportAndPreviewDontNeedDocLock(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	if _, err := a.CreateArtboard(ctx, CreateArtboardOpts{Name: "A", Width: 300, Height: 300}, "api"); err != nil {
		t.Fatal(err)
	}
	id := a.PublishedState().ID

	a.docMu.Lock()
	done := make(chan error, 2)
	go func() { _, err := a.ExportProjectZIP(ctx, "", "both"); done <- err }()
	go func() { _, err := a.ProjectPreview(id); done <- err }()
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			a.docMu.Unlock()
			t.Fatal("export / preview waited for docMu")
		}
	}
	a.docMu.Unlock()

	// And under the race detector, alongside edits.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 20 {
			_, _ = a.CreateArtboard(ctx, CreateArtboardOpts{Name: "B", Width: 100 + i, Height: 100}, "api")
		}
	}()
	go func() {
		defer wg.Done()
		for range 5 {
			if _, err := a.ExportProjectZIP(ctx, id, "html"); err != nil {
				t.Error(err)
			}
			_, _ = a.ProjectPreview(id)
		}
	}()
	wg.Wait()
}

// Deleting a page walks its subtree without recursion and still labels the comments of every removed layer.
func TestDeletePageDeepTreeKeepsCommentContext(t *testing.T) {
	a := newTestApp(t)
	ctx := context.Background()
	page, err := a.CreatePage(ctx, "Doomed", "api")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SwitchPage(ctx, page.ID, "api"); err != nil {
		t.Fatal(err)
	}
	ab, err := a.CreateArtboard(ctx, CreateArtboardOpts{Name: "Deep", Width: 300, Height: 300}, "api")
	if err != nil {
		t.Fatal(err)
	}
	parent := ab.ID
	for range 200 {
		n, err := a.CreateNode(ctx, CreateNodeInput{ParentID: parent, Tag: "div", Name: "Leaf"}, "api", nil)
		if err != nil {
			t.Fatal(err)
		}
		parent = n.ID
	}
	c, err := a.AddComment(comments.AddCommentOptions{NodeID: parent, Text: "deepest"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.DeletePage(ctx, page.ID, "api"); err != nil {
		t.Fatal(err)
	}
	st := a.PublishedState()
	if st.Nodes[parent] != nil || st.Nodes[ab.ID] != nil {
		t.Fatal("the page's layers survived")
	}
	for _, got := range st.Comments {
		if got.ID == c.ID {
			if got.LayerName != "Leaf" || got.PageID != page.ID {
				t.Fatalf("comment context = %q / %q, want Leaf / %s", got.LayerName, got.PageID, page.ID)
			}
			return
		}
	}
	t.Fatal("comment vanished")
}

// A persist that leaves the project index unchanged doesn't rewrite workspace.json.
func TestUnchangedWorkspaceIsNotRewritten(t *testing.T) {
	a := newTestApp(t)
	if err := a.Projects.FlushWrites(); err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(a.cfg.DataDir, "workspace.json")
	a.docMu.Lock()
	a.Projects.Persist(false)
	a.docMu.Unlock()
	if err := a.Projects.FlushWrites(); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(ws)
	if err != nil {
		t.Fatal(err)
	}
	a.docMu.Lock()
	a.Projects.Persist(false)
	a.docMu.Unlock()
	if err := a.Projects.FlushWrites(); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(ws)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("workspace.json was rewritten although nothing in it changed")
	}
}
