// Package designtokens provides W3C Design Tokens (DTCG) export/import and category-aware design lint helpers.
package designtokens

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/rootcss"
	"github.com/rocketonthemoon/weft/internal/types"
)

type Category string

const (
	CategoryColor      Category = "color"
	CategorySpacing    Category = "spacing"
	CategoryRadius     Category = "radius"
	CategoryFontSize   Category = "fontSize"
	CategoryFontFamily Category = "fontFamily"
)

var categoryLabel = map[Category]string{
	CategoryColor:      "color",
	CategorySpacing:    "spacing",
	CategoryRadius:     "radius",
	CategoryFontSize:   "font-size",
	CategoryFontFamily: "font-family",
}

var (
	reColorVar      = regexp.MustCompile(`(?i)^--(color|bg|fg|surface|text|border|brand|accent|muted|danger|success|warning|info|ink|fill|stroke)(-|$)`)
	reSpaceVar      = regexp.MustCompile(`(?i)^--(space|spacing|gap|pad|padding|margin|inset)(-|$)`)
	reRadiusVar     = regexp.MustCompile(`(?i)^--(radius|radii|rounded|corner)(-|$)`)
	reFontSizeVar   = regexp.MustCompile(`(?i)^--(font-size|fs|text-size|type-size)(-|$)|^--text-(xs|sm|base|md|lg|xl|\d+xl)(-|$)`)
	reFontFamilyVar = regexp.MustCompile(`(?i)^--(font-family|font-sans|font-mono|font-serif|font-display|font-ui|ff)(-|$)`)
	reDuration      = regexp.MustCompile(`(?i)^-?\d+(?:\.\d+)?(ms|s)$`)
	reDimension     = regexp.MustCompile(`(?i)^-?\d+(?:\.\d+)?(px|rem|em|%|vw|vh|vmin|vmax|ch|ex|pt)$`)
	reColorVal      = regexp.MustCompile(`(?i)^(#[0-9a-f]{3,8}|(rgb|rgba|hsl|hsla|oklch|oklab|lch|lab|color)\([^)]+\))$`)
	reZeroOrKeyword = regexp.MustCompile(`(?i)^(0(?:px|rem|em|%)?|auto|none|inherit|initial|unset|revert|normal|transparent|currentcolor|100%|fit-content|max-content|min-content)$`)
	reFontWeightVar = regexp.MustCompile(`(?i)^--(font-weight|fw)(-|$)`)
	reThreeDigits   = regexp.MustCompile(`^\d{3}$`)
	reNumberVal     = regexp.MustCompile(`^-?\d+(?:\.\d+)?$`)

	reHex3            = regexp.MustCompile(`^#[0-9a-f]{3}$`)
	reHex4            = regexp.MustCompile(`^#[0-9a-f]{4}$`)
	reHex6            = regexp.MustCompile(`^#[0-9a-f]{6}$`)
	reHex8            = regexp.MustCompile(`^#[0-9a-f]{8}$`)
	reRgbFunc         = regexp.MustCompile(`^rgba?\(\s*(\d+)\s*[,\s]\s*(\d+)\s*[,\s]\s*(\d+)(?:\s*[,/]\s*([0-9.]+%?))?\s*\)$`)
	rePxDim           = regexp.MustCompile(`^(-?\d+(?:\.\d+)?)px$`)
	reRemDim          = regexp.MustCompile(`^(-?\d+(?:\.\d+)?)rem$`)
	reVarExact        = regexp.MustCompile(`^var\(\s*(--[A-Za-z0-9_-]+)\s*\)$`)
	reAliasExact      = regexp.MustCompile(`^\{([^{}]+)\}$`)
	reAliasInline     = regexp.MustCompile(`\{([a-zA-Z0-9_.-]+)\}`)
	reBadSegChars     = regexp.MustCompile(`[^a-zA-Z0-9_-]`)
	reUpperCamel      = regexp.MustCompile(`[A-Z]`)
	reMultiWhitespace = regexp.MustCompile(`\s+`)
)

var (
	spaceProps = toSet([]string{
		"padding", "paddingTop", "paddingRight", "paddingBottom", "paddingLeft",
		"margin", "marginTop", "marginRight", "marginBottom", "marginLeft",
		"gap", "rowGap", "columnGap",
	})
	radiusProps = toSet([]string{
		"borderRadius", "borderTopLeftRadius", "borderTopRightRadius",
		"borderBottomLeftRadius", "borderBottomRightRadius",
	})
	fontSizeProps   = toSet([]string{"fontSize"})
	fontFamilyProps = toSet([]string{"fontFamily"})
	colorProps      = toSet([]string{
		"color", "backgroundColor", "background", "borderColor",
		"borderTopColor", "borderRightColor", "borderBottomColor", "borderLeftColor",
		"outlineColor", "fill", "stroke",
	})
)

func toSet(items []string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, s := range items {
		m[s] = struct{}{}
	}
	return m
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func closestProperty(key string) string {
	k := strings.ToLower(key)
	best := ""
	bestD := 3
	// Sort CSSProperties traversal for deterministic ties
	names := make([]string, 0, len(model.CSSProperties))
	for name := range model.CSSProperties {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		n := strings.ToLower(name)
		diff := len(n) - len(k)
		if diff < 0 {
			diff = -diff
		}
		if diff >= bestD {
			continue
		}
		prev := make([]int, len(n)+1)
		curr := make([]int, len(n)+1)
		for j := 0; j <= len(n); j++ {
			prev[j] = j
		}
		for i := 1; i <= len(k); i++ {
			curr[0] = i
			for j := 1; j <= len(n); j++ {
				cost := 1
				if k[i-1] == n[j-1] {
					cost = 0
				}
				m := prev[j] + 1
				if curr[j-1]+1 < m {
					m = curr[j-1] + 1
				}
				if prev[j-1]+cost < m {
					m = prev[j-1] + cost
				}
				curr[j] = m
			}
			prev, curr = curr, prev
		}
		if prev[len(n)] < bestD {
			bestD = prev[len(n)]
			best = name
		}
	}
	return best
}

// NormalizeCssColor normalizes hex3/4/6/8 and rgb()/rgba() values to lowercase hex6 (or hex8 if alpha < 1).
func NormalizeCssColor(val string) string {
	s := strings.ToLower(strings.TrimSpace(val))
	if s == "" {
		return ""
	}
	if reHex3.MatchString(s) {
		return "#" + string([]byte{s[1], s[1], s[2], s[2], s[3], s[3]})
	}
	if reHex4.MatchString(s) {
		return "#" + string([]byte{s[1], s[1], s[2], s[2], s[3], s[3], s[4], s[4]})
	}
	if reHex6.MatchString(s) {
		return s
	}
	if reHex8.MatchString(s) {
		if strings.HasSuffix(s, "ff") {
			return s[:7]
		}
		return s
	}
	if m := reRgbFunc.FindStringSubmatch(s); m != nil {
		clamp255 := func(str string) int {
			n, _ := strconv.Atoi(str)
			if n < 0 {
				return 0
			}
			if n > 255 {
				return 255
			}
			return n
		}
		r, g, b := clamp255(m[1]), clamp255(m[2]), clamp255(m[3])
		hexStr := fmt.Sprintf("#%02x%02x%02x", r, g, b)
		if m[4] == "" {
			return hexStr
		}
		rawA := m[4]
		var alpha float64
		if strings.HasSuffix(rawA, "%") {
			f, _ := strconv.ParseFloat(strings.TrimSuffix(rawA, "%"), 64)
			alpha = f / 100.0
		} else {
			alpha, _ = strconv.ParseFloat(rawA, 64)
		}
		if alpha >= 0.999 {
			return hexStr
		}
		if alpha < 0 {
			alpha = 0
		}
		aHex := int(math.Round(alpha * 255))
		return fmt.Sprintf("%s%02x", hexStr, aHex)
	}
	return ""
}

// NormalizeDimensionPx converts px and rem values to canonical `<n>px` strings.
func NormalizeDimensionPx(val string) string {
	s := strings.ToLower(strings.TrimSpace(val))
	if m := rePxDim.FindStringSubmatch(s); m != nil {
		f, _ := strconv.ParseFloat(m[1], 64)
		return strconv.FormatFloat(f, 'f', -1, 64) + "px"
	}
	if m := reRemDim.FindStringSubmatch(s); m != nil {
		f, _ := strconv.ParseFloat(m[1], 64)
		px := math.Round(f*16*10000) / 10000
		return strconv.FormatFloat(px, 'f', -1, 64) + "px"
	}
	return ""
}

func inferTokenType(name, value string) string {
	v := strings.TrimSpace(value)
	if reColorVal.MatchString(v) || reColorVar.MatchString(name) {
		return "color"
	}
	if reFontFamilyVar.MatchString(name) {
		return "fontFamily"
	}
	if reFontWeightVar.MatchString(name) && reThreeDigits.MatchString(v) {
		return "fontWeight"
	}
	if reDuration.MatchString(v) {
		return "duration"
	}
	if reDimension.MatchString(v) || reSpaceVar.MatchString(name) || reRadiusVar.MatchString(name) || reFontSizeVar.MatchString(name) {
		return "dimension"
	}
	if reNumberVal.MatchString(v) {
		return "number"
	}
	return "string"
}

func tokenPathForVar(varName string) []string {
	parts := strings.Split(strings.TrimPrefix(varName, "--"), "-")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// ExportDesignTokens converts doc.RootCss.Vars into a W3C Design Tokens (DTCG) tree.
func ExportDesignTokens(doc *types.Doc) map[string]any {
	if doc == nil || len(doc.RootCss.Vars) == 0 {
		return map[string]any{}
	}
	vars := doc.RootCss.Vars
	keys := sortedKeys(vars)

	paths := map[string][]string{}
	joinedPaths := make([]string, 0, len(keys))
	for _, k := range keys {
		segs := tokenPathForVar(k)
		if len(segs) > 0 {
			paths[k] = segs
			joinedPaths = append(joinedPaths, strings.Join(segs, "."))
		}
	}

	rootSlotVars := map[string]bool{}
	for _, k := range keys {
		segs := paths[k]
		if len(segs) == 0 {
			continue
		}
		prefix := strings.Join(segs, ".") + "."
		for _, other := range joinedPaths {
			if strings.HasPrefix(other, prefix) {
				rootSlotVars[k] = true
				break
			}
		}
	}

	formatAlias := func(raw string) string {
		m := reVarExact.FindStringSubmatch(strings.TrimSpace(raw))
		if m == nil {
			return raw
		}
		refSegs, ok := paths[m[1]]
		if !ok {
			return raw
		}
		joined := strings.Join(refSegs, ".")
		if rootSlotVars[m[1]] {
			return "{" + joined + ".$root}"
		}
		return "{" + joined + "}"
	}

	tree := map[string]any{}
	for _, varName := range keys {
		segs := paths[varName]
		if len(segs) == 0 {
			continue
		}
		cur := tree
		for i := 0; i < len(segs)-1; i++ {
			seg := segs[i]
			existing, ok := cur[seg].(map[string]any)
			if !ok {
				existing = map[string]any{}
				cur[seg] = existing
			} else if _, hasVal := existing["$value"]; hasVal {
				existing = map[string]any{}
				cur[seg] = existing
			}
			cur = existing
		}
		last := segs[len(segs)-1]
		tokenObj := map[string]any{
			"$value": formatAlias(vars[varName]),
			"$type":  inferTokenType(varName, vars[varName]),
		}
		if rootSlotVars[varName] {
			grp, ok := cur[last].(map[string]any)
			if !ok {
				grp = map[string]any{}
				cur[last] = grp
			}
			grp["$root"] = tokenObj
		} else {
			cur[last] = tokenObj
		}
	}
	return tree
}

func formatW3cValue(raw any, typ string, warnings *[]string, pathStr string) (string, bool) {
	switch v := raw.(type) {
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case int:
		return strconv.Itoa(v), true
	case int64:
		return strconv.FormatInt(v, 10), true
	case json.Number:
		return v.String(), true
	case string:
		trimmed := strings.TrimSpace(v)
		if m := reAliasExact.FindStringSubmatch(trimmed); m != nil {
			var parts []string
			for _, p := range strings.Split(m[1], ".") {
				if p != "" && p != "$root" {
					parts = append(parts, p)
				}
			}
			if len(parts) > 0 {
				return "var(--" + strings.Join(parts, "-") + ")", true
			}
		}
		res := reAliasInline.ReplaceAllStringFunc(trimmed, func(match string) string {
			ref := match[1 : len(match)-1]
			var parts []string
			for _, p := range strings.Split(ref, ".") {
				if p != "" && p != "$root" {
					parts = append(parts, p)
				}
			}
			if len(parts) > 0 {
				return "var(--" + strings.Join(parts, "-") + ")"
			}
			return "{" + ref + "}"
		})
		return res, true
	case []any:
		if typ == "fontFamily" {
			parts := make([]string, len(v))
			for i, item := range v {
				s := fmt.Sprint(item)
				if strings.ContainsAny(s, " \t\n\r") {
					parts[i] = "'" + strings.ReplaceAll(s, "'", "") + "'"
				} else {
					parts[i] = s
				}
			}
			return strings.Join(parts, ", "), true
		}
		if len(v) > 0 {
			if m0, ok := v[0].(map[string]any); ok {
				if _, hasOX := m0["offsetX"]; typ == "shadow" || hasOX {
					var parts []string
					for _, s := range v {
						if formatted, ok := formatW3cValue(s, "shadow", warnings, pathStr); ok && formatted != "" {
							parts = append(parts, formatted)
						}
					}
					return strings.Join(parts, ", "), true
				}
			}
		}
		if typ == "cubicBezier" && len(v) == 4 {
			parts := make([]string, 4)
			for i, item := range v {
				parts[i] = fmt.Sprint(item)
			}
			return "cubic-bezier(" + strings.Join(parts, ", ") + ")", true
		}
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = fmt.Sprint(item)
		}
		return strings.Join(parts, ", "), true
	case map[string]any:
		if val, hasVal := v["value"]; hasVal {
			if unit, hasUnit := v["unit"]; hasUnit {
				return fmt.Sprintf("%v%v", val, unit), true
			}
		}
		if hexVal, ok := v["hex"].(string); ok {
			return hexVal, true
		}
		if comps, ok := v["components"].([]any); ok && len(comps) >= 3 {
			compByte := func(c any) int {
				f := 0.0
				switch n := c.(type) {
				case float64:
					f = n
				case int:
					f = float64(n)
				case json.Number:
					f, _ = n.Float64()
				}
				if f < 0 {
					f = 0
				} else if f > 1 {
					f = 1
				}
				return int(math.Round(f * 255))
			}
			r, g, b := compByte(comps[0]), compByte(comps[1]), compByte(comps[2])
			if aRaw, hasA := v["alpha"]; hasA {
				af := 1.0
				switch n := aRaw.(type) {
				case float64:
					af = n
				case int:
					af = float64(n)
				case json.Number:
					af, _ = n.Float64()
				}
				if af < 1 {
					return fmt.Sprintf("rgba(%d, %d, %d, %v)", r, g, b, aRaw), true
				}
			}
			return fmt.Sprintf("#%02x%02x%02x", r, g, b), true
		}
		_, hasOX := v["offsetX"]
		_, hasOY := v["offsetY"]
		_, hasBlur := v["blur"]
		if hasOX || hasOY || hasBlur {
			oxVal := v["offsetX"]
			if oxVal == nil {
				oxVal = "0px"
			}
			oyVal := v["offsetY"]
			if oyVal == nil {
				oyVal = "0px"
			}
			blVal := v["blur"]
			if blVal == nil {
				blVal = "0px"
			}
			ox, _ := formatW3cValue(oxVal, "dimension", warnings, pathStr)
			oy, _ := formatW3cValue(oyVal, "dimension", warnings, pathStr)
			bl, _ := formatW3cValue(blVal, "dimension", warnings, pathStr)
			sp := ""
			if v["spread"] != nil {
				if sv, ok := formatW3cValue(v["spread"], "dimension", warnings, pathStr); ok {
					sp = " " + sv
				}
			}
			col := ""
			if v["color"] != nil {
				if cv, ok := formatW3cValue(v["color"], "color", warnings, pathStr); ok {
					col = " " + cv
				}
			}
			inset := ""
			if b, ok := v["inset"].(bool); ok && b {
				inset = "inset "
			}
			return strings.TrimSpace(inset + ox + " " + oy + " " + bl + sp + col), true
		}
	}
	if warnings != nil {
		*warnings = append(*warnings, fmt.Sprintf("%s: unsupported token value shape", pathStr))
	}
	return "", false
}

// ImportResult holds the result of ImportDesignTokens.
type ImportResult struct {
	Vars       map[string]string
	TokenCount int
	Warnings   []string
}

// ImportDesignTokens parses a W3C Design Tokens (DTCG) object or JSON string/bytes into flat `--var: value` pairs.
func ImportDesignTokens(input any) (ImportResult, error) {
	var root any
	switch v := input.(type) {
	case string:
		if err := json.Unmarshal([]byte(v), &root); err != nil {
			return ImportResult{}, model.NewHttpError(400, "Invalid JSON in tokens")
		}
	case []byte:
		if err := json.Unmarshal(v, &root); err != nil {
			return ImportResult{}, model.NewHttpError(400, "Invalid JSON in tokens")
		}
	default:
		root = v
	}

	rootMap, ok := root.(map[string]any)
	if !ok || rootMap == nil {
		return ImportResult{}, model.NewHttpError(400, "Design tokens must be a JSON object")
	}

	vars := map[string]string{}
	warnings := []string{}
	tokenCount := 0

	setVar := func(segs []string, val string) {
		var clean []string
		for _, s := range segs {
			part := reBadSegChars.ReplaceAllString(s, "-")
			part = strings.Trim(part, "-")
			if part != "" {
				clean = append(clean, part)
			}
		}
		if len(clean) == 0 {
			return
		}
		name := "--" + strings.Join(clean, "-")
		if !rootcss.VarNameRe.MatchString(name) {
			name = "--t-" + strings.Join(clean, "-")
			if len(name) > 64 {
				name = name[:64]
			}
		}
		if !rootcss.VarNameRe.MatchString(name) {
			warnings = append(warnings, fmt.Sprintf(`Skipped invalid token name "--%s"`, strings.Join(clean, "-")))
			return
		}
		vars[name] = val
		tokenCount++
	}

	var walk func(node map[string]any, prefix []string, inheritedType string)
	walk = func(node map[string]any, prefix []string, inheritedType string) {
		if node == nil {
			return
		}
		typ := inheritedType
		if t, ok := node["$type"].(string); ok {
			typ = t
		} else if t, ok := node["type"].(string); ok {
			typ = t
		}
		rawVal, hasDollarVal := node["$value"]
		rawValPlain, hasPlainVal := node["value"]
		if hasDollarVal || hasPlainVal {
			if !hasDollarVal {
				rawVal = rawValPlain
			}
			pathStr := "$root"
			if len(prefix) > 0 {
				pathStr = strings.Join(prefix, ".")
			}
			if typ == "typography" {
				if rawMap, ok := rawVal.(map[string]any); ok && rawMap != nil {
					for _, subK := range sortedKeys(rawMap) {
						subV := rawMap[subK]
						kebab := reUpperCamel.ReplaceAllStringFunc(subK, func(m string) string {
							return "-" + strings.ToLower(m)
						})
						subType := "dimension"
						if kebab == "font-family" {
							subType = "fontFamily"
						}
						if formatted, ok := formatW3cValue(subV, subType, &warnings, pathStr+"."+subK); ok {
							setVar(append(slices.Clone(prefix), kebab), formatted)
						}
					}
					return
				}
			}
			if formatted, ok := formatW3cValue(rawVal, typ, &warnings, pathStr); ok {
				setVar(prefix, formatted)
			}
			return
		}

		for _, k := range sortedKeys(node) {
			childMap, isMap := node[k].(map[string]any)
			if k == "$root" && isMap && childMap != nil {
				walk(childMap, prefix, typ)
				continue
			}
			if strings.HasPrefix(k, "$") || !isMap || childMap == nil {
				continue
			}
			walk(childMap, append(slices.Clone(prefix), k), typ)
		}
	}

	walk(rootMap, nil, "")
	return ImportResult{Vars: vars, TokenCount: tokenCount, Warnings: warnings}, nil
}

func classifyVar(varName, rawValue string) Category {
	v := strings.TrimSpace(rawValue)
	if reColorVar.MatchString(varName) || reColorVal.MatchString(v) {
		return CategoryColor
	}
	if reSpaceVar.MatchString(varName) {
		return CategorySpacing
	}
	if reRadiusVar.MatchString(varName) {
		return CategoryRadius
	}
	if reFontSizeVar.MatchString(varName) {
		return CategoryFontSize
	}
	if reFontFamilyVar.MatchString(varName) {
		return CategoryFontFamily
	}
	return ""
}

func propCategory(prop string) Category {
	if _, ok := colorProps[prop]; ok {
		return CategoryColor
	}
	if _, ok := spaceProps[prop]; ok {
		return CategorySpacing
	}
	if _, ok := radiusProps[prop]; ok {
		return CategoryRadius
	}
	if _, ok := fontSizeProps[prop]; ok {
		return CategoryFontSize
	}
	if _, ok := fontFamilyProps[prop]; ok {
		return CategoryFontFamily
	}
	return ""
}

// LintOptions configures AnalyzeDesignLint.
type LintOptions struct {
	Lint  *bool // defaults to true if nil
	Limit int   // defaults to 20 if <= 0
	Props map[string]struct{}
}

// AnalyzeDesignLint inspects layer styles against root CSS variables and CSS property validity.
func AnalyzeDesignLint(nodeIDs []string, doc *types.Doc, opts LintOptions) []string {
	if doc == nil {
		return []string{}
	}
	lint := true
	if opts.Lint != nil {
		lint = *opts.Lint
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}

	vars := doc.RootCss.Vars
	if vars == nil {
		vars = map[string]string{}
	}
	byValue := map[string][]string{}
	byNormColor := map[string][]string{}
	byNormPx := map[string][]string{}
	byCategory := map[Category][]string{}
	varCat := map[string]Category{}

	for _, k := range types.OrderedKeys(vars, doc.RootCss.VarOrder) {
		rawV := vars[k]
		lower := strings.ToLower(rawV)
		byValue[lower] = append(byValue[lower], k)
		if nc := NormalizeCssColor(rawV); nc != "" {
			byNormColor[nc] = append(byNormColor[nc], k)
		}
		if np := NormalizeDimensionPx(rawV); np != "" {
			byNormPx[np] = append(byNormPx[np], k)
		}
		cat := classifyVar(k, rawV)
		varCat[k] = cat
		if cat != "" {
			byCategory[cat] = append(byCategory[cat], k)
		}
	}

	inCategory := func(names []string, prop, value string) []string {
		if len(names) == 0 {
			return nil
		}
		isColor := NormalizeCssColor(value) != ""
		pc := propCategory(prop)
		var out []string
		for _, x := range names {
			c := varCat[x]
			if c == "" {
				out = append(out, x)
			} else if c == CategoryColor {
				if isColor {
					out = append(out, x)
				}
			} else if pc == c {
				out = append(out, x)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}

	hintOrder := []string{}
	hints := map[string][]string{}
	isPageID := func(id string) bool {
		return id != "" && slices.Contains(doc.Pages, id)
	}

	for _, id := range nodeIDs {
		n := doc.Nodes[id]
		if n == nil {
			continue
		}
		who := fmt.Sprintf("%s (%s)", n.Name, n.ID)
		add := func(msg string) {
			if list, exists := hints[msg]; exists {
				if !slices.Contains(list, who) {
					hints[msg] = append(list, who)
				}
			} else {
				hintOrder = append(hintOrder, msg)
				hints[msg] = []string{who}
			}
		}

		parentID := ""
		if n.ParentID != nil {
			parentID = *n.ParentID
		}
		onPage := isPageID(parentID)

		for _, k := range types.OrderedKeys(n.Styles, n.StyleOrder) {
			if opts.Props != nil {
				if _, ok := opts.Props[k]; !ok {
					continue
				}
			}
			v := n.Styles[k]
			if onPage && (k == "left" || k == "top" || k == "position") {
				continue
			}
			if onPage && k == "backgroundColor" && strings.ToLower(v) == "#ffffff" {
				continue
			}

			if _, knownProp := model.CSSProperties[k]; !knownProp {
				near := closestProperty(k)
				nearStr := ""
				if near != "" {
					nearStr = fmt.Sprintf(" (did you mean %s?)", near)
				}
				add(fmt.Sprintf("%s isn't a CSS property, so it has no effect%s", k, nearStr))
				continue
			}

			for _, ref := range model.VarsIn(v) {
				if _, ok := vars[ref]; !ok {
					add(fmt.Sprintf("var(%s) isn't defined in the root CSS (add it with update_root_css)", ref))
				}
			}

			if !lint {
				continue
			}

			if known := inCategory(byValue[strings.ToLower(v)], k, v); len(known) > 0 {
				varRefs := make([]string, len(known))
				for i, x := range known {
					varRefs[i] = fmt.Sprintf("var(%s)", x)
				}
				add(fmt.Sprintf("%s: %s is the root variable %s; use %s so it stays shared",
					k, v, strings.Join(known, " / "), strings.Join(varRefs, " or ")))
				continue
			}

			trimmedV := strings.TrimSpace(v)
			if strings.Contains(v, "var(") || reZeroOrKeyword.MatchString(trimmedV) {
				continue
			}

			if nc := NormalizeCssColor(v); nc != "" {
				if colorMatches := inCategory(byNormColor[nc], k, v); len(colorMatches) > 0 {
					varRefs := make([]string, len(colorMatches))
					for i, x := range colorMatches {
						varRefs[i] = fmt.Sprintf("var(%s)", x)
					}
					add(fmt.Sprintf("%s: %s matches the root variable %s; use %s so it stays shared",
						k, v, strings.Join(colorMatches, " / "), strings.Join(varRefs, " or ")))
					continue
				}
			}

			if np := NormalizeDimensionPx(v); np != "" {
				if pxMatches := inCategory(byNormPx[np], k, v); len(pxMatches) > 0 {
					varRefs := make([]string, len(pxMatches))
					for i, x := range pxMatches {
						varRefs[i] = fmt.Sprintf("var(%s)", x)
					}
					add(fmt.Sprintf("%s: %s matches the root variable %s; use %s so it stays shared",
						k, v, strings.Join(pxMatches, " / "), strings.Join(varRefs, " or ")))
					continue
				}
			}

			parts := reMultiWhitespace.Split(trimmedV, -1)
			if len(parts) > 1 {
				var hits []string
				for _, p := range parts {
					if p == "" || reZeroOrKeyword.MatchString(p) {
						continue
					}
					m := inCategory(byValue[strings.ToLower(p)], k, p)
					if len(m) == 0 {
						if pc := NormalizeCssColor(p); pc != "" {
							m = inCategory(byNormColor[pc], k, p)
						}
					}
					if len(m) == 0 {
						if pp := NormalizeDimensionPx(p); pp != "" {
							m = inCategory(byNormPx[pp], k, p)
						}
					}
					if len(m) > 0 {
						hits = append(hits, fmt.Sprintf("%s → var(%s)", p, m[0]))
					}
				}
				if len(hits) > 0 {
					add(fmt.Sprintf("%s: %s repeats root variable values (%s)", k, v, strings.Join(hits, ", ")))
					continue
				}
			}

			cat := propCategory(k)
			if cat != "" && len(byCategory[cat]) > 0 {
				if cat == CategorySpacing || cat == CategoryRadius || cat == CategoryFontSize || cat == CategoryFontFamily ||
					(cat == CategoryColor && reColorVal.MatchString(trimmedV)) {
					catVars := byCategory[cat]
					maxSample := 4
					if len(catVars) < maxSample {
						maxSample = len(catVars)
					}
					more := ""
					if len(catVars) > 4 {
						more = ", …"
					}
					add(fmt.Sprintf("%s: %s doesn't use a %s token (defined: %s%s)",
						k, v, categoryLabel[cat], strings.Join(catVars[:maxSample], ", "), more))
				}
			}
		}
		if len(hintOrder) >= limit {
			break
		}
	}

	out := make([]string, 0, min(len(hintOrder), limit))
	for i := 0; i < len(hintOrder) && i < limit; i++ {
		msg := hintOrder[i]
		who := hints[msg]
		if len(who) == 1 {
			out = append(out, fmt.Sprintf("%s: %s", who[0], msg))
		} else {
			shown := who
			extra := ""
			if len(who) > 3 {
				shown = who[:3]
				extra = fmt.Sprintf(", +%d more", len(who)-3)
			}
			out = append(out, fmt.Sprintf("%s — on %d layers: %s%s", msg, len(who), strings.Join(shown, ", "), extra))
		}
	}
	return out
}
