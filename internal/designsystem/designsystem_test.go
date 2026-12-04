package designsystem

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

func strPtr(s string) *string { return &s }

func newTestService() (*Service, *types.Doc, *types.Doc) {
	doc := model.EmptyProject("proj1", "Main Project")
	srcDoc := model.EmptyProject("src2", "Source System")
	srcCss := ":root { --brand: #112233; } .btn { color: var(--brand); padding: 8px; }"
	srcMerged, err := model.MergeRootCss(nil, model.RootCssPatch{CSS: &srcCss}, true)
	if err != nil {
		panic(err)
	}
	srcDoc.RootCss = srcMerged

	tr := history.NewTracker(func() *types.Doc { return &doc })
	sv := New(Deps{
		GetState:        func() *types.Doc { return &doc },
		TouchNode:       tr.Touch,
		TouchIcons:      tr.TouchIcons,
		TouchComponents: tr.TouchComponents,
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
		FlushWrites: func(ctx context.Context) error { return nil },
		ReadProject: func(ctx context.Context, id string) (*types.Doc, error) {
			if id == srcDoc.ID {
				cp := srcDoc
				return &cp, nil
			}
			return nil, model.NewHttpError(404, "Not found")
		},
	})
	return sv, &doc, &srcDoc
}

func TestDesignSystemRootCssUpdateImportTokensAndIcons(t *testing.T) {
	ctx := context.Background()
	sv, doc, _ := newTestService()

	// Add a layer using .card so dropping .card later triggers layer cleanup warning
	doc.Nodes["n1"] = &types.Layer{
		ID:       "n1",
		Name:     "Box",
		Tag:      "div",
		ParentID: &doc.RootID,
		Classes:  []string{"card"},
		Styles:   types.StyleMap{},
		Attrs:    types.StyleMap{},
	}
	doc.Nodes[doc.RootID].Children = append(doc.Nodes[doc.RootID].Children, "n1")

	res, err := sv.UpdateRootCss(ctx, UpdateRootCssOptions{
		CSS:     strPtr(`.card { padding: 12px; @media (max-width: 640px) { font-size: 16px; } @media (max-width: 1023px) { font-size: 20px; } }`),
		Verbose: true,
	}, "mcp")
	if err != nil {
		t.Fatalf("UpdateRootCss failed: %v", err)
	}
	if res["classCount"] != 1 {
		t.Fatalf("expected 1 class, got %+v", res)
	}
	warnings := res["warnings"].([]string)
	if len(warnings) == 0 || !strings.Contains(warnings[0], "max-width @media rules") {
		t.Fatalf("expected width media conflict warning, got %v", warnings)
	}

	// GetRootCss formats
	namesView, err := sv.GetRootCss(GetRootCssOptions{Format: "names"}, doc)
	if err != nil || namesView["varsCount"] != 0 || !slices.Equal(namesView["definedClasses"].([]string), []string{"card"}) {
		t.Fatalf("unexpected GetRootCss names view: %+v, err=%v", namesView, err)
	}

	// Replace with empty css -> drops .card from n1
	dropRes, err := sv.UpdateRootCss(ctx, UpdateRootCssOptions{
		CSS:     strPtr(""),
		Replace: true,
	}, "mcp")
	if err != nil {
		t.Fatalf("UpdateRootCss replace failed: %v", err)
	}
	if dropRes["removedFromLayers"] != 1 || len(doc.Nodes["n1"].Classes) != 0 {
		t.Fatalf("expected .card stripped from n1: %+v, classes=%v", dropRes, doc.Nodes["n1"].Classes)
	}

	// ImportRootCss from src2
	impRes, err := sv.ImportRootCss(ctx, ImportRootCssOptions{
		SourceProjectID: "src2",
		Mode:            "merge",
		Classes:         []string{"btn"},
	}, "mcp")
	if err != nil {
		t.Fatalf("ImportRootCss failed: %v", err)
	}
	if impRes["varsImported"] != 1 || impRes["rulesImported"] != 1 {
		t.Fatalf("unexpected ImportRootCss result: %+v", impRes)
	}

	// ApplyDesignTokens
	tokRes, err := sv.ApplyDesignTokens(ctx, ApplyDesignTokensOptions{
		Tokens: map[string]any{
			"space": map[string]any{"md": map[string]any{"$value": "16px", "$type": "dimension"}},
		},
	}, "mcp")
	if err != nil || tokRes["imported"] != 1 || doc.RootCss.Vars["--space-md"] != "16px" {
		t.Fatalf("ApplyDesignTokens failed: %+v, vars=%v, err=%v", tokRes, doc.RootCss.Vars, err)
	}

	// Icons register / list / delete
	regRes, err := sv.RegisterIcons(context.Background(), RegisterIconsOptions{
		Name: "star",
		SVG:  `<svg viewBox="0 0 24 24"><path d="M12 2L15 9H22L16 14L18 21L12 17L6 21L8 14L2 9H9Z"/></svg>`,
	}, "mcp")
	if err != nil || regRes["total"] != 1 {
		t.Fatalf("RegisterIcons failed: %+v, err=%v", regRes, err)
	}
	iconsList := sv.ListIcons(doc)
	if len(iconsList) != 1 || iconsList[0].Name != "star" || iconsList[0].Shapes != 1 {
		t.Fatalf("ListIcons unexpected: %+v", iconsList)
	}
	delRes, err := sv.DeleteIcon(context.Background(), "star", "mcp")
	if err != nil || delRes["deleted"] != "star" || delRes["total"] != 0 {
		t.Fatalf("DeleteIcon failed: %+v, err=%v", delRes, err)
	}
}
