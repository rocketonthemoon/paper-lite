package model

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rocketonthemoon/weft/internal/rootcss"
	"github.com/rocketonthemoon/weft/internal/types"
)

func TestCleanTag(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"DIV", "div"},
		{"Section", "section"},
		{"", "div"},
		{"svg", "svg"},
	}
	for _, c := range cases {
		got, err := CleanTag(c.in)
		if err != nil || got != c.want {
			t.Fatalf("CleanTag(%q) = (%q, %v), want %q", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{"script", "iframe"} {
		if _, err := CleanTag(bad); err == nil {
			t.Fatalf("expected error for tag %q", bad)
		}
	}
}

func TestMergeStyles(t *testing.T) {
	s1, err := MergeStyles(nil, map[string]any{
		"width":      320,
		"height":     "auto",
		"opacity":    0.5,
		"fontWeight": 600,
		"zIndex":     2,
	})
	if err != nil {
		t.Fatalf("MergeStyles s1 failed: %v", err)
	}
	want1 := types.StyleMap{
		"width":      "320px",
		"height":     "auto",
		"opacity":    "0.5",
		"fontWeight": "600",
		"zIndex":     "2",
	}
	if !reflect.DeepEqual(s1, want1) {
		t.Fatalf("s1 = %+v, want %+v", s1, want1)
	}

	s2, err := MergeStyles(s1, map[string]any{
		"width":           nil,
		"height":          "",
		"backgroundColor": "#0000ff",
	})
	if err != nil {
		t.Fatalf("MergeStyles s2 failed: %v", err)
	}
	want2 := types.StyleMap{
		"opacity":         "0.5",
		"fontWeight":      "600",
		"zIndex":          "2",
		"backgroundColor": "#0000ff",
	}
	if !reflect.DeepEqual(s2, want2) {
		t.Fatalf("s2 = %+v, want %+v", s2, want2)
	}

	badCases := []struct {
		patch   map[string]any
		wantSub string
	}{
		{map[string]any{"font-size": "12px"}, "camelCase"},
		{map[string]any{"width": math.Inf(1)}, "Invalid number"},
		{map[string]any{"color": "red; background:url(x)"}, "Unsafe value"},
		{map[string]any{"backgroundImage": "javascript:alert(1)"}, "Unsafe value"},
		{map[string]any{"width": "expression(alert(1))"}, "Unsafe value"},
	}
	for _, bc := range badCases {
		_, err := MergeStyles(nil, bc.patch)
		if err == nil || !strings.Contains(err.Error(), bc.wantSub) {
			t.Fatalf("MergeStyles(%v) err = %v, want substring %q", bc.patch, err, bc.wantSub)
		}
	}
}

func TestMergeAttrs(t *testing.T) {
	a, err := MergeAttrs(nil, map[string]any{"href": "https://example.com", "alt": "logo"}, "a")
	if err != nil || !reflect.DeepEqual(a, types.StyleMap{"href": "https://example.com", "alt": "logo"}) {
		t.Fatalf("unexpected a: %+v, %v", a, err)
	}
	a2, err := MergeAttrs(a, map[string]any{"href": nil}, "a")
	if err != nil || !reflect.DeepEqual(a2, types.StyleMap{"alt": "logo"}) {
		t.Fatalf("unexpected a2: %+v, %v", a2, err)
	}

	okURLs := []string{
		"./tools.html", "../tools.html", "tools.html", "docs/intro.html",
		"/about", "#section", "https://x.dev",
		"http://localhost:3000/api/assets/abc.png",
		"https://example.com:8443/wiki/File:Logo.png",
		"http://[::1]:3000/a.png",
		"data:image/png;base64,AAA",
	}
	for _, ok := range okURLs {
		got, err := MergeAttrs(nil, map[string]any{"src": ok}, "img")
		if err != nil || got["src"] != ok {
			t.Fatalf("should accept %q: got (%+v, %v)", ok, got, err)
		}
	}

	badURLs := []string{
		"javascript:alert(1)", "vbscript:msgbox(1)", "mailto:foo@bar", "tel:+1234567890",
		"file:///etc/passwd", "http://javascript:alert(1)", "data:audio/wav;base64,AAA",
		"..", "foo bar.html",
	}
	for _, bad := range badURLs {
		_, err := MergeAttrs(nil, map[string]any{"href": bad}, "a")
		if err == nil || !strings.Contains(err.Error(), "Unsafe URL") {
			t.Fatalf("should reject %q with Unsafe URL, got %v", bad, err)
		}
	}

	svg, err := MergeAttrs(nil, map[string]any{"viewBox": "0 0 32 32", "fill": "#0000ff", "stroke-width": "2"}, "svg")
	if err != nil || !reflect.DeepEqual(svg, types.StyleMap{"viewBox": "0 0 32 32", "fill": "#0000ff", "stroke-width": "2"}) {
		t.Fatalf("svg attrs failed: %+v %v", svg, err)
	}
	if _, err := MergeAttrs(nil, map[string]any{"href": "#bad"}, "svg"); err == nil {
		t.Fatalf("expected error for href on svg")
	}
	if _, err := MergeAttrs(nil, map[string]any{"fill": "url(#grad)"}, "path"); err == nil {
		t.Fatalf("expected error for url() in SVG fill")
	}

	// Semantic attributes and target="_blank" noopener enforcement.
	sem, err := MergeAttrs(nil, map[string]any{
		"type": "button", "role": "switch", "aria-label": "Toggle dark mode",
		"aria-pressed": "false", "title": "Hi", "tabindex": "0",
	}, "button")
	if err != nil || sem["type"] != "button" || sem["aria-label"] != "Toggle dark mode" {
		t.Fatalf("semantic attrs failed: %+v %v", sem, err)
	}
	blank, err := MergeAttrs(nil, map[string]any{"href": "https://x.dev", "target": "_blank"}, "a")
	if err != nil || blank["rel"] != "noopener noreferrer" {
		t.Fatalf("target=_blank rel failed: %+v %v", blank, err)
	}
	for _, bad := range []string{"onclick", "onmouseover", "style", "id", "class", "aria-", "data-x"} {
		if _, err := MergeAttrs(nil, map[string]any{bad: "1"}, "div"); err == nil {
			t.Fatalf("expected rejection for %q", bad)
		}
	}
}

func TestLenientMergeAndNormalizeProject(t *testing.T) {
	var warnings []string
	res := LenientMerge(MergeStyles, map[string]any{
		"width":   100,
		"bad-key": 12,
		"color":   "#0a0b0d",
		"height":  "x;y",
	}, &warnings, "Card")
	if !reflect.DeepEqual(res, types.StyleMap{"width": "100px", "color": "#0a0b0d"}) {
		t.Fatalf("LenientMerge res = %+v", res)
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], "Card:") {
		t.Fatalf("LenientMerge warnings = %+v", warnings)
	}

	if got := CleanName("   ", "Untitled"); got != "Untitled" {
		t.Fatalf("CleanName blank = %q", got)
	}
	if got := CleanName(strings.Repeat("a", 200), "Untitled"); len(got) != 120 {
		t.Fatalf("CleanName len = %d", len(got))
	}

	p := EmptyProject("abcd1234", "  Demo  ")
	if p.ID != "abcd1234" || p.Name != "Demo" || len(p.Pages) != 1 || p.Nodes[p.RootID].Name != "Page 1" {
		t.Fatalf("EmptyProject unexpected: %+v", p)
	}

	var normWarnings []string
	legacy, err := NormalizeProject(map[string]any{
		"rootId": "root",
		"nodes": map[string]any{
			"root": map[string]any{"id": "root", "name": "Main", "tag": "div", "children": []any{"ab1", "missing", "ab1"}},
			"ab1":  map[string]any{"id": "ab1", "name": "Hero", "tag": "script", "children": []any{}, "text": "Hello", "styles": map[string]any{"width": 390, "bad": "{bad}"}},
		},
	}, NormalizeOptions{ID: "proj1", Warnings: &normWarnings})
	if err != nil {
		t.Fatalf("NormalizeProject failed: %v", err)
	}
	if !slices.Equal(legacy.Pages, []string{"root"}) ||
		!slices.Equal(legacy.Nodes["root"].Children, []string{"ab1"}) ||
		legacy.Nodes["ab1"].Tag != "div" ||
		!reflect.DeepEqual(legacy.Nodes["ab1"].Styles, types.StyleMap{"width": "390px"}) ||
		len(normWarnings) != 2 {
		t.Fatalf("NormalizeProject legacy mismatch: %+v warnings=%v", legacy, normWarnings)
	}

	if _, err := NormalizeProject(map[string]any{"nodes": map[string]any{}}, NormalizeOptions{}); err == nil || !strings.Contains(err.Error(), "no pages") {
		t.Fatalf("expected no pages error, got %v", err)
	}
	if _, err := NormalizeProject(nil, NormalizeOptions{}); err == nil || !strings.Contains(err.Error(), "nodes object") {
		t.Fatalf("expected nodes object error, got %v", err)
	}
}

func TestNormalizeLinkedAndComments(t *testing.T) {
	doc, err := NormalizeProject(map[string]any{
		"rootId": "root",
		"nodes": map[string]any{
			"root": map[string]any{"id": "root", "name": "Main", "tag": "div", "children": []any{}},
		},
		"comments": []any{
			map[string]any{
				"id": "c1", "nodeId": "gone1", "pageId": "root", "layerName": "Deleted card",
				"status": "resolved", "resolvedAt": "2026-01-02T00:00:00.000Z",
				"messages": []any{map[string]any{"text": "hi"}},
			},
			map[string]any{
				"id": "c2", "nodeId": "n2", "pageId": "../../x", "layerName": 42,
				"messages": []any{map[string]any{"text": "yo"}},
			},
		},
	}, NormalizeOptions{ID: "p1"})
	if err != nil {
		t.Fatalf("NormalizeProject comments failed: %v", err)
	}
	kept, cleaned := doc.Comments[0], doc.Comments[1]
	if kept.PageID != "root" || kept.LayerName != "Deleted card" || kept.ResolvedAt != "2026-01-02T00:00:00.000Z" {
		t.Fatalf("kept comment mismatch: %+v", kept)
	}
	if cleaned.PageID != "" || cleaned.LayerName != "" {
		t.Fatalf("cleaned comment should drop invalid pageId/layerName: %+v", cleaned)
	}

	for _, order := range [][]any{{"desk", "mob"}, {"mob", "desk"}} {
		linkedDoc, err := NormalizeProject(map[string]any{
			"pages":  []any{"p1"},
			"rootId": "p1",
			"nodes": map[string]any{
				"p1": map[string]any{"id": "p1", "name": "Page 1", "tag": "div", "children": order},
				"desk": map[string]any{
					"id": "desk", "name": "Desktop", "tag": "div", "parentId": "p1",
					"linkedGroupId": "grp1", "previewWidths": []any{1280, -10, 1440},
					"children": []any{"hero", "ghostChild"},
				},
				"mob": map[string]any{
					"id": "mob", "name": "Mobile", "tag": "div", "parentId": "p1",
					"linkedGroupId": "grp1",
					"children":      []any{"hero", "hero", "ghostChild"},
				},
				"hero": map[string]any{
					"id": "hero", "name": "Hero", "tag": "section", "parentId": "desk",
					"linkedGroupId": "grp1", "children": []any{"copy"},
				},
				"copy": map[string]any{
					"id": "copy", "name": "Copy", "tag": "p", "parentId": "hero",
					"linkedGroupId": "grp1", "text": "Hi", "children": []any{},
				},
			},
		}, NormalizeOptions{ID: "linkedproj"})
		if err != nil {
			t.Fatalf("linked normalize failed: %v", err)
		}
		if !slices.Equal(linkedDoc.Nodes["desk"].Children, []string{"hero"}) ||
			!slices.Equal(linkedDoc.Nodes["mob"].Children, []string{"hero"}) ||
			!slices.Equal(linkedDoc.Nodes["desk"].PreviewWidths, []int{1280, 1440}) {
			t.Fatalf("linked doc mismatch for order %v: %+v", order, linkedDoc.Nodes["desk"])
		}
	}
}

func TestMergeAndAnalyzeRootCss(t *testing.T) {
	cssText := `:root { --accent: #4c7dff; --unused: #999; --indirect: var(--accent); }
.card { padding: 16px; color: var(--indirect); }
.unused { margin: 8px; }`
	merged, err := MergeRootCss(nil, RootCssPatch{CSS: &cssText}, false)
	if err != nil {
		t.Fatalf("MergeRootCss failed: %v", err)
	}
	p1 := "p1"
	nodes := map[string]*types.Layer{
		"p1": {ID: "p1", Name: "Page", Tag: "div", ParentID: nil, Children: []string{"n1"}},
		"n1": {ID: "n1", Name: "Card", Tag: "div", ParentID: &p1, Classes: []string{"card"}},
	}
	usage := AnalyzeRootCssUsage(&merged, nodes)
	if usage.Usage["card"] != 1 || !slices.Equal(usage.UnusedClasses, []string{"unused"}) || !slices.Equal(usage.UnusedVars, []string{"--unused"}) {
		t.Fatalf("AnalyzeRootCssUsage mismatch: %+v", usage)
	}
	pruned := PruneUnusedRootCss(&merged, nodes)
	if len(pruned.Rules) != 1 || pruned.Rules[0].Selector != ".card" || len(pruned.Vars) != 2 {
		t.Fatalf("PruneUnusedRootCss mismatch: %+v", pruned)
	}
	if !strings.Contains(rootcss.ToText(&pruned), ".card") {
		t.Fatalf("ToText missing .card")
	}
}
