package preview

import (
	"strings"
	"testing"

	"github.com/rocketonthemoon/weft/internal/export"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

func TestPreviewShellFrameAndRenderHTML(t *testing.T) {
	doc := model.EmptyProject("p1", "Demo <App>")
	abID := "ab1"
	doc.Nodes[abID] = &types.Layer{
		ID:       abID,
		Name:     "Landing",
		Tag:      "div",
		ParentID: &doc.RootID,
		Styles:   types.StyleMap{"width": "1280px", "height": "720px"},
		Attrs:    types.StyleMap{},
	}
	doc.Nodes[doc.RootID].Children = []string{abID}

	exp := export.New(export.Deps{GetState: func() *types.Doc { return &doc }})
	pv := New(exp)

	frame, err := pv.PreviewFrameHTML(abID, "Landing", doc.Name, true)
	if err != nil {
		t.Fatalf("PreviewFrameHTML failed: %v", err)
	}
	if !strings.Contains(frame, "Landing · Demo &lt;App&gt;") ||
		!strings.Contains(frame, `min-height:100vh`) ||
		!strings.Contains(frame, `data-layer="ab1"`) {
		t.Fatalf("unexpected frame HTML:\n%s", frame)
	}

	shell := pv.PreviewShellHTML(abID, "Landing", doc.Name, 1280, "#f5f5f5")
	if !strings.Contains(shell, `<title>Preview · Landing · Demo &lt;App&gt;</title>`) ||
		!strings.Contains(shell, `const AB = "ab1";`) ||
		!strings.Contains(shell, `width: 1280px;`) {
		t.Fatalf("unexpected shell HTML:\n%s", shell)
	}

	w := 640
	render, err := pv.RenderPageHTML(abID, &w)
	if err != nil {
		t.Fatalf("RenderPageHTML failed: %v", err)
	}
	if !strings.Contains(render, `body>[data-layer="ab1"]{width:640px!important}`) ||
		!strings.Contains(render, `href="/fonts.css"`) {
		t.Fatalf("unexpected render HTML:\n%s", render)
	}
}
