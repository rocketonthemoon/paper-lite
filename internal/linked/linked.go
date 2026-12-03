// Package linked maintains an indexed lookup of linked artboards by linkedGroupId,
// built from page children rather than scanning all document nodes.
package linked

import (
	"reflect"
	"slices"

	"github.com/rocketonthemoon/weft/internal/types"
)

type cacheEntry struct {
	doc      *types.Doc
	nodesPtr uintptr
	pages    []string
	version  int
	groups   map[string][]string
}

// Index caches linkedGroupId -> sorted artboard IDs for a document version.
type Index struct {
	cache *cacheEntry
	dirty bool
}

// NewIndex creates a new linked artboard index.
func NewIndex() *Index {
	return &Index{dirty: true}
}

// Invalidate marks the cached index dirty so the next lookup rebuilds it.
func (idx *Index) Invalidate() {
	idx.dirty = true
}

func (idx *Index) groupMap(s *types.Doc, nodes map[string]*types.Layer) map[string][]string {
	if nodes == nil && s != nil {
		nodes = s.Nodes
	}
	nodesPtr := reflect.ValueOf(nodes).Pointer()
	if !idx.dirty && idx.cache != nil &&
		idx.cache.doc == s &&
		idx.cache.nodesPtr == nodesPtr &&
		idx.cache.version == s.Version &&
		slices.Equal(idx.cache.pages, s.Pages) {
		return idx.cache.groups
	}
	groups := make(map[string][]string)
	for _, pid := range s.Pages {
		page := nodes[pid]
		if page == nil {
			continue
		}
		for _, abID := range page.Children {
			ab := nodes[abID]
			if ab == nil || ab.LinkedGroupID == "" {
				continue
			}
			groups[ab.LinkedGroupID] = append(groups[ab.LinkedGroupID], abID)
		}
	}
	for _, list := range groups {
		if len(list) > 1 {
			slices.Sort(list)
		}
	}
	idx.cache = &cacheEntry{
		doc:      s,
		nodesPtr: nodesPtr,
		pages:    slices.Clone(s.Pages),
		version:  s.Version,
		groups:   groups,
	}
	idx.dirty = false
	return groups
}

// Artboards returns all artboards belonging to groupID, sorted by ID.
// If nodes is nil, s.Nodes is used.
func (idx *Index) Artboards(s *types.Doc, groupID string, nodes map[string]*types.Layer) []*types.Layer {
	if s == nil || groupID == "" {
		return []*types.Layer{}
	}
	if nodes == nil {
		nodes = s.Nodes
	}
	ids := idx.groupMap(s, nodes)[groupID]
	if len(ids) == 0 {
		return []*types.Layer{}
	}
	list := make([]*types.Layer, 0, len(ids))
	for _, id := range ids {
		n := nodes[id]
		if n != nil && n.ParentID != nil && slices.Contains(s.Pages, *n.ParentID) && n.LinkedGroupID == groupID {
			list = append(list, n)
		}
	}
	return list
}
