package export

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"hash"
	"io"
	"sync"

	"github.com/rocketonthemoon/weft/internal/types"
)

// screenCacheCap bounds the number of screens kept (across projects); the cache is dropped when it fills.
const screenCacheCap = 4000

// classCall is one class lookup a screen made on the shared sheet while it rendered.
type classCall struct{ decl, name, tag, cls string }

type screenEntry struct {
	key   [32]byte
	body  string
	fonts []string
	calls []classCall
}

// screenCache keeps each screen's rendered HTML for project exports (checkpoint commits re-export every screen),
// so screens that didn't change aren't rendered again.
//
// A screen's HTML depends on its own layers, the root CSS and the page list, which the key covers, and on the
// class names the shared sheet hands out, which depend on the screens exported before it. So a hit replays the
// screen's recorded class lookups on this export's sheet: that gives the sheet exactly the state a render would,
// and if every lookup returns the class it returned last time, the cached HTML is what a render would produce.
// Otherwise the screen renders afresh (its lookups then find the classes the replay just made).
type screenCache struct {
	mu   sync.Mutex
	m    map[string]*screenEntry
	hits int // screens served from the cache (for tests)
}

func (c *screenCache) clear() {
	c.mu.Lock()
	c.m = nil
	c.mu.Unlock()
}

// screenDocKey covers the document-wide inputs of a screen's HTML: the root CSS (shared classes, SVG rules) and
// the pages (a screen's position depends on whether its parent is a page).
func screenDocKey(doc *types.Doc) string {
	b, _ := json.Marshal(struct {
		R types.RootCss
		P []string
	}{doc.RootCss, doc.Pages})
	return string(b)
}

func screenKey(doc *types.Doc, abID, docKey string) [32]byte {
	h := sha256.New()
	w := keyWriter{h: h}
	w.str(docKey)
	var walk func(id string)
	walk = func(id string) {
		n := doc.Nodes[id]
		if n == nil {
			w.str("\x00missing")
			w.str(id)
			return
		}
		w.layer(n)
		for _, cid := range n.Children {
			walk(cid)
		}
	}
	walk(abID)
	var k [32]byte
	h.Sum(k[:0])
	return k
}

// keyWriter feeds a layer's fields to a hash, each length-prefixed so that no two different layers write the same
// bytes. It's several times faster than encoding the layer as JSON. layerKeyFields (and its test) pins the
// fields of types.Layer that it covers, so a new field can't be left out of the key unnoticed.
type keyWriter struct {
	h   hash.Hash
	buf [8]byte
}

const layerKeyFields = 18

func (w *keyWriter) num(n int) {
	binary.LittleEndian.PutUint64(w.buf[:], uint64(n))
	_, _ = w.h.Write(w.buf[:])
}

func (w *keyWriter) str(s string) {
	w.num(len(s))
	_, _ = io.WriteString(w.h, s)
}

func (w *keyWriter) strs(list []string) {
	w.num(len(list))
	for _, s := range list {
		w.str(s)
	}
}

// styleMap writes a map in its export order (the given order, then any other keys sorted), as exports use it.
func (w *keyWriter) styleMap(m types.StyleMap, order []string) {
	keys := types.OrderedKeys(m, order)
	w.num(len(keys))
	for _, k := range keys {
		w.str(k)
		w.str(m[k])
	}
}

func (w *keyWriter) layer(n *types.Layer) {
	w.str(n.ID)
	w.str(n.Name)
	w.str(n.Tag)
	if n.ParentID != nil {
		w.str("p")
		w.str(*n.ParentID)
	} else {
		w.str("")
	}
	w.strs(n.Children)
	w.str(n.Text)
	w.styleMap(n.Styles, n.StyleOrder)
	w.styleMap(n.Attrs, n.AttrOrder)
	w.strs(n.Classes)
	w.str(n.Slot)
	w.str(n.ComponentID)
	w.str(n.ComponentKey)
	w.str(n.ComponentRootID)
	if n.ComponentOverrides != nil {
		b, _ := json.Marshal(n.ComponentOverrides)
		w.str(string(b))
	} else {
		w.str("")
	}
	w.str(n.LinkedGroupID)
	w.num(len(n.PreviewWidths))
	for _, pw := range n.PreviewWidths {
		w.num(pw)
	}
}

// render returns the screen's HTML body and the font families it uses, from the cache when it still holds.
func (c *screenCache) render(sv *Service, doc *types.Doc, abID string, sheet *SharedSheet, docKey string) (string, []string, error) {
	key := screenKey(doc, abID, docKey)
	id := doc.ID + "\x00" + abID
	c.mu.Lock()
	e := c.m[id]
	c.mu.Unlock()
	if e != nil && e.key == key {
		same := true
		for _, call := range e.calls {
			if sheet.classForDecl(call.decl, call.name, call.tag) != call.cls {
				same = false
			}
		}
		if same {
			c.mu.Lock()
			c.hits++
			c.mu.Unlock()
			return e.body, e.fonts, nil
		}
	}
	var calls []classCall
	sheet.rec = &calls
	body, err := sv.ToHTML(ToHTMLOptions{NodeID: abID, Doc: doc, Sheet: sheet})
	sheet.rec = nil
	if err != nil {
		return "", nil, err
	}
	fonts := sv.usedFonts([]string{abID}, doc)
	c.mu.Lock()
	if c.m == nil || len(c.m) >= screenCacheCap {
		c.m = map[string]*screenEntry{}
	}
	c.m[id] = &screenEntry{key: key, body: body, fonts: fonts, calls: calls}
	c.mu.Unlock()
	return body, fonts, nil
}
