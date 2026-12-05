package comments

import (
	"testing"

	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

func boolPtr(b bool) *bool { return &b }

func TestCommentsLifecycleVisibilityAndLinkStep(t *testing.T) {
	doc := model.EmptyProject("p1", "Comments Test")
	doc.Nodes["n1"] = &types.Layer{
		ID:       "n1",
		Name:     "Hero Card",
		Tag:      "div",
		ParentID: &doc.RootID,
		Styles:   types.StyleMap{},
		Attrs:    types.StyleMap{},
	}
	doc.Nodes[doc.RootID].Children = []string{"n1"}

	var lastEvent string
	sv := New(Deps{
		GetState: func() *types.Doc { return &doc },
		GetHistory: func() ([]TimelineSummary, int) {
			return []TimelineSummary{
				{ID: "h1", Source: "ui", Label: "UI edit"},
				{ID: "h2", Source: "mcp", Label: "Style hero", NodeIDs: []string{"n1"}},
			}, 1
		},
		GetNode: func(id string) (*types.Layer, error) {
			n := doc.Nodes[id]
			if n == nil {
				return nil, model.NewHttpError(404, "Not found")
			}
			return n, nil
		},
		IsPage:    func(id string) bool { return id == doc.RootID },
		PageOf:    func(id string) string { return doc.RootID },
		Persist:   func(touch bool) {},
		SendEvent: func(ev string, data any) { lastEvent = ev },
	})

	// Reject page comment
	if _, err := sv.AddComment(AddCommentOptions{NodeID: doc.RootID, Text: "nope"}); model.AsHttpError(err).Status != 400 {
		t.Fatalf("expected 400 on page comment, got %v", err)
	}

	c1, err := sv.AddComment(AddCommentOptions{NodeID: "n1", Text: "Make padding tighter"})
	if err != nil || lastEvent != "comments" {
		t.Fatalf("AddComment failed: %v (event=%s)", err, lastEvent)
	}
	c2, err := sv.AddComment(AddCommentOptions{NodeID: "n1", Text: "Private note", AgentsCanSee: boolPtr(false)})
	if err != nil {
		t.Fatalf("AddComment private failed: %v", err)
	}
	if sv.OpenCommentCount() != 1 {
		t.Fatalf("expected 1 open agent-visible comment, got %d", sv.OpenCommentCount())
	}

	// Agent cannot see hidden thread
	if _, err := sv.AgentVisibleComment(c2.ID); model.AsHttpError(err).Status != 404 {
		t.Fatalf("expected 404 for hidden comment, got %v", err)
	}

	// Summary + markRead
	summary := sv.MCPGetComments(MCPGetCommentsOptions{SummaryOnly: true, MarkRead: true})
	if len(summary) != 1 || summary[0]["status"] != "read" || summary[0]["unread"] != false {
		t.Fatalf("unexpected MCPGetComments summary: %+v", summary)
	}

	// Resolve then reply from agent -> stays resolved unless reopen=true
	resolved := "resolved"
	if _, err := sv.UpdateComment(c1.ID, UpdateOptions{Status: &resolved}); err != nil {
		t.Fatalf("UpdateComment resolve failed: %v", err)
	}
	if sv.OpenCommentCount() != 0 {
		t.Fatalf("expected 0 open comments, got %d", sv.OpenCommentCount())
	}
	replyRes, err := sv.ReplyComment(c1.ID, ReplyOptions{
		Text:     "Updated hero padding",
		Author:   "Claude",
		LinkStep: true,
	})
	if err != nil || replyRes.Status != "resolved" || replyRes.Note == "" || replyRes.Messages[len(replyRes.Messages)-1].LinkedStep == nil {
		t.Fatalf("unexpected agent reply to resolved thread: %+v, err=%v", replyRes, err)
	}

	if err := sv.DeleteComment(c2.ID); err != nil {
		t.Fatalf("DeleteComment failed: %v", err)
	}
	if len(sv.ListComments(ListOptions{})) != 1 {
		t.Fatalf("expected 1 comment remaining")
	}
}

// An agent's reply keeps the agent's colour (a plain #rrggbb only); your own replies have none.
func TestReplyKeepsAgentColour(t *testing.T) {
	doc := model.EmptyProject("p1", "Colours")
	doc.Nodes["n1"] = &types.Layer{ID: "n1", Name: "Card", Tag: "div", ParentID: &doc.RootID, Styles: types.StyleMap{}, Attrs: types.StyleMap{}}
	doc.Nodes[doc.RootID].Children = []string{"n1"}
	sv := New(Deps{
		GetState: func() *types.Doc { return &doc },
		GetNode: func(id string) (*types.Layer, error) {
			if n := doc.Nodes[id]; n != nil {
				return n, nil
			}
			return nil, model.NewHttpError(404, "Not found")
		},
		IsPage: func(id string) bool { return id == doc.RootID },
	})
	c, err := sv.AddComment(AddCommentOptions{NodeID: "n1", Text: "Hi"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ author, color, want string }{
		{"Claude", "#2563eb", "#2563eb"},
		{"Claude", "red;background:url(x)", ""},
		{"you", "#2563eb", ""},
	} {
		res, err := sv.ReplyComment(c.ID, ReplyOptions{Text: "ok", Author: tc.author, Color: tc.color})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Messages[len(res.Messages)-1].Color; got != tc.want {
			t.Fatalf("author %q colour %q: got %q, want %q", tc.author, tc.color, got, tc.want)
		}
	}
}
