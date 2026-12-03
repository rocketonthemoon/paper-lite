package designtokens

import (
	"reflect"
	"regexp"
	"testing"

	"github.com/rocketonthemoon/weft/internal/types"
)

func boolPtr(b bool) *bool { return &b }

func containsPattern(list []string, pat string) bool {
	re := regexp.MustCompile(pat)
	for _, s := range list {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

func TestDesignTokensExportImportRoundTrip(t *testing.T) {
	doc := &types.Doc{
		RootCss: types.RootCss{
			Vars: map[string]string{
				"--color-primary": "#0000ff",
				"--color-accent":  "var(--color-primary)",
				"--radius":        "12px",
				"--radius-lg":     "20px",
				"--space-4":       "16px",
				"--font-ui":       "'Geist', sans-serif",
			},
			Rules: []types.RootCssRule{},
		},
	}

	tokens := ExportDesignTokens(doc)
	colorGrp := tokens["color"].(map[string]any)
	if colorGrp["primary"].(map[string]any)["$type"] != "color" {
		t.Fatalf("expected color type, got %+v", colorGrp["primary"])
	}
	if colorGrp["accent"].(map[string]any)["$value"] != "{color.primary}" {
		t.Fatalf("expected alias, got %+v", colorGrp["accent"])
	}
	radiusGrp := tokens["radius"].(map[string]any)
	if radiusGrp["$root"].(map[string]any)["$value"] != "12px" {
		t.Fatalf("expected $root value 12px, got %+v", radiusGrp["$root"])
	}
	if radiusGrp["lg"].(map[string]any)["$value"] != "20px" {
		t.Fatalf("expected lg value 20px, got %+v", radiusGrp["lg"])
	}
	if tokens["font"].(map[string]any)["ui"].(map[string]any)["$type"] != "fontFamily" {
		t.Fatalf("expected fontFamily type")
	}

	reimported, err := ImportDesignTokens(tokens)
	if err != nil {
		t.Fatalf("ImportDesignTokens failed: %v", err)
	}
	if !reflect.DeepEqual(reimported.Vars, doc.RootCss.Vars) {
		t.Fatalf("round-trip mismatch:\ngot:  %#v\nwant: %#v", reimported.Vars, doc.RootCss.Vars)
	}

	dtcg, err := ImportDesignTokens(map[string]any{
		"spacing": map[string]any{
			"$type": "dimension",
			"sm":    map[string]any{"$value": map[string]any{"value": 8, "unit": "px"}},
		},
		"brand": map[string]any{
			"$type": "color",
			"base":  map[string]any{"$value": map[string]any{"colorSpace": "srgb", "components": []any{1, 0, 0}}},
			"alias": map[string]any{"$value": "{brand.base}"},
		},
		"heading": map[string]any{
			"$type": "typography",
			"$value": map[string]any{
				"fontFamily": []any{"Inter", "sans-serif"},
				"fontSize":   map[string]any{"value": 24, "unit": "px"},
			},
		},
	})
	if err != nil {
		t.Fatalf("dtcg import failed: %v", err)
	}
	if dtcg.Vars["--spacing-sm"] != "8px" ||
		dtcg.Vars["--brand-base"] != "#ff0000" ||
		dtcg.Vars["--brand-alias"] != "var(--brand-base)" ||
		dtcg.Vars["--heading-font-family"] != "Inter, sans-serif" ||
		dtcg.Vars["--heading-font-size"] != "24px" {
		t.Fatalf("unexpected dtcg vars: %#v", dtcg.Vars)
	}
}

func TestAnalyzeDesignLint(t *testing.T) {
	p1 := "p1"
	doc := &types.Doc{
		Pages: []string{p1},
		Nodes: map[string]*types.Layer{
			p1: {ID: p1, Children: []string{"n1"}},
			"n1": {
				ID:       "n1",
				Name:     "Card",
				ParentID: &p1,
				Styles: map[string]string{
					"padding":         "12px 16px",
					"borderRadius":    "10px",
					"fontSize":        "19px",
					"color":           "rgb(0, 0, 255)",
					"backgroundColor": "#ff00ff",
				},
			},
		},
		RootCss: types.RootCss{
			Vars: map[string]string{
				"--color-primary": "#0000ff",
				"--space-3":       "12px",
				"--space-4":       "16px",
				"--radius-md":     "8px",
				"--font-size-md":  "16px",
			},
		},
	}

	hints := AnalyzeDesignLint([]string{"n1"}, doc, LintOptions{})
	if !containsPattern(hints, `12px 16px repeats root variable values`) {
		t.Errorf("missing shorthand hint in %v", hints)
	}
	if !containsPattern(hints, `borderRadius: 10px doesn't use a radius token`) {
		t.Errorf("missing radius hint in %v", hints)
	}
	if !containsPattern(hints, `fontSize: 19px doesn't use a font-size token`) {
		t.Errorf("missing fontSize hint in %v", hints)
	}
	if !containsPattern(hints, `color: rgb\(0, 0, 255\) matches the root variable --color-primary`) {
		t.Errorf("missing color match hint in %v", hints)
	}
	if !containsPattern(hints, `backgroundColor: #ff00ff doesn't use a color token`) {
		t.Errorf("missing color token hint in %v", hints)
	}

	if noLint := AnalyzeDesignLint([]string{"n1"}, doc, LintOptions{Lint: boolPtr(false)}); len(noLint) != 0 {
		t.Fatalf("expected empty hints with lint=false, got %v", noLint)
	}
}

func TestAnalyzeDesignLintCategoriesAndUnknownVars(t *testing.T) {
	p1 := "p1"
	run := func(styles map[string]string, opts LintOptions) []string {
		doc := &types.Doc{
			Pages: []string{p1},
			Nodes: map[string]*types.Layer{
				p1:   {ID: p1, Children: []string{"n1"}},
				"n1": {ID: "n1", Name: "Box", ParentID: &p1, Styles: styles},
			},
			RootCss: types.RootCss{
				Vars: map[string]string{
					"--radius-lg":    "18px",
					"--radius-md":    "12px",
					"--fs-md":        "16px",
					"--space-3":      "12px",
					"--color-x":      "#123456",
					"--shadow-float": "0 8px 24px rgba(0,0,0,.12)",
					"--size-18":      "18px",
				},
			},
		}
		return AnalyzeDesignLint([]string{"n1"}, doc, opts)
	}

	h := run(map[string]string{"fontSize": "18px"}, LintOptions{})
	if containsPattern(h, `--radius-lg`) {
		t.Fatalf("fontSize suggested radius-lg: %v", h)
	}
	if !containsPattern(h, `fontSize: 18px is the root variable --size-18`) {
		t.Fatalf("expected uncategorized --size-18 match: %v", h)
	}

	h = run(map[string]string{"gap": "12px"}, LintOptions{})
	if !containsPattern(h, `gap: 12px is the root variable --space-3; use var\(--space-3\)`) {
		t.Fatalf("expected --space-3 match: %v", h)
	}
	if containsPattern(h, `--radius-md`) {
		t.Fatalf("gap suggested --radius-md: %v", h)
	}

	h = run(map[string]string{"color": "var(--missing)", "colour": "red"}, LintOptions{Lint: boolPtr(false)})
	if !containsPattern(h, `var\(--missing\) isn't defined`) {
		t.Fatalf("expected undefined var hint even when lint=false: %v", h)
	}
	if !containsPattern(h, `colour isn't a CSS property.*did you mean color`) {
		t.Fatalf("expected typo suggestion: %v", h)
	}
}
