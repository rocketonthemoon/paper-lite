package icons

import (
	"strings"
	"testing"

	"github.com/rocketonthemoon/weft/internal/htmlimport"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

func TestParseSvgIconAndExpandIconSpecs(t *testing.T) {
	icon, err := ParseSvgIcon("nf-n", `<svg viewBox="0 0 24 24" width="24" height="24" fill="none"><path d="M4 2V22M20 2V22" stroke="#e50914" stroke-width="4"/></svg>`)
	if err != nil {
		t.Fatalf("ParseSvgIcon failed: %v", err)
	}
	if icon.Name != "nf-n" || icon.ViewBox != "0 0 24 24" || len(icon.Children) != 1 {
		t.Fatalf("unexpected icon: %+v", icon)
	}

	if _, err := ParseSvgIcon("bad name", `<svg><path d="M0 0"/></svg>`); err == nil || !strings.Contains(err.Error(), "letters, digits") {
		t.Fatalf("expected invalid name error, got %v", err)
	}
	if _, err := ParseSvgIcon("bad-url", `<svg><path d="M0 0" fill="url(#g)"/></svg>`); err == nil || !strings.Contains(strings.ToLower(err.Error()), "unsafe") {
		t.Fatalf("expected unsafe url error, got %v", err)
	}
	if _, err := ParseSvgIcon("bad-script", `<svg><script>alert(1)</script></svg>`); err == nil || !strings.Contains(strings.ToLower(err.Error()), "unsafe") {
		t.Fatalf("expected unsafe script error, got %v", err)
	}
	if _, err := ParseSvgIcon("bad-use", `<svg><use href="#x"/></svg>`); err == nil || !strings.Contains(strings.ToLower(err.Error()), "unsafe") {
		t.Fatalf("expected unsafe use error, got %v", err)
	}

	specs, warnings := htmlimport.HTMLToSpecs(`<div><icon name="nf-n" width="16" style="opacity: 0.8" /><icon name="missing" /><span>Title</span></div>`)
	expanded := ExpandIconSpecs(specs, map[string]types.Icon{"nf-n": icon}, &warnings)
	if len(expanded) != 1 || len(expanded[0].Children) != 2 {
		t.Fatalf("expected 1 div with 2 children, got %+v", expanded)
	}
	if expanded[0].Children[0].Tag != "svg" || expanded[0].Children[0].Attrs["width"] != "16" || expanded[0].Children[0].Styles["opacity"] != "0.8" {
		t.Fatalf("unexpected expanded icon: %+v", expanded[0].Children[0])
	}
	if expanded[0].Children[1].Tag != "span" {
		t.Fatalf("expected span sibling, got %+v", expanded[0].Children[1])
	}
	foundWarn := false
	for _, w := range warnings {
		if strings.Contains(w, "missing") && strings.Contains(w, "isn't registered") {
			foundWarn = true
		}
	}
	if !foundWarn {
		t.Fatalf("expected missing icon warning, got %v", warnings)
	}

	// Ensure icon round-trips through NormalizeIcons
	normIcons, err := model.NormalizeIcons(map[string]any{
		"nf-n": map[string]any{
			"name":     icon.Name,
			"attrs":    map[string]any{"viewBox": icon.ViewBox, "width": "24", "height": "24", "fill": "none"},
			"children": []any{map[string]any{"tag": "path", "attrs": map[string]any{"d": "M4 2V22M20 2V22"}}},
		},
	}, nil)
	if err != nil || normIcons["nf-n"].ViewBox != "0 0 24 24" {
		t.Fatalf("NormalizeIcons failed: %+v, err=%v", normIcons, err)
	}
}
