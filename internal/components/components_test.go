package components

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/htmlimport"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/rootcss"
	"github.com/rocketonthemoon/weft/internal/types"
)

func newTestEngine() (*Engine, *types.Doc, *history.Tracker) {
	doc := model.EmptyProject("proj0001", "CompTest")
	tr := history.NewTracker(func() *types.Doc { return &doc })

	var engine *Engine
	engine = New(Deps{
		GetState:  func() *types.Doc { return &doc },
		PeekNodes: tr.PeekNodes,
		TouchNode: tr.Touch,
		GetNode: func(id string) (*types.Layer, error) {
			n := doc.Nodes[id]
			if n == nil {
				return nil, model.NewHttpError(404, fmt.Sprintf(`Node "%s" not found`, id))
			}
			return n, nil
		},
		IsPage: func(id string) bool {
			return slices.Contains(doc.Pages, id)
		},
		SafePageOf: func(id string) string {
			cur := doc.Nodes[id]
			for cur != nil {
				if slices.Contains(doc.Pages, cur.ID) {
					return cur.ID
				}
				if cur.ParentID == nil {
					break
				}
				cur = doc.Nodes[*cur.ParentID]
			}
			return doc.RootID
		},
		NestError: func(parent *types.Layer, childTag string, artboard bool) string {
			if parent == nil {
				return "Parent not found"
			}
			if _, isVoid := model.VoidTags[parent.Tag]; isVoid {
				return fmt.Sprintf("<%s> cannot contain children", parent.Tag)
			}
			return ""
		},
		InsertChild: func(parent *types.Layer, id string, index *int) {
			tr.Touch(parent.ID)
			if index == nil || *index < 0 || *index >= len(parent.Children) {
				parent.Children = append(parent.Children, id)
				return
			}
			parent.Children = slices.Insert(parent.Children, *index, id)
		},
		NextArtboardPosition: func(pageID string) (int, int) {
			return 0, 0
		},
		DefinedClasses: func(classes []string) ([]string, error) {
			def := map[string]struct{}{}
			for _, c := range rootcss.DefinedClasses(&doc.RootCss) {
				def[c] = struct{}{}
			}
			for _, c := range classes {
				if _, ok := def[c]; !ok {
					return nil, model.NewHttpError(400, fmt.Sprintf(".%s isn't defined in root CSS", c))
				}
			}
			return classes, nil
		},
		Mutate: func(_ context.Context, source string, fn func(s *types.Doc) (any, error), meta map[string]any) (any, error) {
			t := tr.BeginTracking()
			res, err := fn(&doc)
			if err != nil {
				tr.RollbackTracking(t)
				return nil, err
			}
			tr.EndTracking(t)
			doc.Version++
			return res, nil
		},
	})
	return engine, &doc, tr
}

func TestComponentsLifecycleCreateInstantiateUpdatePropagateRemove(t *testing.T) {
	eng, doc, _ := newTestEngine()

	// Create component from HTML with a slot
	cr, err := eng.Create(context.Background(), CreateOptions{
		Name: "HeroCard",
		HTML: `<div data-name="Hero Card" style="padding:12px; display:flex; flex-direction:column"><span data-slot="title">Default Title</span><p data-slot="body">Default Body</p></div>`,
	}, "mcp")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if cr.ID != "HeroCard" || len(cr.Slots) != 3 {
		t.Fatalf("unexpected CreateResult: %+v", cr)
	}

	// Duplicate without overwrite rejects 409
	if _, err := eng.Create(context.Background(), CreateOptions{Name: "HeroCard", HTML: `<div>x</div>`}, "mcp"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected 409 conflict, got %v", err)
	}

	// Instantiate with slot override + unknown override warning
	inst, err := eng.Instantiate(context.Background(), InstantiateOptions{
		Component: "HeroCard",
		Overrides: Overrides{
			"title":   "Custom Heading",
			"missing": "ignored",
		},
	}, "mcp")
	if err != nil {
		t.Fatalf("Instantiate failed: %v", err)
	}
	if inst.Layers != 3 || len(inst.Warnings) != 1 || !strings.Contains(inst.Warnings[0], `"missing"`) {
		t.Fatalf("unexpected InstantiateResult: %+v", inst)
	}

	rootNode := doc.Nodes[inst.ID]
	if rootNode == nil || rootNode.Styles["position"] != "absolute" || rootNode.Styles["width"] != "390px" {
		t.Fatalf("expected artboard defaults on root instance, got %+v", rootNode)
	}
	titleNode := doc.Nodes[rootNode.Children[0]]
	bodyNode := doc.Nodes[rootNode.Children[1]]
	if titleNode.Text != "Custom Heading" || titleNode.ComponentOverrides == nil || !titleNode.ComponentOverrides.Text {
		t.Fatalf("title override failed: %+v", titleNode)
	}
	if bodyNode.Text != "Default Body" {
		t.Fatalf("body default mismatch: %+v", bodyNode)
	}

	// List components reports 1 instance on doc.RootID
	listed := eng.List(doc)
	if len(listed) != 1 || listed[0].InstanceCount != 1 || listed[0].InstanceCountByPage[doc.RootID] != 1 {
		t.Fatalf("unexpected List: %+v", listed)
	}

	// Update component: patch body text and append a new slot -> propagates while keeping title override!
	up, err := eng.Update(context.Background(), UpdateOptions{
		Component: "HeroCard",
		Patches: []UpdatePatchItem{
			{Slot: "title", Patch: map[string]any{"text": "New Default Title"}},
			{Slot: "body", Patch: map[string]any{"text": "Updated Body"}},
		},
		AppendHtml: &AppendHtmlSpec{
			HTML: `<button data-slot="cta">Go</button>`,
		},
		Verbose: true,
	}, "mcp")
	if err != nil {
		t.Fatalf("Update failed: %v", err)
	}
	if up.UpdatedInstances != 1 || up.CreatedNodes != 1 || up.SlotCount != 4 || len(up.Slots) != 4 {
		t.Fatalf("unexpected UpdateResult: %+v", up)
	}
	if titleNode.Text != "Custom Heading" {
		t.Fatalf("overridden title should stay preserved, got %q", titleNode.Text)
	}
	if bodyNode.Text != "Updated Body" {
		t.Fatalf("non-overridden body should update, got %q", bodyNode.Text)
	}
	if len(rootNode.Children) != 3 || doc.Nodes[rootNode.Children[2]].Tag != "button" {
		t.Fatalf("expected new cta child on instance, got children %v", rootNode.Children)
	}

	// Remove body slot -> prunes instance node
	up2, err := eng.Update(context.Background(), UpdateOptions{
		Component:  "HeroCard",
		RemoveSlot: "body",
	}, "mcp")
	if err != nil {
		t.Fatalf("RemoveSlot update failed: %v", err)
	}
	if up2.RemovedNodes != 1 || len(rootNode.Children) != 2 {
		t.Fatalf("expected body removed from instance: %+v, children=%v", up2, rootNode.Children)
	}

	// ExtractComponentOverridesFromSpec
	specs, _ := htmlimport.HTMLToSpecs(`<div data-component="HeroCard"><span data-slot="title">Hello</span></div>`)
	extracted := ExtractComponentOverridesFromSpec(specs[0])
	if _, ok := extracted["title"]; !ok {
		t.Fatalf("expected title override extracted, got %+v", extracted)
	}

	// Delete component detaches instance
	rem, err := eng.Remove(context.Background(), RemoveOptions{Component: "HeroCard"}, "mcp")
	if err != nil || rem.DetachedInstances != 1 || rem.Deleted != "HeroCard" {
		t.Fatalf("Remove failed: %+v, err=%v", rem, err)
	}
	if rootNode.ComponentID != "" || titleNode.ComponentRootID != "" {
		t.Fatalf("expected detached instance metadata cleared")
	}
}
