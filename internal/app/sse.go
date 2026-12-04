// Package app wires all weft backend subsystems into a zero-global App runtime
// suitable for CLI HTTP/MCP servers, stdio MCP adapters, and desktop Wails hosting.
package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/rocketonthemoon/weft/internal/types"
)

// SSEMessage represents a single formatted Server-Sent Event frame.
type SSEMessage struct {
	Event string
	Data  []byte
}

// FormatFrame returns the wire-format SSE frame bytes ("event: ...\ndata: ...\n\n").
func (m SSEMessage) FormatFrame() []byte {
	var b bytes.Buffer
	b.Grow(len(m.Event) + len(m.Data) + 18)
	fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", m.Event, m.Data)
	return b.Bytes()
}

// SSEClient represents one subscribed SSE listener (either a full editor tab or a preview listener).
type SSEClient struct {
	Editor bool
	ch     chan SSEMessage
	hub    *SSEHub
	once   sync.Once
}

// Messages exposes the read-only channel of SSE events queued for this client.
func (c *SSEClient) Messages() <-chan SSEMessage {
	return c.ch
}

// Close unsubscribes and closes the client stream cleanly.
func (c *SSEClient) Close() {
	c.hub.RemoveClient(c)
}

// SSEHub manages active SSE subscribers and tracks diff baseline for state/patch events.
//
// The rootCss/components baseline is shared by all clients, so it is only correct if every connected
// client has received every patch. dispatch guarantees that by disconnecting (rather than skipping) a client
// whose queue overflows; a client that reconnects starts from a full "state" snapshot.
type SSEHub struct {
	onEvent func(event string, data any)

	mu                     sync.Mutex
	clients                map[*SSEClient]struct{}
	lastSentRootCssJSON    []byte
	lastSentComponentsJSON []byte
}

// NewSSEHub constructs an isolated SSEHub with an optional desktop/observer callback.
func NewSSEHub(onEvent func(event string, data any)) *SSEHub {
	return &SSEHub{
		onEvent: onEvent,
		clients: map[*SSEClient]struct{}{},
	}
}

// AddClient subscribes a new SSE client. If editor is true, the client also receives "measure" RPC events.
func (h *SSEHub) AddClient(editor bool) *SSEClient {
	c := &SSEClient{
		Editor: editor,
		ch:     make(chan SSEMessage, 256),
		hub:    h,
	}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	return c
}

// RemoveClient unsubscribes c and closes its message channel idempotently.
func (h *SSEHub) RemoveClient(c *SSEClient) {
	if c == nil {
		return
	}
	c.once.Do(func() {
		// Close c.ch under h.mu so non-blocking sends in dispatch cannot race with close(c.ch).
		h.mu.Lock()
		delete(h.clients, c)
		close(c.ch)
		h.mu.Unlock()
	})
}

// ClientCount returns total connected SSE clients.
func (h *SSEHub) ClientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// EditorCount returns currently connected full editor tab clients.
func (h *SSEHub) EditorCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for c := range h.clients {
		if c.Editor {
			n++
		}
	}
	return n
}

func (h *SSEHub) dispatch(event string, data any, editorsOnly bool) {
	payload, err := json.Marshal(data)
	if err != nil {
		return
	}
	msg := SSEMessage{Event: event, Data: payload}

	var lagged []*SSEClient
	h.mu.Lock()
	for c := range h.clients {
		if !editorsOnly || c.Editor {
			select {
			case c.ch <- msg:
			default:
				// The client's queue is full: it is too slow or stalled. Silently skipping this one event
				// would leave it permanently out of date (a missed comments/history/projects push is never
				// re-sent, and a missed final patch is only noticed at the next edit), so end its stream
				// instead. The browser's EventSource reconnects and receives a fresh full snapshot.
				lagged = append(lagged, c)
			}
		}
	}
	h.mu.Unlock()
	for _, c := range lagged {
		h.RemoveClient(c)
	}

	if !editorsOnly && h.onEvent != nil {
		h.onEvent(event, data)
	}
}

// SendEvent broadcasts an SSE event to all connected clients.
func (h *SSEHub) SendEvent(event string, data any) {
	h.dispatch(event, data, false)
}

// SendEditorEvent broadcasts an SSE event only to full editor tab clients (e.g. "measure").
func (h *SSEHub) SendEditorEvent(event string, data any) {
	h.dispatch(event, data, true)
}

// BroadcastState sends a full "state" snapshot and records RootCss/Components baselines for subsequent patches.
func (h *SSEHub) BroadcastState(source string, doc *types.Doc) {
	if doc == nil {
		return
	}
	rcBytes, _ := json.Marshal(doc.RootCss)
	compBytes, _ := json.Marshal(doc.Components)

	h.mu.Lock()
	h.lastSentRootCssJSON = rcBytes
	h.lastSentComponentsJSON = compBytes
	h.mu.Unlock()

	h.SendEvent("state", map[string]any{
		"source": source,
		"state":  doc,
	})
}

// BroadcastPatch sends an incremental "patch" containing changed/deleted nodes plus RootCss/Components when modified.
// BroadcastPatchChanges sends a patch for a commit whose step says whether rootCss / components changed.
// Unchanged ones aren't encoded at all (BroadcastPatch marshals both on every edit to compare them). A changed
// one is sent and the baseline cleared, so the next BroadcastPatch (undo/redo) compares against nothing and
// resends: a client never misses a value.
func (h *SSEHub) BroadcastPatchChanges(source string, doc *types.Doc, ids []string, baseVersion int, rootCssChanged, componentsChanged bool) {
	if doc == nil {
		return
	}
	nodes := make(map[string]*types.Layer, len(ids))
	for _, id := range ids {
		nodes[id] = doc.Nodes[id]
	}
	if rootCssChanged || componentsChanged {
		h.mu.Lock()
		if rootCssChanged {
			h.lastSentRootCssJSON = nil
		}
		if componentsChanged {
			h.lastSentComponentsJSON = nil
		}
		h.mu.Unlock()
	}
	payload := map[string]any{
		"source":      source,
		"id":          doc.ID,
		"baseVersion": baseVersion,
		"version":     doc.Version,
		"name":        doc.Name,
		"pages":       doc.Pages,
		"rootId":      doc.RootID,
		"nodes":       nodes,
	}
	if rootCssChanged {
		payload["rootCss"] = doc.RootCss
	}
	if componentsChanged {
		payload["components"] = doc.Components
	}
	h.SendEvent("patch", payload)
}

func (h *SSEHub) BroadcastPatch(source string, doc *types.Doc, ids []string, baseVersion int) {
	if doc == nil {
		return
	}
	nodes := make(map[string]*types.Layer, len(ids))
	for _, id := range ids {
		if n, ok := doc.Nodes[id]; ok {
			nodes[id] = n
		} else {
			nodes[id] = nil
		}
	}

	rcBytes, _ := json.Marshal(doc.RootCss)
	compBytes, _ := json.Marshal(doc.Components)

	h.mu.Lock()
	sendRootCss := !bytes.Equal(rcBytes, h.lastSentRootCssJSON)
	sendComponents := !bytes.Equal(compBytes, h.lastSentComponentsJSON)
	h.lastSentRootCssJSON = rcBytes
	h.lastSentComponentsJSON = compBytes
	h.mu.Unlock()

	payload := map[string]any{
		"source":      source,
		"id":          doc.ID,
		"baseVersion": baseVersion,
		"version":     doc.Version,
		"name":        doc.Name,
		"pages":       doc.Pages,
		"rootId":      doc.RootID,
		"nodes":       nodes,
	}
	if sendRootCss {
		payload["rootCss"] = doc.RootCss
	}
	if sendComponents {
		payload["components"] = doc.Components
	}
	h.SendEvent("patch", payload)
}

// CloseAll disconnects all active SSE subscribers (used on shutdown).
func (h *SSEHub) CloseAll() {
	h.mu.Lock()
	all := make([]*SSEClient, 0, len(h.clients))
	for c := range h.clients {
		all = append(all, c)
	}
	h.mu.Unlock()
	for _, c := range all {
		h.RemoveClient(c)
	}
}
