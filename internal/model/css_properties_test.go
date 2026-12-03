package model

import "testing"

func TestCSSProperties(t *testing.T) {
	for _, valid := range []string{"display", "backgroundColor", "WebkitLineClamp", "zIndex", "gridTemplateColumns"} {
		if !IsKnownCSSProperty(valid) {
			t.Errorf("expected %q to be a known CSS property", valid)
		}
	}
	for _, invalid := range []string{"colour", "textColour", "font-size", "notARealProp"} {
		if IsKnownCSSProperty(invalid) {
			t.Errorf("expected %q not to be a known CSS property", invalid)
		}
	}
	if len(CSSProperties) < 500 {
		t.Fatalf("unexpectedly small CSSProperties count: %d", len(CSSProperties))
	}
}
