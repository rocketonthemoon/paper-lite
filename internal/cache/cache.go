// Package cache implements per-artboard content fingerprinting and bounded LRU caches
// so edits to one artboard don't force headless Chrome reloads or duplicate DOM audits.
package cache

import (
	"container/list"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/rocketonthemoon/weft/internal/types"
)

// ArtboardContentHasher computes deterministic per-artboard content fingerprints
// invalidated only when doc.ID, doc.Version, RootCss, fontsRev, assetsRev, or the
// artboard's own subtree changes.
type ArtboardContentHasher struct {
	mu              sync.Mutex
	lastDocID       string
	lastVersion     int
	lastRootCssHash string
	subtreeCache    map[string]string
}

// NewArtboardContentHasher creates a new ArtboardContentHasher.
func NewArtboardContentHasher() *ArtboardContentHasher {
	return &ArtboardContentHasher{
		lastVersion:  -1,
		subtreeCache: make(map[string]string),
	}
}

func (h *ArtboardContentHasher) rootCssDigestLocked(doc *types.Doc) string {
	if doc.ID == h.lastDocID && doc.Version == h.lastVersion && h.lastRootCssHash != "" {
		return h.lastRootCssHash
	}
	h.lastDocID = doc.ID
	h.lastVersion = doc.Version
	clear(h.subtreeCache)
	b, _ := json.Marshal(doc.RootCss)
	sum := sha1.Sum(b)
	h.lastRootCssHash = hex.EncodeToString(sum[:])[:16]
	return h.lastRootCssHash
}

func (h *ArtboardContentHasher) subtreeDigestLocked(doc *types.Doc, artboardID string) string {
	h.rootCssDigestLocked(doc)
	if cached, ok := h.subtreeCache[artboardID]; ok {
		return cached
	}
	hasher := sha1.New()
	seen := make(map[string]struct{})
	var walk func(id string)
	walk = func(id string) {
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		n := doc.Nodes[id]
		if n == nil {
			hasher.Write([]byte("!" + id + "\x00"))
			return
		}
		var classes any
		if n.Classes != nil {
			classes = n.Classes
		}
		payload := []any{
			n.ID,
			n.Name,
			n.Tag,
			n.Text,
			classes,
			n.Styles,
			n.Attrs,
			n.Children,
		}
		b, _ := json.Marshal(payload)
		hasher.Write(b)
		hasher.Write([]byte{0})
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(artboardID)
	digest := hex.EncodeToString(hasher.Sum(nil))[:16]
	h.subtreeCache[artboardID] = digest
	return digest
}

// KeyFor returns a fingerprint string for (doc, artboardID, fontsRev, assetsRev).
func (h *ArtboardContentHasher) KeyFor(doc *types.Doc, artboardID string, fontsRev, assetsRev int) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return fmt.Sprintf("%s:%d:%d:%s:%s", doc.ID, fontsRev, assetsRev, h.rootCssDigestLocked(doc), h.subtreeDigestLocked(doc, artboardID))
}

type lruEntry[T any] struct {
	key string
	val T
}

// LRUCache is a bounded, thread-safe LRU cache with an optional clone function.
type LRUCache[T any] struct {
	mu      sync.Mutex
	limit   int
	ll      *list.List
	entries map[string]*list.Element
	clone   func(T) T
}

// NewLRUCache creates a bounded LRU cache. If limit <= 0, defaults to 32.
// If clone != nil, values are cloned on Set and Get (matching structuredClone in AuditCache).
func NewLRUCache[T any](limit int, clone func(T) T) *LRUCache[T] {
	if limit <= 0 {
		limit = 32
	}
	return &LRUCache[T]{
		limit:   limit,
		ll:      list.New(),
		entries: make(map[string]*list.Element, limit),
		clone:   clone,
	}
}

// Get retrieves a cached value and marks it most-recently-used.
func (c *LRUCache[T]) Get(key string) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[key]
	if !ok {
		var zero T
		return zero, false
	}
	c.ll.MoveToBack(elem)
	val := elem.Value.(*lruEntry[T]).val
	if c.clone != nil {
		val = c.clone(val)
	}
	return val, true
}

// Set inserts or updates key in the cache, evicting the least-recently-used entry if full.
func (c *LRUCache[T]) Set(key string, value T) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stored := value
	if c.clone != nil {
		stored = c.clone(value)
	}
	if elem, ok := c.entries[key]; ok {
		c.ll.MoveToBack(elem)
		elem.Value.(*lruEntry[T]).val = stored
		return
	}
	if c.ll.Len() >= c.limit {
		oldest := c.ll.Front()
		if oldest != nil {
			c.ll.Remove(oldest)
			delete(c.entries, oldest.Value.(*lruEntry[T]).key)
		}
	}
	elem := c.ll.PushBack(&lruEntry[T]{key: key, val: stored})
	c.entries[key] = elem
}

// Clear removes all entries from the cache.
func (c *LRUCache[T]) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ll.Init()
	clear(c.entries)
}

// Size returns the number of entries currently in the cache.
func (c *LRUCache[T]) Size() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

// NewStringCache creates a bounded string LRU cache.
func NewStringCache(limit int) *LRUCache[string] {
	return NewLRUCache[string](limit, nil)
}

// NewAuditCache creates a bounded LRU cache that deep-clones stored values.
func NewAuditCache[T any](limit int, clone func(T) T) *LRUCache[T] {
	if clone == nil {
		clone = func(v T) T {
			b, err := json.Marshal(v)
			if err != nil {
				return v
			}
			var out T
			if err := json.Unmarshal(b, &out); err != nil {
				return v
			}
			return out
		}
	}
	return NewLRUCache[T](limit, clone)
}
