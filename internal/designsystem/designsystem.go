// Package designsystem manages the project's shared Root CSS stylesheet, design tokens import, and SVG icon registry.
package designsystem

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/rocketonthemoon/weft/internal/designtokens"
	"github.com/rocketonthemoon/weft/internal/icons"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/rootcss"
	"github.com/rocketonthemoon/weft/internal/types"
)

// Deps injects state access, persistence, and project loading into Service (no global singletons).
type Deps struct {
	GetState        func() *types.Doc
	TouchNode       func(id string)
	TouchIcons      func()
	TouchComponents func()
	Mutate          func(ctx context.Context, source string, fn func(s *types.Doc) (any, error), meta map[string]any) (any, error)
	FlushWrites     func(ctx context.Context) error
	ReadProject     func(ctx context.Context, id string) (*types.Doc, error)
}

// Service provides design system, root CSS, token, and icon operations for one App instance.
type Service struct {
	deps Deps
}

// New constructs a designsystem Service bound to deps.
func New(deps Deps) *Service {
	return &Service{deps: deps}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// DefinedClasses returns list unchanged if every class exists in root CSS, else a 400 error.
func (sv *Service) DefinedClasses(list []string) ([]string, error) {
	defined := map[string]struct{}{}
	for _, c := range rootcss.DefinedClasses(&sv.deps.GetState().RootCss) {
		defined[c] = struct{}{}
	}
	var missing []string
	for _, c := range list {
		if _, ok := defined[c]; !ok {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		dotted := make([]string, len(missing))
		for i, c := range missing {
			dotted[i] = "." + c
		}
		verb, pron := "aren't", "them"
		if len(missing) == 1 {
			verb, pron = "isn't", "it"
		}
		return nil, model.NewHttpError(400, fmt.Sprintf("%s %s defined in the root CSS; add %s with update_root_css first", strings.Join(dotted, ", "), verb, pron))
	}
	return list, nil
}

// GetRootCssOptions configures Service.GetRootCss.
type GetRootCssOptions struct {
	Include []string
	Classes []string
	Format  string
}

// GetRootCss returns the root CSS in the requested format ("full", "summary", "names", "css") and optional include/classes filters.
func (sv *Service) GetRootCss(opts GetRootCssOptions, doc *types.Doc) (map[string]any, error) {
	if doc == nil {
		doc = sv.deps.GetState()
	}
	root := doc.RootCss
	if root.Vars == nil {
		root = model.EmptyRootCss()
	}
	analysis := model.AnalyzeRootCssUsage(&root, doc.Nodes)
	format := opts.Format
	if format == "" {
		format = "full"
	}

	var wantedClasses map[string]struct{}
	if len(opts.Classes) > 0 {
		trimmed := make([]string, len(opts.Classes))
		for i, c := range opts.Classes {
			trimmed[i] = strings.TrimPrefix(strings.TrimSpace(c), ".")
		}
		cleaned, err := model.CleanClassList(trimmed)
		if err != nil {
			return nil, err
		}
		wantedClasses = map[string]struct{}{}
		for _, c := range cleaned {
			wantedClasses[c] = struct{}{}
		}
	}

	ruleMatchesWanted := func(r types.RootCssRule) bool {
		for _, c := range rootcss.ClassesIn(r.Selector) {
			if _, ok := wantedClasses[c]; ok {
				return true
			}
		}
		return false
	}

	collectVarsFrom := func(rulesList []types.RootCssRule) map[string]struct{} {
		used := map[string]struct{}{}
		var addVars func(val string)
		addVars = func(val string) {
			for _, ref := range model.VarsIn(val) {
				if _, ok := used[ref]; ok {
					continue
				}
				used[ref] = struct{}{}
				if v, ok := root.Vars[ref]; ok {
					addVars(v)
				}
				for _, rr := range root.Rules {
					if rr.Selector == ":root" {
						if v, ok := rr.Styles[ref]; ok {
							addVars(v)
						}
					}
				}
			}
		}
		for _, r := range rulesList {
			for _, val := range r.Styles {
				addVars(val)
			}
		}
		return used
	}

	scopedRules := root.Rules
	scopedVars := root.Vars
	scopedVarOrder := slices.Clone(root.VarOrder)
	scopedDefined := rootcss.DefinedClasses(&root)
	scopedUsage := analysis.Usage
	unusedClasses := analysis.UnusedClasses
	unusedVars := analysis.UnusedVars

	if wantedClasses != nil {
		var classRules []types.RootCssRule
		for _, r := range root.Rules {
			if ruleMatchesWanted(r) {
				classRules = append(classRules, r)
			}
		}
		neededVars := collectVarsFrom(classRules)
		scopedRules = []types.RootCssRule{}
		for _, r := range root.Rules {
			if r.Selector == ":root" {
				sub := map[string]string{}
				for k, v := range r.Styles {
					if _, need := neededVars[k]; need {
						sub[k] = v
					}
				}
				if len(sub) > 0 {
					cp := r
					cp.Styles = sub
					cp.StyleOrder = types.MergeKeyOrder(r.StyleOrder, nil, sub)
					scopedRules = append(scopedRules, cp)
				}
			} else if ruleMatchesWanted(r) {
				scopedRules = append(scopedRules, r)
			}
		}
		scopedVars = map[string]string{}
		for k, v := range root.Vars {
			if _, need := neededVars[k]; need {
				scopedVars[k] = v
			}
		}
		scopedVarOrder = types.MergeKeyOrder(root.VarOrder, nil, scopedVars)
		var nextDef []string
		for _, c := range scopedDefined {
			if _, ok := wantedClasses[c]; ok {
				nextDef = append(nextDef, c)
			}
		}
		if nextDef == nil {
			nextDef = []string{}
		}
		scopedDefined = nextDef

		scopedUsage = map[string]int{}
		for c, n := range analysis.Usage {
			if _, ok := wantedClasses[c]; ok {
				scopedUsage[c] = n
			}
		}
		var nextUnusedCls []string
		for _, c := range analysis.UnusedClasses {
			if _, ok := wantedClasses[c]; ok {
				nextUnusedCls = append(nextUnusedCls, c)
			}
		}
		if nextUnusedCls == nil {
			nextUnusedCls = []string{}
		}
		unusedClasses = nextUnusedCls

		unusedVarSet := map[string]struct{}{}
		for _, v := range analysis.UnusedVars {
			unusedVarSet[v] = struct{}{}
		}
		unusedVars = []string{}
		for _, k := range types.OrderedKeys(scopedVars, scopedVarOrder) {
			if _, ok := unusedVarSet[k]; ok {
				unusedVars = append(unusedVars, k)
			}
		}
	}

	scopedRoot := types.RootCss{Vars: scopedVars, VarOrder: scopedVarOrder, Rules: scopedRules}
	orderedBaseClasses := map[string]types.OrderedStringMap{}
	for _, r := range scopedRules {
		if rootcss.IsBase(r) {
			name := r.Selector[1:]
			cur := orderedBaseClasses[name]
			if cur.Values == nil {
				cur.Values = map[string]string{}
			}
			for k, v := range r.Styles {
				cur.Values[k] = v
			}
			cur.Order = types.MergeKeyOrder(cur.Order, r.StyleOrder, cur.Values)
			orderedBaseClasses[name] = cur
		}
	}
	varsOut := types.OrderedStringMap{Values: scopedVars, Order: scopedVarOrder}
	nonBaseRules := []types.RootCssRule{}
	for _, r := range scopedRules {
		if !rootcss.IsBase(r) {
			nonBaseRules = append(nonBaseRules, r)
		}
	}
	cssText := rootcss.ToText(&scopedRoot)

	if len(opts.Include) > 0 {
		want := map[string]bool{}
		for _, k := range opts.Include {
			want[k] = true
		}
		if want["unused"] {
			want["unusedClasses"] = true
			want["unusedVars"] = true
		}
		if format == "css" {
			want["css"] = true
		}
		out := map[string]any{}
		if want["vars"] {
			out["vars"] = varsOut
		}
		if want["classes"] {
			out["classes"] = orderedBaseClasses
		}
		if want["rules"] {
			out["rules"] = nonBaseRules
		}
		if want["definedClasses"] {
			out["definedClasses"] = scopedDefined
		}
		if want["css"] {
			out["css"] = cssText
		}
		if want["usage"] {
			out["usage"] = scopedUsage
		}
		if want["unusedClasses"] {
			out["unusedClasses"] = unusedClasses
		}
		if want["unusedVars"] {
			out["unusedVars"] = unusedVars
		}
		return out, nil
	}

	varNames := types.OrderedKeys(scopedVars, scopedVarOrder)

	if format == "summary" {
		return map[string]any{
			"varsCount":      len(scopedVars),
			"rulesCount":     len(scopedRules),
			"varNames":       varNames,
			"definedClasses": scopedDefined,
			"usage":          scopedUsage,
			"unusedClasses":  unusedClasses,
			"unusedVars":     unusedVars,
		}, nil
	}

	if format == "names" {
		return map[string]any{
			"varsCount":          len(scopedVars),
			"rulesCount":         len(scopedRules),
			"varNames":           varNames,
			"definedClasses":     scopedDefined,
			"classesCount":       len(scopedUsage),
			"unusedClassesCount": len(unusedClasses),
			"unusedVarsCount":    len(unusedVars),
		}, nil
	}

	if format == "css" {
		return map[string]any{
			"css":            cssText,
			"definedClasses": scopedDefined,
			"varsCount":      len(scopedVars),
			"rulesCount":     len(scopedRules),
		}, nil
	}

	return map[string]any{
		"vars":           varsOut,
		"classes":        orderedBaseClasses,
		"rules":          nonBaseRules,
		"definedClasses": scopedDefined,
		"css":            cssText,
		"usage":          scopedUsage,
		"unusedClasses":  unusedClasses,
		"unusedVars":     unusedVars,
	}, nil
}

func widthMediaConflicts(rules []types.RootCssRule) []string {
	type seenEntry struct {
		selector string
		prop     string
		kind     string
		px       float64
		value    string
	}
	var out []string
	reported := map[string]bool{}
	var seen []seenEntry

	for _, r := range rules {
		if r.Media == "" {
			continue
		}
		maxW, hasMax := rootcss.MaxWidthOf(r.Media)
		var minW float64
		var hasMin bool
		if !hasMax {
			minW, hasMin = rootcss.MinWidthOf(r.Media)
		}
		if !hasMax && !hasMin {
			continue
		}
		kind := "min"
		px := minW
		if hasMax {
			kind = "max"
			px = maxW
		}
		for _, prop := range types.OrderedKeys(r.Styles, r.StyleOrder) {
			value := r.Styles[prop]
			if strings.HasPrefix(prop, "--") {
				continue
			}
			for _, e := range seen {
				if e.kind != kind || e.selector != r.Selector || e.prop != prop || e.px == px {
					continue
				}
				if e.value == value {
					continue
				}
				winner, loser := math.Max(e.px, px), math.Min(e.px, px)
				if kind == "max" {
					winner, loser = math.Min(e.px, px), math.Max(e.px, px)
				}
				if math.Abs(winner-loser) < 1 {
					continue
				}
				pairKey := r.Selector + "\x00" + prop
				if reported[pairKey] {
					continue
				}
				reported[pairKey] = true
				firstSel := strings.TrimPrefix(strings.TrimSpace(strings.Split(r.Selector, ",")[0]), ".")
				head := fmt.Sprintf(".%s { %s }", firstSel, prop)
				if kind == "max" {
					out = append(out, fmt.Sprintf("%s has two max-width @media rules (≤%gpx and ≤%gpx); the later one in source order wins in the cascade, so the ≤%gpx rule never applies. Use a range query for the wider step: (min-width: %gpx) and (max-width: %gpx).",
						head, loser, winner, loser, loser+1, winner))
				} else {
					out = append(out, fmt.Sprintf("%s has two min-width @media rules (≥%gpx and ≥%gpx); the later one in source order wins in the cascade, so the ≥%gpx rule never applies.",
						head, loser, winner, loser))
				}
			}
			seen = append(seen, seenEntry{selector: r.Selector, prop: prop, kind: kind, px: px, value: value})
		}
	}
	return out
}

func varCycles(vars map[string]string) [][]string {
	var cycles [][]string
	done := map[string]bool{}
	var walk func(name string, path []string)
	walk = func(name string, path []string) {
		if idx := slices.Index(path, name); idx >= 0 {
			cycle := append(slices.Clone(path[idx:]), name)
			cycles = append(cycles, cycle)
			return
		}
		if done[name] {
			return
		}
		val, ok := vars[name]
		if !ok {
			return
		}
		for _, ref := range model.VarsIn(val) {
			walk(ref, append(slices.Clone(path), name))
		}
		done[name] = true
	}
	for _, name := range sortedKeys(vars) {
		walk(name, nil)
	}
	return cycles
}

// UpdateRootCssOptions configures Service.UpdateRootCss.
type UpdateRootCssOptions struct {
	Vars        map[string]any
	VarOrder    []string
	Classes     map[string]any
	ClassOrders map[string][]string
	CSS         *string
	Rules       []model.RawRuleInput
	Replace     bool
	PruneUnused bool
	Verbose     bool
}

// UpdateRootCss updates variables, rules, and classes, propagates dropped-class cleanup, flushes persistence, and emits lint warnings.
func (sv *Service) UpdateRootCss(ctx context.Context, opts UpdateRootCssOptions, source string) (map[string]any, error) {
	if source == "" {
		source = "api"
	}
	before := sv.deps.GetState().RootCss
	if before.Vars == nil {
		before = model.EmptyRootCss()
	}
	next, err := model.MergeRootCss(&before, model.RootCssPatch{
		CSS:         opts.CSS,
		Vars:        opts.Vars,
		VarOrder:    opts.VarOrder,
		Classes:     opts.Classes,
		ClassOrders: opts.ClassOrders,
		Rules:       opts.Rules,
	}, opts.Replace)
	if err != nil {
		return nil, err
	}
	if opts.PruneUnused {
		next = model.PruneUnusedRootCss(&next, sv.deps.GetState().Nodes)
	}

	ruleKey := func(r types.RootCssRule) string {
		if r.Media != "" {
			return fmt.Sprintf("@media %s { %s }", r.Media, r.Selector)
		}
		return r.Selector
	}
	ruleMap := func(root types.RootCss) map[string]string {
		m := map[string]string{}
		for _, r := range root.Rules {
			k := ruleKey(r)
			b, _ := json.Marshal([]any{m[k], r.Styles})
			m[k] = string(b)
		}
		return m
	}
	// Compute class signatures using explicit slice (matching JS [r.Selector, r.media || "", r.styles])
	buildClassSig := func(root types.RootCss) map[string]string {
		lists := map[string][][]any{}
		for _, r := range root.Rules {
			for _, c := range rootcss.ClassesIn(r.Selector) {
				lists[c] = append(lists[c], []any{r.Selector, r.Media, r.Styles})
			}
		}
		m := map[string]string{}
		for c, list := range lists {
			b, _ := json.Marshal(list)
			m[c] = string(b)
		}
		return m
	}

	rb, rn := ruleMap(before), ruleMap(next)
	cb, cn := buildClassSig(before), buildClassSig(next)

	var changed []string
	allVars := map[string]struct{}{}
	for k := range before.Vars {
		allVars[k] = struct{}{}
	}
	for k := range next.Vars {
		allVars[k] = struct{}{}
	}
	for _, k := range sortedKeys(allVars) {
		bv, bOk := before.Vars[k]
		nv, nOk := next.Vars[k]
		if !bOk || !nOk || bv != nv {
			changed = append(changed, k)
		}
	}
	allRuleKeys := map[string]struct{}{}
	for k := range rb {
		allRuleKeys[k] = struct{}{}
	}
	for k := range rn {
		allRuleKeys[k] = struct{}{}
	}
	for _, k := range sortedKeys(allRuleKeys) {
		if rb[k] != rn[k] {
			changed = append(changed, k)
		}
	}
	if changed == nil {
		changed = []string{}
	}

	addedClasses := []string{}
	removedClasses := []string{}
	updatedClasses := []string{}
	for _, c := range sortedKeys(cn) {
		if _, ok := cb[c]; !ok {
			addedClasses = append(addedClasses, c)
		} else if cb[c] != cn[c] {
			updatedClasses = append(updatedClasses, c)
		}
	}
	for _, c := range sortedKeys(cb) {
		if _, ok := cn[c]; !ok {
			removedClasses = append(removedClasses, c)
		}
	}

	addedVars := []string{}
	removedVars := []string{}
	updatedVars := []string{}
	for _, k := range sortedKeys(next.Vars) {
		if bv, ok := before.Vars[k]; !ok {
			addedVars = append(addedVars, k)
		} else if bv != next.Vars[k] {
			updatedVars = append(updatedVars, k)
		}
	}
	for _, k := range sortedKeys(before.Vars) {
		if _, ok := next.Vars[k]; !ok {
			removedVars = append(removedVars, k)
		}
	}

	stillDefinedList := rootcss.DefinedClasses(&next)
	stillDefined := map[string]struct{}{}
	for _, c := range stillDefinedList {
		stillDefined[c] = struct{}{}
	}
	droppedSet := map[string]struct{}{}
	var dropped []string
	for _, c := range rootcss.DefinedClasses(&before) {
		if _, ok := stillDefined[c]; !ok {
			droppedSet[c] = struct{}{}
			dropped = append(dropped, c)
		}
	}

	touchedIDs := []string{}
	warnings := []string{}

	toolName := "Edit root CSS"
	if source == "mcp" {
		toolName = "update_root_css"
	}
	targetDesc := "Root CSS"
	if len(changed) > 0 {
		shown := changed
		ellipsis := ""
		if len(changed) > 3 {
			shown = changed[:3]
			ellipsis = "…"
		}
		targetDesc = fmt.Sprintf("Root CSS · %s%s", strings.Join(shown, ", "), ellipsis)
	}

	_, err = sv.deps.Mutate(ctx, source, func(s *types.Doc) (any, error) {
		s.RootCss = next
		if len(dropped) > 0 {
			for _, nid := range sortedKeys(s.Nodes) {
				n := s.Nodes[nid]
				if n == nil || len(n.Classes) == 0 {
					continue
				}
				hasDrop := false
				for _, c := range n.Classes {
					if _, ok := droppedSet[c]; ok {
						hasDrop = true
						break
					}
				}
				if !hasDrop {
					continue
				}
				if sv.deps.TouchNode != nil {
					sv.deps.TouchNode(n.ID)
				}
				var kept []string
				for _, c := range n.Classes {
					if _, ok := droppedSet[c]; !ok {
						kept = append(kept, c)
					}
				}
				n.Classes = kept
				touchedIDs = append(touchedIDs, n.ID)
			}
			var pruneTree func(t *types.ComponentTree)
			pruneTree = func(t *types.ComponentTree) {
				if len(t.Classes) > 0 {
					var kept []string
					for _, c := range t.Classes {
						if _, ok := droppedSet[c]; !ok {
							kept = append(kept, c)
						}
					}
					t.Classes = kept
				}
				for i := range t.Children {
					pruneTree(&t.Children[i])
				}
			}
			if len(s.Components) > 0 {
				if sv.deps.TouchComponents != nil {
					sv.deps.TouchComponents()
				}
				nextComps := make(map[string]types.Component, len(s.Components))
				for k, comp := range s.Components {
					cp := cloneComponent(comp)
					pruneTree(&cp.Tree)
					nextComps[k] = cp
				}
				s.Components = nextComps
			}
		}
		return nil, nil
	}, map[string]any{"tool": toolName, "target": targetDesc, "nodeIds": touchedIDs})
	if err != nil {
		return nil, err
	}

	if sv.deps.FlushWrites != nil {
		if err := sv.deps.FlushWrites(ctx); err != nil {
			return nil, err
		}
	}

	if len(touchedIDs) > 0 {
		dotted := make([]string, len(dropped))
		for i, c := range dropped {
			dotted[i] = "." + c
		}
		plural := "s"
		if len(touchedIDs) == 1 {
			plural = ""
		}
		warnings = append(warnings, fmt.Sprintf("Removed %s from %d layer%s", strings.Join(dotted, ", "), len(touchedIDs), plural))
	}

	missingVars := map[string]struct{}{}
	for _, r := range next.Rules {
		for _, v := range r.Styles {
			for _, ref := range model.VarsIn(v) {
				if _, ok := next.Vars[ref]; ok {
					continue
				}
				inRootRule := false
				for _, rr := range next.Rules {
					if rr.Selector == ":root" {
						if _, ok := rr.Styles[ref]; ok {
							inRootRule = true
							break
						}
					}
				}
				if !inRootRule {
					missingVars[ref] = struct{}{}
				}
			}
		}
	}
	if len(missingVars) > 0 {
		warnings = append(warnings, fmt.Sprintf("Undefined variables referenced in root CSS: %s", strings.Join(sortedKeys(missingVars), ", ")))
	}

	beforeMsgs := map[string]bool{}
	for _, msg := range widthMediaConflicts(before.Rules) {
		beforeMsgs[msg] = true
	}
	for _, msg := range widthMediaConflicts(next.Rules) {
		if !beforeMsgs[msg] {
			warnings = append(warnings, msg)
		}
	}
	if cycles := varCycles(next.Vars); len(cycles) > 0 {
		parts := make([]string, len(cycles))
		for i, c := range cycles {
			parts[i] = strings.Join(c, " → ")
		}
		warnings = append(warnings, fmt.Sprintf("Variables that reference each other in a loop are invalid in CSS and resolve to nothing: %s", strings.Join(parts, "; ")))
	}

	out := map[string]any{
		"addedClasses":   addedClasses,
		"updatedClasses": updatedClasses,
		"removedClasses": removedClasses,
		"addedVars":      addedVars,
		"updatedVars":    updatedVars,
		"removedVars":    removedVars,
		"changed":        changed,
		"classCount":     len(stillDefinedList),
		"varsCount":      len(next.Vars),
		"rulesCount":     len(next.Rules),
		"warnings":       warnings,
	}
	if opts.Verbose {
		out["definedClasses"] = stillDefinedList
	}
	if len(touchedIDs) > 0 {
		out["removedFromLayers"] = len(touchedIDs)
	}
	return out, nil
}

func cloneComponent(c types.Component) types.Component {
	var cloneTree func(t types.ComponentTree) types.ComponentTree
	cloneTree = func(t types.ComponentTree) types.ComponentTree {
		out := t
		out.Styles = maps.Clone(t.Styles)
		out.StyleOrder = slices.Clone(t.StyleOrder)
		out.Attrs = maps.Clone(t.Attrs)
		out.Classes = slices.Clone(t.Classes)
		out.Children = make([]types.ComponentTree, len(t.Children))
		for i, ch := range t.Children {
			out.Children[i] = cloneTree(ch)
		}
		return out
	}
	return types.Component{ID: c.ID, Name: c.Name, Tree: cloneTree(c.Tree)}
}

// ImportRootCssOptions configures Service.ImportRootCss.
type ImportRootCssOptions struct {
	SourceProjectID string
	Mode            string
	VarsOnly        bool
	Classes         []string
	Verbose         bool
}

// ImportRootCss imports variables and/or class rules from another project.
func (sv *Service) ImportRootCss(ctx context.Context, opts ImportRootCssOptions, source string) (map[string]any, error) {
	mode := opts.Mode
	if mode == "" {
		mode = "merge"
	}
	if mode != "merge" && mode != "replace" {
		return nil, model.NewHttpError(400, fmt.Sprintf(`Invalid mode "%s" (use merge or replace)`, mode))
	}
	if opts.SourceProjectID == "" || !model.IDRe.MatchString(opts.SourceProjectID) {
		return nil, model.NewHttpError(400, "Invalid sourceProjectId")
	}
	cur := sv.deps.GetState()
	if opts.SourceProjectID == cur.ID {
		return nil, model.NewHttpError(400, fmt.Sprintf(`"%s" is the open project; pass the id of the project to import from`, cur.Name))
	}
	srcDoc, err := sv.deps.ReadProject(ctx, opts.SourceProjectID)
	if err != nil {
		return nil, err
	}
	srcRoot := srcDoc.RootCss
	if srcRoot.Vars == nil {
		srcRoot = model.EmptyRootCss()
	}

	var classSet map[string]struct{}
	if len(opts.Classes) > 0 {
		cleaned, err := model.CleanClassList(opts.Classes)
		if err != nil {
			return nil, err
		}
		classSet = map[string]struct{}{}
		for _, c := range cleaned {
			classSet[c] = struct{}{}
		}
	}

	srcClasses := map[string]struct{}{}
	for _, r := range srcRoot.Rules {
		for _, c := range rootcss.ClassesIn(r.Selector) {
			srcClasses[c] = struct{}{}
		}
	}
	var missingClasses []string
	if classSet != nil {
		for _, c := range sortedKeys(classSet) {
			if _, ok := srcClasses[c]; !ok {
				missingClasses = append(missingClasses, c)
			}
		}
	}

	var rulesToImport []model.RawRuleInput
	if !opts.VarsOnly {
		for _, r := range srcRoot.Rules {
			if classSet != nil {
				matches := false
				for _, c := range rootcss.ClassesIn(r.Selector) {
					if _, ok := classSet[c]; ok {
						matches = true
						break
					}
				}
				if !matches {
					continue
				}
			}
			stylesAny := make(map[string]any, len(r.Styles))
			for k, v := range r.Styles {
				stylesAny[k] = v
			}
			rulesToImport = append(rulesToImport, model.RawRuleInput{
				Selector:   r.Selector,
				Media:      r.Media,
				Styles:     stylesAny,
				StyleOrder: slices.Clone(r.StyleOrder),
			})
		}
	}

	varsToImport := map[string]any{}
	if classSet != nil && !opts.VarsOnly {
		needed := map[string]struct{}{}
		var queue []string
		for _, r := range rulesToImport {
			for _, val := range r.Styles {
				for _, v := range model.VarsIn(fmt.Sprint(val)) {
					if _, seen := needed[v]; !seen {
						needed[v] = struct{}{}
						queue = append(queue, v)
					}
				}
			}
		}
		for len(queue) > 0 {
			v := queue[0]
			queue = queue[1:]
			rawVal, ok := srcRoot.Vars[v]
			if !ok {
				continue
			}
			varsToImport[v] = rawVal
			for _, ref := range model.VarsIn(rawVal) {
				if _, seen := needed[ref]; !seen {
					needed[ref] = struct{}{}
					queue = append(queue, ref)
				}
			}
		}
	} else {
		for k, v := range srcRoot.Vars {
			varsToImport[k] = v
		}
	}

	if source == "" {
		source = "mcp"
	}
	var importVarOrder []string
	for _, k := range types.OrderedKeys(srcRoot.Vars, srcRoot.VarOrder) {
		if _, ok := varsToImport[k]; ok {
			importVarOrder = append(importVarOrder, k)
		}
	}
	res, err := sv.UpdateRootCss(ctx, UpdateRootCssOptions{
		Vars:     varsToImport,
		VarOrder: importVarOrder,
		Rules:    rulesToImport,
		Replace:  mode == "replace",
		Verbose:  opts.Verbose,
	}, source)
	if err != nil {
		return nil, err
	}

	res["importedFrom"] = map[string]any{"id": srcDoc.ID, "name": srcDoc.Name}
	res["mode"] = mode
	res["varsImported"] = len(varsToImport)
	res["rulesImported"] = len(rulesToImport)
	if len(missingClasses) > 0 {
		res["notInSource"] = missingClasses
	}
	return res, nil
}

// ApplyDesignTokensOptions configures Service.ApplyDesignTokens.
type ApplyDesignTokensOptions struct {
	Tokens  any
	Mode    string
	Verbose bool
}

// ApplyDesignTokens imports W3C Design Tokens into :root variables.
func (sv *Service) ApplyDesignTokens(ctx context.Context, opts ApplyDesignTokensOptions, source string) (map[string]any, error) {
	mode := opts.Mode
	if mode == "" {
		mode = "merge"
	}
	if mode != "merge" && mode != "replace" {
		return nil, model.NewHttpError(400, fmt.Sprintf(`Invalid mode "%s" (use merge or replace)`, mode))
	}
	parsed, err := designtokens.ImportDesignTokens(opts.Tokens)
	if err != nil {
		return nil, err
	}
	varsPatch := map[string]any{}
	if mode == "replace" {
		existing := sv.deps.GetState().RootCss.Vars
		for k := range existing {
			varsPatch[k] = nil
		}
	}
	for k, v := range parsed.Vars {
		varsPatch[k] = v
	}

	if source == "" {
		source = "mcp"
	}
	res, err := sv.UpdateRootCss(ctx, UpdateRootCssOptions{
		Vars:    varsPatch,
		Verbose: opts.Verbose,
	}, source)
	if err != nil {
		return nil, err
	}
	res["mode"] = mode
	res["imported"] = parsed.TokenCount
	if len(parsed.Warnings) > 0 {
		existingWarns, _ := res["warnings"].([]string)
		// Preserve TS order if parsed.Warnings existed: parsed.warnings spreads before ...res, meaning res.warnings overrides unless merged.
		// Match TS `{ mode, imported, ...parsedWarnings, ...res }` where res.warnings is final warnings array, or combine if res.warnings is empty.
		if len(existingWarns) == 0 {
			res["warnings"] = parsed.Warnings
		}
	}
	return res, nil
}

// RootCssHints runs design-system linting on nodeIDs against doc.
func (sv *Service) RootCssHints(nodeIDs []string, doc *types.Doc, opts designtokens.LintOptions) []string {
	if doc == nil {
		doc = sv.deps.GetState()
	}
	return designtokens.AnalyzeDesignLint(nodeIDs, doc, opts)
}

// IconSummary is returned by ListIcons.
type IconSummary struct {
	Name    string `json:"name"`
	ViewBox string `json:"viewBox,omitempty"`
	Shapes  int    `json:"shapes"`
}

// ListIcons lists registered project SVG icons sorted by name.
func (sv *Service) ListIcons(doc *types.Doc) []IconSummary {
	if doc == nil {
		doc = sv.deps.GetState()
	}
	out := make([]IconSummary, 0, len(doc.Icons))
	for _, k := range sortedKeys(doc.Icons) {
		ic := doc.Icons[k]
		out = append(out, IconSummary{
			Name:    ic.Name,
			ViewBox: ic.ViewBox,
			Shapes:  len(ic.Children),
		})
	}
	return out
}

// IconInput represents one `{name, svg}` icon registration entry.
type IconInput struct {
	Name string `json:"name"`
	SVG  string `json:"svg"`
}

// RegisterIconsOptions configures Service.RegisterIcons.
type RegisterIconsOptions struct {
	Icons   []IconInput
	Name    string
	SVG     string
	Replace bool
}

// RegisterIcons parses and registers SVG icons into doc.Icons.
func (sv *Service) RegisterIcons(ctx context.Context, opts RegisterIconsOptions, source string) (map[string]any, error) {
	entries := opts.Icons
	if len(entries) == 0 && (opts.Name != "" || opts.SVG != "") {
		entries = []IconInput{{Name: opts.Name, SVG: opts.SVG}}
	}
	if len(entries) == 0 {
		return nil, model.NewHttpError(400, "Provide icons: [{ name, svg }] or { name, svg }")
	}

	parsed := make([]types.Icon, 0, len(entries))
	for _, e := range entries {
		ic, err := icons.ParseSvgIcon(e.Name, e.SVG)
		if err != nil {
			return nil, err
		}
		parsed = append(parsed, ic)
	}

	var next map[string]types.Icon
	if opts.Replace {
		next = map[string]types.Icon{}
	} else {
		next = maps.Clone(sv.deps.GetState().Icons)
		if next == nil {
			next = map[string]types.Icon{}
		}
	}
	names := make([]string, 0, len(parsed))
	for _, asset := range parsed {
		next[asset.Name] = asset
		names = append(names, asset.Name)
	}
	if len(next) > icons.MaxIcons {
		return nil, model.NewHttpError(400, fmt.Sprintf("At most %d registered icons per project", icons.MaxIcons))
	}

	if source == "" {
		source = "mcp"
	}
	tool := "Register icons"
	if source == "mcp" {
		tool = "register_icons"
	}
	target := fmt.Sprintf("%d icons", len(parsed))
	if len(parsed) == 1 {
		target = parsed[0].Name
	}

	_, err := sv.deps.Mutate(ctx, source, func(s *types.Doc) (any, error) {
		if sv.deps.TouchIcons != nil {
			sv.deps.TouchIcons()
		}
		s.Icons = next
		return nil, nil
	}, map[string]any{"tool": tool, "target": target})
	if err != nil {
		return nil, err
	}

	return map[string]any{
		"registered": names,
		"total":      len(next),
	}, nil
}

// DeleteIcon deletes a registered SVG icon by name.
func (sv *Service) DeleteIcon(ctx context.Context, name, source string) (map[string]any, error) {
	key := strings.TrimSpace(name)
	cur := sv.deps.GetState()
	if key == "" {
		return nil, model.NewHttpError(404, fmt.Sprintf(`Icon "%s" not found`, key))
	}
	if _, ok := cur.Icons[key]; !ok {
		return nil, model.NewHttpError(404, fmt.Sprintf(`Icon "%s" not found`, key))
	}
	if source == "" {
		source = "mcp"
	}
	tool := "Delete icon"
	if source == "mcp" {
		tool = "delete_icon"
	}
	_, err := sv.deps.Mutate(ctx, source, func(s *types.Doc) (any, error) {
		if sv.deps.TouchIcons != nil {
			sv.deps.TouchIcons()
		}
		next := maps.Clone(s.Icons)
		delete(next, key)
		s.Icons = next
		return nil, nil
	}, map[string]any{"tool": tool, "target": key})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"deleted": key,
		"total":   len(sv.deps.GetState().Icons),
	}, nil
}
