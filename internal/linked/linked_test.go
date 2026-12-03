package linked

import (
	"slices"
	"testing"

	"github.com/rocketonthemoon/weft/internal/types"
)

func TestLinkedIndex(t *testing.T) {
	idx := NewIndex()
	p1, p2 := "p1", "p2"
	nodes := map[string]*types.Layer{
		"p1":       {ID: "p1", Name: "Page 1", Tag: "div", ParentID: nil, Children: []string{"ab_b", "ab_plain"}},
		"p2":       {ID: "p2", Name: "Page 2", Tag: "div", ParentID: nil, Children: []string{"ab_a", "ab_other"}},
		"ab_b":     {ID: "ab_b", Name: "Mobile", Tag: "div", ParentID: &p1, Children: []string{}, LinkedGroupID: "grp1"},
		"ab_a":     {ID: "ab_a", Name: "Desktop", Tag: "div", ParentID: &p2, Children: []string{}, LinkedGroupID: "grp1"},
		"ab_plain": {ID: "ab_plain", Name: "Plain", Tag: "div", ParentID: &p1, Children: []string{}},
		"ab_other": {ID: "ab_other", Name: "Other", Tag: "div", ParentID: &p2, Children: []string{}, LinkedGroupID: "grp2"},
	}
	doc := &types.Doc{
		ID:      "doc1",
		Name:    "T",
		Version: 1,
		Pages:   []string{"p1", "p2"},
		RootID:  "p1",
		Nodes:   nodes,
	}

	if got := idx.Artboards(doc, "", nil); len(got) != 0 {
		t.Fatalf("expected empty for empty groupId")
	}
	if got := idx.Artboards(doc, "missing", nil); len(got) != 0 {
		t.Fatalf("expected empty for missing groupId")
	}

	idsOf := func(list []*types.Layer) []string {
		out := make([]string, len(list))
		for i, n := range list {
			out[i] = n.ID
		}
		return out
	}

	if got := idsOf(idx.Artboards(doc, "grp1", nil)); !slices.Equal(got, []string{"ab_a", "ab_b"}) {
		t.Fatalf("grp1 = %v, want [ab_a ab_b]", got)
	}
	if got := idsOf(idx.Artboards(doc, "grp2", nil)); !slices.Equal(got, []string{"ab_other"}) {
		t.Fatalf("grp2 = %v, want [ab_other]", got)
	}

	// Structural mutation at the same version requires Invalidate().
	nodes["ab_c"] = &types.Layer{ID: "ab_c", Name: "Tablet", Tag: "div", ParentID: &p1, LinkedGroupID: "grp1"}
	nodes["p1"].Children = append(nodes["p1"].Children, "ab_c")
	if got := idsOf(idx.Artboards(doc, "grp1", nil)); !slices.Equal(got, []string{"ab_a", "ab_b"}) {
		t.Fatalf("expected cached result before Invalidate, got %v", got)
	}
	idx.Invalidate()
	if got := idsOf(idx.Artboards(doc, "grp1", nil)); !slices.Equal(got, []string{"ab_a", "ab_b", "ab_c"}) {
		t.Fatalf("expected refreshed result after Invalidate, got %v", got)
	}

	// Version bump invalidates automatically.
	nodes["ab_d"] = &types.Layer{ID: "ab_d", Name: "Wide", Tag: "div", ParentID: &p2, LinkedGroupID: "grp1"}
	nodes["p2"].Children = append(nodes["p2"].Children, "ab_d")
	doc.Version = 2
	if got := idsOf(idx.Artboards(doc, "grp1", nil)); !slices.Equal(got, []string{"ab_a", "ab_b", "ab_c", "ab_d"}) {
		t.Fatalf("expected refreshed result after Version bump, got %v", got)
	}
}
