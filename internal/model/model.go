// Package model provides canvas document validation, style/attribute sanitization,
// Root CSS merging/usage analysis, and legacy project normalization.
package model

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rocketonthemoon/weft/internal/rootcss"
	"github.com/rocketonthemoon/weft/internal/types"
)

const (
	MaxTextAttr     = 200
	MaxVars         = 400
	MaxRules        = 800
	MaxLayerClasses = 12
)

var (
	AllowedTags = map[string]struct{}{
		"div": {}, "section": {}, "header": {}, "footer": {}, "nav": {}, "main": {}, "article": {}, "aside": {},
		"h1": {}, "h2": {}, "h3": {}, "h4": {}, "h5": {}, "h6": {}, "p": {}, "span": {}, "strong": {}, "em": {}, "small": {}, "label": {},
		"a": {}, "button": {}, "img": {}, "ul": {}, "ol": {}, "li": {}, "figure": {}, "figcaption": {}, "hr": {}, "br": {},
		"svg": {}, "g": {}, "path": {}, "circle": {}, "rect": {}, "ellipse": {}, "line": {}, "polyline": {}, "polygon": {},
	}
	SVGTags  = map[string]struct{}{"svg": {}, "g": {}, "path": {}, "circle": {}, "rect": {}, "ellipse": {}, "line": {}, "polyline": {}, "polygon": {}}
	VoidTags = map[string]struct{}{"img": {}, "hr": {}, "br": {}}

	SVGAttrs = map[string]struct{}{
		"viewBox": {}, "aria-hidden": {}, "width": {}, "height": {}, "d": {}, "fill": {}, "fill-opacity": {}, "fill-rule": {}, "clip-rule": {}, "stroke": {}, "stroke-width": {},
		"stroke-opacity": {}, "stroke-linecap": {}, "stroke-linejoin": {}, "stroke-dasharray": {}, "stroke-miterlimit": {}, "opacity": {}, "transform": {},
		"cx": {}, "cy": {}, "r": {}, "rx": {}, "ry": {}, "x": {}, "y": {}, "x1": {}, "y1": {}, "x2": {}, "y2": {}, "points": {}, "preserveAspectRatio": {},
	}
	Unitless = map[string]struct{}{
		"opacity": {}, "zIndex": {}, "flexGrow": {}, "flexShrink": {}, "fontWeight": {}, "lineHeight": {}, "order": {}, "aspectRatio": {},
	}
	CommentStatuses = map[string]struct{}{"open": {}, "read": {}, "replied": {}, "resolved": {}}

	IDRe            = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	IconNameRe      = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
	ComponentNameRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{0,63}$`)
	SlotNameRe      = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

	reSafeSVGValue    = regexp.MustCompile(`^[A-Za-z0-9_\s.,#%()+-]*$`)
	reUnsafeSVG       = regexp.MustCompile(`(?i)javascript|url\s*\(`)
	reSafeURL         = regexp.MustCompile(`(?i)^(?:https?://(?:\[[^\s\]]+\]|[^\s:/?#]+)(?::\d{1,5})?(?:[/?#][^\s]*)?|data:image/(?:png|jpe?g|gif|webp|svg\+xml);[^\s]+|/(?:[A-Za-z0-9._~%-][A-Za-z0-9._~%/-]*)?|#[A-Za-z0-9_./-]*|\.{0,2}/(?:[A-Za-z0-9._~%-][A-Za-z0-9._~%/-]*)?|[A-Za-z0-9][A-Za-z0-9._~%/]*)$`)
	reUnsafeURLPrefix = regexp.MustCompile(`(?i)^[a-z][a-z0-9+.-]*:|^[a-z]+:|^[.][.]`)
	reTokenList       = regexp.MustCompile(`^[a-z]+(?: [a-z]+)*$`)
	reTabIndex        = regexp.MustCompile(`^-?\d{1,3}$`)
	reUnsafeText      = regexp.MustCompile(`[<>` + "\x00-\x1f\x7f" + `]`)
	reAriaAttr        = regexp.MustCompile(`^aria-[a-z]+$`)
	reNoopener        = regexp.MustCompile(`\bnoopener\b`)
	reCamelKey        = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9]*$`)
	reAttrOverrideKey = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9-]*$`)
	reUnsafeStyleVal  = regexp.MustCompile(`(?i)[;{}<>]|javascript:|expression\s*\(`)
	reBareNumber      = regexp.MustCompile(`^-?\d*\.?\d+$`)
	reLengthProp      = regexp.MustCompile(`^(width|height|(min|max)(Width|Height)|top|right|bottom|left|inset(Block|Inline)?(Start|End)?|(margin|padding)(Top|Right|Bottom|Left|Block|Inline|BlockStart|BlockEnd|InlineStart|InlineEnd)?|gap|rowGap|columnGap|fontSize|letterSpacing|wordSpacing|textIndent|flexBasis|outlineWidth|outlineOffset|border(Top|Right|Bottom|Left)?Width|border(TopLeft|TopRight|BottomLeft|BottomRight)?Radius)$`)
	reVarsIn          = regexp.MustCompile(`var\(\s*(--[A-Za-z0-9_-]+)`)
	reWhitespace      = regexp.MustCompile(`\s+`)
	reControl         = regexp.MustCompile("[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F-\u009F]")
	reBidiControl     = regexp.MustCompile("[\u202A-\u202E\u2066-\u2069]")
)

type attrRule struct {
	url    bool
	text   bool
	re     *regexp.Regexp
	tags   []string
	values []string
}

var htmlAttrs = map[string]attrRule{
	"src":      {url: true},
	"href":     {url: true},
	"alt":      {},
	"title":    {text: true},
	"role":     {re: reTokenList},
	"type":     {tags: []string{"button"}, values: []string{"button", "submit", "reset"}},
	"target":   {tags: []string{"a"}, values: []string{"_blank", "_self"}},
	"rel":      {tags: []string{"a"}, re: reTokenList},
	"tabindex": {re: reTabIndex},
}

var ariaRule = attrRule{text: true}

// HttpError represents an HTTP/validation error with a status code and optional JSON details.
type HttpError struct {
	Status  int
	Message string
	Details map[string]any
}

// hexColorRe matches a #rrggbb colour (an agent author's colour on a comment message).
var hexColorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

func (e *HttpError) Error() string { return e.Message }

// HTTPStatus returns the HTTP status code for this error.
func (e *HttpError) HTTPStatus() int { return e.Status }

// NewHttpError constructs an *HttpError with the given status and message.
func NewHttpError(status int, message string) *HttpError {
	return &HttpError{Status: status, Message: message}
}

// AsHttpError converts err to an *HttpError if it isn't one already (mapping rootcss.ValidationError to its status).
func AsHttpError(err error) *HttpError {
	if err == nil {
		return nil
	}
	var he *HttpError
	if errors.As(err, &he) {
		return he
	}
	var ve *rootcss.ValidationError
	if errors.As(err, &ve) {
		return NewHttpError(ve.Status, ve.Message)
	}
	type statusError interface {
		error
		HTTPStatus() int
	}
	var se statusError
	if errors.As(err, &se) {
		return NewHttpError(se.HTTPStatus(), se.Error())
	}
	return NewHttpError(400, err.Error())
}

// NewID generates an 8-character random hex identifier (4 random bytes).
func NewID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// CleanTag validates and normalizes an HTML/SVG tag name. Empty defaults to "div".
func CleanTag(tag string) (string, error) {
	t := strings.ToLower(tag)
	if t == "" {
		t = "div"
	}
	if _, ok := AllowedTags[t]; !ok {
		return "", NewHttpError(400, fmt.Sprintf(`Tag "%s" is not allowed`, t))
	}
	return t, nil
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func cleanStyleValue(key string, value any) (string, error) {
	if f, ok := toFloat64(value); ok {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return "", NewHttpError(400, fmt.Sprintf("Invalid number for %s", key))
		}
		numStr := strconv.FormatFloat(f, 'f', -1, 64)
		if _, isUnitless := Unitless[key]; isUnitless {
			return numStr, nil
		}
		return numStr + "px", nil
	}
	v := strings.TrimSpace(fmt.Sprint(value))
	if reUnsafeStyleVal.MatchString(v) {
		return "", NewHttpError(400, fmt.Sprintf(`Unsafe value for style "%s"`, key))
	}
	if reLengthProp.MatchString(key) && reBareNumber.MatchString(v) {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f != 0 {
			return v + "px", nil
		}
	}
	return v, nil
}

func copyStyleMap(m types.StyleMap) types.StyleMap {
	out := make(types.StyleMap, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// MergeStyles applies a style patch on top of base: nil/"" removes a key, other values are validated.
func MergeStyles(base types.StyleMap, patch map[string]any) (types.StyleMap, error) {
	out, _, err := MergeStylesOrdered(base, nil, patch, nil)
	return out, err
}

// MergeStylesOrdered applies a style patch onto base while maintaining key insertion order.
func MergeStylesOrdered(base types.StyleMap, baseOrder []string, patch map[string]any, patchOrder []string) (types.StyleMap, []string, error) {
	out := copyStyleMap(base)
	orderedPatchKeys := types.OrderedAnyKeys(patch, patchOrder)
	for _, key := range orderedPatchKeys {
		value := patch[key]
		if !reCamelKey.MatchString(key) {
			return nil, nil, NewHttpError(400, fmt.Sprintf(`Style keys must be camelCase: "%s"`, key))
		}
		if value == nil || value == "" {
			delete(out, key)
			continue
		}
		cleaned, err := cleanStyleValue(key, value)
		if err != nil {
			return nil, nil, err
		}
		out[key] = cleaned
	}
	finalOrder := types.MergeKeyOrder(types.OrderedKeys(base, baseOrder), orderedPatchKeys, out)
	return out, finalOrder, nil
}

// MergeAttrs validates and applies an attribute patch onto base for a given tag.
func MergeAttrs(base types.StyleMap, patch map[string]any, tag string) (types.StyleMap, error) {
	out, _, err := MergeAttrsOrdered(base, nil, patch, nil, tag)
	return out, err
}

// MergeAttrsOrdered validates and applies an attribute patch onto base while preserving
// existing and patched key insertion order.
func MergeAttrsOrdered(base types.StyleMap, baseOrder []string, patch map[string]any, patchOrder []string, tag string) (types.StyleMap, []string, error) {
	out := copyStyleMap(base)
	_, isSVG := SVGTags[tag]
	orderedPatchKeys := types.OrderedAnyKeys(patch, patchOrder)
	for _, key := range orderedPatchKeys {
		value := patch[key]
		if value == nil || value == "" {
			delete(out, key)
			continue
		}
		v := fmt.Sprint(value)
		if isSVG {
			if _, ok := SVGAttrs[key]; !ok {
				return nil, nil, NewHttpError(400, fmt.Sprintf(`SVG attribute "%s" is not supported`, key))
			}
			if !reSafeSVGValue.MatchString(v) || reUnsafeSVG.MatchString(v) {
				return nil, nil, NewHttpError(400, fmt.Sprintf("Unsafe value for %s", key))
			}
			out[key] = v
			continue
		}
		var rule attrRule
		var ok bool
		if reAriaAttr.MatchString(key) {
			rule, ok = ariaRule, true
		} else {
			rule, ok = htmlAttrs[key]
		}
		if !ok {
			return nil, nil, NewHttpError(400, fmt.Sprintf(`Attribute "%s" is not supported`, key))
		}
		if len(rule.tags) > 0 && tag != "" && !slices.Contains(rule.tags, tag) {
			return nil, nil, NewHttpError(400, fmt.Sprintf(`Attribute "%s" is only supported on <%s>`, key, strings.Join(rule.tags, ">, <")))
		}
		if rule.url && !reSafeURL.MatchString(v) {
			_ = reUnsafeURLPrefix.MatchString(v)
			return nil, nil, NewHttpError(400, fmt.Sprintf("Unsafe URL for %s", key))
		}
		if len(rule.values) > 0 && !slices.Contains(rule.values, v) {
			return nil, nil, NewHttpError(400, fmt.Sprintf("Unsupported value for %s (use %s)", key, strings.Join(rule.values, ", ")))
		}
		if rule.re != nil && !rule.re.MatchString(v) {
			return nil, nil, NewHttpError(400, fmt.Sprintf("Unsafe value for %s", key))
		}
		if rule.text && reUnsafeText.MatchString(v) {
			return nil, nil, NewHttpError(400, fmt.Sprintf("Unsafe value for %s (plain text only, no < > or control characters)", key))
		}
		if rule.text && len(v) > MaxTextAttr {
			return nil, nil, NewHttpError(400, fmt.Sprintf("%s is too long (max %d characters)", key, MaxTextAttr))
		}
		out[key] = v
	}
	if out["target"] == "_blank" && !reNoopener.MatchString(out["rel"]) {
		if out["rel"] != "" {
			out["rel"] += " noopener noreferrer"
		} else {
			out["rel"] = "noopener noreferrer"
		}
	}
	finalOrder := types.MergeKeyOrder(types.OrderedKeys(base, baseOrder), orderedPatchKeys, out)
	return out, finalOrder, nil
}

// EmptyRootCss returns an initialized empty RootCss value.
func EmptyRootCss() types.RootCss {
	return types.RootCss{Vars: map[string]string{}, Rules: []types.RootCssRule{}}
}

func cloneRootCss(r *types.RootCss) types.RootCss {
	if r == nil {
		return EmptyRootCss()
	}
	out := types.RootCss{
		Vars:     make(map[string]string, len(r.Vars)),
		VarOrder: slices.Clone(r.VarOrder),
		Rules:    make([]types.RootCssRule, len(r.Rules)),
	}
	for k, v := range r.Vars {
		out.Vars[k] = v
	}
	for i, rule := range r.Rules {
		styles := make(map[string]string, len(rule.Styles))
		for k, v := range rule.Styles {
			styles[k] = v
		}
		out.Rules[i] = types.RootCssRule{
			Selector:   rule.Selector,
			Media:      rule.Media,
			Styles:     styles,
			StyleOrder: slices.Clone(rule.StyleOrder),
		}
	}
	return out
}

func cleanCssMapKey(raw string) string {
	k := strings.TrimSpace(raw)
	if len(k) >= 2 && ((strings.HasPrefix(k, `"`) && strings.HasSuffix(k, `"`)) || (strings.HasPrefix(k, `'`) && strings.HasSuffix(k, `'`))) {
		k = strings.TrimSpace(k[1 : len(k)-1])
	}
	return k
}

func cleanVarValue(name string, value any) (string, error) {
	if !rootcss.VarNameRe.MatchString(name) {
		return "", NewHttpError(400, fmt.Sprintf(`CSS variable names look like --color-primary: "%s"`, name))
	}
	if f, ok := toFloat64(value); ok {
		return cleanStyleValue(name, strconv.FormatFloat(f, 'f', -1, 64))
	}
	return cleanStyleValue(name, value)
}

func mergeRuleStylesOrdered(base map[string]string, baseOrder []string, patch map[string]any, patchOrder []string, where string) (map[string]string, []string, error) {
	out := make(map[string]string, len(base))
	for k, v := range base {
		out[k] = v
	}
	orderedPatchKeys := types.OrderedAnyKeys(patch, patchOrder)
	for _, key := range orderedPatchKeys {
		value := patch[key]
		if value == nil || value == "" {
			delete(out, key)
			continue
		}
		if strings.HasPrefix(key, "--") {
			cv, err := cleanVarValue(key, value)
			if err != nil {
				return nil, nil, err
			}
			out[key] = cv
		} else if !reCamelKey.MatchString(key) {
			return nil, nil, NewHttpError(400, fmt.Sprintf(`%s: style keys must be camelCase: "%s"`, where, key))
		} else {
			cv, err := cleanStyleValue(key, value)
			if err != nil {
				return nil, nil, err
			}
			out[key] = cv
		}
	}
	order := types.MergeKeyOrder(types.OrderedKeys(base, baseOrder), orderedPatchKeys, out)
	return out, order, nil
}

func cleanRuleOrdered(selector, media string, styles map[string]any, styleOrder []string) (types.RootCssRule, error) {
	var cleanMedia string
	if media != "" {
		cm, err := rootcss.CheckMedia(media)
		if err != nil {
			return types.RootCssRule{}, AsHttpError(err)
		}
		cleanMedia = cm
	}
	cleanSel := ":root"
	if selector != ":root" {
		cs, err := rootcss.CheckSelector(selector)
		if err != nil {
			return types.RootCssRule{}, AsHttpError(err)
		}
		cleanSel = cs
	}
	if cleanSel == ":root" && cleanMedia == "" {
		return types.RootCssRule{}, NewHttpError(400, "Top-level :root variables go in vars")
	}
	mergedStyles, mergedOrder, err := mergeRuleStylesOrdered(nil, nil, styles, styleOrder, cleanSel)
	if err != nil {
		return types.RootCssRule{}, err
	}
	if cleanSel == ":root" {
		for k := range mergedStyles {
			if !strings.HasPrefix(k, "--") {
				return types.RootCssRule{}, NewHttpError(400, ":root only holds variables")
			}
		}
	}
	return types.RootCssRule{Selector: cleanSel, Media: cleanMedia, Styles: mergedStyles, StyleOrder: mergedOrder}, nil
}

func sameRule(a, b types.RootCssRule) bool {
	return a.Selector == b.Selector && a.Media == b.Media
}

func toAnyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func coalesceMatchingRule(rules []types.RootCssRule, rule types.RootCssRule) ([]types.RootCssRule, error) {
	firstIdx := -1
	kept := make([]types.RootCssRule, 0, len(rules)+1)
	for _, r := range rules {
		if sameRule(r, rule) {
			if firstIdx == -1 {
				firstIdx = len(kept)
				kept = append(kept, r)
			} else {
				merged, order, err := mergeRuleStylesOrdered(kept[firstIdx].Styles, kept[firstIdx].StyleOrder, toAnyMap(r.Styles), r.StyleOrder, r.Selector)
				if err != nil {
					return nil, err
				}
				kept[firstIdx].Styles = merged
				kept[firstIdx].StyleOrder = order
			}
		} else {
			kept = append(kept, r)
		}
	}
	if firstIdx != -1 {
		merged, order, err := mergeRuleStylesOrdered(kept[firstIdx].Styles, kept[firstIdx].StyleOrder, toAnyMap(rule.Styles), rule.StyleOrder, rule.Selector)
		if err != nil {
			return nil, err
		}
		kept[firstIdx].Styles = merged
		kept[firstIdx].StyleOrder = order
		return kept, nil
	}
	kept = append(kept, rule)
	return kept, nil
}

// RootCssPatch describes an incremental or replacement update to RootCss.
type RootCssPatch struct {
	CSS         *string
	Vars        map[string]any
	VarOrder    []string
	Classes     map[string]any
	ClassOrders map[string][]string
	Rules       []RawRuleInput
}

// RawRuleInput represents an incoming structured rule in MergeRootCss.
type RawRuleInput struct {
	Selector   string
	Media      string
	Styles     map[string]any
	StyleOrder []string
}

// MergeRootCss applies a root-CSS patch on top of base (or replaces it when replace is true).
func MergeRootCss(base *types.RootCss, patch RootCssPatch, replace bool) (types.RootCss, error) {
	var out types.RootCss
	if replace {
		out = EmptyRootCss()
	} else {
		out = cloneRootCss(base)
	}
	if out.Vars == nil {
		out.Vars = map[string]string{}
	}
	if out.Rules == nil {
		out.Rules = []types.RootCssRule{}
	}

	if patch.CSS != nil {
		parsed, err := rootcss.Parse(*patch.CSS)
		if err != nil {
			return types.RootCss{}, AsHttpError(err)
		}
		prevVarsOrder := types.OrderedKeys(out.Vars, out.VarOrder)
		var cssVarOrder []string
		for _, rawK := range types.OrderedKeys(parsed.Vars, parsed.VarOrder) {
			k := cleanCssMapKey(rawK)
			v, err := cleanVarValue(k, parsed.Vars[rawK])
			if err != nil {
				return types.RootCss{}, err
			}
			out.Vars[k] = v
			cssVarOrder = append(cssVarOrder, k)
		}
		out.VarOrder = types.MergeKeyOrder(prevVarsOrder, cssVarOrder, out.Vars)
		for _, raw := range parsed.Rules {
			rule, err := cleanRuleOrdered(raw.Selector, raw.Media, toAnyMap(raw.Styles), raw.StyleOrder)
			if err != nil {
				return types.RootCss{}, err
			}
			if !replace || rule.Media != "" {
				out.Rules, err = coalesceMatchingRule(out.Rules, rule)
				if err != nil {
					return types.RootCss{}, err
				}
			} else {
				out.Rules = append(out.Rules, rule)
			}
		}
	}

	for _, raw := range patch.Rules {
		rule, err := cleanRuleOrdered(raw.Selector, raw.Media, raw.Styles, raw.StyleOrder)
		if err != nil {
			return types.RootCss{}, err
		}
		if !replace || rule.Media != "" {
			out.Rules, err = coalesceMatchingRule(out.Rules, rule)
			if err != nil {
				return types.RootCss{}, err
			}
		} else {
			out.Rules = append(out.Rules, rule)
		}
	}

	if len(patch.Vars) > 0 {
		prevVarsOrder := types.OrderedKeys(out.Vars, out.VarOrder)
		var patchVarNames []string
		for _, rawName := range types.OrderedAnyKeys(patch.Vars, patch.VarOrder) {
			value := patch.Vars[rawName]
			name := cleanCssMapKey(rawName)
			if !rootcss.VarNameRe.MatchString(name) {
				return types.RootCss{}, NewHttpError(400, fmt.Sprintf(`CSS variable names look like --color-primary: "%s"`, name))
			}
			if value == nil || value == "" {
				delete(out.Vars, name)
			} else {
				cv, err := cleanVarValue(name, value)
				if err != nil {
					return types.RootCss{}, err
				}
				out.Vars[name] = cv
				patchVarNames = append(patchVarNames, name)
			}
		}
		out.VarOrder = types.MergeKeyOrder(prevVarsOrder, patchVarNames, out.Vars)
	}

	for _, rawName := range sortedMapKeys(patch.Classes) {
		stylesVal := patch.Classes[rawName]
		name := cleanCssMapKey(rawName)
		if !rootcss.ClassNameRe.MatchString(name) {
			return types.RootCss{}, NewHttpError(400, fmt.Sprintf(`Class names start with a letter and use letters, digits, - or _: "%s"`, name))
		}
		selector := "." + name
		if stylesVal == nil || stylesVal == "" {
			filtered := out.Rules[:0]
			for _, r := range out.Rules {
				if !(r.Selector == selector && r.Media == "") {
					filtered = append(filtered, r)
				}
			}
			out.Rules = filtered
			continue
		}
		stylesMap, ok := stylesVal.(map[string]any)
		if !ok {
			return types.RootCss{}, NewHttpError(400, fmt.Sprintf(`Class "%s" must be an object of camelCase styles`, name))
		}
		var classOrder []string
		if patch.ClassOrders != nil {
			if o, ok := patch.ClassOrders[rawName]; ok {
				classOrder = o
			} else if o, ok := patch.ClassOrders[name]; ok {
				classOrder = o
			}
		}
		hitIdx := -1
		for idx, r := range out.Rules {
			if r.Selector == selector && r.Media == "" {
				hitIdx = idx
				break
			}
		}
		if hitIdx >= 0 {
			merged, order, err := mergeRuleStylesOrdered(out.Rules[hitIdx].Styles, out.Rules[hitIdx].StyleOrder, stylesMap, classOrder, selector)
			if err != nil {
				return types.RootCss{}, err
			}
			out.Rules[hitIdx].Styles = merged
			out.Rules[hitIdx].StyleOrder = order
		} else {
			merged, order, err := mergeRuleStylesOrdered(nil, nil, stylesMap, classOrder, selector)
			if err != nil {
				return types.RootCss{}, err
			}
			out.Rules = append(out.Rules, types.RootCssRule{Selector: selector, Styles: merged, StyleOrder: order})
		}
	}

	nonEmpty := make([]types.RootCssRule, 0, len(out.Rules))
	for _, r := range out.Rules {
		if len(r.Styles) > 0 {
			nonEmpty = append(nonEmpty, r)
		}
	}
	out.Rules = rootcss.SortWidthMedia(nonEmpty)
	if len(out.Vars) > MaxVars {
		return types.RootCss{}, NewHttpError(400, fmt.Sprintf("At most %d CSS variables", MaxVars))
	}
	if len(out.Rules) > MaxRules {
		return types.RootCss{}, NewHttpError(400, fmt.Sprintf("At most %d root CSS rules", MaxRules))
	}
	return out, nil
}

// RootBaseClasses returns plain `.class { }` rules as map[name]styles (merged when a class appears multiple times).
func RootBaseClasses(root *types.RootCss) map[string]map[string]string {
	out := map[string]map[string]string{}
	if root == nil {
		return out
	}
	for _, r := range root.Rules {
		if rootcss.IsBase(r) {
			name := r.Selector[1:]
			if out[name] == nil {
				out[name] = map[string]string{}
			}
			for k, v := range r.Styles {
				out[name][k] = v
			}
		}
	}
	return out
}

// CleanClassList normalizes an array or space-separated string of class names.
func CleanClassList(value any) ([]string, error) {
	var rawList []string
	switch v := value.(type) {
	case nil:
		rawList = nil
	case []string:
		rawList = v
	case []any:
		rawList = make([]string, len(v))
		for i, item := range v {
			rawList[i] = fmt.Sprint(item)
		}
	case string:
		rawList = reWhitespace.Split(v, -1)
	default:
		rawList = reWhitespace.Split(fmt.Sprint(v), -1)
	}
	out := []string{}
	for _, raw := range rawList {
		c := strings.TrimSpace(raw)
		if c == "" {
			continue
		}
		if !rootcss.ClassNameRe.MatchString(c) {
			return nil, NewHttpError(400, fmt.Sprintf(`Class names start with a letter and use letters, digits, - or _: "%s"`, c))
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	if len(out) > MaxLayerClasses {
		return nil, NewHttpError(400, fmt.Sprintf("A layer can use at most %d classes", MaxLayerClasses))
	}
	return out, nil
}

// VarsIn extracts CSS custom property references from a style value, e.g. `1px solid var(--line)` -> `["--line"]`.
func VarsIn(value string) []string {
	matches := reVarsIn.FindAllStringSubmatch(value, -1)
	if len(matches) == 0 {
		return []string{}
	}
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m[1]
	}
	return out
}

func ruleUsedByNodes(rule types.RootCssRule, usage map[string]int) bool {
	if rule.Selector == ":root" {
		return true
	}
	for _, part := range rootcss.SplitTop(rule.Selector, ',') {
		cls := rootcss.ClassesIn(part)
		if len(cls) == 0 {
			return true
		}
		allUsed := true
		for _, c := range cls {
			if usage[c] <= 0 {
				allUsed = false
				break
			}
		}
		if allUsed {
			return true
		}
	}
	return false
}

// RootCssUsage summarizes active class counts, unused classes, unused vars, and used vars.
type RootCssUsage struct {
	Usage         map[string]int
	UnusedClasses []string
	UnusedVars    []string
	UsedVars      map[string]struct{}
}

// AnalyzeRootCssUsage computes class usage counts, unused classes, and unused :root variables (including transitive var() chains).
func AnalyzeRootCssUsage(root *types.RootCss, nodes map[string]*types.Layer) RootCssUsage {
	var r types.RootCss
	if root != nil {
		r = *root
	} else {
		r = EmptyRootCss()
	}
	usage := map[string]int{}
	for _, n := range nodes {
		if n == nil {
			continue
		}
		for _, c := range n.Classes {
			usage[c]++
		}
	}
	defined := rootcss.DefinedClasses(&r)
	unusedClasses := []string{}
	for _, c := range defined {
		if usage[c] == 0 {
			unusedClasses = append(unusedClasses, c)
		}
	}

	usedVars := map[string]struct{}{}
	var addVars func(val string)
	addVars = func(val string) {
		for _, ref := range VarsIn(val) {
			if _, ok := usedVars[ref]; ok {
				continue
			}
			usedVars[ref] = struct{}{}
			if v, ok := r.Vars[ref]; ok {
				addVars(v)
			}
			for _, rule := range r.Rules {
				if rule.Selector == ":root" {
					if v, ok := rule.Styles[ref]; ok {
						addVars(v)
					}
				}
			}
		}
	}
	for _, n := range nodes {
		if n == nil {
			continue
		}
		for _, val := range n.Styles {
			addVars(val)
		}
	}
	for _, rule := range r.Rules {
		if rule.Selector == ":root" || !ruleUsedByNodes(rule, usage) {
			continue
		}
		for _, val := range rule.Styles {
			addVars(val)
		}
	}
	unusedVars := []string{}
	for _, k := range sortedMapKeys(r.Vars) {
		if _, ok := usedVars[k]; !ok {
			unusedVars = append(unusedVars, k)
		}
	}
	return RootCssUsage{
		Usage:         usage,
		UnusedClasses: unusedClasses,
		UnusedVars:    unusedVars,
		UsedVars:      usedVars,
	}
}

// PruneUnusedRootCss returns a copy of root with unreferenced class rules and unreferenced :root variables removed.
func PruneUnusedRootCss(root *types.RootCss, nodes map[string]*types.Layer) types.RootCss {
	base := cloneRootCss(root)
	usage := AnalyzeRootCssUsage(&base, nodes).Usage
	keptRules := make([]types.RootCssRule, 0, len(base.Rules))
	for _, rule := range base.Rules {
		if rule.Selector == ":root" || ruleUsedByNodes(rule, usage) {
			keptRules = append(keptRules, rule)
		}
	}
	base.Rules = keptRules

	usedVars := AnalyzeRootCssUsage(&base, nodes).UsedVars
	for k := range base.Vars {
		if _, ok := usedVars[k]; !ok {
			delete(base.Vars, k)
		}
	}
	base.VarOrder = types.MergeKeyOrder(base.VarOrder, nil, base.Vars)
	finalRules := make([]types.RootCssRule, 0, len(base.Rules))
	for _, rule := range base.Rules {
		if rule.Selector != ":root" {
			finalRules = append(finalRules, rule)
			continue
		}
		for k := range rule.Styles {
			if _, ok := usedVars[k]; !ok {
				delete(rule.Styles, k)
			}
		}
		rule.StyleOrder = types.MergeKeyOrder(rule.StyleOrder, nil, rule.Styles)
		if len(rule.Styles) > 0 {
			finalRules = append(finalRules, rule)
		}
	}
	base.Rules = finalRules
	return base
}

// LenientMerge validates one property at a time, dropping invalid properties and recording up to 50 warnings.
func LenientMerge(merge func(types.StyleMap, map[string]any) (types.StyleMap, error), obj map[string]any, warnings *[]string, where string) types.StyleMap {
	out, _ := LenientMergeOrdered(merge, obj, nil, warnings, where)
	return out
}

// LenientMergeOrdered validates one property at a time while preserving key order.
func LenientMergeOrdered(merge func(types.StyleMap, map[string]any) (types.StyleMap, error), obj map[string]any, order []string, warnings *[]string, where string) (types.StyleMap, []string) {
	out := types.StyleMap{}
	var outOrder []string
	seen := map[string]bool{}
	for _, k := range types.OrderedAnyKeys(obj, order) {
		res, err := merge(out, map[string]any{k: obj[k]})
		if err != nil {
			if warnings != nil && len(*warnings) < 50 {
				*warnings = append(*warnings, fmt.Sprintf("%s: %s", where, err.Error()))
			}
			continue
		}
		out = res
		if _, ok := out[k]; ok && !seen[k] {
			seen[k] = true
			outOrder = append(outOrder, k)
		}
		for _, rk := range sortedMapKeys(out) {
			if !seen[rk] {
				seen[rk] = true
				outOrder = append(outOrder, rk)
			}
		}
	}
	outOrder = types.MergeKeyOrder(outOrder, nil, out)
	return out, outOrder
}

// NamedItem is an item with ID and optional Name used by DidYouMean.
type NamedItem struct {
	ID   string
	Name string
}

// DidYouMean formats a helpful suggestion when a caller passes a name or mismatched case for an ID.
func DidYouMean(kind, given string, items []NamedItem) string {
	g := strings.ToLower(strings.TrimSpace(given))
	if g == "" {
		return ""
	}
	var hits []NamedItem
	for _, it := range items {
		if strings.ToLower(strings.TrimSpace(it.Name)) == g || strings.ToLower(it.ID) == g {
			hits = append(hits, it)
		}
	}
	if len(hits) == 0 {
		return ""
	}
	limit := 3
	if len(hits) < limit {
		limit = len(hits)
	}
	shown := make([]string, limit)
	for i := 0; i < limit; i++ {
		shown[i] = fmt.Sprintf(`"%s" (%s)`, hits[i].Name, hits[i].ID)
	}
	allCaseID := true
	for _, it := range hits {
		if strings.ToLower(it.ID) != g {
			allCaseID = false
			break
		}
	}
	why := "Ids are expected, not names"
	if allCaseID {
		why = "Ids are case-sensitive"
	}
	extra := ""
	if len(hits) > 3 {
		extra = fmt.Sprintf(", +%d more", len(hits)-3)
	}
	return fmt.Sprintf(". %s: did you mean %s %s%s?", why, kind, strings.Join(shown, ", "), extra)
}

// CleanText strips C0/C1 control characters from layer text while preserving tabs, newlines, and bidi controls.
func CleanText(text string) string {
	return reControl.ReplaceAllString(text, "")
}

// CleanName strips control and bidi override characters, trims, caps at 120 runes, and applies fallback if empty.
func CleanName(name, fallback string) string {
	if fallback == "" {
		fallback = "Untitled"
	}
	s := reControl.ReplaceAllString(name, "")
	s = reBidiControl.ReplaceAllString(s, "")
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) > 120 {
		s = string(runes[:120])
	}
	if s == "" {
		return fallback
	}
	return s
}

// HoldsNoText reports whether a tag cannot hold text content (SVG or void HTML tags).
func HoldsNoText(tag string) bool {
	if _, ok := SVGTags[tag]; ok {
		return true
	}
	_, ok := VoidTags[tag]
	return ok
}

// EmptyPage creates an empty page layer. If id is empty, a new random ID is generated.
func EmptyPage(name, id string) types.Layer {
	if name == "" {
		name = "Page 1"
	}
	if id == "" {
		id = NewID()
	}
	return types.Layer{
		ID:       id,
		Name:     CleanName(name, "Page 1"),
		Tag:      "div",
		ParentID: nil,
		Children: []string{},
		Text:     "",
		Styles:   types.StyleMap{},
		Attrs:    types.StyleMap{},
	}
}

// EmptyProject creates a new empty Doc with one empty page.
func EmptyProject(id, name string) types.Doc {
	page := EmptyPage("Page 1", "")
	return types.Doc{
		Version:    1,
		ID:         id,
		Name:       CleanName(name, "Untitled"),
		Pages:      []string{page.ID},
		RootID:     page.ID,
		Nodes:      map[string]*types.Layer{page.ID: &page},
		RootCss:    EmptyRootCss(),
		Icons:      map[string]types.Icon{},
		Components: map[string]types.Component{},
		Comments:   []types.Comment{},
	}
}

func asString(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

func normalizeComments(rawComments any) []types.Comment {
	arr := asSlice(rawComments)
	if len(arr) == 0 {
		return []types.Comment{}
	}
	out := make([]types.Comment, 0, len(arr))
	nowISO := time.Now().UTC().Format(time.RFC3339Nano)
	for _, raw := range arr {
		c := asMap(raw)
		if c == nil {
			continue
		}
		cid, _ := asString(c["id"])
		if !IDRe.MatchString(cid) {
			cid = NewID()
		}
		nid, _ := asString(c["nodeId"])
		if !IDRe.MatchString(nid) {
			continue
		}
		messages := []types.CommentMessage{}
		for _, rawMsg := range asSlice(c["messages"]) {
			m := asMap(rawMsg)
			if m == nil {
				continue
			}
			txt, ok := asString(m["text"])
			if !ok || strings.TrimSpace(txt) == "" {
				continue
			}
			if len(txt) > 4000 {
				txt = txt[:4000]
			}
			mid, _ := asString(m["id"])
			if !IDRe.MatchString(mid) {
				mid = NewID()
			}
			author, _ := asString(m["author"])
			at, okAt := asString(m["at"])
			if !okAt {
				at = nowISO
			}
			msg := types.CommentMessage{
				ID:     mid,
				Author: CleanName(author, "you"),
				Text:   txt,
				At:     at,
			}
			if c, _ := asString(m["color"]); hexColorRe.MatchString(c) {
				msg.Color = c
			}
			if ls := asMap(m["linkedStep"]); ls != nil {
				hid, _ := asString(ls["historyId"])
				lbl, _ := asString(ls["label"])
				nids := []string{}
				for _, x := range asSlice(ls["nodeIds"]) {
					if s, ok := asString(x); ok {
						nids = append(nids, s)
						if len(nids) >= 40 {
							break
						}
					}
				}
				msg.LinkedStep = &types.LinkedStep{
					HistoryID: hid,
					Label:     CleanName(lbl, "Edit"),
					NodeIDs:   nids,
				}
			}
			messages = append(messages, msg)
		}
		status, _ := asString(c["status"])
		if _, ok := CommentStatuses[status]; !ok {
			status = "open"
		}
		agentsCanSee := true
		if v, ok := c["agentsCanSee"].(bool); ok {
			agentsCanSee = v
		}
		createdAt, okCreated := asString(c["createdAt"])
		if !okCreated {
			if len(messages) > 0 {
				createdAt = messages[0].At
			} else {
				createdAt = nowISO
			}
		}
		comment := types.Comment{
			ID:           cid,
			NodeID:       nid,
			Status:       status,
			AgentsCanSee: agentsCanSee,
			Messages:     messages,
			CreatedAt:    createdAt,
		}
		if pid, _ := asString(c["pageId"]); IDRe.MatchString(pid) {
			comment.PageID = pid
		}
		if ln, ok := asString(c["layerName"]); ok && strings.TrimSpace(ln) != "" {
			comment.LayerName = CleanName(ln, "Layer")
		}
		if ra, ok := asString(c["readAt"]); ok {
			comment.ReadAt = ra
		}
		if resA, ok := asString(c["resolvedAt"]); ok {
			comment.ResolvedAt = resA
		}
		out = append(out, comment)
	}
	return out
}

// NormalizeOptions configures NormalizeProject.
type NormalizeOptions struct {
	ID       string
	Name     string
	Warnings *[]string
	RawJSON  []byte
}

// NormalizeProject normalizes a raw JSON project document (from disk or import) into a consistent Doc.
func NormalizeProject(raw map[string]any, opts NormalizeOptions) (types.Doc, error) {
	if raw == nil {
		return types.Doc{}, NewHttpError(400, "Project must have a nodes object")
	}
	rawNodes := asMap(raw["nodes"])
	if rawNodes == nil {
		return types.Doc{}, NewHttpError(400, "Project must have a nodes object")
	}

	rawRootID, _ := asString(raw["rootId"])
	if rawRootID == "" {
		rawRootID = "root"
	}
	var candidatePages []string
	if arr := asSlice(raw["pages"]); len(arr) > 0 {
		for _, item := range arr {
			if s, ok := asString(item); ok && rawNodes[s] != nil {
				candidatePages = append(candidatePages, s)
			}
		}
	} else if rawNodes[rawRootID] != nil {
		candidatePages = []string{rawRootID}
	}
	if len(candidatePages) == 0 {
		return types.Doc{}, NewHttpError(400, "Project has no pages")
	}

	nodes := map[string]*types.Layer{}
	seen := map[string]struct{}{}
	warnings := opts.Warnings

	var walk func(nid string, parentID *string) *types.Layer
	var walkErr error
	walk = func(nid string, parentID *string) *types.Layer {
		if walkErr != nil {
			return nil
		}
		n := asMap(rawNodes[nid])
		if n == nil {
			return nil
		}
		if _, ok := seen[nid]; ok || !IDRe.MatchString(nid) {
			return nil
		}
		seen[nid] = struct{}{}

		rawName, _ := asString(n["name"])
		label := CleanName(rawName, nid)
		rawTag, _ := asString(n["tag"])
		tag, err := CleanTag(rawTag)
		if err != nil {
			if warnings == nil {
				walkErr = err
				return nil
			}
			*warnings = append(*warnings, fmt.Sprintf("%s: %s; using div", label, err.Error()))
			tag = "div"
		}

		rawStyles := asMap(n["styles"])
		inStyleOrder, _ := n["__styleOrder"].([]string)
		var styles types.StyleMap
		var styleOrder []string
		if warnings != nil {
			styles, styleOrder = LenientMergeOrdered(MergeStyles, rawStyles, inStyleOrder, warnings, label)
		} else {
			styles, styleOrder, err = MergeStylesOrdered(nil, nil, rawStyles, inStyleOrder)
			if err != nil {
				walkErr = err
				return nil
			}
		}

		rawAttrs := asMap(n["attrs"])
		inAttrOrder, _ := n["__attrOrder"].([]string)
		var attrs types.StyleMap
		var attrOrder []string
		if warnings != nil {
			attrs, attrOrder = LenientMergeOrdered(func(b types.StyleMap, p map[string]any) (types.StyleMap, error) {
				return MergeAttrs(b, p, tag)
			}, rawAttrs, inAttrOrder, warnings, label)
		} else {
			attrs, attrOrder, err = MergeAttrsOrdered(nil, nil, rawAttrs, inAttrOrder, tag)
			if err != nil {
				walkErr = err
				return nil
			}
		}

		var textStr string
		if n["text"] != nil {
			textStr = fmt.Sprint(n["text"])
		}

		layer := &types.Layer{
			ID:         nid,
			Name:       label,
			Tag:        tag,
			ParentID:   parentID,
			Children:   []string{},
			Text:       textStr,
			Styles:     styles,
			StyleOrder: styleOrder,
			Attrs:      attrs,
			AttrOrder:  attrOrder,
		}
		nodes[nid] = layer

		if rawClasses, exists := n["classes"]; exists && rawClasses != nil {
			var classes []string
			if warnings == nil {
				classes, err = CleanClassList(rawClasses)
				if err != nil {
					walkErr = err
					return nil
				}
			} else {
				var items []string
				if sArr := asSlice(rawClasses); sArr != nil {
					for _, x := range sArr {
						items = append(items, fmt.Sprint(x))
					}
				} else {
					items = reWhitespace.Split(fmt.Sprint(rawClasses), -1)
				}
				for _, c := range items {
					next, err := CleanClassList(append(slices.Clone(classes), c))
					if err != nil {
						*warnings = append(*warnings, fmt.Sprintf("%s: %s", label, err.Error()))
					} else {
						classes = next
					}
				}
			}
			if len(classes) > 0 {
				layer.Classes = classes
			}
		}

		if cid, ok := asString(n["componentId"]); ok && ComponentNameRe.MatchString(cid) {
			layer.ComponentID = cid
		}
		if crid, ok := asString(n["componentRootId"]); ok && IDRe.MatchString(crid) {
			layer.ComponentRootID = crid
		}
		if ckey, ok := asString(n["componentKey"]); ok && SlotNameRe.MatchString(ckey) {
			layer.ComponentKey = ckey
		}
		if slot, ok := asString(n["slot"]); ok && SlotNameRe.MatchString(slot) {
			layer.Slot = slot
		}
		if lgid, ok := asString(n["linkedGroupId"]); ok && IDRe.MatchString(lgid) {
			layer.LinkedGroupID = lgid
		}
		if pwRaw := asSlice(n["previewWidths"]); pwRaw != nil {
			var pw []int
			for _, w := range pwRaw {
				if f, ok := toFloat64(w); ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 && f <= 100_000 {
					pw = append(pw, int(f))
				}
			}
			if len(pw) > 0 {
				layer.PreviewWidths = pw
			}
		}
		if ov := normalizeOverrides(n["componentOverrides"]); ov != nil {
			layer.ComponentOverrides = ov
		}

		for _, rawChild := range asSlice(n["children"]) {
			cid, ok := asString(rawChild)
			if !ok {
				continue
			}
			if walk(cid, &nid) != nil {
				layer.Children = append(layer.Children, cid)
			} else if walkErr != nil {
				return nil
			} else if layer.LinkedGroupID != "" && parentID != nil && slices.Contains(candidatePages, *parentID) {
				childNode := nodes[cid]
				if childNode != nil && childNode.LinkedGroupID == layer.LinkedGroupID && childNode.ParentID != nil {
					if origParent := nodes[*childNode.ParentID]; origParent != nil && origParent.LinkedGroupID == layer.LinkedGroupID && !slices.Contains(layer.Children, cid) {
						layer.Children = append(layer.Children, cid)
					}
				}
			}
		}
		return layer
	}

	pages := []string{}
	for _, p := range candidatePages {
		if walk(p, nil) != nil {
			pages = append(pages, p)
		}
		if walkErr != nil {
			return types.Doc{}, walkErr
		}
	}

	rootID := rawRootID
	if !slices.Contains(pages, rootID) && len(pages) > 0 {
		rootID = pages[0]
	}

	version := 1
	if vf, ok := toFloat64(raw["version"]); ok && vf != 0 {
		version = int(vf)
	}
	docID := opts.ID
	if docID == "" {
		docID, _ = asString(raw["id"])
	}
	docName := opts.Name
	if docName == "" {
		docName, _ = asString(raw["name"])
	}

	rc, err := normalizeRootCss(raw["rootCss"], warnings)
	if err != nil {
		return types.Doc{}, err
	}
	icons, err := NormalizeIcons(raw["icons"], warnings)
	if err != nil {
		return types.Doc{}, err
	}
	comps, err := normalizeComponents(raw["components"], warnings)
	if err != nil {
		return types.Doc{}, err
	}

	doc := types.Doc{
		Version:    version,
		ID:         docID,
		Name:       CleanName(docName, "Untitled"),
		Pages:      pages,
		RootID:     rootID,
		Nodes:      nodes,
		RootCss:    rc,
		Icons:      icons,
		Components: comps,
		Comments:   normalizeComments(raw["comments"]),
	}
	if len(opts.RawJSON) > 0 {
		applyRawJSONOrder(&doc, opts.RawJSON)
	}
	return doc, nil
}

func applyRawIconNodeOrder(n *types.IconNode, raw types.IconNode) {
	if n == nil {
		return
	}
	n.StyleOrder = types.MergeKeyOrder(raw.StyleOrder, nil, n.Styles)
	n.AttrOrder = types.MergeKeyOrder(raw.AttrOrder, nil, n.Attrs)
	for i := range n.Children {
		if i < len(raw.Children) && n.Children[i].Tag == raw.Children[i].Tag {
			applyRawIconNodeOrder(&n.Children[i], raw.Children[i])
		}
	}
}

func applyRawComponentTreeOrder(t *types.ComponentTree, raw types.ComponentTree) {
	if t == nil {
		return
	}
	t.StyleOrder = types.MergeKeyOrder(raw.StyleOrder, nil, t.Styles)
	t.AttrOrder = types.MergeKeyOrder(raw.AttrOrder, nil, t.Attrs)
	for i := range t.Children {
		for j := range raw.Children {
			if t.Children[i].Key == raw.Children[j].Key || (i == j && t.Children[i].Tag == raw.Children[j].Tag) {
				applyRawComponentTreeOrder(&t.Children[i], raw.Children[j])
				break
			}
		}
	}
}

func applyRawJSONOrder(doc *types.Doc, rawJSON []byte) {
	var rawDoc types.Doc
	if err := json.Unmarshal(rawJSON, &rawDoc); err != nil {
		return
	}
	for id, layer := range doc.Nodes {
		if rawLayer, ok := rawDoc.Nodes[id]; ok && rawLayer != nil {
			layer.StyleOrder = types.MergeKeyOrder(rawLayer.StyleOrder, nil, layer.Styles)
			layer.AttrOrder = types.MergeKeyOrder(rawLayer.AttrOrder, nil, layer.Attrs)
		}
	}
	doc.RootCss.VarOrder = types.MergeKeyOrder(rawDoc.RootCss.VarOrder, nil, doc.RootCss.Vars)
	for i := range doc.RootCss.Rules {
		r := &doc.RootCss.Rules[i]
		for _, rr := range rawDoc.RootCss.Rules {
			if rr.Selector == r.Selector && rr.Media == r.Media {
				r.StyleOrder = types.MergeKeyOrder(rr.StyleOrder, nil, r.Styles)
				break
			}
		}
	}
	for k, ic := range doc.Icons {
		if rawIc, ok := rawDoc.Icons[k]; ok {
			ic.StyleOrder = types.MergeKeyOrder(rawIc.StyleOrder, nil, ic.Styles)
			ic.AttrOrder = types.MergeKeyOrder(rawIc.AttrOrder, nil, ic.Attrs)
			for i := range ic.Children {
				if i < len(rawIc.Children) {
					applyRawIconNodeOrder(&ic.Children[i], rawIc.Children[i])
				}
			}
			doc.Icons[k] = ic
		}
	}
	for k, comp := range doc.Components {
		if rawComp, ok := rawDoc.Components[k]; ok {
			applyRawComponentTreeOrder(&comp.Tree, rawComp.Tree)
			doc.Components[k] = comp
		}
	}
}

// SanitizeSvgSpecNode validates and recursively sanitizes an SVG element tree for an icon.
func SanitizeSvgSpecNode(spec map[string]any, label string) (types.IconNode, error) {
	if spec == nil {
		return types.IconNode{}, NewHttpError(400, fmt.Sprintf("%s: icon markup can only contain SVG elements (got <>)", label))
	}
	tagRaw, _ := asString(spec["tag"])
	tag := strings.ToLower(tagRaw)
	if _, ok := SVGTags[tag]; !ok {
		return types.IconNode{}, NewHttpError(400, fmt.Sprintf("%s: icon markup can only contain SVG elements (got <%s>)", label, tag))
	}
	inAttrOrder, _ := spec["__attrOrder"].([]string)
	attrs, attrOrder, err := MergeAttrsOrdered(nil, nil, asMap(spec["attrs"]), inAttrOrder, tag)
	if err != nil {
		return types.IconNode{}, err
	}
	inOrder, _ := spec["__styleOrder"].([]string)
	styles, styleOrder, err := MergeStylesOrdered(nil, nil, asMap(spec["styles"]), inOrder)
	if err != nil {
		return types.IconNode{}, err
	}
	rawChildren := asSlice(spec["children"])
	children := make([]types.IconNode, 0, len(rawChildren))
	for _, rc := range rawChildren {
		child, err := SanitizeSvgSpecNode(asMap(rc), label)
		if err != nil {
			return types.IconNode{}, err
		}
		children = append(children, child)
	}
	node := types.IconNode{
		Tag:      tag,
		Children: children,
	}
	if len(attrs) > 0 {
		node.Attrs = attrs
		node.AttrOrder = attrOrder
	}
	if len(styles) > 0 {
		node.Styles = styles
		node.StyleOrder = styleOrder
	}
	return node, nil
}

// NormalizeIcons validates a raw icon map, dropping/reporting invalid entries when warnings != nil.
func NormalizeIcons(rawIcons any, warnings *[]string) (map[string]types.Icon, error) {
	m := asMap(rawIcons)
	if m == nil {
		return map[string]types.Icon{}, nil
	}
	out := map[string]types.Icon{}
	for _, k := range sortedMapKeys(m) {
		asset := asMap(m[k])
		if asset == nil {
			continue
		}
		name, _ := asString(asset["name"])
		if name == "" {
			name = k
		}
		name = strings.TrimSpace(name)
		if !IconNameRe.MatchString(name) {
			err := NewHttpError(400, fmt.Sprintf(`Invalid icon name "%s"`, name))
			if warnings == nil {
				return nil, err
			}
			*warnings = append(*warnings, fmt.Sprintf(`Icon "%s": %s`, k, err.Error()))
			continue
		}
		spec := map[string]any{
			"tag":      "svg",
			"attrs":    asset["attrs"],
			"styles":   asset["styles"],
			"children": asset["children"],
		}
		cleanRoot, err := SanitizeSvgSpecNode(spec, fmt.Sprintf(`Icon "%s"`, name))
		if err != nil {
			if warnings == nil {
				return nil, err
			}
			*warnings = append(*warnings, fmt.Sprintf(`Icon "%s": %s`, k, err.Error()))
			continue
		}
		attrs := cleanRoot.Attrs
		if attrs == nil {
			attrs = types.StyleMap{}
		}
		icon := types.Icon{
			Name:      name,
			ViewBox:   attrs["viewBox"],
			Attrs:     attrs,
			AttrOrder: cleanRoot.AttrOrder,
			Children:  cleanRoot.Children,
		}
		if len(cleanRoot.Styles) > 0 {
			icon.Styles = cleanRoot.Styles
			icon.StyleOrder = cleanRoot.StyleOrder
		}
		out[name] = icon
	}
	return out, nil
}

func normalizeRootCss(raw any, warnings *[]string) (types.RootCss, error) {
	m := asMap(raw)
	if m == nil {
		return EmptyRootCss(), nil
	}
	type rawRule struct {
		selector string
		media    string
		styles   map[string]any
	}
	var rules []rawRule
	for _, item := range asSlice(m["rules"]) {
		rm := asMap(item)
		if rm == nil {
			continue
		}
		sel, _ := asString(rm["selector"])
		med, _ := asString(rm["media"])
		rules = append(rules, rawRule{selector: sel, media: med, styles: asMap(rm["styles"])})
	}
	if legacyClasses := asMap(m["classes"]); legacyClasses != nil {
		for _, name := range sortedMapKeys(legacyClasses) {
			rules = append(rules, rawRule{selector: "." + name, styles: asMap(legacyClasses[name])})
		}
	}

	out := EmptyRootCss()
	report := func(where string, err error) error {
		if warnings == nil {
			return err
		}
		*warnings = append(*warnings, fmt.Sprintf("Root CSS %s: %s", where, err.Error()))
		return nil
	}
	if rawVars := asMap(m["vars"]); rawVars != nil {
		for _, k := range sortedMapKeys(rawVars) {
			cv, err := cleanVarValue(k, rawVars[k])
			if err != nil {
				if rErr := report(k, err); rErr != nil {
					return types.RootCss{}, rErr
				}
				continue
			}
			out.Vars[k] = cv
		}
	}
	for _, r := range rules {
		rule, err := cleanRuleOrdered(r.selector, r.media, r.styles, nil)
		if err != nil {
			where := r.selector
			if where == "" {
				where = "rule"
			}
			if len(where) > 60 {
				where = where[:60]
			}
			if rErr := report(where, err); rErr != nil {
				return types.RootCss{}, rErr
			}
			continue
		}
		if len(rule.Styles) > 0 {
			out.Rules = append(out.Rules, rule)
		}
	}
	return out, nil
}

func normalizeOverrides(raw any) *types.ComponentOverrides {
	m := asMap(raw)
	if m == nil {
		return nil
	}
	out := &types.ComponentOverrides{}
	hasAny := false
	if b, _ := m["text"].(bool); b {
		out.Text = true
		hasAny = true
	}
	if b, _ := m["tag"].(bool); b {
		out.Tag = true
		hasAny = true
	}
	if b, _ := m["name"].(bool); b {
		out.Name = true
		hasAny = true
	}
	if b, _ := m["classes"].(bool); b {
		out.Classes = true
		hasAny = true
	}
	if sArr := asSlice(m["styles"]); sArr != nil {
		seen := map[string]struct{}{}
		for _, x := range sArr {
			if k, ok := asString(x); ok && reCamelKey.MatchString(k) {
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					out.Styles = append(out.Styles, k)
				}
			}
		}
		if len(out.Styles) > 0 {
			hasAny = true
		}
	}
	if aArr := asSlice(m["attrs"]); aArr != nil {
		seen := map[string]struct{}{}
		for _, x := range aArr {
			if k, ok := asString(x); ok && reAttrOverrideKey.MatchString(k) {
				if _, dup := seen[k]; !dup {
					seen[k] = struct{}{}
					out.Attrs = append(out.Attrs, k)
				}
			}
		}
		if len(out.Attrs) > 0 {
			hasAny = true
		}
	}
	if !hasAny {
		return nil
	}
	return out
}

// ComponentTreeOpts carries state across recursive NormalizeComponentTree calls.
type ComponentTreeOpts struct {
	Warnings *[]string
	Depth    int
	UsedKeys map[string]struct{}
	Counter  int
}

// NormalizeComponentTree normalizes a raw component template tree.
func NormalizeComponentTree(raw map[string]any, opts *ComponentTreeOpts) (types.ComponentTree, error) {
	if opts == nil {
		opts = &ComponentTreeOpts{}
	}
	if opts.UsedKeys == nil {
		opts.UsedKeys = map[string]struct{}{}
	}
	if raw == nil || opts.Depth > 50 {
		return types.ComponentTree{}, NewHttpError(400, "Invalid component tree node")
	}

	rawTag, _ := asString(raw["tag"])
	fallbackName := rawTag
	if fallbackName == "" {
		fallbackName = "Frame"
	}
	rawName, _ := asString(raw["name"])
	label := CleanName(rawName, fallbackName)
	tag, err := CleanTag(rawTag)
	if err != nil {
		if opts.Warnings == nil {
			return types.ComponentTree{}, err
		}
		*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("%s: %s; using div", label, err.Error()))
		tag = "div"
	}

	key, _ := asString(raw["key"])
	if !SlotNameRe.MatchString(key) {
		key = ""
	}
	if _, used := opts.UsedKeys[key]; key == "" || used {
		for {
			opts.Counter++
			key = fmt.Sprintf("k%d", opts.Counter)
			if _, used := opts.UsedKeys[key]; !used {
				break
			}
		}
	}
	opts.UsedKeys[key] = struct{}{}

	slot, _ := asString(raw["slot"])
	if !SlotNameRe.MatchString(slot) {
		slot = ""
	}
	noText := HoldsNoText(tag)
	rawStyles := asMap(raw["styles"])
	inOrder, _ := raw["__styleOrder"].([]string)
	var styles types.StyleMap
	var styleOrder []string
	if opts.Warnings != nil {
		styles, styleOrder = LenientMergeOrdered(MergeStyles, rawStyles, inOrder, opts.Warnings, label)
	} else {
		styles, styleOrder, err = MergeStylesOrdered(nil, nil, rawStyles, inOrder)
		if err != nil {
			return types.ComponentTree{}, err
		}
	}
	rawAttrs := asMap(raw["attrs"])
	inAttrOrder, _ := raw["__attrOrder"].([]string)
	var attrs types.StyleMap
	var attrOrder []string
	if opts.Warnings != nil {
		attrs, attrOrder = LenientMergeOrdered(func(b types.StyleMap, p map[string]any) (types.StyleMap, error) {
			return MergeAttrs(b, p, tag)
		}, rawAttrs, inAttrOrder, opts.Warnings, label)
	} else {
		attrs, attrOrder, err = MergeAttrsOrdered(nil, nil, rawAttrs, inAttrOrder, tag)
		if err != nil {
			return types.ComponentTree{}, err
		}
	}

	var classes []string
	if rawClasses, exists := raw["classes"]; exists && rawClasses != nil {
		if opts.Warnings == nil {
			classes, err = CleanClassList(rawClasses)
			if err != nil {
				return types.ComponentTree{}, err
			}
		} else {
			var items []string
			if sArr := asSlice(rawClasses); sArr != nil {
				for _, x := range sArr {
					items = append(items, fmt.Sprint(x))
				}
			} else {
				items = reWhitespace.Split(fmt.Sprint(rawClasses), -1)
			}
			for _, c := range items {
				next, err := CleanClassList(append(slices.Clone(classes), c))
				if err != nil {
					*opts.Warnings = append(*opts.Warnings, fmt.Sprintf("%s: %s", label, err.Error()))
				} else {
					classes = next
				}
			}
		}
	}

	children := []types.ComponentTree{}
	if _, isVoid := VoidTags[tag]; !isVoid {
		for _, child := range asSlice(raw["children"]) {
			cm := asMap(child)
			if cm == nil {
				continue
			}
			childOpts := &ComponentTreeOpts{
				Warnings: opts.Warnings,
				Depth:    opts.Depth + 1,
				UsedKeys: opts.UsedKeys,
				Counter:  opts.Counter,
			}
			normChild, err := NormalizeComponentTree(cm, childOpts)
			opts.Counter = childOpts.Counter
			if err != nil {
				return types.ComponentTree{}, err
			}
			children = append(children, normChild)
		}
	}

	text := ""
	if !noText && raw["text"] != nil {
		text = fmt.Sprint(raw["text"])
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
	}, nil
}

func normalizeComponents(raw any, warnings *[]string) (map[string]types.Component, error) {
	m := asMap(raw)
	if m == nil {
		return map[string]types.Component{}, nil
	}
	out := map[string]types.Component{}
	for _, compID := range sortedMapKeys(m) {
		if !ComponentNameRe.MatchString(compID) {
			continue
		}
		def := asMap(m[compID])
		if def == nil {
			continue
		}
		rawTree := asMap(def["tree"])
		if rawTree == nil {
			continue
		}
		tree, err := NormalizeComponentTree(rawTree, &ComponentTreeOpts{Warnings: warnings})
		if err != nil {
			if warnings == nil {
				return nil, err
			}
			*warnings = append(*warnings, fmt.Sprintf(`Component "%s": %s`, compID, err.Error()))
			continue
		}
		defName, _ := asString(def["name"])
		out[compID] = types.Component{
			ID:   compID,
			Name: CleanName(defName, compID),
			Tree: tree,
		}
	}
	return out, nil
}
