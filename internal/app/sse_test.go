package app

import (
	"testing"
	"time"
)

// A client that stops reading must be disconnected (so its browser reconnects with a full snapshot), not
// left connected with events silently missing.
func TestSSEHubDisconnectsLaggingClient(t *testing.T) {
	h := NewSSEHub(nil)
	slow := h.AddClient(true)
	fast := h.AddClient(true)

	received := 0
	done := make(chan struct{})
	ack := make(chan struct{})
	go func() {
		defer close(done)
		for range fast.Messages() {
			received++
			ack <- struct{}{}
		}
	}()

	// Wait for the reading client to take each event, so only the client that never reads can fall behind
	// (under -race on a busy machine a free-running reader can lag 256 events too).
	const n = 1000
	for i := 0; i < n; i++ {
		h.SendEvent("comments", map[string]any{"i": i})
		select {
		case <-ack:
		case <-time.After(5 * time.Second):
			t.Fatalf("reading client stopped receiving at event %d", i)
		}
	}

	// The slow client's channel holds what was queued before it overflowed, then is closed.
	drained := 0
	timeout := time.After(5 * time.Second)
	for open := true; open; {
		select {
		case _, ok := <-slow.Messages():
			if !ok {
				open = false
				break
			}
			drained++
		case <-timeout:
			t.Fatalf("lagging client was not disconnected (drained %d events)", drained)
		}
	}
	if drained >= n {
		t.Fatalf("slow client got all %d events; expected it to overflow", drained)
	}
	if got := h.ClientCount(); got != 1 {
		t.Fatalf("ClientCount=%d after dropping the lagging client, want 1", got)
	}

	fast.Close()
	<-done
	if received == 0 {
		t.Fatalf("reading client received nothing")
	}
}

func TestSSEHubKeepsUpToDateClient(t *testing.T) {
	h := NewSSEHub(nil)
	c := h.AddClient(false)
	for i := 0; i < 100; i++ {
		h.SendEvent("history", i)
	}
	for i := 0; i < 100; i++ {
		select {
		case <-c.Messages():
		case <-time.After(time.Second):
			t.Fatalf("event %d missing", i)
		}
	}
	if h.ClientCount() != 1 {
		t.Fatalf("up-to-date client was dropped")
	}
	c.Close()
}
