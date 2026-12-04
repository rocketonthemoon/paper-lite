package main

import "testing"

func TestParsePort(t *testing.T) {
	for raw, want := range map[string]int{"": 3000, " 8080 ": 8080, "0": 0, "65535": 65535} {
		if got, err := parsePort(raw); err != nil || got != want {
			t.Errorf("parsePort(%q)=%d,%v want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{"80a", "-1", "65536", "three thousand"} {
		if _, err := parsePort(raw); err == nil {
			t.Errorf("parsePort(%q) accepted an invalid port", raw)
		}
	}
}
