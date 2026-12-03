package cache

import (
	"testing"

	"github.com/rocketonthemoon/weft/internal/types"
)

func TestArtboardContentHasherAndAuditCache(t *testing.T) {
	hasher := NewArtboardContentHasher()
	p1 := "p1"
	ab1 := "ab1"
	ab2 := "ab2"
	doc := &types.Doc{
		ID:      "proj1",
		Version: 1,
		RootCss: types.RootCss{Vars: map[string]string{"--c": "#111"}, Rules: []types.RootCssRule{}},
		Nodes: map[string]*types.Layer{
			"p1":  {ID: "p1", Name: "P1", Tag: "div", ParentID: nil, Children: []string{"ab1", "ab2"}, Styles: types.StyleMap{}, Attrs: types.StyleMap{}},
			"ab1": {ID: "ab1", Name: "Home", Tag: "div", ParentID: &p1, Children: []string{"t1"}, Styles: types.StyleMap{"width": "400px"}, Attrs: types.StyleMap{}},
			"t1":  {ID: "t1", Name: "Title", Tag: "p", ParentID: &ab1, Children: []string{}, Text: "Hello", Styles: types.StyleMap{"color": "var(--c)"}, Attrs: types.StyleMap{}},
			"ab2": {ID: "ab2", Name: "About", Tag: "div", ParentID: &p1, Children: []string{"t2"}, Styles: types.StyleMap{"width": "400px"}, Attrs: types.StyleMap{}},
			"t2":  {ID: "t2", Name: "Copy", Tag: "p", ParentID: &ab2, Children: []string{}, Text: "World", Styles: types.StyleMap{}, Attrs: types.StyleMap{}},
		},
	}

	kAb1v1 := hasher.KeyFor(doc, "ab1", 0, 0)
	kAb2v1 := hasher.KeyFor(doc, "ab2", 0, 0)
	if kAb1v1 == kAb2v1 {
		t.Fatalf("expected distinct keys for ab1 and ab2")
	}

	// Edit on ab2 + version bump keeps ab1's key identical.
	doc.Version = 2
	t2Copy := *doc.Nodes["t2"]
	t2Copy.Text = "Edited"
	doc.Nodes["t2"] = &t2Copy
	if got := hasher.KeyFor(doc, "ab1", 0, 0); got != kAb1v1 {
		t.Fatalf("ab1 key changed unexpectedly: got %s want %s", got, kAb1v1)
	}
	if got := hasher.KeyFor(doc, "ab2", 0, 0); got == kAb2v1 {
		t.Fatalf("ab2 key should change after edit")
	}

	// Edit inside ab1, rootCss, fontsRev, or assetsRev changes ab1's key.
	doc.Version = 3
	t1Copy := *doc.Nodes["t1"]
	t1Copy.Text = "Updated"
	doc.Nodes["t1"] = &t1Copy
	kAb1v3 := hasher.KeyFor(doc, "ab1", 0, 0)
	if kAb1v3 == kAb1v1 {
		t.Fatalf("expected ab1 key to change on subtree edit")
	}

	doc.Version = 4
	doc.RootCss = types.RootCss{Vars: map[string]string{"--c": "#222"}, Rules: []types.RootCssRule{}}
	kAb1v4 := hasher.KeyFor(doc, "ab1", 0, 0)
	if kAb1v4 == kAb1v3 {
		t.Fatalf("expected ab1 key to change on rootCss edit")
	}
	if hasher.KeyFor(doc, "ab1", 1, 0) == kAb1v4 {
		t.Fatalf("expected fontsRev to change key")
	}
	if hasher.KeyFor(doc, "ab1", 0, 1) == kAb1v4 {
		t.Fatalf("expected assetsRev to change key")
	}

	type auditRes struct {
		OK       bool     `json:"ok"`
		Overlaps []string `json:"overlaps"`
	}
	ac := NewAuditCache[auditRes](2, nil)
	ac.Set("k1", auditRes{OK: true, Overlaps: []string{}})
	ac.Set("k2", auditRes{OK: false, Overlaps: []string{}})
	hit1, ok := ac.Get("k1")
	if !ok {
		t.Fatalf("expected k1 hit")
	}
	hit1.Overlaps = append(hit1.Overlaps, "mutated")
	hit1Again, _ := ac.Get("k1")
	if len(hit1Again.Overlaps) != 0 {
		t.Fatalf("mutating returned clone corrupted cache: %+v", hit1Again)
	}
	ac.Set("k3", auditRes{OK: true, Overlaps: []string{}})
	if _, ok := ac.Get("k1"); !ok {
		t.Fatalf("expected k1 to stay (touched recently)")
	}
	if _, ok := ac.Get("k2"); ok {
		t.Fatalf("expected k2 to be evicted")
	}
	if _, ok := ac.Get("k3"); !ok {
		t.Fatalf("expected k3 hit")
	}
}

func TestStringCacheLRU(t *testing.T) {
	lru := NewStringCache(2)
	lru.Set("a", "1")
	lru.Set("b", "2")
	if v, ok := lru.Get("a"); !ok || v != "1" {
		t.Fatalf("expected a=1, got %q %v", v, ok)
	}
	lru.Set("c", "3")
	if _, ok := lru.Get("b"); ok {
		t.Fatalf("expected b to be evicted")
	}
	if v, ok := lru.Get("a"); !ok || v != "1" {
		t.Fatalf("expected a=1, got %q %v", v, ok)
	}
	if v, ok := lru.Get("c"); !ok || v != "3" {
		t.Fatalf("expected c=3, got %q %v", v, ok)
	}
	if lru.Size() != 2 {
		t.Fatalf("size = %d, want 2", lru.Size())
	}
	lru.Clear()
	if lru.Size() != 0 {
		t.Fatalf("size after Clear = %d, want 0", lru.Size())
	}
}
