package app

import (
	"context"
	"fmt"
	"testing"

	"github.com/rocketonthemoon/weft/internal/types"
)

// bigDoc fills one artboard with n absolutely positioned layers, bypassing history (setup only).
func bigDoc(b *testing.B, n int) (*App, string) {
	b.Helper()
	a, err := New(Config{DataDir: b.TempDir(), PersistThrottleMs: 300, TabMeasureMs: -1})
	if err != nil {
		b.Fatal(err)
	}
	ctx := context.Background()
	if err := a.Start(ctx); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = a.Shutdown(context.Background()) })
	ab, err := a.CreateArtboard(ctx, CreateArtboardOpts{Name: "Big", Width: 1440, Height: 9000}, "api")
	if err != nil {
		b.Fatal(err)
	}
	a.docMu.Lock()
	parent := a.state.Nodes[ab.ID]
	var last string
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("n%05d", i)
		pid := ab.ID
		a.state.Nodes[id] = &types.Layer{
			ID: id, Tag: "div", Name: id, ParentID: &pid, Children: []string{},
			Styles:  types.StyleMap{"position": "absolute", "left": "10px", "top": fmt.Sprintf("%dpx", i), "width": "100px", "height": "20px", "backgroundColor": "#eee"},
			Attrs:   types.StyleMap{},
			Classes: []string{},
		}
		parent.Children = append(parent.Children, id)
		last = id
	}
	a.publishSnapshotLocked()
	a.docMu.Unlock()
	return a, last
}

func BenchmarkUpdateNode5kLayers(b *testing.B) {
	a, id := bigDoc(b, 5000)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := a.UpdateNode(ctx, id, map[string]any{"styles": map[string]any{"left": i % 500}}, "api", nil); err != nil {
			b.Fatal(err)
		}
	}
}
