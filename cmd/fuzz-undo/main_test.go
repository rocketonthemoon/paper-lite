package main

import "testing"

func TestFuzzUndoSmoke(t *testing.T) {
	baseURL, cleanup, err := startTempServer()
	if err != nil {
		t.Fatalf("startTempServer: %v", err)
	}
	defer cleanup()

	ok, err := runSeed(baseURL, 1, 50, true)
	if err != nil {
		t.Fatalf("runSeed error: %v", err)
	}
	if !ok {
		t.Fatalf("fuzzer invariant check failed")
	}
}
