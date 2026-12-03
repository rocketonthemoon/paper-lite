package history

import (
	"maps"
	"slices"

	"github.com/rocketonthemoon/weft/internal/types"
)

// SkippedItem reports a layer and the fields that could not be reverted without overwriting someone else's edits.
type SkippedItem struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Fields []string `json:"fields"`
}

// RevertResult summarizes what RevertPatches reverted and what it kept.
type RevertResult struct {
	Reverted    []string      `json:"reverted"`
	Skipped     []SkippedItem `json:"skipped"`
	MetaSkipped []string      `json:"metaSkipped"`
}

func sameLinks(a, b *types.Layer) bool {
	if a == nil && b == nil {
		return true
	}
	var aCID, aCKey, aCRoot string
	var aOv *types.ComponentOverrides
	if a != nil {
		aCID, aCKey, aCRoot, aOv = a.ComponentID, a.ComponentKey, a.ComponentRootID, a.ComponentOverrides
	}
	var bCID, bCKey, bCRoot string
	var bOv *types.ComponentOverrides
	if b != nil {
		bCID, bCKey, bCRoot, bOv = b.ComponentID, b.ComponentKey, b.ComponentRootID, b.ComponentOverrides
	}
	return aCID == bCID && aCKey == bCKey && aCRoot == bCRoot && EqualOverrides(aOv, bOv)
}

func copyLinks(dst, src *types.Layer) {
	dst.ComponentID = src.ComponentID
	dst.ComponentKey = src.ComponentKey
	dst.ComponentRootID = src.ComponentRootID
	if src.ComponentOverrides != nil {
		ov := *src.ComponentOverrides
		ov.Styles = slices.Clone(src.ComponentOverrides.Styles)
		ov.Attrs = slices.Clone(src.ComponentOverrides.Attrs)
		dst.ComponentOverrides = &ov
	} else {
		dst.ComponentOverrides = nil
	}
}

func clearLinks(n *types.Layer) {
	n.ComponentID = ""
	n.ComponentKey = ""
	n.ComponentRootID = ""
	n.ComponentOverrides = nil
}

func equalLayerIgnoringChildren(a, b *types.Layer) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.ID == b.ID &&
		a.Name == b.Name &&
		a.Tag == b.Tag &&
		sameStrPtr(a.ParentID, b.ParentID) &&
		a.Text == b.Text &&
		maps.Equal(a.Styles, b.Styles) &&
		maps.Equal(a.Attrs, b.Attrs) &&
		slices.Equal(a.Classes, b.Classes) &&
		a.Slot == b.Slot &&
		sameLinks(a, b) &&
		a.LinkedGroupID == b.LinkedGroupID &&
		slices.Equal(a.PreviewWidths, b.PreviewWidths)
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func unionSortedKeys(a, b map[string]string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	var out []string
	for k := range a {
		seen[k] = struct{}{}
		out = append(out, k)
	}
	for k := range b {
		if _, ok := seen[k]; !ok {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func sameMapKey(a, b map[string]string, k string) bool {
	va, oka := a[k]
	vb, okb := b[k]
	return oka == okb && va == vb
}

// RevertPatches takes back what `patches` (ordered oldest-first) changed, while keeping
// any edits made since by the user or other agents. Mutates `doc` in place.
func RevertPatches(doc *types.Doc, patches []types.Patch) RevertResult {
	revertedSet := map[string]struct{}{}
	var revertedOrder []string
	addReverted := func(id string) {
		if _, ok := revertedSet[id]; !ok {
			revertedSet[id] = struct{}{}
			revertedOrder = append(revertedOrder, id)
		}
	}

	type skipEntry struct {
		id     string
		name   string
		fields []string
		seen   map[string]struct{}
	}
	skippedMap := map[string]*skipEntry{}
	var skippedOrder []string
	skip := func(id, name, field string) {
		entry := skippedMap[id]
		if entry == nil {
			entry = &skipEntry{id: id, name: name, seen: map[string]struct{}{}}
			skippedMap[id] = entry
			skippedOrder = append(skippedOrder, id)
		}
		if _, ok := entry.seen[field]; !ok {
			entry.seen[field] = struct{}{}
			entry.fields = append(entry.fields, field)
		}
	}

	metaSkippedSet := map[string]struct{}{}
	var metaSkippedOrder []string
	addMetaSkipped := func(s string) {
		if _, ok := metaSkippedSet[s]; !ok {
			metaSkippedSet[s] = struct{}{}
			metaSkippedOrder = append(metaSkippedOrder, s)
		}
	}

	for pi := len(patches) - 1; pi >= 0; pi-- {
		patch := patches[pi]
		before := patch.Before
		after := patch.After
		parents := map[string]struct{}{}
		beforeOrder := map[string][]string{}
		type restoreItem struct {
			id   string
			node *types.Layer
		}
		var restore []restoreItem

		beforeIDs := sortedMapKeys(before.Nodes)

		// Created layers that were edited since or had external children added must stay.
		keptCreated := map[string]struct{}{}
		for _, id := range beforeIDs {
			b := before.Nodes[id]
			a := after.Nodes[id]
			cur := doc.Nodes[id]
			if b != nil || a == nil || cur == nil {
				continue
			}
			othersInside := false
			for _, c := range cur.Children {
				if !slices.Contains(a.Children, c) && doc.Nodes[c] != nil {
					othersInside = true
					break
				}
			}
			if !equalLayerIgnoringChildren(cur, a) || othersInside {
				keptCreated[id] = struct{}{}
				skip(id, cur.Name, "created layer was edited since")
			}
		}

		// Ancestors created by the same step around a kept layer stay too.
		initialKept := make([]string, 0, len(keptCreated))
		for id := range keptCreated {
			initialKept = append(initialKept, id)
		}
		for _, id := range initialKept {
			curNode := doc.Nodes[id]
			for curNode != nil && curNode.ParentID != nil {
				p := *curNode.ParentID
				bParent, bExists := before.Nodes[p]
				if !bExists || bParent != nil || after.Nodes[p] == nil {
					break
				}
				if _, ok := keptCreated[p]; ok {
					break
				}
				keptCreated[p] = struct{}{}
				pName := p
				if pn := doc.Nodes[p]; pn != nil {
					pName = pn.Name
				}
				skip(p, pName, "keeps a layer that was edited since")
				curNode = doc.Nodes[p]
			}
		}

		insideKept := func(id string) bool {
			n := doc.Nodes[id]
			for n != nil && n.ParentID != nil {
				if _, ok := keptCreated[*n.ParentID]; ok {
					return true
				}
				n = doc.Nodes[*n.ParentID]
			}
			return false
		}

		for _, id := range beforeIDs {
			b := before.Nodes[id]
			a := after.Nodes[id]
			cur := doc.Nodes[id]
			if b != nil && b.Children != nil {
				beforeOrder[id] = b.Children
			}

			var bParent, aParent, curParent *string
			if b != nil {
				bParent = b.ParentID
			}
			if a != nil {
				aParent = a.ParentID
			}
			if cur != nil {
				curParent = cur.ParentID
			}
			structural := b == nil || a == nil || !sameStrPtr(bParent, aParent) || (cur != nil && !sameStrPtr(curParent, aParent))
			if structural {
				for _, n := range []*types.Layer{b, a, cur} {
					if n != nil && n.ParentID != nil {
						parents[*n.ParentID] = struct{}{}
					}
				}
			}
			var bChildren, aChildren []string
			if b != nil {
				bChildren = b.Children
			}
			if a != nil {
				aChildren = a.Children
			}
			if isPageNode(doc, id, b, a) || !slices.Equal(bChildren, aChildren) {
				parents[id] = struct{}{}
			}

			if b == nil {
				if _, isKept := keptCreated[id]; cur == nil || isKept || insideKept(id) {
					continue
				}
				if slices.Contains(doc.Pages, id) {
					hasOtherPage := false
					for _, p := range doc.Pages {
						if p != id && doc.Nodes[p] != nil {
							hasOtherPage = true
							break
						}
					}
					if !hasOtherPage {
						skip(id, cur.Name, "it is the only page left")
						continue
					}
				}
				delete(doc.Nodes, id)
				addReverted(id)
				continue
			}

			if a == nil {
				if cur == nil {
					restore = append(restore, restoreItem{id: id, node: b})
				}
				continue
			}

			if cur == nil {
				skip(id, b.Name, "deleted since")
				continue
			}

			changed := false
			if !sameLinks(b, a) {
				if !sameLinks(cur, a) {
					skip(id, cur.Name, "component link")
				} else {
					copyLinks(cur, b)
					changed = true
				}
			}

			// Styles & Attrs property-by-property three-way merge.
			for _, propKey := range []struct {
				name string
				bm   types.StyleMap
				am   types.StyleMap
				cm   *types.StyleMap
			}{
				{"styles", b.Styles, a.Styles, &cur.Styles},
				{"attrs", b.Attrs, a.Attrs, &cur.Attrs},
			} {
				co := maps.Clone(*propKey.cm)
				if co == nil {
					co = types.StyleMap{}
				}
				for _, p := range unionSortedKeys(propKey.bm, propKey.am) {
					if sameMapKey(propKey.bm, propKey.am, p) {
						continue
					}
					if !sameMapKey(co, propKey.am, p) {
						skip(id, cur.Name, propKey.name+"."+p)
						continue
					}
					if val, ok := propKey.bm[p]; !ok {
						delete(co, p)
					} else {
						co[p] = val
					}
					changed = true
				}
				*propKey.cm = co
			}

			if b.Name != a.Name {
				if cur.Name != a.Name {
					skip(id, cur.Name, "name")
				} else {
					cur.Name = b.Name
					changed = true
				}
			}
			if b.Tag != a.Tag {
				if cur.Tag != a.Tag {
					skip(id, cur.Name, "tag")
				} else {
					cur.Tag = b.Tag
					changed = true
				}
			}
			if !sameStrPtr(b.ParentID, a.ParentID) {
				if !sameStrPtr(cur.ParentID, a.ParentID) {
					skip(id, cur.Name, "parentId")
				} else if b.ParentID != nil && doc.Nodes[*b.ParentID] == nil {
					skip(id, cur.Name, "parentId: its old parent was deleted since")
				} else {
					cur.ParentID = cloneStrPtr(b.ParentID)
					changed = true
				}
			}
			if b.Text != a.Text {
				if cur.Text != a.Text {
					skip(id, cur.Name, "text")
				} else {
					cur.Text = b.Text
					changed = true
				}
			}
			if !slices.Equal(b.Classes, a.Classes) {
				if !slices.Equal(cur.Classes, a.Classes) {
					skip(id, cur.Name, "classes")
				} else {
					cur.Classes = slices.Clone(b.Classes)
					changed = true
				}
			}
			if b.Slot != a.Slot {
				if cur.Slot != a.Slot {
					skip(id, cur.Name, "slot")
				} else {
					cur.Slot = b.Slot
					changed = true
				}
			}
			if b.LinkedGroupID != a.LinkedGroupID {
				if cur.LinkedGroupID != a.LinkedGroupID {
					skip(id, cur.Name, "linkedGroupId")
				} else {
					cur.LinkedGroupID = b.LinkedGroupID
					changed = true
				}
			}
			if !slices.Equal(b.PreviewWidths, a.PreviewWidths) {
				if !slices.Equal(cur.PreviewWidths, a.PreviewWidths) {
					skip(id, cur.Name, "previewWidths")
				} else {
					cur.PreviewWidths = slices.Clone(b.PreviewWidths)
					changed = true
				}
			}

			if !slices.Equal(b.Children, a.Children) && slices.Equal(cur.Children, a.Children) {
				changed = true
			}
			if changed {
				addReverted(id)
			}
		}

		// Restore deleted nodes whose parent exists (or is restored in this pass); repeat for nested ones.
		pending := restore
		for len(pending) > 0 {
			progress := false
			var next []restoreItem
			for _, item := range pending {
				parentOK := item.node.ParentID == nil || doc.Nodes[*item.node.ParentID] != nil || slices.Contains(doc.Pages, item.id)
				if parentOK {
					doc.Nodes[item.id] = CloneLayer(item.node)
					addReverted(item.id)
					progress = true
				} else {
					next = append(next, item)
				}
			}
			pending = next
			if !progress {
				break
			}
		}
		for _, item := range pending {
			skip(item.id, item.node.Name, "its parent was deleted since")
		}

		// Document meta.
		if before.Meta != nil && after.Meta != nil {
			revertMeta(doc, before.Meta, after.Meta, addMetaSkipped, addReverted)
		}

		// Rebuild child lists of affected parents from parentId, keeping original order where possible.
		byParent := map[string][]string{}
		for _, id := range beforeIDs {
			if n := doc.Nodes[id]; n != nil && n.ParentID != nil {
				if _, ok := parents[*n.ParentID]; ok {
					byParent[*n.ParentID] = append(byParent[*n.ParentID], id)
				}
			}
		}
		for _, pid := range sortedMapKeys(parents) {
			var afterChildren []string
			if aNode := after.Nodes[pid]; aNode != nil {
				afterChildren = aNode.Children
			}
			rebuildChildren(doc, pid, beforeOrder[pid], afterChildren, byParent[pid])
		}

		// Detach component links pointing to missing components or missing instance roots.
		for _, id := range beforeIDs {
			n := doc.Nodes[id]
			if n == nil || n.ComponentID == "" {
				continue
			}
			rootOK := n.ComponentRootID == "" || (doc.Nodes[n.ComponentRootID] != nil && doc.Nodes[n.ComponentRootID].ComponentID == n.ComponentID)
			_, compExists := doc.Components[n.ComponentID]
			if compExists && rootOK {
				continue
			}
			clearLinks(n)
			skip(id, n.Name, "component link: the component or instance no longer exists")
		}
	}

	if !slices.Contains(doc.Pages, doc.RootID) && len(doc.Pages) > 0 {
		doc.RootID = doc.Pages[0]
	}

	if revertedOrder == nil {
		revertedOrder = []string{}
	}
	skippedOut := make([]SkippedItem, 0, len(skippedOrder))
	for _, id := range skippedOrder {
		e := skippedMap[id]
		skippedOut = append(skippedOut, SkippedItem{ID: e.id, Name: e.name, Fields: e.fields})
	}
	if metaSkippedOrder == nil {
		metaSkippedOrder = []string{}
	}
	return RevertResult{
		Reverted:    revertedOrder,
		Skipped:     skippedOut,
		MetaSkipped: metaSkippedOrder,
	}
}

func isPageNode(doc *types.Doc, id string, b, a *types.Layer) bool {
	return slices.Contains(doc.Pages, id) || (b != nil && b.ParentID == nil) || (a != nil && a.ParentID == nil)
}

func rebuildChildren(doc *types.Doc, pid string, beforeList, afterList, candidates []string) {
	parent := doc.Nodes[pid]
	if parent == nil {
		return
	}
	belongs := func(c string) bool {
		n := doc.Nodes[c]
		return n != nil && n.ParentID != nil && *n.ParentID == pid
	}
	base := parent.Children
	if beforeList != nil && slices.Equal(parent.Children, afterList) {
		base = beforeList
	}
	list := make([]string, 0, len(base))
	listed := make(map[string]struct{}, len(base))
	for _, c := range base {
		if _, dup := listed[c]; dup || !belongs(c) {
			continue
		}
		listed[c] = struct{}{}
		list = append(list, c)
	}
	for _, id := range candidates {
		if !belongs(id) {
			continue
		}
		if _, already := listed[id]; already {
			continue
		}
		listed[id] = struct{}{}
		idx := slices.Index(beforeList, id)
		at := len(list)
		if idx > 0 {
			for j := idx - 1; j >= 0; j-- {
				if k := slices.Index(list, beforeList[j]); k != -1 {
					at = k + 1
					break
				}
			}
		} else if idx == 0 {
			at = 0
		}
		list = slices.Insert(list, at, id)
	}
	parent.Children = list
}

func revertMeta(doc *types.Doc, b, a *types.PatchMeta, addMetaSkipped, addReverted func(string)) {
	if !slices.Equal(b.Pages, a.Pages) {
		base := doc.Pages
		if slices.Equal(doc.Pages, a.Pages) {
			base = b.Pages
		}
		seen := map[string]struct{}{}
		list := make([]string, 0, len(base))
		for _, id := range base {
			if _, dup := seen[id]; dup || doc.Nodes[id] == nil {
				continue
			}
			seen[id] = struct{}{}
			list = append(list, id)
		}
		for i, id := range b.Pages {
			if doc.Nodes[id] != nil {
				if _, ok := seen[id]; !ok {
					seen[id] = struct{}{}
					pos := i
					if pos > len(list) {
						pos = len(list)
					}
					list = slices.Insert(list, pos, id)
				}
			}
		}
		for _, id := range doc.Pages {
			if doc.Nodes[id] != nil {
				if _, ok := seen[id]; !ok {
					seen[id] = struct{}{}
					list = append(list, id)
				}
			}
		}
		doc.Pages = list
	}

	var bc, ac types.RootCss
	if b.RootCss != nil {
		bc = *b.RootCss
	}
	if a.RootCss != nil {
		ac = *a.RootCss
	}
	if doc.RootCss.Vars == nil {
		doc.RootCss.Vars = map[string]string{}
	}
	if doc.RootCss.Rules == nil {
		doc.RootCss.Rules = []types.RootCssRule{}
	}
	clonedRootCss := false
	writableRootCss := func() *types.RootCss {
		if !clonedRootCss {
			doc.RootCss = CloneRootCss(doc.RootCss)
			clonedRootCss = true
		}
		return &doc.RootCss
	}
	for _, v := range unionSortedKeys(bc.Vars, ac.Vars) {
		if sameMapKey(bc.Vars, ac.Vars, v) {
			continue
		}
		if !sameMapKey(doc.RootCss.Vars, ac.Vars, v) {
			addMetaSkipped("root CSS " + v)
			continue
		}
		target := writableRootCss()
		if val, ok := bc.Vars[v]; !ok {
			delete(target.Vars, v)
		} else {
			target.Vars[v] = val
		}
		addReverted("rootCss:" + v)
	}
	if !EqualRootCssRules(bc.Rules, ac.Rules) {
		if EqualRootCssRules(doc.RootCss.Rules, ac.Rules) {
			target := writableRootCss()
			if bc.Rules != nil {
				target.Rules = CloneRootCss(bc).Rules
			} else {
				target.Rules = []types.RootCssRule{}
			}
			addReverted("rootCss:rules")
		} else {
			addMetaSkipped("root CSS rules")
		}
	}

	// Icons one by one.
	if b.Icons != nil || a.Icons != nil {
		var iconsCloned bool
		writableIcons := func() map[string]types.Icon {
			if !iconsCloned {
				doc.Icons = CloneIcons(doc.Icons)
				iconsCloned = true
			}
			return doc.Icons
		}
		iconKeys := map[string]struct{}{}
		for k := range b.Icons {
			iconKeys[k] = struct{}{}
		}
		for k := range a.Icons {
			iconKeys[k] = struct{}{}
		}
		for _, k := range sortedMapKeys(iconKeys) {
			bv, bok := b.Icons[k]
			av, aok := a.Icons[k]
			if bok == aok && (!bok || EqualIcon(bv, av)) {
				continue
			}
			cv, cok := doc.Icons[k]
			if cok != aok || (cok && !EqualIcon(cv, av)) {
				addMetaSkipped("icon " + k)
				continue
			}
			m := writableIcons()
			if !bok {
				delete(m, k)
			} else {
				m[k] = CloneIcon(bv)
			}
			addReverted("icons:" + k)
		}
	}

	// Components one by one.
	if b.Components != nil || a.Components != nil {
		var compsCloned bool
		writableComps := func() map[string]types.Component {
			if !compsCloned {
				doc.Components = CloneComponents(doc.Components)
				compsCloned = true
			}
			return doc.Components
		}
		compKeys := map[string]struct{}{}
		for k := range b.Components {
			compKeys[k] = struct{}{}
		}
		for k := range a.Components {
			compKeys[k] = struct{}{}
		}
		for _, k := range sortedMapKeys(compKeys) {
			bv, bok := b.Components[k]
			av, aok := a.Components[k]
			if bok == aok && (!bok || EqualComponent(bv, av)) {
				continue
			}
			cv, cok := doc.Components[k]
			if cok != aok || (cok && !EqualComponent(cv, av)) {
				addMetaSkipped("component " + k)
				continue
			}
			if !bok {
				stillUsed := false
				for _, n := range doc.Nodes {
					if n != nil && n.ComponentID == k {
						stillUsed = true
						break
					}
				}
				if stillUsed {
					addMetaSkipped("component " + k + " (still used)")
					continue
				}
			}
			m := writableComps()
			if !bok {
				delete(m, k)
			} else {
				m[k] = CloneComponent(bv)
			}
			addReverted("components:" + k)
		}
	}
}
