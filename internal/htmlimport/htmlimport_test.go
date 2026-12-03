package htmlimport

import (
	"slices"
	"strings"
	"testing"
)

func TestParseInlineStyle(t *testing.T) {
	styles := ParseInlineStyle(
		`color: #0000ff !important; background-image: url('data:image/svg+xml;utf8,<svg/>'); -webkit-backdrop-filter: blur(8px); --token: 4px; font-size: 16px;`,
	)
	want := map[string]string{
		"color":                "#0000ff",
		"backgroundImage":      "url('data:image/svg+xml;utf8,<svg/>')",
		"WebkitBackdropFilter": "blur(8px)",
		"fontSize":             "16px",
	}
	if len(styles) != len(want) {
		t.Fatalf("got %#v, want %#v", styles, want)
	}
	for k, v := range want {
		if styles[k] != v {
			t.Errorf("styles[%q] = %q, want %q", k, styles[k], v)
		}
	}
}

func TestHTMLToSpecsLayoutAliasesSVGAndMixedText(t *testing.T) {
	specs, warnings := HTMLToSpecs(`
		<!-- ignored comment -->
		<script>alert(1)</script>
		<section data-name="Hero Card" class="hero" onclick="bad()" style="display:flex; flex-direction:column; gap:12px">
			<h1>Welcome <b>team</b> today</h1>
			<svg viewBox="0 0 24 24"><defs><path d="M1 1 L10 10"/></defs></svg>
			<img src="https://example.com/a.png" alt="Preview">
		</section>
	`)
	if len(specs) != 1 {
		t.Fatalf("expected 1 root spec, got %d", len(specs))
	}
	if len(warnings) != 1 || warnings[0] != `Event handler attribute "onclick" isn't allowed; dropped` {
		t.Fatalf("unexpected warnings: %#v", warnings)
	}
	root := specs[0]
	if !slices.Equal(root.Classes, []string{"hero"}) {
		t.Fatalf("unexpected classes: %#v", root.Classes)
	}
	if root.Name != "Hero Card" || root.Tag != "section" || root.Styles["flexDirection"] != "column" {
		t.Fatalf("unexpected root: %+v", root)
	}
	if len(root.Children) != 3 {
		t.Fatalf("expected 3 children, got %d", len(root.Children))
	}

	h1 := root.Children[0]
	if h1.Tag != "h1" || len(h1.Children) != 3 {
		t.Fatalf("unexpected h1: %+v", h1)
	}
	if h1.Children[0].Text != "Welcome " || h1.Children[1].Tag != "strong" || h1.Children[1].Text != "team" || h1.Children[2].Text != " today" {
		t.Fatalf("unexpected h1 mixed children: %+v", h1.Children)
	}

	svg := root.Children[1]
	if svg.Tag != "svg" || svg.Attrs["viewBox"] != "0 0 24 24" || len(svg.Children) != 1 || svg.Children[0].Tag != "g" {
		t.Fatalf("unexpected svg: %+v", svg)
	}

	img := root.Children[2]
	if img.Tag != "img" || img.Attrs["alt"] != "Preview" {
		t.Fatalf("unexpected img: %+v", img)
	}
}

func TestHTMLToSpecsLossyWarningsAndComponentsAndIcons(t *testing.T) {
	specs, warnings := HTMLToSpecs(`<b>x</b><i>y</i><table><tr><td>a</td><td>b</td></tr></table><table></table><input>`)
	if len(specs) != 5 {
		t.Fatalf("expected 5 specs, got %d", len(specs))
	}
	gotTags := []string{specs[0].Tag, specs[1].Tag, specs[2].Tag, specs[3].Tag, specs[4].Tag}
	wantTags := []string{"strong", "em", "div", "div", "div"}
	if !slices.Equal(gotTags, wantTags) {
		t.Fatalf("tags = %v, want %v", gotTags, wantTags)
	}
	countSub := func(sub string) int {
		n := 0
		for _, w := range warnings {
			if strings.Contains(w, sub) {
				n++
			}
		}
		return n
	}
	if countSub("<table>") != 1 || countSub("<td>") != 1 || countSub("<tr>") != 1 || countSub("<input>") != 1 {
		t.Fatalf("unexpected warnings counts: %v", warnings)
	}
	if countSub("<b>") != 0 || countSub("<i>") != 0 {
		t.Fatalf("b/i should map silently, got %v", warnings)
	}
	if _, w := HTMLToSpecs(`<b>bold</b><em>e</em>`); len(w) != 0 {
		t.Fatalf("expected no warnings, got %v", w)
	}

	compSpecs, _ := HTMLToSpecs(`<div data-component="hero-card"><span data-slot="title">Hi</span></div>`)
	if len(compSpecs) != 1 || compSpecs[0].Component != "hero-card" || compSpecs[0].Children[0].Slot != "title" {
		t.Fatalf("unexpected component/slot parse: %+v", compSpecs)
	}

	iconSpecs, iconWarns := HTMLToSpecs(`<div><icon name="nf-n" width="16" style="opacity: 0.8" /><span>After</span></div>`)
	if len(iconWarns) != 0 || len(iconSpecs) != 1 || len(iconSpecs[0].Children) != 2 {
		t.Fatalf("self-closing icon failed: specs=%+v warns=%v", iconSpecs, iconWarns)
	}
	ic := iconSpecs[0].Children[0]
	if ic.Tag != "icon" || ic.IconName != "nf-n" || ic.Attrs["width"] != "16" || ic.Styles["opacity"] != "0.8" {
		t.Fatalf("unexpected icon spec: %+v", ic)
	}
}
