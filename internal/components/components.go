// Package components implements weft's reusable component templates, instantiation,
// slot override tracking, and instance propagation.
package components

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/rocketonthemoon/weft/internal/htmlimport"
	"github.com/rocketonthemoon/weft/internal/icons"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/rootcss"
	"github.com/rocketonthemoon/weft/internal/types"
)

// SlotOverride represents an override for one component slot/key in an instance.
type SlotOverride struct {
	Text       *string        `json:"text,omitempty"`
	Name       *string        `json:"name,omitempty"`
	Tag        *string        `json:"tag,omitempty"`
	Styles     map[string]any `json:"styles,omitempty"`
	StyleOrder []string       `json:"-"`
	Attrs      map[string]any `json:"attrs,omitempty"`
	AttrOrder  []string       `json:"-"`
	Classes    any            `json:"classes,omitempty"`
}

// Overrides maps slot name / component key / layer name -> SlotOverride (or string text shorthand).
type Overrides map[string]any

// SlotInfo describes a slot/node inside a ComponentTree.
type SlotInfo struct {
	Key  string `json:"key"`
	Slot string `json:"slot,omitempty"`
	Tag  string `json:"tag"`
	Name string `json:"name"`
}

// PropagateStats counts instances and layers updated during component propagation.
type PropagateStats struct {
	UpdatedInstances int `json:"updatedInstances"`
	CreatedNodes     int `json:"createdNodes"`
	RemovedNodes     int `json:"removedNodes"`
}

// Deps injects document state and mutation primitives required by Engine.
type Deps struct {
	GetState             func() *types.Doc
	PeekNodes            func() map[string]*types.Layer
	TouchNode            func(id string)
	GetNode              func(id string) (*types.Layer, error)
	IsPage               func(id string) bool
	SafePageOf           func(id string) string
	NestError            func(parent *types.Layer, childTag string, artboard bool) string
	InsertChild          func(parent *types.Layer, id string, index *int)
	NextArtboardPosition func(pageID string) (int, int)
	DefinedClasses       func(classes []string) ([]string, error)
	Mutate               func(ctx context.Context, source string, fn func(s *types.Doc) (any, error), meta map[string]any) (any, error)
	SpecTag              func(spec types.LayerSpec) string
}

// Engine manages reusable components and propagates updates across instances.
type Engine struct {
	deps Deps
}

// New constructs a component Engine with the supplied dependencies.
func New(deps Deps) *Engine {
	return &Engine{deps: deps}
}

func (e *Engine) peekNodes() map[string]*types.Layer {
	if e.deps.PeekNodes != nil {
		return e.deps.PeekNodes()
	}
	return e.deps.GetState().Nodes
}

func (e *Engine) touch(id string) {
	if e.deps.TouchNode != nil && id != "" {
		e.deps.TouchNode(id)
	}
}

func (e *Engine) specTag(spec types.LayerSpec) string {
	if e.deps.SpecTag != nil {
		return e.deps.SpecTag(spec)
	}
	t, err := model.CleanTag(spec.Tag)
	if err != nil {
		return "div"
	}
	return t
}

// ValidateComponentID validates a component identifier.
func ValidateComponentID(raw string) (string, error) {
	id := strings.TrimSpace(raw)
	if !model.ComponentNameRe.MatchString(id) {
		return "", model.NewHttpError(400, fmt.Sprintf(`Component names start with a letter and use letters, digits, - or _: "%s"`, id))
	}
	return id, nil
}

// CollectComponentSlots returns a flat pre-order list of slots in tree.
func CollectComponentSlots(tree *types.ComponentTree) []SlotInfo {
	out := []SlotInfo{}
	var walk func(t *types.ComponentTree)
	walk = func(t *types.ComponentTree) {
		if t == nil {
			return
		}
		out = append(out, SlotInfo{
			Key:  t.Key,
			Slot: t.Slot,
			Tag:  t.Tag,
			Name: t.Name,
		})
		for i := range t.Children {
			walk(&t.Children[i])
		}
	}
	walk(tree)
	return out
}

func collectTreeKeys(tree *types.ComponentTree) map[string]struct{} {
	set := map[string]struct{}{}
	var walk func(t *types.ComponentTree)
	walk = func(t *types.ComponentTree) {
		if t == nil {
			return
		}
		if t.Key != "" {
			set[t.Key] = struct{}{}
		}
		for i := range t.Children {
			walk(&t.Children[i])
		}
	}
	walk(tree)
	return set
}

func findTreeNode(tree *types.ComponentTree, slotOrKey string) *types.ComponentTree {
	if tree == nil {
		return nil
	}
	target := slotOrKey
	if target == "" {
		target = "root"
	}
	if tree.Slot == target || tree.Key == target || tree.Name == target {
		return tree
	}
	for i := range tree.Children {
		if hit := findTreeNode(&tree.Children[i], target); hit != nil {
			return hit
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// ExtractComponentOverridesFromSpec extracts slot overrides implied by a parsed HTML spec.
func ExtractComponentOverridesFromSpec(spec types.LayerSpec) Overrides {
	overrides := Overrides{}
	rootOv := SlotOverride{}
	hasRoot := false
	if strings.TrimSpace(spec.Text) != "" {
		txt := spec.Text
		rootOv.Text = &txt
		hasRoot = true
	}
	if len(spec.Styles) > 0 {
		rootOv.Styles = spec.Styles
		rootOv.StyleOrder = slices.Clone(spec.StyleOrder)
		hasRoot = true
	}
	if len(spec.Attrs) > 0 {
		rootOv.Attrs = spec.Attrs
		rootOv.AttrOrder = slices.Clone(spec.AttrOrder)
		hasRoot = true
	}
	if len(spec.Classes) > 0 {
		rootOv.Classes = spec.Classes
		hasRoot = true
	}
	if hasRoot {
		overrides["root"] = rootOv
	}

	var walk func(children []types.LayerSpec)
	walk = func(children []types.LayerSpec) {
		for _, c := range children {
			if c.Slot != "" {
				cov := SlotOverride{}
				hasCov := false
				if c.Text != "" {
					txt := c.Text
					cov.Text = &txt
					hasCov = true
				}
				if len(c.Styles) > 0 {
					cov.Styles = c.Styles
					cov.StyleOrder = slices.Clone(c.StyleOrder)
					hasCov = true
				}
				if len(c.Attrs) > 0 {
					cov.Attrs = c.Attrs
					cov.AttrOrder = slices.Clone(c.AttrOrder)
					hasCov = true
				}
				if len(c.Classes) > 0 {
					cov.Classes = c.Classes
					hasCov = true
				}
				if hasCov {
					overrides[c.Slot] = cov
				}
			}
			if len(c.Children) > 0 {
				walk(c.Children)
			}
		}
	}
	walk(spec.Children)
	return overrides
}

// TrackNodeOverrides merges touched fields from patch into node.ComponentOverrides.
func TrackNodeOverrides(node *types.Layer, patch map[string]any, nextStyles types.StyleMap) *types.ComponentOverrides {
	ov := types.ComponentOverrides{}
	hasAny := false
	if node != nil && node.ComponentOverrides != nil {
		ov = *node.ComponentOverrides
		ov.Styles = slices.Clone(node.ComponentOverrides.Styles)
		ov.Attrs = slices.Clone(node.ComponentOverrides.Attrs)
		hasAny = ov.Text || ov.Tag || ov.Name || ov.Classes || len(ov.Styles) > 0 || len(ov.Attrs) > 0
	}
	if _, ok := patch["name"]; ok {
		ov.Name = true
		hasAny = true
	}
	if _, ok := patch["tag"]; ok {
		ov.Tag = true
		hasAny = true
	}
	if _, ok := patch["text"]; ok {
		ov.Text = true
		hasAny = true
	}
	if _, ok := patch["classes"]; ok {
		ov.Classes = true
		hasAny = true
	}
	if rawStyles, ok := patch["styles"]; ok && rawStyles != nil {
		seen := map[string]struct{}{}
		for _, k := range ov.Styles {
			seen[k] = struct{}{}
		}
		if replace, _ := patch["replaceStyles"].(bool); replace {
			for k := range nextStyles {
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					ov.Styles = append(ov.Styles, k)
				}
			}
		}
		if sm, ok := rawStyles.(map[string]any); ok {
			for _, k := range sortedKeys(sm) {
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					ov.Styles = append(ov.Styles, k)
				}
			}
		} else if sm, ok := rawStyles.(types.StyleMap); ok {
			for _, k := range sortedKeys(sm) {
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					ov.Styles = append(ov.Styles, k)
				}
			}
		}
		if len(ov.Styles) > 0 {
			hasAny = true
		}
	}
	if rawAttrs, ok := patch["attrs"]; ok && rawAttrs != nil {
		seen := map[string]struct{}{}
		for _, k := range ov.Attrs {
			seen[k] = struct{}{}
		}
		if am, ok := rawAttrs.(map[string]any); ok {
			for _, k := range sortedKeys(am) {
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					ov.Attrs = append(ov.Attrs, k)
				}
			}
		} else if am, ok := rawAttrs.(types.StyleMap); ok {
			for _, k := range sortedKeys(am) {
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					ov.Attrs = append(ov.Attrs, k)
				}
			}
		}
		if len(ov.Attrs) > 0 {
			hasAny = true
		}
	}
	if !hasAny {
		return nil
	}
	return &ov
}

func (e *Engine) parseComponentHtml(htmlStr string, warnings *[]string) []types.LayerSpec {
	specs, w := htmlimport.HTMLToSpecs(htmlStr)
	if warnings != nil {
		*warnings = append(*warnings, w...)
	}
	return icons.ExpandIconSpecs(specs, e.deps.GetState().Icons, warnings)
}

func (e *Engine) nodeToComponentTree(nodeID string, doc *types.Doc) (types.ComponentTree, error) {
	usedKeys := map[string]struct{}{"root": {}}
	counter := 0
	var build func(nid string, isRoot bool) (types.ComponentTree, error)
	build = func(nid string, isRoot bool) (types.ComponentTree, error) {
		n := doc.Nodes[nid]
		if n == nil {
			return types.ComponentTree{}, model.NewHttpError(404, fmt.Sprintf(`Node "%s" not found`, nid))
		}
		var slot string
		if !isRoot && n.Slot != "" && model.SlotNameRe.MatchString(n.Slot) {
			if _, used := usedKeys[n.Slot]; !used {
				slot = n.Slot
			}
		}
		var key string
		if isRoot {
			key = "root"
		} else if slot != "" {
			key = slot
		} else if n.ComponentKey != "" && model.SlotNameRe.MatchString(n.ComponentKey) {
			if _, used := usedKeys[n.ComponentKey]; !used {
				key = n.ComponentKey
			}
		}
		if key == "" {
			for {
				counter++
				key = fmt.Sprintf("k%d", counter)
				if _, used := usedKeys[key]; !used {
					break
				}
			}
		}
		usedKeys[key] = struct{}{}

		styles := maps.Clone(n.Styles)
		if styles == nil {
			styles = types.StyleMap{}
		}
		if isRoot && n.ParentID != nil && slices.Contains(doc.Pages, *n.ParentID) {
			delete(styles, "left")
			delete(styles, "top")
			if styles["position"] == "absolute" {
				delete(styles, "position")
			}
		}
		children := []types.ComponentTree{}
		if _, isVoid := model.VoidTags[n.Tag]; !isVoid {
			for _, cid := range n.Children {
				childTree, err := build(cid, false)
				if err != nil {
					return types.ComponentTree{}, err
				}
				children = append(children, childTree)
			}
		}
		text := ""
		if !model.HoldsNoText(n.Tag) {
			text = n.Text
		}
		attrs := maps.Clone(n.Attrs)
		if attrs == nil {
			attrs = types.StyleMap{}
		}
		var classes []string
		if len(n.Classes) > 0 {
			classes = slices.Clone(n.Classes)
		}
		return types.ComponentTree{
			Key:        key,
			Slot:       slot,
			Tag:        n.Tag,
			Name:       n.Name,
			Text:       text,
			Styles:     styles,
			StyleOrder: types.MergeKeyOrder(n.StyleOrder, nil, styles),
			Attrs:      attrs,
			AttrOrder:  types.MergeKeyOrder(n.AttrOrder, nil, attrs),
			Classes:    classes,
			Children:   children,
		}, nil
	}
	return build(nodeID, true)
}

type specTreeOpts struct {
	prevTree *types.ComponentTree
	usedKeys map[string]struct{}
	counter  *int
	warnings *[]string
	isRoot   bool
}

func (e *Engine) specToComponentTree(spec types.LayerSpec, opts specTreeOpts) types.ComponentTree {
	s := e.deps.GetState()
	if opts.usedKeys == nil {
		opts.usedKeys = map[string]struct{}{}
	}
	if opts.counter == nil {
		c := 0
		opts.counter = &c
	}
	label := model.CleanName(spec.Name, spec.Tag)
	tag, err := model.CleanTag(spec.Tag)
	if err != nil {
		if opts.warnings != nil {
			*opts.warnings = append(*opts.warnings, fmt.Sprintf("%s: %s; using div", label, err.Error()))
		}
		tag = "div"
	}
	var slot string
	if spec.Slot != "" && model.SlotNameRe.MatchString(spec.Slot) {
		slot = spec.Slot
	}
	var key string
	if opts.isRoot {
		key = "root"
	} else if slot != "" {
		if _, used := opts.usedKeys[slot]; !used {
			key = slot
		}
	} else if opts.prevTree != nil && opts.prevTree.Key != "" {
		if _, used := opts.usedKeys[opts.prevTree.Key]; !used {
			key = opts.prevTree.Key
		}
	}
	if key == "" {
		for {
			*opts.counter++
			key = fmt.Sprintf("k%d", *opts.counter)
			if _, used := opts.usedKeys[key]; !used {
				break
			}
		}
	}
	opts.usedKeys[key] = struct{}{}

	styles, styleOrder := model.LenientMergeOrdered(model.MergeStyles, spec.Styles, spec.StyleOrder, opts.warnings, label)
	attrs, attrOrder := model.LenientMergeOrdered(func(b types.StyleMap, p map[string]any) (types.StyleMap, error) {
		return model.MergeAttrs(b, p, tag)
	}, spec.Attrs, spec.AttrOrder, opts.warnings, label)

	var classes []string
	for _, c := range spec.Classes {
		next, err := model.CleanClassList(append(slices.Clone(classes), c))
		if err != nil {
			if opts.warnings != nil {
				*opts.warnings = append(*opts.warnings, fmt.Sprintf("%s: %s", label, err.Error()))
			}
		} else {
			classes = next
		}
	}
	defined := map[string]struct{}{}
	for _, c := range rootcss.DefinedClasses(&s.RootCss) {
		defined[c] = struct{}{}
	}
	var missing, kept []string
	for _, c := range classes {
		if _, ok := defined[c]; ok {
			kept = append(kept, c)
		} else {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 && opts.warnings != nil {
		dotted := make([]string, len(missing))
		for i, c := range missing {
			dotted[i] = "." + c
		}
		verb := "aren't"
		if len(missing) == 1 {
			verb = "isn't"
		}
		*opts.warnings = append(*opts.warnings, fmt.Sprintf("%s: %s %s in root CSS; dropped", label, strings.Join(dotted, ", "), verb))
	}
	classes = kept

	noText := model.HoldsNoText(tag)
	text := spec.Text
	if noText && strings.TrimSpace(text) != "" && opts.warnings != nil {
		*opts.warnings = append(*opts.warnings, fmt.Sprintf("%s: <%s> can't hold text; dropped", label, tag))
	}
	if noText {
		text = ""
	}

	var prevChildren []types.ComponentTree
	if opts.prevTree != nil {
		prevChildren = opts.prevTree.Children
	}
	children := []types.ComponentTree{}
	if _, isVoid := model.VoidTags[tag]; !isVoid {
		compDummy := &types.Layer{ID: "comp", Tag: tag}
		for idx, child := range spec.Children {
			cTag := e.specTag(child)
			if why := e.deps.NestError(compDummy, cTag, false); why != "" {
				if opts.warnings != nil {
					*opts.warnings = append(*opts.warnings, fmt.Sprintf("%s: %s; skipped", model.CleanName(child.Name, child.Tag), why))
				}
				continue
			}
			var matchedPrev *types.ComponentTree
			if child.Slot != "" {
				for i := range prevChildren {
					if prevChildren[i].Slot == child.Slot || prevChildren[i].Key == child.Slot {
						matchedPrev = &prevChildren[i]
						break
					}
				}
			} else if idx < len(prevChildren) {
				matchedPrev = &prevChildren[idx]
			}
			children = append(children, e.specToComponentTree(child, specTreeOpts{
				prevTree: matchedPrev,
				usedKeys: opts.usedKeys,
				counter:  opts.counter,
				warnings: opts.warnings,
				isRoot:   false,
			}))
		}
	}

	return types.ComponentTree{
		Key:        key,
		Slot:       slot,
		Tag:        tag,
		Name:       label,
		Text:       text,
		Styles:     styles,
		StyleOrder: styleOrder,
		Attrs:      attrs,
		AttrOrder:  attrOrder,
		Classes:    classes,
		Children:   children,
	}
}

func (e *Engine) linkNodeSubtreeToComponent(nodeID string, comp types.Component) {
	s := e.deps.GetState()
	var walk func(nid string, spec *types.ComponentTree, rootID string)
	walk = func(nid string, spec *types.ComponentTree, rootID string) {
		n := s.Nodes[nid]
		if n == nil || spec == nil {
			return
		}
		e.touch(nid)
		n.ComponentID = comp.ID
		n.ComponentKey = spec.Key
		if nid != rootID {
			n.ComponentRootID = rootID
		} else {
			n.ComponentRootID = ""
		}
		for i := 0; i < len(spec.Children) && i < len(n.Children); i++ {
			walk(n.Children[i], &spec.Children[i], rootID)
		}
	}
	walk(nodeID, &comp.Tree, nodeID)
}

func resolveSpecOverride(spec *types.ComponentTree, overrides Overrides) *SlotOverride {
	if len(overrides) == 0 || spec == nil {
		return nil
	}
	var raw any
	var ok bool
	if spec.Slot != "" {
		raw, ok = overrides[spec.Slot]
	}
	if (!ok || raw == nil) && spec.Key != "" {
		raw, ok = overrides[spec.Key]
	}
	if (!ok || raw == nil) && spec.Name != "" {
		raw, ok = overrides[spec.Name]
	}
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case string:
		txt := v
		return &SlotOverride{Text: &txt}
	case SlotOverride:
		cp := v
		return &cp
	case *SlotOverride:
		return v
	case map[string]any:
		ov := &SlotOverride{}
		if s, ok := v["text"].(string); ok {
			ov.Text = &s
		}
		if s, ok := v["name"].(string); ok {
			ov.Name = &s
		}
		if s, ok := v["tag"].(string); ok {
			ov.Tag = &s
		}
		if st, ok := v["styles"].(map[string]any); ok {
			ov.Styles = st
		} else if st, ok := v["styles"].(types.StyleMap); ok {
			m := make(map[string]any, len(st))
			for k, val := range st {
				m[k] = val
			}
			ov.Styles = m
		}
		if so, ok := v["__styleOrder"].([]string); ok {
			ov.StyleOrder = slices.Clone(so)
		}
		if at, ok := v["attrs"].(map[string]any); ok {
			ov.Attrs = at
		} else if at, ok := v["attrs"].(types.StyleMap); ok {
			m := make(map[string]any, len(at))
			for k, val := range at {
				m[k] = val
			}
			ov.Attrs = m
		}
		if ao, ok := v["__attrOrder"].([]string); ok {
			ov.AttrOrder = slices.Clone(ao)
		}
		if cl, exists := v["classes"]; exists {
			ov.Classes = cl
		}
		return ov
	default:
		return nil
	}
}

func (e *Engine) createInstanceNodeFromSpec(
	spec types.ComponentTree,
	compID, instanceRootID, parentID string,
	index *int,
	overrides Overrides,
	rootNameOverride string,
	isRoot bool,
	warnings *[]string,
) int {
	s := e.deps.GetState()
	ovInput := resolveSpecOverride(&spec, overrides)

	label := spec.Name
	if isRoot && rootNameOverride != "" {
		label = model.CleanName(rootNameOverride, spec.Name)
	} else if ovInput != nil && ovInput.Name != nil {
		label = model.CleanName(*ovInput.Name, spec.Name)
	}

	tag := spec.Tag
	ov := types.ComponentOverrides{}
	hasOv := false
	if isRoot && rootNameOverride != "" && label != spec.Name {
		ov.Name = true
		hasOv = true
	}
	if ovInput != nil && ovInput.Name != nil {
		ov.Name = true
		hasOv = true
	}
	if ovInput != nil && ovInput.Tag != nil {
		nextTag, err := model.CleanTag(*ovInput.Tag)
		if err != nil {
			if warnings != nil {
				*warnings = append(*warnings, fmt.Sprintf("%s: %s", label, err.Error()))
			}
		} else {
			tag = nextTag
			ov.Tag = true
			hasOv = true
		}
	}

	var styles types.StyleMap
	var styleOrder []string
	if isRoot && e.deps.IsPage(parentID) {
		x, y := e.deps.NextArtboardPosition(parentID)
		styles = types.StyleMap{
			"left":            fmt.Sprintf("%dpx", x),
			"top":             fmt.Sprintf("%dpx", y),
			"width":           "390px",
			"height":          "fit-content",
			"backgroundColor": "#ffffff",
			"overflow":        "hidden",
		}
		for k, v := range spec.Styles {
			styles[k] = v
		}
		styles["position"] = "absolute"
		styleOrder = append([]string{"left", "top", "width", "height", "backgroundColor", "overflow"}, spec.StyleOrder...)
		styleOrder = append(styleOrder, "position")
		styleOrder = types.MergeKeyOrder(styleOrder, nil, styles)
	} else {
		styles = maps.Clone(spec.Styles)
		if styles == nil {
			styles = types.StyleMap{}
		}
		styleOrder = types.MergeKeyOrder(spec.StyleOrder, nil, styles)
	}
	if ovInput != nil && len(ovInput.Styles) > 0 {
		merged, mOrder := model.LenientMergeOrdered(model.MergeStyles, ovInput.Styles, ovInput.StyleOrder, warnings, label)
		for k, v := range merged {
			styles[k] = v
		}
		styleOrder = types.MergeKeyOrder(styleOrder, mOrder, styles)
		if len(merged) > 0 {
			ov.Styles = mOrder
			hasOv = true
		}
	}

	attrs := maps.Clone(spec.Attrs)
	if attrs == nil {
		attrs = types.StyleMap{}
	}
	attrOrder := types.MergeKeyOrder(spec.AttrOrder, nil, attrs)
	if ovInput != nil && len(ovInput.Attrs) > 0 {
		attrTag := tag
		merged, mAttrOrder := model.LenientMergeOrdered(func(b types.StyleMap, p map[string]any) (types.StyleMap, error) {
			return model.MergeAttrs(b, p, attrTag)
		}, ovInput.Attrs, ovInput.AttrOrder, warnings, label)
		for k, v := range ovInput.Attrs {
			if v == nil || v == "" {
				delete(attrs, k)
			}
		}
		for k, v := range merged {
			attrs[k] = v
		}
		attrOrder = types.MergeKeyOrder(attrOrder, mAttrOrder, attrs)
		if len(ovInput.Attrs) > 0 {
			ov.Attrs = types.OrderedAnyKeys(ovInput.Attrs, ovInput.AttrOrder)
			hasOv = true
		}
	}

	defined := map[string]struct{}{}
	for _, c := range rootcss.DefinedClasses(&s.RootCss) {
		defined[c] = struct{}{}
	}
	var classes []string
	for _, c := range spec.Classes {
		if _, ok := defined[c]; ok {
			classes = append(classes, c)
		}
	}
	if ovInput != nil && ovInput.Classes != nil {
		cleaned, err := model.CleanClassList(ovInput.Classes)
		if err != nil {
			if warnings != nil {
				*warnings = append(*warnings, fmt.Sprintf("%s: %s", label, err.Error()))
			}
		} else {
			classes = nil
			for _, c := range cleaned {
				if _, ok := defined[c]; ok {
					classes = append(classes, c)
				}
			}
			ov.Classes = true
			hasOv = true
		}
	}

	noText := model.HoldsNoText(tag)
	text := spec.Text
	if noText {
		text = ""
	}
	if !noText && ovInput != nil && ovInput.Text != nil {
		text = model.CleanText(*ovInput.Text)
		ov.Text = true
		hasOv = true
	}

	id := instanceRootID
	if !isRoot {
		id = model.NewID()
	}
	e.touch(id)
	pid := parentID
	layer := &types.Layer{
		ID:           id,
		Name:         label,
		Tag:          tag,
		ParentID:     &pid,
		Children:     []string{},
		Text:         text,
		Styles:       styles,
		StyleOrder:   styleOrder,
		Attrs:        attrs,
		AttrOrder:    attrOrder,
		Classes:      classes,
		ComponentID:  compID,
		ComponentKey: spec.Key,
	}
	if !isRoot {
		layer.ComponentRootID = instanceRootID
	}
	if hasOv {
		ovCopy := ov
		layer.ComponentOverrides = &ovCopy
	}
	s.Nodes[id] = layer
	e.touch(parentID)
	e.deps.InsertChild(s.Nodes[parentID], id, index)

	createdCount := 1
	if _, isVoid := model.VoidTags[tag]; !isVoid {
		for _, childSpec := range spec.Children {
			if why := e.deps.NestError(s.Nodes[id], childSpec.Tag, false); why != "" {
				if warnings != nil {
					*warnings = append(*warnings, fmt.Sprintf("%s: %s; skipped", childSpec.Name, why))
				}
				continue
			}
			createdCount += e.createInstanceNodeFromSpec(childSpec, compID, instanceRootID, id, nil, overrides, "", false, warnings)
		}
	}
	return createdCount
}

// InstantiateIntoState instantiates comp under parentID inside the active Doc mutation.
func (e *Engine) InstantiateIntoState(
	comp types.Component,
	parentID string,
	index *int,
	overrides Overrides,
	rootNameOverride string,
	warnings *[]string,
) (string, int) {
	rootID := model.NewID()
	count := e.createInstanceNodeFromSpec(comp.Tree, comp.ID, rootID, parentID, index, overrides, rootNameOverride, true, warnings)
	return rootID, count
}

// Propagate updates all live instances of comp to match its updated tree while preserving instance overrides.
func (e *Engine) Propagate(comp types.Component, warnings *[]string) PropagateStats {
	s := e.deps.GetState()
	readNodes := e.peekNodes()
	var rootIDs []string
	for _, n := range readNodes {
		if n != nil && n.ComponentID == comp.ID && (n.ComponentRootID == "" || n.ComponentRootID == n.ID) {
			rootIDs = append(rootIDs, n.ID)
		}
	}
	slices.Sort(rootIDs)

	defined := map[string]struct{}{}
	for _, c := range rootcss.DefinedClasses(&s.RootCss) {
		defined[c] = struct{}{}
	}

	stats := PropagateStats{}
	for _, instRootID := range rootIDs {
		rootNode := s.Nodes[instRootID]
		if rootNode == nil {
			continue
		}
		stats.UpdatedInstances++

		byKey := map[string]*types.Layer{}
		curReadNodes := e.peekNodes()
		for _, nid := range sortedKeys(curReadNodes) {
			n := curReadNodes[nid]
			if n != nil && n.ComponentRootID == rootNode.ID && n.ComponentKey != "" {
				byKey[n.ComponentKey] = s.Nodes[n.ID]
			}
		}
		visited := map[string]struct{}{}

		var syncSpec func(spec types.ComponentTree, parentID string, isRoot bool) string
		syncSpec = func(spec types.ComponentTree, parentID string, isRoot bool) string {
			var existing *types.Layer
			if isRoot {
				existing = rootNode
			} else {
				existing = byKey[spec.Key]
			}

			if existing == nil {
				stats.CreatedNodes += e.createInstanceNodeFromSpec(spec, comp.ID, rootNode.ID, parentID, nil, nil, "", false, warnings)
				parent := s.Nodes[parentID]
				var createdID string
				if parent != nil && len(parent.Children) > 0 {
					createdID = parent.Children[len(parent.Children)-1]
				}
				var markVisited func(nid string)
				markVisited = func(nid string) {
					visited[nid] = struct{}{}
					n := s.Nodes[nid]
					if n == nil {
						return
					}
					for _, c := range n.Children {
						markVisited(c)
					}
				}
				if createdID != "" {
					markVisited(createdID)
				}
				return createdID
			}

			visited[existing.ID] = struct{}{}
			e.touch(existing.ID)

			prevParentID := ""
			if existing.ParentID != nil {
				prevParentID = *existing.ParentID
			}
			if !isRoot && prevParentID != parentID && prevParentID != "" {
				if prev := s.Nodes[prevParentID]; prev != nil {
					e.touch(prevParentID)
					filtered := make([]string, 0, len(prev.Children))
					for _, c := range prev.Children {
						if c != existing.ID {
							filtered = append(filtered, c)
						}
					}
					prev.Children = filtered
				}
			}

			pid := parentID
			existing.ParentID = &pid
			existing.ComponentID = comp.ID
			existing.ComponentKey = spec.Key
			if isRoot {
				existing.ComponentRootID = ""
			} else {
				existing.ComponentRootID = rootNode.ID
			}

			ov := types.ComponentOverrides{}
			if existing.ComponentOverrides != nil {
				ov = *existing.ComponentOverrides
			}
			if !ov.Name {
				existing.Name = spec.Name
			}
			if !ov.Tag && existing.Tag != spec.Tag {
				if why := e.deps.NestError(s.Nodes[parentID], spec.Tag, e.deps.IsPage(parentID)); why != "" {
					if warnings != nil {
						*warnings = append(*warnings, fmt.Sprintf("%s: cannot switch tag to <%s> (%s)", existing.Name, spec.Tag, why))
					}
				} else {
					existing.Tag = spec.Tag
				}
			}

			noText := model.HoldsNoText(existing.Tag)
			if !ov.Text {
				if noText {
					existing.Text = ""
				} else {
					existing.Text = spec.Text
				}
			} else if noText {
				existing.Text = ""
			}

			nextStyles := maps.Clone(spec.Styles)
			if nextStyles == nil {
				nextStyles = types.StyleMap{}
			}
			if isRoot && e.deps.IsPage(parentID) {
				for _, k := range []string{"left", "top", "position"} {
					if val, ok := existing.Styles[k]; ok {
						nextStyles[k] = val
					}
				}
			}
			nextOrder := slices.Clone(spec.StyleOrder)
			if isRoot && e.deps.IsPage(parentID) {
				nextOrder = append(nextOrder, "left", "top", "position")
			}
			for _, k := range ov.Styles {
				if val, ok := existing.Styles[k]; ok {
					nextStyles[k] = val
					nextOrder = append(nextOrder, k)
				} else {
					delete(nextStyles, k)
				}
			}
			existing.Styles = nextStyles
			existing.StyleOrder = types.MergeKeyOrder(nextOrder, nil, nextStyles)

			nextAttrs := maps.Clone(spec.Attrs)
			if nextAttrs == nil {
				nextAttrs = types.StyleMap{}
			}
			nextAttrOrder := slices.Clone(spec.AttrOrder)
			for _, k := range ov.Attrs {
				if val, ok := existing.Attrs[k]; ok {
					nextAttrs[k] = val
					nextAttrOrder = append(nextAttrOrder, k)
				} else {
					delete(nextAttrs, k)
				}
			}
			existing.Attrs = nextAttrs
			existing.AttrOrder = types.MergeKeyOrder(nextAttrOrder, nil, nextAttrs)

			if !ov.Classes {
				var cls []string
				for _, c := range spec.Classes {
					if _, ok := defined[c]; ok {
						cls = append(cls, c)
					}
				}
				existing.Classes = cls
			}

			var customChildren []string
			for _, cid := range existing.Children {
				if child := s.Nodes[cid]; child != nil && child.ComponentRootID != rootNode.ID {
					customChildren = append(customChildren, cid)
				}
			}
			nextChildren := make([]string, 0, len(spec.Children)+len(customChildren))
			if _, isVoid := model.VoidTags[existing.Tag]; !isVoid {
				for _, cSpec := range spec.Children {
					if why := e.deps.NestError(existing, cSpec.Tag, false); why != "" {
						if warnings != nil {
							*warnings = append(*warnings, fmt.Sprintf("%s: %s; skipped", cSpec.Name, why))
						}
						continue
					}
					if cid := syncSpec(cSpec, existing.ID, false); cid != "" {
						nextChildren = append(nextChildren, cid)
					}
				}
			}
			nextChildren = append(nextChildren, customChildren...)
			existing.Children = nextChildren
			return existing.ID
		}

		rootParent := ""
		if rootNode.ParentID != nil {
			rootParent = *rootNode.ParentID
		}
		syncSpec(comp.Tree, rootParent, true)

		pid := e.deps.SafePageOf(rootNode.ID)
		afterNodes := e.peekNodes()
		stray := map[string]struct{}{}
		for nid, n := range afterNodes {
			if n != nil && n.ComponentRootID == rootNode.ID {
				if _, vis := visited[nid]; !vis {
					stray[nid] = struct{}{}
				}
			}
		}
		strayIDs := sortedKeys(stray)

		// Rescue custom children inside removed component slots by moving them to nearest surviving ancestor.
		for _, nid := range strayIDs {
			n := afterNodes[nid]
			if n == nil {
				continue
			}
			for _, cid := range slices.Clone(n.Children) {
				if _, isStray := stray[cid]; isStray || afterNodes[cid] == nil {
					continue
				}
				var up string
				if n.ParentID != nil {
					up = *n.ParentID
				}
				for up != "" {
					if _, upStray := stray[up]; !upStray {
						break
					}
					upNode := afterNodes[up]
					if upNode == nil || upNode.ParentID == nil {
						up = ""
						break
					}
					up = *upNode.ParentID
				}
				if up == "" || afterNodes[up] == nil {
					continue
				}
				e.touch(cid)
				e.touch(up)
				upCopy := up
				s.Nodes[cid].ParentID = &upCopy
				s.Nodes[up].Children = append(s.Nodes[up].Children, cid)
			}
		}

		for _, nid := range strayIDs {
			n := s.Nodes[nid]
			if n == nil {
				continue
			}
			e.touch(nid)
			for i := range s.Comments {
				if s.Comments[i].NodeID == nid {
					if s.Comments[i].LayerName == "" {
						s.Comments[i].LayerName = n.Name
					}
					if s.Comments[i].PageID == "" && pid != "" {
						s.Comments[i].PageID = pid
					}
				}
			}
			if n.ParentID != nil && *n.ParentID != "" {
				if parent := s.Nodes[*n.ParentID]; parent != nil {
					e.touch(*n.ParentID)
					filtered := make([]string, 0, len(parent.Children))
					for _, c := range parent.Children {
						if c != nid {
							filtered = append(filtered, c)
						}
					}
					parent.Children = filtered
				}
			}
			delete(s.Nodes, nid)
			stats.RemovedNodes++
		}
	}
	return stats
}

// ComponentSummary is returned by List.
type ComponentSummary struct {
	ID                  string         `json:"id"`
	Name                string         `json:"name"`
	RootTag             string         `json:"rootTag"`
	Classes             []string       `json:"classes"`
	Slots               []SlotInfo     `json:"slots"`
	InstanceCount       int            `json:"instanceCount"`
	InstanceCountByPage map[string]int `json:"instanceCountByPage"`
}

// List summarizes every component and where it is instantiated across pages.
func (e *Engine) List(doc *types.Doc) []ComponentSummary {
	if doc == nil {
		doc = e.deps.GetState()
	}
	counts := map[string]int{}
	perPage := map[string]map[string]int{}
	for _, n := range doc.Nodes {
		if n == nil || n.ComponentID == "" || n.ComponentRootID != "" {
			continue
		}
		counts[n.ComponentID]++
		pid := ""
		if n.ParentID != nil {
			pid = *n.ParentID
		}
		for pid != "" {
			p := doc.Nodes[pid]
			if p == nil {
				break
			}
			if slices.Contains(doc.Pages, pid) {
				break
			}
			if p.ParentID != nil {
				pid = *p.ParentID
			} else {
				pid = ""
			}
		}
		if pid == "" || !slices.Contains(doc.Pages, pid) {
			if len(doc.Pages) > 0 {
				pid = doc.Pages[0]
			} else {
				pid = ""
			}
		}
		if pid == "" {
			continue
		}
		if perPage[n.ComponentID] == nil {
			perPage[n.ComponentID] = map[string]int{}
		}
		perPage[n.ComponentID][pid]++
	}

	out := make([]ComponentSummary, 0, len(doc.Components))
	for _, cid := range sortedKeys(doc.Components) {
		c := doc.Components[cid]
		classes := slices.Clone(c.Tree.Classes)
		if classes == nil {
			classes = []string{}
		}
		pp := perPage[c.ID]
		if pp == nil {
			pp = map[string]int{}
		}
		out = append(out, ComponentSummary{
			ID:                  c.ID,
			Name:                c.Name,
			RootTag:             c.Tree.Tag,
			Classes:             classes,
			Slots:               CollectComponentSlots(&c.Tree),
			InstanceCount:       counts[c.ID],
			InstanceCountByPage: pp,
		})
	}
	return out
}

func (e *Engine) didYouMeanComponent(compID string, comps map[string]types.Component) string {
	items := make([]model.NamedItem, 0, len(comps))
	for _, k := range sortedKeys(comps) {
		c := comps[k]
		items = append(items, model.NamedItem{ID: c.ID, Name: c.Name})
	}
	return model.DidYouMean("component", compID, items)
}

func (e *Engine) assertCanNest(parent *types.Layer, childTag string, artboard bool) error {
	if why := e.deps.NestError(parent, childTag, artboard); why != "" {
		return model.NewHttpError(400, why)
	}
	return nil
}

// CreateOptions configures Engine.Create.
type CreateOptions struct {
	Name       string
	NodeID     string
	HTML       string
	LinkSource *bool // defaults to true if nil
	Overwrite  bool
}

// CreateResult is returned by Engine.Create.
type CreateResult struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Slots        []SlotInfo `json:"slots"`
	LinkedSource bool       `json:"linkedSource"`
	*PropagateStats
	Warnings []string `json:"warnings,omitempty"`
}

// Create registers a new component from either an existing layer subtree or HTML.
func (e *Engine) Create(ctx context.Context, opts CreateOptions, source string) (CreateResult, error) {
	if source == "" {
		source = "mcp"
	}
	s0 := e.deps.GetState()
	compID, err := ValidateComponentID(opts.Name)
	if err != nil {
		return CreateResult{}, err
	}
	if opts.NodeID == "" && opts.HTML == "" {
		return CreateResult{}, model.NewHttpError(400, "Provide either nodeId or html to create a component")
	}
	if _, exists := s0.Components[compID]; exists && !opts.Overwrite {
		return CreateResult{}, model.NewHttpError(409, fmt.Sprintf(`Component "%s" already exists (pass overwrite: true to replace it)`, compID))
	}

	linkSource := true
	if opts.LinkSource != nil {
		linkSource = *opts.LinkSource
	}

	var warnings []string
	var tree types.ComponentTree
	if opts.NodeID != "" {
		src, err := e.deps.GetNode(opts.NodeID)
		if err != nil {
			return CreateResult{}, err
		}
		if e.deps.IsPage(src.ID) {
			return CreateResult{}, model.NewHttpError(400, "Pages cannot be converted into components")
		}
		tree, err = e.nodeToComponentTree(src.ID, s0)
		if err != nil {
			return CreateResult{}, err
		}
	} else {
		specs := e.parseComponentHtml(opts.HTML, &warnings)
		if len(specs) != 1 {
			return CreateResult{}, model.NewHttpError(400, "Component HTML must have a single root element")
		}
		var prevTree *types.ComponentTree
		if prev, ok := s0.Components[compID]; ok {
			tCopy := prev.Tree
			prevTree = &tCopy
		}
		tree = e.specToComponentTree(specs[0], specTreeOpts{
			prevTree: prevTree,
			warnings: &warnings,
			isRoot:   true,
		})
	}

	normTree, err := model.NormalizeComponentTree(treeToRawMap(tree), &model.ComponentTreeOpts{Warnings: &warnings})
	if err != nil {
		return CreateResult{}, err
	}
	comp := types.Component{
		ID:   compID,
		Name: model.CleanName(opts.Name, compID),
		Tree: normTree,
	}

	var stats PropagateStats
	var nodeIDs []string
	if opts.NodeID != "" {
		nodeIDs = []string{opts.NodeID}
	}
	_, err = e.deps.Mutate(ctx, source, func(s *types.Doc) (any, error) {
		next := maps.Clone(s.Components)
		if next == nil {
			next = map[string]types.Component{}
		}
		next[compID] = comp
		s.Components = next
		if opts.NodeID != "" && linkSource {
			e.linkNodeSubtreeToComponent(opts.NodeID, comp)
		}
		if opts.Overwrite {
			stats = e.Propagate(comp, &warnings)
		}
		return comp, nil
	}, map[string]any{"tool": "create_component", "target": compID, "nodeIds": nodeIDs})
	if err != nil {
		return CreateResult{}, err
	}

	res := CreateResult{
		ID:           comp.ID,
		Name:         comp.Name,
		Slots:        CollectComponentSlots(&comp.Tree),
		LinkedSource: opts.NodeID != "" && linkSource,
		Warnings:     warnings,
	}
	if opts.Overwrite {
		res.PropagateStats = &stats
	}
	return res, nil
}

// InstantiateOptions configures Engine.Instantiate.
type InstantiateOptions struct {
	Component string
	ParentID  string
	Index     *int
	Name      string
	Overrides Overrides
}

// InstantiateResult is returned by Engine.Instantiate.
type InstantiateResult struct {
	ID        string   `json:"id"`
	Component string   `json:"component"`
	Name      string   `json:"name"`
	ParentID  string   `json:"parentId"`
	Layers    int      `json:"layers"`
	Warnings  []string `json:"warnings,omitempty"`
}

// Instantiate creates a live component instance under parentId (or the active page).
func (e *Engine) Instantiate(ctx context.Context, opts InstantiateOptions, source string) (InstantiateResult, error) {
	if source == "" {
		source = "mcp"
	}
	s0 := e.deps.GetState()
	comp, ok := s0.Components[opts.Component]
	if !ok {
		return InstantiateResult{}, model.NewHttpError(404, fmt.Sprintf(`Component "%s" not found%s`, opts.Component, e.didYouMeanComponent(opts.Component, s0.Components)))
	}
	pid := strings.TrimSpace(opts.ParentID)
	if pid == "" {
		pid = s0.RootID
	}
	parent, err := e.deps.GetNode(pid)
	if err != nil {
		return InstantiateResult{}, err
	}
	if err := e.assertCanNest(parent, comp.Tree.Tag, false); err != nil {
		return InstantiateResult{}, err
	}

	var warnings []string
	var unknown []string
	for _, k := range sortedKeys(opts.Overrides) {
		if findTreeNode(&comp.Tree, k) == nil {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		slots := CollectComponentSlots(&comp.Tree)
		slotNames := make([]string, len(slots))
		for i, sl := range slots {
			if sl.Slot != "" {
				slotNames[i] = sl.Slot
			} else {
				slotNames[i] = sl.Key
			}
		}
		quoted := make([]string, len(unknown))
		for i, k := range unknown {
			quoted[i] = fmt.Sprintf(`"%s"`, k)
		}
		plural, matchVerb, wasVerb := "", "es", "was"
		if len(unknown) > 1 {
			plural, matchVerb, wasVerb = "s", "", "were"
		}
		warnings = append(warnings, fmt.Sprintf(`Override%s %s match%s no slot in "%s" and %s ignored (slots: %s)`,
			plural, strings.Join(quoted, ", "), matchVerb, comp.ID, wasVerb, strings.Join(slotNames, ", ")))
	}

	type instOut struct {
		rootID string
		count  int
	}
	rawRes, err := e.deps.Mutate(ctx, source, func(s *types.Doc) (any, error) {
		rootID, count := e.InstantiateIntoState(comp, parent.ID, opts.Index, opts.Overrides, opts.Name, &warnings)
		return instOut{rootID: rootID, count: count}, nil
	}, map[string]any{"tool": "instantiate_component", "target": comp.ID})
	if err != nil {
		return InstantiateResult{}, err
	}
	res := rawRes.(instOut)
	return InstantiateResult{
		ID:        res.rootID,
		Component: comp.ID,
		Name:      e.deps.GetState().Nodes[res.rootID].Name,
		ParentID:  parent.ID,
		Layers:    res.count,
		Warnings:  warnings,
	}, nil
}

// UpdatePatchItem targets a single slot with a layer patch in Engine.Update.
type UpdatePatchItem struct {
	Slot       string         `json:"slot"`
	Patch      map[string]any `json:"patch"`
	StyleOrder []string       `json:"-"`
	AttrOrder  []string       `json:"-"`
}

// AppendHtmlSpec appends HTML children into a parent slot in Engine.Update.
type AppendHtmlSpec struct {
	HTML       string `json:"html"`
	ParentSlot string `json:"parentSlot"`
	Index      *int   `json:"index"`
}

// UpdateOptions configures Engine.Update.
type UpdateOptions struct {
	Component  string
	HTML       *string
	Slot       string
	Patch      map[string]any
	StyleOrder []string
	AttrOrder  []string
	Patches    []UpdatePatchItem
	AppendHtml *AppendHtmlSpec
	RemoveSlot string
	Verbose    bool
}

// UpdateResult is returned by Engine.Update.
type UpdateResult struct {
	Component        string     `json:"component"`
	UpdatedInstances int        `json:"updatedInstances"`
	CreatedNodes     int        `json:"createdNodes"`
	RemovedNodes     int        `json:"removedNodes"`
	SlotCount        int        `json:"slotCount"`
	ChangedSlots     []string   `json:"changedSlots"`
	Slots            []SlotInfo `json:"slots,omitempty"`
	Warnings         []string   `json:"warnings,omitempty"`
}

func cloneComponentTree(t types.ComponentTree) types.ComponentTree {
	out := t
	out.Styles = maps.Clone(t.Styles)
	out.StyleOrder = slices.Clone(t.StyleOrder)
	if out.Styles == nil {
		out.Styles = types.StyleMap{}
	}
	out.Attrs = maps.Clone(t.Attrs)
	out.AttrOrder = slices.Clone(t.AttrOrder)
	if out.Attrs == nil {
		out.Attrs = types.StyleMap{}
	}
	if len(t.Classes) > 0 {
		out.Classes = slices.Clone(t.Classes)
	}
	out.Children = make([]types.ComponentTree, len(t.Children))
	for i, c := range t.Children {
		out.Children[i] = cloneComponentTree(c)
	}
	return out
}

// Update edits a component template (HTML replace, slot removal, appendHtml, or slot patch list) and propagates to instances.
func (e *Engine) Update(ctx context.Context, opts UpdateOptions, source string) (UpdateResult, error) {
	if source == "" {
		source = "mcp"
	}
	s0 := e.deps.GetState()
	prevComp, ok := s0.Components[opts.Component]
	if !ok {
		return UpdateResult{}, model.NewHttpError(404, fmt.Sprintf(`Component "%s" not found%s`, opts.Component, e.didYouMeanComponent(opts.Component, s0.Components)))
	}
	hasAppend := opts.AppendHtml != nil && opts.AppendHtml.HTML != ""
	if opts.HTML == nil && opts.Patch == nil && len(opts.Patches) == 0 && !hasAppend && opts.RemoveSlot == "" {
		return UpdateResult{}, model.NewHttpError(400, "Nothing to update: pass html, patch, patches, appendHtml or removeSlot")
	}

	var warnings []string
	var nextTree types.ComponentTree

	if opts.HTML != nil {
		specs := e.parseComponentHtml(*opts.HTML, &warnings)
		if len(specs) != 1 {
			return UpdateResult{}, model.NewHttpError(400, "Component HTML must have a single root element")
		}
		prevTreeCopy := prevComp.Tree
		nextTree = e.specToComponentTree(specs[0], specTreeOpts{
			prevTree: &prevTreeCopy,
			warnings: &warnings,
			isRoot:   true,
		})
	} else {
		nextTree = cloneComponentTree(prevComp.Tree)
		if opts.RemoveSlot != "" {
			if opts.RemoveSlot == "root" || opts.RemoveSlot == nextTree.Key {
				return UpdateResult{}, model.NewHttpError(400, "Cannot remove the component root")
			}
			removed := false
			var prune func(node *types.ComponentTree)
			prune = func(node *types.ComponentTree) {
				before := len(node.Children)
				kept := make([]types.ComponentTree, 0, before)
				for _, c := range node.Children {
					if c.Slot == opts.RemoveSlot || c.Key == opts.RemoveSlot || c.Name == opts.RemoveSlot {
						removed = true
						continue
					}
					kept = append(kept, c)
				}
				node.Children = kept
				if len(node.Children) == before || !removed {
					for i := range node.Children {
						prune(&node.Children[i])
					}
				}
			}
			prune(&nextTree)
			if !removed {
				return UpdateResult{}, model.NewHttpError(404, fmt.Sprintf(`Slot "%s" not found in component "%s"`, opts.RemoveSlot, opts.Component))
			}
		}

		if hasAppend {
			ps := opts.AppendHtml.ParentSlot
			if ps == "" {
				ps = "root"
			}
			target := findTreeNode(&nextTree, ps)
			if target == nil {
				return UpdateResult{}, model.NewHttpError(404, fmt.Sprintf(`Parent slot "%s" not found`, opts.AppendHtml.ParentSlot))
			}
			specs := e.parseComponentHtml(opts.AppendHtml.HTML, &warnings)
			if len(specs) == 0 {
				for _, w := range warnings {
					if strings.HasPrefix(w, "<icon") {
						return UpdateResult{}, model.NewHttpError(400, w)
					}
				}
				return UpdateResult{}, model.NewHttpError(400, "No elements found in appendHtml.html")
			}
			usedKeys := collectTreeKeys(&nextTree)
			counter := len(usedKeys)
			idx := len(target.Children)
			if opts.AppendHtml.Index != nil {
				idx = *opts.AppendHtml.Index
				if idx < 0 {
					idx = 0
				} else if idx > len(target.Children) {
					idx = len(target.Children)
				}
			}
			inserted := make([]types.ComponentTree, 0, len(specs))
			compDummy := &types.Layer{ID: "comp", Tag: target.Tag}
			for _, sp := range specs {
				if err := e.assertCanNest(compDummy, e.specTag(sp), false); err != nil {
					return UpdateResult{}, err
				}
				inserted = append(inserted, e.specToComponentTree(sp, specTreeOpts{
					usedKeys: usedKeys,
					counter:  &counter,
					warnings: &warnings,
					isRoot:   false,
				}))
			}
			target.Children = slices.Insert(target.Children, idx, inserted...)
		}

		patchList := opts.Patches
		if len(patchList) == 0 && opts.Patch != nil {
			sl := opts.Slot
			if sl == "" {
				sl = "root"
			}
			patchList = []UpdatePatchItem{{Slot: sl, Patch: opts.Patch, StyleOrder: opts.StyleOrder, AttrOrder: opts.AttrOrder}}
		}
		for _, item := range patchList {
			targetSlot := item.Slot
			if targetSlot == "" {
				targetSlot = "root"
			}
			target := findTreeNode(&nextTree, targetSlot)
			if target == nil {
				return UpdateResult{}, model.NewHttpError(404, fmt.Sprintf(`Slot "%s" not found in component "%s"`, targetSlot, opts.Component))
			}
			p := item.Patch
			if rawName, ok := p["name"]; ok && rawName != nil {
				target.Name = model.CleanName(fmt.Sprint(rawName), target.Name)
			}
			if rawTag, ok := p["tag"]; ok && rawTag != nil {
				nextTag, err := model.CleanTag(fmt.Sprint(rawTag))
				if err != nil {
					return UpdateResult{}, err
				}
				if _, isVoid := model.VoidTags[nextTag]; isVoid && len(target.Children) > 0 {
					return UpdateResult{}, model.NewHttpError(400, fmt.Sprintf("<%s> can't contain child layers", nextTag))
				}
				target.Tag = nextTag
			}
			if rawText, ok := p["text"]; ok {
				if model.HoldsNoText(target.Tag) || rawText == nil {
					target.Text = ""
				} else {
					target.Text = model.CleanText(fmt.Sprint(rawText))
				}
			}
			if rawStyles, ok := p["styles"].(map[string]any); ok {
				base := target.Styles
				baseOrder := target.StyleOrder
				if rep, _ := p["replaceStyles"].(bool); rep {
					base = types.StyleMap{}
					baseOrder = nil
				}
				merged, nextOrder, err := model.MergeStylesOrdered(base, baseOrder, rawStyles, item.StyleOrder)
				if err != nil {
					return UpdateResult{}, err
				}
				target.Styles = merged
				target.StyleOrder = nextOrder
			}
			if rawAttrs, ok := p["attrs"].(map[string]any); ok {
				merged, nextAttrOrder, err := model.MergeAttrsOrdered(target.Attrs, target.AttrOrder, rawAttrs, item.AttrOrder, target.Tag)
				if err != nil {
					return UpdateResult{}, err
				}
				target.Attrs = merged
				target.AttrOrder = nextAttrOrder
			}
			nextClasses := slices.Clone(target.Classes)
			if rawCls, ok := p["classes"]; ok {
				cleaned, err := model.CleanClassList(rawCls)
				if err != nil {
					return UpdateResult{}, err
				}
				nextClasses, err = e.deps.DefinedClasses(cleaned)
				if err != nil {
					return UpdateResult{}, err
				}
			}
			if addCls, ok := p["addClasses"]; ok {
				added, err := model.CleanClassList(addCls)
				if err != nil {
					return UpdateResult{}, err
				}
				combined, err := model.CleanClassList(append(nextClasses, added...))
				if err != nil {
					return UpdateResult{}, err
				}
				nextClasses, err = e.deps.DefinedClasses(combined)
				if err != nil {
					return UpdateResult{}, err
				}
			}
			if remCls, ok := p["removeClasses"]; ok {
				dropList, err := model.CleanClassList(remCls)
				if err != nil {
					return UpdateResult{}, err
				}
				drop := map[string]struct{}{}
				for _, c := range dropList {
					drop[c] = struct{}{}
				}
				var filtered []string
				for _, c := range nextClasses {
					if _, d := drop[c]; !d {
						filtered = append(filtered, c)
					}
				}
				nextClasses = filtered
			}
			if len(nextClasses) > 0 {
				target.Classes = nextClasses
			} else {
				target.Classes = nil
			}
		}
	}

	normTree, err := model.NormalizeComponentTree(treeToRawMap(nextTree), &model.ComponentTreeOpts{Warnings: &warnings})
	if err != nil {
		return UpdateResult{}, err
	}
	updatedComp := types.Component{
		ID:   prevComp.ID,
		Name: prevComp.Name,
		Tree: normTree,
	}

	var stats PropagateStats
	_, err = e.deps.Mutate(ctx, source, func(s *types.Doc) (any, error) {
		next := maps.Clone(s.Components)
		if next == nil {
			next = map[string]types.Component{}
		}
		next[updatedComp.ID] = updatedComp
		s.Components = next
		stats = e.Propagate(updatedComp, &warnings)
		return updatedComp, nil
	}, map[string]any{"tool": "update_component", "target": updatedComp.ID})
	if err != nil {
		return UpdateResult{}, err
	}

	allSlots := CollectComponentSlots(&updatedComp.Tree)
	changedSlots := []string{}
	if len(opts.Patches) > 0 {
		for _, p := range opts.Patches {
			sl := p.Slot
			if sl == "" {
				sl = "root"
			}
			changedSlots = append(changedSlots, sl)
		}
	} else if opts.Patch != nil {
		sl := opts.Slot
		if sl == "" {
			sl = "root"
		}
		changedSlots = append(changedSlots, sl)
	}

	res := UpdateResult{
		Component:        updatedComp.ID,
		UpdatedInstances: stats.UpdatedInstances,
		CreatedNodes:     stats.CreatedNodes,
		RemovedNodes:     stats.RemovedNodes,
		SlotCount:        len(allSlots),
		ChangedSlots:     changedSlots,
		Warnings:         warnings,
	}
	if opts.Verbose {
		res.Slots = allSlots
	}
	return res, nil
}

// RemoveOptions configures Engine.Remove.
type RemoveOptions struct {
	Component string
	Detach    *bool // defaults to true
}

// RemoveResult is returned by Engine.Remove.
type RemoveResult struct {
	Deleted           string `json:"deleted"`
	DetachedInstances int    `json:"detachedInstances"`
}

// Remove deletes a component definition and optionally detaches all instances.
func (e *Engine) Remove(ctx context.Context, opts RemoveOptions, source string) (RemoveResult, error) {
	if source == "" {
		source = "mcp"
	}
	s0 := e.deps.GetState()
	comp, ok := s0.Components[opts.Component]
	if !ok {
		return RemoveResult{}, model.NewHttpError(404, fmt.Sprintf(`Component "%s" not found%s`, opts.Component, e.didYouMeanComponent(opts.Component, s0.Components)))
	}
	detach := true
	if opts.Detach != nil {
		detach = *opts.Detach
	}

	detachedInstances := 0
	_, err := e.deps.Mutate(ctx, source, func(s *types.Doc) (any, error) {
		nextComps := maps.Clone(s.Components)
		delete(nextComps, comp.ID)
		s.Components = nextComps
		if detach {
			for nid, n := range e.peekNodes() {
				if n == nil || n.ComponentID != comp.ID {
					continue
				}
				if n.ComponentRootID == "" {
					detachedInstances++
				}
				e.touch(nid)
				live := s.Nodes[nid]
				live.ComponentID = ""
				live.ComponentRootID = ""
				live.ComponentKey = ""
				live.ComponentOverrides = nil
			}
		}
		return nil, nil
	}, map[string]any{"tool": "delete_component", "target": comp.ID})
	if err != nil {
		return RemoveResult{}, err
	}
	return RemoveResult{
		Deleted:           comp.ID,
		DetachedInstances: detachedInstances,
	}, nil
}

func treeToRawMap(t types.ComponentTree) map[string]any {
	styles := make(map[string]any, len(t.Styles))
	for k, v := range t.Styles {
		styles[k] = v
	}
	attrs := make(map[string]any, len(t.Attrs))
	for k, v := range t.Attrs {
		attrs[k] = v
	}
	children := make([]any, len(t.Children))
	for i, c := range t.Children {
		children[i] = treeToRawMap(c)
	}
	m := map[string]any{
		"key":          t.Key,
		"tag":          t.Tag,
		"name":         t.Name,
		"text":         t.Text,
		"styles":       styles,
		"__styleOrder": t.StyleOrder,
		"attrs":        attrs,
		"__attrOrder":  t.AttrOrder,
		"children":     children,
	}
	if t.Slot != "" {
		m["slot"] = t.Slot
	}
	if t.Classes != nil {
		cls := make([]any, len(t.Classes))
		for i, c := range t.Classes {
			cls[i] = c
		}
		m["classes"] = cls
	}
	return m
}
