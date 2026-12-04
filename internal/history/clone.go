// Package history implements copy-on-write edit tracking, patch diffing,
// selective per-agent revert, undo/redo, and checkpoint coordination.
package history

import (
	"maps"
	"slices"

	"github.com/rocketonthemoon/weft/internal/types"
)

func cloneStrPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func sameStrPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// CloneLayer returns an independent deep copy of l (or nil if l == nil).
func CloneLayer(l *types.Layer) *types.Layer {
	if l == nil {
		return nil
	}
	cp := *l
	cp.ParentID = cloneStrPtr(l.ParentID)
	if l.Children != nil {
		cp.Children = slices.Clone(l.Children)
	} else {
		cp.Children = []string{}
	}
	if l.Styles != nil {
		cp.Styles = maps.Clone(l.Styles)
	} else {
		cp.Styles = types.StyleMap{}
	}
	cp.StyleOrder = slices.Clone(l.StyleOrder)
	cp.AttrOrder = slices.Clone(l.AttrOrder)
	if l.Attrs != nil {
		cp.Attrs = maps.Clone(l.Attrs)
	} else {
		cp.Attrs = types.StyleMap{}
	}
	if l.Classes != nil {
		cp.Classes = slices.Clone(l.Classes)
	}
	if l.PreviewWidths != nil {
		cp.PreviewWidths = slices.Clone(l.PreviewWidths)
	}
	if l.ComponentOverrides != nil {
		ov := *l.ComponentOverrides
		if l.ComponentOverrides.Styles != nil {
			ov.Styles = slices.Clone(l.ComponentOverrides.Styles)
		}
		if l.ComponentOverrides.Attrs != nil {
			ov.Attrs = slices.Clone(l.ComponentOverrides.Attrs)
		}
		cp.ComponentOverrides = &ov
	}
	return &cp
}

// EqualOverrides reports whether two ComponentOverrides pointers are structurally equal.
func EqualOverrides(a, b *types.ComponentOverrides) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Text == b.Text &&
		a.Tag == b.Tag &&
		a.Name == b.Name &&
		a.Classes == b.Classes &&
		slices.Equal(a.Styles, b.Styles) &&
		slices.Equal(a.Attrs, b.Attrs)
}

// EqualLayer reports whether two Layer pointers are structurally equal.
func EqualLayer(a, b *types.Layer) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.ID == b.ID &&
		a.Name == b.Name &&
		a.Tag == b.Tag &&
		sameStrPtr(a.ParentID, b.ParentID) &&
		slices.Equal(a.Children, b.Children) &&
		a.Text == b.Text &&
		maps.Equal(a.Styles, b.Styles) &&
		maps.Equal(a.Attrs, b.Attrs) &&
		slices.Equal(a.Classes, b.Classes) &&
		a.Slot == b.Slot &&
		a.ComponentID == b.ComponentID &&
		a.ComponentKey == b.ComponentKey &&
		a.ComponentRootID == b.ComponentRootID &&
		EqualOverrides(a.ComponentOverrides, b.ComponentOverrides) &&
		a.LinkedGroupID == b.LinkedGroupID &&
		slices.Equal(a.PreviewWidths, b.PreviewWidths)
}

// CloneRootCss returns a deep copy of r.
func CloneRootCss(r types.RootCss) types.RootCss {
	vars := maps.Clone(r.Vars)
	if vars == nil {
		vars = map[string]string{}
	}
	rules := make([]types.RootCssRule, len(r.Rules))
	for i, rule := range r.Rules {
		styles := maps.Clone(rule.Styles)
		if styles == nil {
			styles = map[string]string{}
		}
		rules[i] = types.RootCssRule{
			Selector:   rule.Selector,
			Media:      rule.Media,
			Styles:     styles,
			StyleOrder: slices.Clone(rule.StyleOrder),
		}
	}
	return types.RootCss{Vars: vars, VarOrder: slices.Clone(r.VarOrder), Rules: rules}
}

// EqualRootCssRules reports whether two rule slices are equal.
func EqualRootCssRules(a, b []types.RootCssRule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Selector != b[i].Selector || a[i].Media != b[i].Media || !maps.Equal(a[i].Styles, b[i].Styles) {
			return false
		}
	}
	return true
}

// EqualRootCss reports whether two RootCss values are equal.
func EqualRootCss(a, b types.RootCss) bool {
	return maps.Equal(a.Vars, b.Vars) && EqualRootCssRules(a.Rules, b.Rules)
}

func cloneIconNode(n types.IconNode) types.IconNode {
	cp := types.IconNode{
		Tag:      n.Tag,
		Children: make([]types.IconNode, len(n.Children)),
	}
	if n.Attrs != nil {
		cp.Attrs = maps.Clone(n.Attrs)
	}
	if n.Styles != nil {
		cp.Styles = maps.Clone(n.Styles)
	}
	cp.StyleOrder = slices.Clone(n.StyleOrder)
	cp.AttrOrder = slices.Clone(n.AttrOrder)
	for i, c := range n.Children {
		cp.Children[i] = cloneIconNode(c)
	}
	return cp
}

func equalIconNode(a, b types.IconNode) bool {
	if a.Tag != b.Tag || !maps.Equal(a.Attrs, b.Attrs) || !maps.Equal(a.Styles, b.Styles) || len(a.Children) != len(b.Children) {
		return false
	}
	for i := range a.Children {
		if !equalIconNode(a.Children[i], b.Children[i]) {
			return false
		}
	}
	return true
}

// CloneIcon returns a deep copy of an Icon.
func CloneIcon(ic types.Icon) types.Icon {
	cp := types.Icon{
		Name:     ic.Name,
		ViewBox:  ic.ViewBox,
		Attrs:    maps.Clone(ic.Attrs),
		Children: make([]types.IconNode, len(ic.Children)),
	}
	if cp.Attrs == nil {
		cp.Attrs = types.StyleMap{}
	}
	if ic.Styles != nil {
		cp.Styles = maps.Clone(ic.Styles)
	}
	cp.StyleOrder = slices.Clone(ic.StyleOrder)
	cp.AttrOrder = slices.Clone(ic.AttrOrder)
	for i, c := range ic.Children {
		cp.Children[i] = cloneIconNode(c)
	}
	return cp
}

// EqualIcon reports whether two Icons are structurally equal.
func EqualIcon(a, b types.Icon) bool {
	if a.Name != b.Name || a.ViewBox != b.ViewBox || !maps.Equal(a.Attrs, b.Attrs) || !maps.Equal(a.Styles, b.Styles) || len(a.Children) != len(b.Children) {
		return false
	}
	for i := range a.Children {
		if !equalIconNode(a.Children[i], b.Children[i]) {
			return false
		}
	}
	return true
}

// CloneIcons returns a deep copy of an icons map.
func CloneIcons(m map[string]types.Icon) map[string]types.Icon {
	out := make(map[string]types.Icon, len(m))
	for k, v := range m {
		out[k] = CloneIcon(v)
	}
	return out
}

// EqualIcons reports whether two icon maps are structurally equal.
func EqualIcons(a, b map[string]types.Icon) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !EqualIcon(va, vb) {
			return false
		}
	}
	return true
}

func cloneComponentTree(t types.ComponentTree) types.ComponentTree {
	cp := types.ComponentTree{
		Key:      t.Key,
		Slot:     t.Slot,
		Tag:      t.Tag,
		Name:     t.Name,
		Text:     t.Text,
		Styles:     maps.Clone(t.Styles),
		StyleOrder: slices.Clone(t.StyleOrder),
		Attrs:      maps.Clone(t.Attrs),
		AttrOrder:  slices.Clone(t.AttrOrder),
		Children: make([]types.ComponentTree, len(t.Children)),
	}
	if cp.Styles == nil {
		cp.Styles = types.StyleMap{}
	}
	if cp.Attrs == nil {
		cp.Attrs = types.StyleMap{}
	}
	if t.Classes != nil {
		cp.Classes = slices.Clone(t.Classes)
	}
	for i, c := range t.Children {
		cp.Children[i] = cloneComponentTree(c)
	}
	return cp
}

func equalComponentTree(a, b types.ComponentTree) bool {
	if a.Key != b.Key || a.Slot != b.Slot || a.Tag != b.Tag || a.Name != b.Name || a.Text != b.Text ||
		!maps.Equal(a.Styles, b.Styles) || !maps.Equal(a.Attrs, b.Attrs) || !slices.Equal(a.Classes, b.Classes) ||
		len(a.Children) != len(b.Children) {
		return false
	}
	for i := range a.Children {
		if !equalComponentTree(a.Children[i], b.Children[i]) {
			return false
		}
	}
	return true
}

// CloneComponent returns a deep copy of a Component.
func CloneComponent(c types.Component) types.Component {
	return types.Component{
		ID:   c.ID,
		Name: c.Name,
		Tree: cloneComponentTree(c.Tree),
	}
}

// EqualComponent reports whether two Components are structurally equal.
func EqualComponent(a, b types.Component) bool {
	return a.ID == b.ID && a.Name == b.Name && equalComponentTree(a.Tree, b.Tree)
}

// CloneComponents returns a deep copy of a components map.
func CloneComponents(m map[string]types.Component) map[string]types.Component {
	out := make(map[string]types.Component, len(m))
	for k, v := range m {
		out[k] = CloneComponent(v)
	}
	return out
}

// EqualComponents reports whether two component maps are structurally equal.
func EqualComponents(a, b map[string]types.Component) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !EqualComponent(va, vb) {
			return false
		}
	}
	return true
}
