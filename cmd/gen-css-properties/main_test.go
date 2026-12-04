package main

import (
	"slices"
	"strings"
	"testing"
)

func TestParsePropertiesAndFormatGoFile(t *testing.T) {
	dom := `<html><body><pre id="out">[&quot;width&quot;,&quot;color&quot;,&quot;backgroundColor&quot;,&quot;color&quot;]</pre></body></html>`
	names, err := parsePropertiesFromDOM(dom)
	if err != nil {
		t.Fatalf("parsePropertiesFromDOM failed: %v", err)
	}
	want := []string{"backgroundColor", "color", "width"}
	if !slices.Equal(names, want) {
		t.Fatalf("got %v, want %v", names, want)
	}

	src := string(formatGoFile(names))
	for _, sub := range []string{
		"package model",
		`"backgroundColor": {},`,
		`"color": {},`,
		`"width": {},`,
		"func IsKnownCSSProperty(name string) bool",
	} {
		if !strings.Contains(src, sub) {
			t.Fatalf("generated source missing %q:\n%s", sub, src)
		}
	}
}
