package mcp

import (
	"encoding/json"
	"slices"

	"github.com/rocketonthemoon/weft/internal/types"
)

const maxListed = 50

// LayerSummary matches the compact layer shape returned across read/write MCP tools.
type LayerSummary struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Tag      string   `json:"tag"`
	Text     string   `json:"text,omitempty"`
	Width    string   `json:"width,omitempty"`
	Height   string   `json:"height,omitempty"`
	Position string   `json:"position,omitempty"`
	ZIndex   string   `json:"zIndex,omitempty"`
	Classes  []string `json:"classes,omitempty"`
	Children int      `json:"children,omitempty"`
}

// Trunc truncates s to at most n runes with a trailing ellipsis, returning "" when empty.
func Trunc(s string, n int) string {
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) > n && n > 1 {
		return string(runes[:n-1]) + "…"
	}
	return s
}

// SummaryOf returns a compact LayerSummary for id in doc, or nil if absent.
func SummaryOf(doc *types.Doc, id string) *LayerSummary {
	if doc == nil {
		return nil
	}
	n := doc.Nodes[id]
	if n == nil {
		return nil
	}
	st := n.Styles
	var cls []string
	if len(n.Classes) > 0 {
		cls = slices.Clone(n.Classes)
	}
	return &LayerSummary{
		ID:       id,
		Name:     n.Name,
		Tag:      n.Tag,
		Text:     Trunc(n.Text, 60),
		Width:    st["width"],
		Height:   st["height"],
		Position: st["position"],
		ZIndex:   st["zIndex"],
		Classes:  cls,
		Children: len(n.Children),
	}
}

// CapSlice truncates a slice to 50 items and records `<key>Total` when capped.
func CapSlice[T any](list []T, key string) map[string]any {
	if list == nil {
		list = []T{}
	}
	if len(list) > maxListed {
		return map[string]any{
			key:           list[:maxListed],
			key + "Total": len(list),
		}
	}
	return map[string]any{key: list}
}

// LayerDiffResult describes a per-field diff for one layer in a history step.
type LayerDiffResult struct {
	Status string
	Full   *types.Layer
	Diff   map[string]any
}

// LayerDiff computes the per-field diff between before and after layer snapshots.
func LayerDiff(before, after *types.Layer) LayerDiffResult {
	if before != nil && after == nil {
		return LayerDiffResult{Status: "deleted", Full: before}
	}
	if before == nil && after != nil {
		return LayerDiffResult{Status: "created", Full: after}
	}
	if before == nil && after == nil {
		return LayerDiffResult{Status: "unchanged"}
	}
	diff := map[string]any{}
	if before.Name != after.Name {
		diff["name"] = map[string]any{"before": before.Name, "after": after.Name}
	}
	if before.Tag != after.Tag {
		diff["tag"] = map[string]any{"before": before.Tag, "after": after.Tag}
	}
	bParent := ""
	aParent := ""
	var bParentAny any
	var aParentAny any
	if before.ParentID != nil {
		bParent = *before.ParentID
		bParentAny = bParent
	}
	if after.ParentID != nil {
		aParent = *after.ParentID
		aParentAny = aParent
	}
	if (before.ParentID == nil) != (after.ParentID == nil) || bParent != aParent {
		diff["parentId"] = map[string]any{"before": bParentAny, "after": aParentAny}
	}
	if before.Text != after.Text {
		diff["text"] = map[string]any{"before": before.Text, "after": after.Text}
	}

	bClasses := before.Classes
	if bClasses == nil {
		bClasses = []string{}
	}
	aClasses := after.Classes
	if aClasses == nil {
		aClasses = []string{}
	}
	if !slices.Equal(bClasses, aClasses) {
		diff["classes"] = map[string]any{"before": bClasses, "after": aClasses}
	}

	if sub := mapDiff(before.Styles, after.Styles); len(sub) > 0 {
		diff["styles"] = sub
	}
	if sub := mapDiff(before.Attrs, after.Attrs); len(sub) > 0 {
		diff["attrs"] = sub
	}

	if len(diff) == 0 {
		return LayerDiffResult{Status: "unchanged"}
	}
	return LayerDiffResult{Status: "updated", Diff: diff}
}

func mapDiff(before, after map[string]string) map[string]any {
	keys := map[string]struct{}{}
	for k := range before {
		keys[k] = struct{}{}
	}
	for k := range after {
		keys[k] = struct{}{}
	}
	if len(keys) == 0 {
		return nil
	}
	sub := map[string]any{}
	for k := range keys {
		bv, bOK := before[k]
		av, aOK := after[k]
		if bOK != aOK || (bOK && bv != av) {
			var bVal, aVal any
			if bOK {
				bVal = bv
			}
			if aOK {
				aVal = av
			}
			sub[k] = map[string]any{"before": bVal, "after": aVal}
		}
	}
	return sub
}

// MetaDiff computes a compact project-meta diff matching metaDiff in server/mcp-tools.ts.
func MetaDiff(before, after *types.PatchMeta) map[string]any {
	if before == nil && after == nil {
		return nil
	}
	diff := map[string]any{}
	var bPages, aPages []string
	var bRoot, aRoot any
	var bIcons, aIcons any
	var bComps, aComps any
	if before != nil {
		bPages = before.Pages
		if before.RootCss != nil {
			bRoot = before.RootCss
		}
		if before.Icons != nil {
			bIcons = before.Icons
		}
		if before.Components != nil {
			bComps = before.Components
		}
	}
	if after != nil {
		aPages = after.Pages
		if after.RootCss != nil {
			aRoot = after.RootCss
		}
		if after.Icons != nil {
			aIcons = after.Icons
		}
		if after.Components != nil {
			aComps = after.Components
		}
	}
	if !jsonEqual(bPages, aPages) {
		diff["pages"] = map[string]any{"before": bPages, "after": aPages}
	}
	if !jsonEqual(bRoot, aRoot) {
		diff["rootCss"] = map[string]any{"changed": true, "hint": "get_root_css() for the new state"}
	}
	if !jsonEqual(bIcons, aIcons) {
		diff["icons"] = map[string]any{"changed": true, "hint": "list_icons() for the new state"}
	}
	if !jsonEqual(bComps, aComps) {
		diff["components"] = map[string]any{"changed": true, "hint": "list_components() for the new state"}
	}
	if len(diff) == 0 {
		return nil
	}
	return diff
}

func jsonEqual(a, b any) bool {
	ab, aErr := json.Marshal(a)
	bb, bErr := json.Marshal(b)
	if aErr != nil || bErr != nil {
		return false
	}
	return string(ab) == string(bb)
}
