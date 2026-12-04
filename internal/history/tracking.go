package history

import (
	"maps"
	"slices"

	"github.com/rocketonthemoon/weft/internal/types"
)

// TrackingMeta holds the pre-edit metadata snapshot for a transaction.
// Pages is copied at BeginTracking; RootCss, Icons, and Components are captured
// lazily via TouchRootCss / TouchIcons / TouchComponents (or compared by value on CoW replacement).
type TrackingMeta struct {
	Pages            []string
	RootCss          types.RootCss
	Icons            map[string]types.Icon
	Components       map[string]types.Component
	rootCssCloned    bool
	iconsCloned      bool
	componentsCloned bool
}

// Tracking represents an active transactional edit over a Doc.
type Tracking struct {
	Raw           map[string]*types.Layer
	Touched       map[string]*types.Layer
	Meta          TrackingMeta
	nodesReplaced bool
}

// Tracker provides transactional node & metadata patch tracking for a live Doc.
type Tracker struct {
	getState       func() *types.Doc
	activeTracking *Tracking
}

// NewTracker creates a Tracker bound to getState.
func NewTracker(getState func() *types.Doc) *Tracker {
	return &Tracker{getState: getState}
}

// PeekNode returns the layer with id without marking it touched.
func (t *Tracker) PeekNode(id string) *types.Layer {
	state := t.getState()
	if state == nil || state.Nodes == nil {
		return nil
	}
	return state.Nodes[id]
}

// PeekNodes returns the live nodes map without marking nodes touched.
func (t *Tracker) PeekNodes() map[string]*types.Layer {
	state := t.getState()
	if state == nil {
		return nil
	}
	return state.Nodes
}

// IsTracking reports whether a tracking transaction is currently active.
func (t *Tracker) IsTracking() bool {
	return t.activeTracking != nil
}

// BeginTracking starts a new edit transaction on the current Doc.
func (t *Tracker) BeginTracking() *Tracking {
	state := t.getState()
	tr := &Tracking{
		Raw:     state.Nodes,
		Touched: make(map[string]*types.Layer),
		Meta: TrackingMeta{
			Pages:      slices.Clone(state.Pages),
			RootCss:    state.RootCss,
			Icons:      state.Icons,
			Components: state.Components,
		},
	}
	t.activeTracking = tr
	return tr
}

// Touch snapshots the pre-mutation state of node id (nil if absent) on first touch in the active transaction.
// Call this before mutating, adding, or deleting doc.Nodes[id].
func (t *Tracker) Touch(id string) {
	tr := t.activeTracking
	if tr == nil {
		return
	}
	if _, seen := tr.Touched[id]; seen {
		return
	}
	if existing, ok := tr.Raw[id]; ok && existing != nil {
		tr.Touched[id] = CloneLayer(existing)
	} else {
		tr.Touched[id] = nil
	}
}

// TouchRootCss snapshots doc.RootCss before in-place mutation.
// CoW callers that assign a new doc.RootCss value do not need to call this, though calling it is harmless.
func (t *Tracker) TouchRootCss() {
	tr := t.activeTracking
	if tr == nil || tr.Meta.rootCssCloned {
		return
	}
	tr.Meta.RootCss = CloneRootCss(tr.Meta.RootCss)
	tr.Meta.rootCssCloned = true
}

// TouchIcons snapshots doc.Icons before in-place mutation.
func (t *Tracker) TouchIcons() {
	tr := t.activeTracking
	if tr == nil || tr.Meta.iconsCloned {
		return
	}
	tr.Meta.Icons = CloneIcons(tr.Meta.Icons)
	tr.Meta.iconsCloned = true
}

// TouchComponents snapshots doc.Components before in-place mutation.
func (t *Tracker) TouchComponents() {
	tr := t.activeTracking
	if tr == nil || tr.Meta.componentsCloned {
		return
	}
	tr.Meta.Components = CloneComponents(tr.Meta.Components)
	tr.Meta.componentsCloned = true
}

// TouchAddedNodes marks any keys currently in state.Nodes that were not previously touched
// as newly created (previous value = nil). Useful when a mutation adds nodes directly without Touch.
func (t *Tracker) TouchAddedNodes() {
	tr := t.activeTracking
	if tr == nil {
		return
	}
	state := t.getState()
	if state == nil {
		return
	}
	for id := range state.Nodes {
		if _, seen := tr.Touched[id]; !seen {
			tr.Touched[id] = nil
		}
	}
}

// MarkNodesReplaced marks that doc.Nodes was replaced with a new map during the transaction,
// prompting EndTracking to diff all keys between tr.Raw and state.Nodes.
func (t *Tracker) MarkNodesReplaced(prevRaw map[string]*types.Layer) {
	tr := t.activeTracking
	if tr == nil {
		return
	}
	if !tr.nodesReplaced && prevRaw != nil {
		snapshot := make(map[string]*types.Layer, len(prevRaw))
		for id, l := range prevRaw {
			snapshot[id] = CloneLayer(l)
		}
		tr.Raw = snapshot
		tr.nodesReplaced = true
	}
}

// RollbackTracking restores all touched nodes and metadata back to their pre-transaction values.
func (t *Tracker) RollbackTracking(tr *Tracking) {
	if tr == nil {
		return
	}
	if t.activeTracking == tr {
		t.activeTracking = nil
	}
	state := t.getState()
	if tr.nodesReplaced {
		state.Nodes = tr.Raw
	} else {
		state.Nodes = tr.Raw
		for id, prev := range tr.Touched {
			if prev != nil {
				state.Nodes[id] = prev
			} else {
				delete(state.Nodes, id)
			}
		}
	}
	state.Pages = tr.Meta.Pages
	state.RootCss = tr.Meta.RootCss
	if state.RootCss.Vars == nil {
		state.RootCss.Vars = map[string]string{}
	}
	if state.RootCss.Rules == nil {
		state.RootCss.Rules = []types.RootCssRule{}
	}
	if tr.Meta.Icons != nil {
		state.Icons = tr.Meta.Icons
	} else {
		state.Icons = map[string]types.Icon{}
	}
	if tr.Meta.Components != nil {
		state.Components = tr.Meta.Components
	} else {
		state.Components = map[string]types.Component{}
	}
}

// EndTracking completes tr and computes the minimal before/after Patch.
func (t *Tracker) EndTracking(tr *Tracking) types.Patch {
	if t.activeTracking == tr {
		t.activeTracking = nil
	}
	state := t.getState()
	before := types.PatchSide{Nodes: map[string]*types.Layer{}}
	after := types.PatchSide{Nodes: map[string]*types.Layer{}}

	var ids []string
	if tr.nodesReplaced {
		seen := make(map[string]struct{}, len(tr.Raw)+len(state.Nodes))
		for id := range tr.Raw {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
		for id := range state.Nodes {
			if _, ok := seen[id]; !ok {
				ids = append(ids, id)
			}
		}
	} else {
		ids = make([]string, 0, len(tr.Touched))
		for id := range tr.Touched {
			ids = append(ids, id)
		}
	}

	for _, id := range ids {
		var prev *types.Layer
		if p, ok := tr.Touched[id]; ok {
			prev = p
		} else {
			prev = tr.Raw[id]
		}
		cur := state.Nodes[id]
		if prev == nil && cur == nil {
			continue
		}
		if prev != nil && cur != nil && EqualLayer(prev, cur) {
			continue
		}
		before.Nodes[id] = prev
		after.Nodes[id] = CloneLayer(cur)
	}

	pagesChanged := !slices.Equal(tr.Meta.Pages, state.Pages)
	cssChanged := !EqualRootCss(tr.Meta.RootCss, state.RootCss)
	iconsChanged := !EqualIcons(tr.Meta.Icons, state.Icons)
	compsChanged := !EqualComponents(tr.Meta.Components, state.Components)

	if pagesChanged || cssChanged || iconsChanged || compsChanged {
		beforeMeta := &types.PatchMeta{Pages: tr.Meta.Pages}
		afterMeta := &types.PatchMeta{Pages: slices.Clone(state.Pages)}
		if cssChanged {
			bCss := CloneRootCss(tr.Meta.RootCss)
			aCss := CloneRootCss(state.RootCss)
			beforeMeta.RootCss = &bCss
			afterMeta.RootCss = &aCss
		}
		if iconsChanged {
			beforeMeta.Icons = CloneIcons(tr.Meta.Icons)
			afterMeta.Icons = CloneIcons(state.Icons)
		}
		if compsChanged {
			beforeMeta.Components = CloneComponents(tr.Meta.Components)
			afterMeta.Components = CloneComponents(state.Components)
		}
		before.Meta = beforeMeta
		after.Meta = afterMeta
	}

	return types.Patch{Before: before, After: after}
}

// ApplyPatchSide applies one side of a Patch (undo = Before, redo = After) to the current Doc.
func (t *Tracker) ApplyPatchSide(side types.PatchSide) {
	state := t.getState()
	for id, n := range side.Nodes {
		if n != nil {
			state.Nodes[id] = CloneLayer(n)
		} else {
			delete(state.Nodes, id)
		}
	}
	if side.Meta != nil {
		state.Pages = slices.Clone(side.Meta.Pages)
		if side.Meta.RootCss != nil {
			state.RootCss = CloneRootCss(*side.Meta.RootCss)
		}
		if side.Meta.Icons != nil {
			state.Icons = CloneIcons(side.Meta.Icons)
		}
		if side.Meta.Components != nil {
			state.Components = CloneComponents(side.Meta.Components)
		}
	}
	if !slices.Contains(state.Pages, state.RootID) && len(state.Pages) > 0 {
		state.RootID = state.Pages[0]
	}
	// Ensure maps stay non-nil even if empty.
	if state.Icons == nil {
		state.Icons = map[string]types.Icon{}
	}
	if state.Components == nil {
		state.Components = map[string]types.Component{}
	}
	if state.RootCss.Vars == nil {
		state.RootCss.Vars = map[string]string{}
	}
	if state.RootCss.Rules == nil {
		state.RootCss.Rules = []types.RootCssRule{}
	}
	_ = maps.Clone[map[string]string](nil) // keep maps import used cleanly if refactored
}
