package audit

import (
	"math"
	"slices"
	"strings"
	"testing"
)

func TestAuditWCAGContrastAndScript(t *testing.T) {
	fams := ExtractCustomFontFamilies(`'Bebas Neue', 'Inter', system-ui, sans-serif`)
	if !slices.Equal(fams, []string{"Bebas Neue", "Inter"}) {
		t.Fatalf("unexpected families: %v", fams)
	}
	if got := ExtractCustomFontFamilies(`system-ui, -apple-system, sans-serif`); len(got) != 0 {
		t.Fatalf("expected empty families, got %v", got)
	}

	c1 := ParseRgbaColor("rgb(255, 0, 128)")
	if c1 == nil || *c1 != (Rgba{R: 255, G: 0, B: 128, A: 1}) {
		t.Fatalf("unexpected parseRgba: %+v", c1)
	}
	c2 := ParseRgbaColor("rgba(0, 0, 0, 0.5)")
	if c2 == nil || *c2 != (Rgba{R: 0, G: 0, B: 0, A: 0.5}) {
		t.Fatalf("unexpected parseRgba: %+v", c2)
	}
	if ParseRgbaColor("not-a-color") != nil {
		t.Fatal("expected nil for invalid color")
	}

	half := BlendColor(Rgba{R: 0, G: 0, B: 0, A: 0.5}, Rgba{R: 255, G: 255, B: 255, A: 1})
	if math.Round(half.R) != 128 {
		t.Fatalf("expected blended R=128, got %v", half.R)
	}

	r := ContrastRatio("rgb(0, 0, 0)", "rgb(255, 255, 255)")
	if r == nil || *r != 21 {
		t.Fatalf("expected contrast 21, got %v", r)
	}
	r2 := ContrastRatio("rgb(153, 153, 153)", "rgb(255, 255, 255)")
	if r2 == nil || *r2 >= 4.5 {
		t.Fatalf("expected < 4.5, got %v", r2)
	}
	r3 := ContrastRatio("rgba(0, 0, 0, 0.5)", "rgb(255, 255, 255)")
	if r3 == nil || *r3 >= 4.5 {
		t.Fatalf("expected < 4.5, got %v", r3)
	}

	if !IsLargeText("24px", "400") || !IsLargeText("19px", "700") || IsLargeText("16px", "400") {
		t.Fatal("IsLargeText mismatch")
	}

	script := BuildDomAuditScript(DomAuditOptions{ArtboardID: "ab123456", Width: 390, CheckContrast: true})
	for _, needle := range []string{"ab123456", "brokenImages", "lowContrast", "missingGlyphs", "getNotdef", "isBackdropLayer"} {
		if !strings.Contains(script, needle) {
			t.Errorf("script missing %q", needle)
		}
	}
}
