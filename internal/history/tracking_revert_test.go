package history

import (
	"slices"
	"strings"
	"testing"

	"github.com/rocketonthemoon/weft/internal/types"
)

func strPtr(s string) *string { return &s }

func makeTestDoc() *types.Doc {
	return &types.Doc{
		Version:    1,
		ID:         "proj",
		Name:       "Test",
		Pages:      []string{"P"},
		RootID:     "P",
		RootCss:    types.RootCss{Vars: map[string]string{"--c": "#000"}, Rules: []types.RootCssRule{}},
		Icons:      map[string]types.Icon{},
		Components: map[string]types.Component{},
		Comments:   []types.Comment{},
		Nodes: map[string]*types.Layer{
			"P": {ID: "P", Name: "Page", Tag: "div", ParentID: nil, Children: []string{"A"}, Styles: types.StyleMap{}, Attrs: types.StyleMap{}},
			"A": {ID: "A", Name: "Board", Tag: "div", ParentID: strPtr("P"), Children: []string{"x", "y"}, Styles: types.StyleMap{"width": "400px"}, Attrs: types.StyleMap{}},
			"x": {ID: "x", Name: "X", Tag: "div", ParentID: strPtr("A"), Children: []string{}, Styles: types.StyleMap{"color": "red", "padding": "4px"}, Attrs: types.StyleMap{}},
			"y": {ID: "y", Name: "Y", Tag: "p", ParentID: strPtr("A"), Children: []string{}, Text: "hi", Styles: types.StyleMap{}, Attrs: types.StyleMap{}},
		},
	}
}

func cloneDoc(d *types.Doc) *types.Doc {
	cp := *d
	cp.Pages = slices.Clone(d.Pages)
	cp.Nodes = make(map[string]*types.Layer, len(d.Nodes))
	for k, v := range d.Nodes {
		cp.Nodes[k] = CloneLayer(v)
	}
	cp.RootCss = CloneRootCss(d.RootCss)
	cp.Icons = CloneIcons(d.Icons)
	cp.Components = CloneComponents(d.Components)
	cp.Comments = slices.Clone(d.Comments)
	return &cp
}

func recordStep(d *types.Doc, edit func(*types.Doc)) types.Patch {
	prev := cloneDoc(d)
	edit(d)
	before := types.PatchSide{Nodes: map[string]*types.Layer{}}
	after := types.PatchSide{Nodes: map[string]*types.Layer{}}
	seen := map[string]struct{}{}
	for id := range prev.Nodes {
		seen[id] = struct{}{}
	}
	for id := range d.Nodes {
		seen[id] = struct{}{}
	}
	for id := range seen {
		a := prev.Nodes[id]
		b := d.Nodes[id]
		if EqualLayer(a, b) {
			continue
		}
		before.Nodes[id] = CloneLayer(a)
		after.Nodes[id] = CloneLayer(b)
	}
	if !slices.Equal(prev.Pages, d.Pages) || !EqualRootCss(prev.RootCss, d.RootCss) || !EqualIcons(prev.Icons, d.Icons) || !EqualComponents(prev.Components, d.Components) {
		bCss := CloneRootCss(prev.RootCss)
		aCss := CloneRootCss(d.RootCss)
		before.Meta = &types.PatchMeta{
			Pages:      slices.Clone(prev.Pages),
			RootCss:    &bCss,
			Icons:      CloneIcons(prev.Icons),
			Components: CloneComponents(prev.Components),
		}
		after.Meta = &types.PatchMeta{
			Pages:      slices.Clone(d.Pages),
			RootCss:    &aCss,
			Icons:      CloneIcons(d.Icons),
			Components: CloneComponents(d.Components),
		}
	}
	return types.Patch{Before: before, After: after}
}

func hasSkipped(items []SkippedItem, id, fieldSub string) bool {
	for _, it := range items {
		if it.ID == id {
			for _, f := range it.Fields {
				if strings.Contains(f, fieldSub) {
					return true
				}
			}
		}
	}
	return false
}

func TestTrackerCoWAndPatching(t *testing.T) {
	doc := makeTestDoc()
	doc.Icons["star"] = types.Icon{Name: "star", Attrs: types.StyleMap{}, Children: []types.IconNode{}}
	doc.Components["badge"] = types.Component{ID: "badge", Name: "Badge", Tree: types.ComponentTree{Key: "root", Tag: "div", Name: "Badge", Styles: types.StyleMap{}, Attrs: types.StyleMap{}, Children: []types.ComponentTree{}}}
	tracker := NewTracker(func() *types.Doc { return doc })

	tr1 := tracker.BeginTracking()
	if tracker.PeekNode("A").ParentID == nil || *tracker.PeekNode("A").ParentID != "P" {
		t.Fatalf("PeekNode unexpected")
	}
	tracker.Touch("x")
	doc.Nodes["x"].Text = "updated"
	patch1 := tracker.EndTracking(tr1)
	if patch1.Before.Meta != nil || patch1.After.Meta != nil {
		t.Fatalf("unchanged metadata must omit meta diff")
	}
	if _, ok := patch1.Before.Nodes["P"]; ok {
		t.Fatalf("untouched node P must not appear in patch1")
	}
	if patch1.Before.Nodes["x"].Text != "" || patch1.After.Nodes["x"].Text != "updated" {
		t.Fatalf("x text diff mismatch: %+v -> %+v", patch1.Before.Nodes["x"], patch1.After.Nodes["x"])
	}

	tr2 := tracker.BeginTracking()
	tracker.Touch("p2")
	doc.Nodes["p2"] = &types.Layer{ID: "p2", Name: "Page 2", Tag: "div", ParentID: nil, Children: []string{}, Styles: types.StyleMap{}, Attrs: types.StyleMap{}}
	doc.Pages = append(slices.Clone(doc.Pages), "p2")
	patch2 := tracker.EndTracking(tr2)
	if !slices.Equal(patch2.Before.Meta.Pages, []string{"P"}) || !slices.Equal(patch2.After.Meta.Pages, []string{"P", "p2"}) {
		t.Fatalf("page meta diff mismatch")
	}
	tracker.ApplyPatchSide(patch2.Before)
	if !slices.Equal(doc.Pages, []string{"P"}) || doc.RootCss.Vars["--c"] != "#000" || doc.Icons["star"].Name != "star" || doc.Components["badge"].ID != "badge" {
		t.Fatalf("page undo clobbered unrelated metadata")
	}
	tracker.ApplyPatchSide(patch2.After)
	if !slices.Equal(doc.Pages, []string{"P", "p2"}) {
		t.Fatalf("page redo failed")
	}

	tr3 := tracker.BeginTracking()
	tracker.Touch("x")
	doc.Nodes["x"].Text = "rolled back"
	doc.RootCss = types.RootCss{Vars: map[string]string{"--c": "#999"}, Rules: []types.RootCssRule{}}
	tracker.RollbackTracking(tr3)
	if doc.RootCss.Vars["--c"] != "#000" || doc.Nodes["x"].Text != "updated" || tracker.IsTracking() {
		t.Fatalf("rollback failed")
	}
}

func TestSelectiveRevertStyleAndConflict(t *testing.T) {
	d := makeTestDoc()
	mine := recordStep(d, func(s *types.Doc) {
		s.Nodes["x"].Styles["color"] = "blue"
		s.Nodes["x"].Styles["padding"] = "12px"
	})
	recordStep(d, func(s *types.Doc) {
		s.Nodes["x"].Styles["color"] = "green"
	})
	r := RevertPatches(d, []types.Patch{mine})
	if d.Nodes["x"].Styles["padding"] != "4px" || d.Nodes["x"].Styles["color"] != "green" {
		t.Fatalf("unexpected styles after selective revert: %+v", d.Nodes["x"].Styles)
	}
	if !hasSkipped(r.Skipped, "x", "styles.color") {
		t.Fatalf("unexpected skipped: %+v", r.Skipped)
	}
}

func TestSelectiveRevertCreatedLayerAndEditedInside(t *testing.T) {
	d := makeTestDoc()
	mine := recordStep(d, func(s *types.Doc) {
		s.Nodes["c"] = &types.Layer{ID: "c", Name: "Card", Tag: "div", ParentID: strPtr("A"), Children: []string{"t"}, Styles: types.StyleMap{}, Attrs: types.StyleMap{}}
		s.Nodes["t"] = &types.Layer{ID: "t", Name: "Title", Tag: "h3", ParentID: strPtr("c"), Children: []string{}, Text: "T", Styles: types.StyleMap{}, Attrs: types.StyleMap{}}
		s.Nodes["A"].Children = append(s.Nodes["A"].Children, "c")
	})

	clean := cloneDoc(d)
	RevertPatches(clean, []types.Patch{mine})
	if clean.Nodes["c"] != nil || clean.Nodes["t"] != nil || !slices.Equal(clean.Nodes["A"].Children, []string{"x", "y"}) {
		t.Fatalf("clean created revert failed")
	}

	recordStep(d, func(s *types.Doc) {
		s.Nodes["t"].Text = "Edited by someone"
	})
	r := RevertPatches(d, []types.Patch{mine})
	if d.Nodes["c"] == nil || d.Nodes["t"] == nil || *d.Nodes["t"].ParentID != "c" || !slices.Equal(d.Nodes["A"].Children, []string{"x", "y", "c"}) {
		t.Fatalf("expected c and t to stay when t was edited: %+v", r)
	}
}

func TestSelectiveRevertDeletedAndMovesAndOrder(t *testing.T) {
	d := makeTestDoc()
	mine := recordStep(d, func(s *types.Doc) {
		delete(s.Nodes, "x")
		s.Nodes["A"].Children = []string{"y"}
	})
	recordStep(d, func(s *types.Doc) {
		s.Nodes["z"] = &types.Layer{ID: "z", Name: "Z", Tag: "div", ParentID: strPtr("A"), Children: []string{}, Styles: types.StyleMap{}, Attrs: types.StyleMap{}}
		s.Nodes["A"].Children = append(s.Nodes["A"].Children, "z")
	})
	recordStep(d, func(s *types.Doc) { s.Nodes["A"].Name = "Renamed" })
	RevertPatches(d, []types.Patch{mine})
	if d.Nodes["x"] == nil || !slices.Equal(d.Nodes["A"].Children, []string{"x", "y", "z"}) || d.Nodes["A"].Name != "Renamed" {
		t.Fatalf("deleted restore mismatch: %+v", d.Nodes["A"].Children)
	}

	d2 := makeTestDoc()
	mine2 := recordStep(d2, func(s *types.Doc) {
		delete(s.Nodes, "x")
		s.Nodes["A"].Children = []string{"y"}
	})
	recordStep(d2, func(s *types.Doc) {
		delete(s.Nodes, "A")
		delete(s.Nodes, "y")
		s.Nodes["P"].Children = []string{}
	})
	r2 := RevertPatches(d2, []types.Patch{mine2})
	if d2.Nodes["x"] != nil || !hasSkipped(r2.Skipped, "x", "its parent was deleted since") {
		t.Fatalf("expected parent deleted skip, got %+v", r2)
	}

	d3 := makeTestDoc()
	d3.Nodes["B"] = &types.Layer{ID: "B", Name: "Other", Tag: "div", ParentID: strPtr("P"), Children: []string{}, Styles: types.StyleMap{}, Attrs: types.StyleMap{}}
	d3.Nodes["P"].Children = append(d3.Nodes["P"].Children, "B")
	moveStep := recordStep(d3, func(s *types.Doc) {
		s.Nodes["x"].ParentID = strPtr("B")
		s.Nodes["A"].Children = []string{"y"}
		s.Nodes["B"].Children = []string{"x"}
	})
	recordStep(d3, func(s *types.Doc) {
		delete(s.Nodes, "A")
		delete(s.Nodes, "y")
		s.Nodes["P"].Children = []string{"B"}
	})
	r3 := RevertPatches(d3, []types.Patch{moveStep})
	if *d3.Nodes["x"].ParentID != "B" || !slices.Equal(d3.Nodes["B"].Children, []string{"x"}) {
		t.Fatalf("expected x to stay in B")
	}
	if !hasSkipped(r3.Skipped, "x", "parentId") {
		t.Fatalf("expected parentId skip, got %+v", r3)
	}
}

func TestSelectiveRevertMetaComponentsAndLastPage(t *testing.T) {
	d := makeTestDoc()
	mine := recordStep(d, func(s *types.Doc) {
		s.RootCss.Vars["--c"] = "#111"
		s.RootCss.Vars["--new"] = "1px"
	})
	recordStep(d, func(s *types.Doc) {
		s.RootCss.Vars["--c"] = "#222"
	})
	r := RevertPatches(d, []types.Patch{mine})
	if _, ok := d.RootCss.Vars["--new"]; ok || d.RootCss.Vars["--c"] != "#222" || !slices.Equal(r.MetaSkipped, []string{"root CSS --c"}) {
		t.Fatalf("rootCss revert mismatch: vars=%+v metaSkipped=%+v", d.RootCss.Vars, r.MetaSkipped)
	}

	dPage := makeTestDoc()
	pageStep := recordStep(dPage, func(s *types.Doc) {
		s.Nodes["Q"] = &types.Layer{ID: "Q", Name: "Page 2", Tag: "div", ParentID: nil, Children: []string{}, Styles: types.StyleMap{}, Attrs: types.StyleMap{}}
		s.Pages = append(s.Pages, "Q")
	})
	recordStep(dPage, func(s *types.Doc) {
		delete(s.Nodes, "P")
		delete(s.Nodes, "A")
		delete(s.Nodes, "x")
		delete(s.Nodes, "y")
		s.Pages = []string{"Q"}
		s.RootID = "Q"
	})
	rPage := RevertPatches(dPage, []types.Patch{pageStep})
	if !slices.Equal(dPage.Pages, []string{"Q"}) || dPage.RootID != "Q" || !hasSkipped(rPage.Skipped, "Q", "only page") {
		t.Fatalf("last page protection failed: %+v %+v", dPage.Pages, rPage)
	}

	dComp := makeTestDoc()
	dComp.Components["gone"] = types.Component{ID: "gone", Name: "gone", Tree: types.ComponentTree{Key: "root", Tag: "div", Name: "Y", Styles: types.StyleMap{}, Attrs: types.StyleMap{}, Children: []types.ComponentTree{}}}
	del := recordStep(dComp, func(s *types.Doc) {
		delete(s.Nodes, "y")
		s.Nodes["A"].Children = []string{"x"}
	})
	del.Before.Nodes["y"].ComponentID = "gone"
	del.Before.Nodes["y"].ComponentKey = "root"
	recordStep(dComp, func(s *types.Doc) {
		delete(s.Components, "gone")
	})
	rComp := RevertPatches(dComp, []types.Patch{del})
	if dComp.Nodes["y"] == nil || dComp.Nodes["y"].ComponentID != "" {
		t.Fatalf("expected y restored without missing component link")
	}
	if !hasSkipped(rComp.Skipped, "y", "component link") {
		t.Fatalf("expected component link skip, got %+v", rComp)
	}
}
