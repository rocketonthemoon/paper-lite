package export

import (
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"testing"

	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

// Exports with the screen cache must match fresh exports byte for byte, across edits that reuse styles and
// names between screens (so class names depend on screen order), reorder and move screens, and change root CSS.
func TestScreenCacheMatchesFreshExport(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	doc := model.EmptyProject("p1", "Cache test")
	page2 := model.EmptyPage("Page 2", "")
	doc.Nodes[page2.ID] = &page2
	doc.Pages = append(doc.Pages, page2.ID)

	names := []string{"Card", "Title", "card", "Button", "1 Row", "Title"}
	colors := []string{"#111", "#222", "#333"}
	n := 0
	add := func(parent string, tag string) string {
		n++
		id := fmt.Sprintf("n%04d", n)
		p := parent
		st := types.StyleMap{"color": colors[rng.Intn(len(colors))]}
		if rng.Intn(3) == 0 {
			st["fontFamily"] = []string{"Inter", "Roboto", "Lora"}[rng.Intn(3)]
		}
		doc.Nodes[id] = &types.Layer{ID: id, Name: names[rng.Intn(len(names))], Tag: tag, ParentID: &p, Children: []string{},
			Text: fmt.Sprintf("text %d", n), Styles: st, Attrs: types.StyleMap{}}
		doc.Nodes[parent].Children = append(doc.Nodes[parent].Children, id)
		return id
	}
	var all []string
	for s := 0; s < 6; s++ {
		ab := add(doc.Pages[s%2], "div")
		doc.Nodes[ab].Styles = types.StyleMap{"width": "390px", "height": "800px"}
		for i := 0; i < 8; i++ {
			sec := add(ab, "section")
			all = append(all, sec, add(sec, "p"), add(sec, "span"))
		}
	}
	screens := func() []string {
		var out []string
		for _, pid := range doc.Pages {
			out = append(out, doc.Nodes[pid].Children...)
		}
		return out
	}

	cached := New(Deps{GetState: func() *types.Doc { return &doc }})
	hits := 0
	for step := 0; step < 300; step++ {
		switch rng.Intn(9) {
		case 0, 1: // restyle a layer
			id := all[rng.Intn(len(all))]
			doc.Nodes[id].Styles["color"] = colors[rng.Intn(len(colors))]
		case 2: // rename a layer
			doc.Nodes[all[rng.Intn(len(all))]].Name = names[rng.Intn(len(names))]
		case 3: // edit text
			doc.Nodes[all[rng.Intn(len(all))]].Text = fmt.Sprintf("edit %d", step)
		case 4: // reorder screens on a page
			pg := doc.Nodes[doc.Pages[rng.Intn(2)]]
			rng.Shuffle(len(pg.Children), func(i, j int) { pg.Children[i], pg.Children[j] = pg.Children[j], pg.Children[i] })
		case 5: // move a screen to the other page
			sc := screens()
			ab := doc.Nodes[sc[rng.Intn(len(sc))]]
			from, to := doc.Nodes[*ab.ParentID], doc.Nodes[doc.Pages[0]]
			if from.ID == to.ID {
				to = doc.Nodes[doc.Pages[1]]
			}
			from.Children = slices.DeleteFunc(from.Children, func(c string) bool { return c == ab.ID })
			to.Children = append(to.Children, ab.ID)
			p := to.ID
			ab.ParentID = &p
		case 6: // add a layer
			sc := screens()
			all = append(all, add(sc[rng.Intn(len(sc))], "p"))
		case 7: // root CSS class that layers use
			doc.RootCss.Rules = []types.RootCssRule{{Selector: ".card", Styles: map[string]string{"padding": fmt.Sprintf("%dpx", rng.Intn(3))}}}
			doc.Nodes[all[rng.Intn(len(all))]].Classes = []string{"card"}
		case 8: // drop the shared class: layers that use it are unchanged, but their HTML isn't
			doc.RootCss.Rules = nil
		}

		got, err := cached.RepoFiles(&doc)
		if err != nil {
			t.Fatal(err)
		}
		want, err := New(Deps{GetState: func() *types.Doc { return &doc }}).RepoFiles(&doc)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("step %d: %d files, want %d", step, len(got), len(want))
		}
		for i := range want {
			if got[i].Name != want[i].Name || got[i].Text != want[i].Text {
				t.Fatalf("step %d: %s differs from a fresh export:\n--- cached\n%s\n--- fresh\n%s", step, want[i].Name, got[i].Text, want[i].Text)
			}
		}
		hits += cached.screens.hits
		cached.screens.hits = 0
	}
	if hits < 300 {
		t.Fatalf("only %d cache hits in 300 exports of 6 screens", hits)
	}
	t.Logf("%d screen cache hits", hits)
}

// The screen cache key writes every field of a layer (keyWriter.layer). A field added to types.Layer must be added
// there too, or edits to it would leave stale screens in exports.
func TestScreenKeyCoversEveryLayerField(t *testing.T) {
	if got := reflect.TypeOf(types.Layer{}).NumField(); got != layerKeyFields {
		t.Fatalf("types.Layer has %d fields; keyWriter.layer covers %d. Add the new field to the key, then update layerKeyFields.", got, layerKeyFields)
	}
}
