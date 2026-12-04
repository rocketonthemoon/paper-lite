// Package rootcss parses, validates, canonicalizes, and serializes weft's
// project-wide Root CSS stylesheet, matching ui/src/lib/root-css.ts.
package rootcss

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/rocketonthemoon/weft/internal/types"
)

const (
	MaxDepth     = 8
	CanvasPrefix = "wc-"
)

var (
	VarNameRe   = regexp.MustCompile(`^--[a-zA-Z][A-Za-z0-9_-]{0,127}$`)
	ClassNameRe = regexp.MustCompile(`^[a-zA-Z][A-Za-z0-9_-]{0,127}$`)

	tags = map[string]struct{}{
		"div": {}, "section": {}, "header": {}, "footer": {}, "nav": {}, "main": {}, "article": {}, "aside": {},
		"h1": {}, "h2": {}, "h3": {}, "h4": {}, "h5": {}, "h6": {}, "p": {}, "span": {}, "strong": {}, "em": {}, "small": {}, "label": {},
		"a": {}, "button": {}, "img": {}, "ul": {}, "ol": {}, "li": {}, "figure": {}, "figcaption": {}, "hr": {}, "br": {},
		"svg": {}, "g": {}, "path": {}, "circle": {}, "rect": {}, "ellipse": {}, "line": {}, "polyline": {}, "polygon": {},
	}

	pseudoClassOrder = []string{
		"hover", "focus", "focus-visible", "focus-within", "active", "visited", "link", "target", "disabled", "enabled",
		"checked", "empty", "first-child", "last-child", "only-child", "first-of-type", "last-of-type", "only-of-type",
	}
	pseudoClasses = toSet(pseudoClassOrder)

	pseudoFuncs = map[string]string{
		"nth-child":        "nth",
		"nth-last-child":   "nth",
		"nth-of-type":      "nth",
		"nth-last-of-type": "nth",
		"not":              "list",
		"is":               "list",
		"where":            "list",
		"has":              "relative",
	}

	pseudoElementOrder = []string{"before", "after", "placeholder", "selection", "marker", "first-letter", "first-line"}
	pseudoElements     = toSet(pseudoElementOrder)

	reLeadingCombinator = regexp.MustCompile(`^\s*([>+~])\s*`)
	reCombinatorOrSpace = regexp.MustCompile(`^\s*([>+~])\s*|^\s+`)
	reTagOrStar         = regexp.MustCompile(`^(?:\*|[a-zA-Z][a-zA-Z0-9]*)`)
	reClassToken        = regexp.MustCompile(`^\.(-?[a-zA-Z_][A-Za-z0-9_-]*)`)
	rePseudoElem        = regexp.MustCompile(`^::([a-zA-Z-]+)`)
	rePseudoClass       = regexp.MustCompile(`^:([a-zA-Z-]+)`)
	reNthArg            = regexp.MustCompile(`^(odd|even|[+-]?\d*n( ?[+-] ?\d+)?|[+-]?\d+)$`)
	reMediaChars        = regexp.MustCompile(`^[A-Za-z0-9_\s:().,<>=/-]+$`)
	reOpenParenSpace    = regexp.MustCompile(`\(\s+`)
	reCloseParenSpace   = regexp.MustCompile(`\s+\)`)
	reColonSpace        = regexp.MustCompile(`\s*:\s*`)
	reWhitespace        = regexp.MustCompile(`\s+`)
	reBlockComment      = regexp.MustCompile(`/\*[\s\S]*?\*/`)
	rePropName          = regexp.MustCompile(`^(--[a-zA-Z][A-Za-z0-9_-]*|-?[a-zA-Z][a-zA-Z-]*)$`)
	reMediaAtPrefix     = regexp.MustCompile(`(?is)^@media\b([\s\S]*)$`)
	reMediaSplit        = regexp.MustCompile(`[\s(]`)
	reAtSplit           = regexp.MustCompile(`[\s(;]`)
	reClassInSel        = regexp.MustCompile(`\.([a-zA-Z][A-Za-z0-9_-]*)`)
	reBaseSelector      = regexp.MustCompile(`^\.[a-zA-Z][A-Za-z0-9_-]*$`)
	reAnchorPrefix      = regexp.MustCompile(`^\.[a-zA-Z][A-Za-z0-9_-]*`)
	reWidthMax          = regexp.MustCompile(`(?i)^\(max-width:\s*([0-9.]+)(px)?\)$`)
	reWidthMin          = regexp.MustCompile(`(?i)^\(min-width:\s*([0-9.]+)(px)?\)$`)
	reParens            = regexp.MustCompile(`\([^()]*\)`)
	reWidthPrefix       = regexp.MustCompile(`(?i)^\s*(only\s+)?(screen|all)\s+and\s+`)
	reAndOr             = regexp.MustCompile(`(?i)\b(and|or)\b`)
	reWidthFeature      = regexp.MustCompile(`(?i)\b(min-|max-)?width\b`)
	reVendorCamel       = regexp.MustCompile(`^-(webkit|moz|ms)-`)
	reDashLetter        = regexp.MustCompile(`-([a-z])`)
)

func toSet(items []string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, item := range items {
		m[item] = struct{}{}
	}
	return m
}

// ValidationError is a status-400 error matching the JS error with `.status = 400`.
type ValidationError struct {
	Status  int
	Message string
}

func (e *ValidationError) Error() string { return e.Message }

// HTTPStatus returns the HTTP status code associated with this error.
func (e *ValidationError) HTTPStatus() int { return e.Status }

func fail(msg string) error {
	return &ValidationError{Status: 400, Message: msg}
}

// Camel converts a CSS property name (e.g. "background-color", "-webkit-line-clamp") to camelCase,
// leaving custom properties ("--foo") unchanged.
func Camel(k string) string {
	if strings.HasPrefix(k, "--") {
		return k
	}
	s := strings.ToLower(strings.TrimSpace(k))
	s = reVendorCamel.ReplaceAllStringFunc(s, func(m string) string {
		p := strings.TrimSuffix(strings.TrimPrefix(m, "-"), "-")
		if p == "ms" {
			return "ms-"
		}
		return strings.ToUpper(p[:1]) + p[1:] + "-"
	})
	s = reDashLetter.ReplaceAllStringFunc(s, func(m string) string {
		return strings.ToUpper(m[1:])
	})
	return s
}

// Kebab converts a camelCase CSS property name back to kebab-case,
// leaving custom properties ("--foo") unchanged.
func Kebab(k string) string {
	if strings.HasPrefix(k, "--") {
		return k
	}
	s := k
	for _, p := range []string{"Webkit", "Moz", "ms"} {
		if strings.HasPrefix(s, p) && len(s) > len(p) && s[len(p)] >= 'A' && s[len(p)] <= 'Z' {
			s = "-" + strings.ToLower(p) + s[len(p):]
			break
		}
	}
	var b strings.Builder
	b.Grow(len(s) + 4)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			b.WriteByte('-')
			b.WriteByte(c + ('a' - 'A'))
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// SplitTop splits s on sep only when outside parentheses.
func SplitTop(s string, sep byte) []string {
	var out []string
	depth := 0
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
		case sep:
			if depth == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

func closeParen(s string, open int) (int, error) {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	prefix := s
	if len(prefix) > 60 {
		prefix = prefix[:60]
	}
	return 0, fail(fmt.Sprintf(`Unclosed "(" in selector "%s"`, prefix))
}

func checkComplex(raw string, relative bool) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fail("Empty selector")
	}
	i := 0
	var out strings.Builder
	empty := true
	pseudoElement := false

	if relative {
		if m := reLeadingCombinator.FindStringSubmatch(s[i:]); m != nil {
			i += len(m[0])
			out.WriteString(m[1])
			out.WriteByte(' ')
		}
	}

	for i < len(s) {
		if m := reCombinatorOrSpace.FindStringSubmatch(s[i:]); m != nil {
			i += len(m[0])
			if empty || i >= len(s) {
				return "", fail(fmt.Sprintf(`Selector "%s" has a dangling combinator`, s))
			}
			if pseudoElement {
				return "", fail(fmt.Sprintf(`Nothing can follow a pseudo-element in "%s"`, s))
			}
			if m[1] != "" {
				out.WriteByte(' ')
				out.WriteString(m[1])
				out.WriteByte(' ')
			} else {
				out.WriteByte(' ')
			}
			empty = true
			pseudoElement = false
			continue
		}
		if pseudoElement {
			return "", fail(fmt.Sprintf(`Nothing can follow a pseudo-element in "%s"`, s))
		}
		if empty {
			if m := reTagOrStar.FindString(s[i:]); m != "" {
				i += len(m)
				tag := "*"
				if m != "*" {
					tag = strings.ToLower(m)
					if _, ok := tags[tag]; !ok {
						return "", fail(fmt.Sprintf(`<%s> isn't a canvas tag, so "%s" can never match`, tag, s))
					}
				}
				out.WriteString(tag)
				empty = false
				continue
			}
		}
		if m := reClassToken.FindStringSubmatch(s[i:]); m != nil {
			i += len(m[0])
			if !ClassNameRe.MatchString(m[1]) {
				return "", fail(fmt.Sprintf(`Class names start with a letter and use letters, digits, - or _: ".%s"`, m[1]))
			}
			out.WriteByte('.')
			out.WriteString(m[1])
		} else if m := rePseudoElem.FindStringSubmatch(s[i:]); m != nil {
			i += len(m[0])
			name := strings.ToLower(m[1])
			if _, ok := pseudoElements[name]; !ok {
				listed := make([]string, len(pseudoElementOrder))
				for idx, p := range pseudoElementOrder {
					listed[idx] = "::" + p
				}
				return "", fail(fmt.Sprintf(`::%s isn't supported (use %s)`, name, strings.Join(listed, ", ")))
			}
			out.WriteString("::")
			out.WriteString(name)
			pseudoElement = true
		} else if m := rePseudoClass.FindStringSubmatch(s[i:]); m != nil {
			i += len(m[0])
			name := strings.ToLower(m[1])
			if i < len(s) && s[i] == '(' {
				end, err := closeParen(s, i)
				if err != nil {
					return "", err
				}
				inner := s[i+1 : end]
				i = end + 1
				kind, ok := pseudoFuncs[name]
				if !ok {
					return "", fail(fmt.Sprintf(":%s() isn't supported", name))
				}
				var norm string
				if kind == "nth" {
					norm = reWhitespace.ReplaceAllString(strings.ToLower(strings.TrimSpace(inner)), " ")
					if !reNthArg.MatchString(norm) {
						return "", fail(fmt.Sprintf(`Bad :%s() argument "%s"`, name, strings.TrimSpace(inner)))
					}
				} else {
					parts := SplitTop(inner, ',')
					normParts := make([]string, len(parts))
					for idx, p := range parts {
						cp, err := checkComplex(p, kind == "relative")
						if err != nil {
							return "", err
						}
						normParts[idx] = cp
					}
					norm = strings.Join(normParts, ", ")
				}
				out.WriteByte(':')
				out.WriteString(name)
				out.WriteByte('(')
				out.WriteString(norm)
				out.WriteByte(')')
			} else {
				if name == "root" {
					return "", fail(":root only holds variables: write :root { --name: value; } on its own")
				}
				if _, ok := pseudoClasses[name]; !ok {
					listed := make([]string, 6)
					for idx := 0; idx < 6; idx++ {
						listed[idx] = ":" + pseudoClassOrder[idx]
					}
					return "", fail(fmt.Sprintf(`:%s isn't supported (states: %s…)`, name, strings.Join(listed, ", ")))
				}
				out.WriteByte(':')
				out.WriteString(name)
			}
		} else if s[i] == '&' {
			return "", fail("& only works inside a rule")
		} else {
			frag := s[i:]
			if len(frag) > 24 {
				frag = frag[:24]
			}
			return "", fail(fmt.Sprintf(`Unsupported selector syntax near "%s" (ids and attribute selectors aren't supported; use classes)`, frag))
		}
		empty = false
	}
	if empty {
		return "", fail(fmt.Sprintf(`Selector "%s" ends with a combinator`, s))
	}
	return out.String(), nil
}

// CheckSelector validates and canonicalizes a selector list.
func CheckSelector(sel string) (string, error) {
	parts := SplitTop(sel, ',')
	out := make([]string, len(parts))
	for i, p := range parts {
		cp, err := checkComplex(p, false)
		if err != nil {
			return "", err
		}
		out[i] = cp
	}
	return strings.Join(out, ", "), nil
}

// CheckMedia validates and normalizes a @media query condition.
func CheckMedia(raw string) (string, error) {
	q := strings.TrimSpace(raw)
	q = reWhitespace.ReplaceAllString(q, " ")
	q = reOpenParenSpace.ReplaceAllString(q, "(")
	q = reCloseParenSpace.ReplaceAllString(q, ")")
	q = reColonSpace.ReplaceAllString(q, ": ")
	if q == "" {
		return "", fail("@media needs a query, e.g. @media (max-width: 640px)")
	}
	if !reMediaChars.MatchString(q) || strings.Contains(q, "</") {
		frag := q
		if len(frag) > 40 {
			frag = frag[:40]
		}
		return "", fail(fmt.Sprintf("Unsupported characters in @media %s", frag))
	}
	depth := 0
	for i := 0; i < len(q); i++ {
		switch q[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth < 0 {
				goto unbalanced
			}
		}
	}
unbalanced:
	if depth != 0 {
		frag := q
		if len(frag) > 40 {
			frag = frag[:40]
		}
		return "", fail(fmt.Sprintf("Unbalanced parentheses in @media %s", frag))
	}
	return q, nil
}

func combineMedia(outer, inner string) (string, error) {
	if outer == "" {
		return inner, nil
	}
	if len(SplitTop(outer, ',')) > 1 || len(SplitTop(inner, ',')) > 1 {
		return "", fail("Nested @media can't use comma lists; write the combined query instead")
	}
	return outer + " and " + inner, nil
}

func resolveSelectors(prelude string, parents []string) ([]string, error) {
	parts := SplitTop(prelude, ',')
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	if parents == nil {
		out := make([]string, len(parts))
		for i, p := range parts {
			cp, err := checkComplex(p, false)
			if err != nil {
				return nil, err
			}
			out[i] = cp
		}
		return out, nil
	}
	var out []string
	for _, p := range parts {
		if p == "" {
			return nil, fail("Empty selector")
		}
		for _, parent := range parents {
			var combined string
			if strings.Contains(p, "&") {
				combined = strings.ReplaceAll(p, "&", parent)
			} else {
				combined = parent + " " + p
			}
			cp, err := checkComplex(combined, false)
			if err != nil {
				return nil, err
			}
			out = append(out, cp)
		}
	}
	return out, nil
}

func matchBrace(text string, open int) (int, error) {
	depth := 0
	for i := open; i < len(text); i++ {
		switch text[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i, nil
			}
		}
	}
	start := open - 40
	if start < 0 {
		start = 0
	}
	return 0, fail(fmt.Sprintf(`Missing "}" after "%s"`, strings.TrimSpace(text[start:open])))
}

type declPair struct {
	key string
	val string
}

func isSpaceOrSemi(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v' || b == ';'
}

func parseBlock(text string, parents []string, media string, out *types.RootCss, depth int) error {
	if depth > MaxDepth {
		return fail(fmt.Sprintf("Nesting is limited to %d levels", MaxDepth))
	}
	i := 0
	var run []declPair
	flush := func() error {
		if len(run) == 0 {
			return nil
		}
		if parents == nil {
			return fail(fmt.Sprintf(`"%s: %s" needs a selector around it`, run[0].key, run[0].val))
		}
		styles := make(map[string]string, len(run))
		order := make([]string, 0, len(run))
		for _, kv := range run {
			ck := Camel(kv.key)
			if _, exists := styles[ck]; !exists {
				order = append(order, ck)
			}
			styles[ck] = kv.val
		}
		out.Rules = append(out.Rules, types.RootCssRule{
			Selector:   strings.Join(parents, ", "),
			Media:      media,
			Styles:     styles,
			StyleOrder: order,
		})
		run = nil
		return nil
	}

	for i < len(text) {
		for i < len(text) && isSpaceOrSemi(text[i]) {
			i++
		}
		if i >= len(text) {
			break
		}
		j := i
		for j < len(text) && text[j] != '{' && text[j] != ';' && text[j] != '}' {
			j++
		}
		if j < len(text) && text[j] == '}' {
			ctx := strings.TrimSpace(text[i:j])
			if len(ctx) > 40 {
				ctx = ctx[:40]
			}
			if ctx == "" {
				start := j - 40
				if start < 0 {
					start = 0
				}
				ctx = strings.TrimSpace(text[start:j])
			}
			return fail(fmt.Sprintf(`Unexpected "}" after "%s"`, ctx))
		}
		if j < len(text) && text[j] == '{' {
			prelude := strings.TrimSpace(text[i:j])
			end, err := matchBrace(text, j)
			if err != nil {
				return err
			}
			if err := flush(); err != nil {
				return err
			}
			if err := nested(prelude, text[j+1:end], parents, media, out, depth); err != nil {
				return err
			}
			i = end + 1
			continue
		}
		decl := strings.TrimSpace(text[i:j])
		i = j + 1
		if decl != "" && decl[0] == '@' {
			parts := reAtSplit.Split(decl, 2)
			rule := parts[0]
			extra := " (only @media blocks are)"
			if strings.EqualFold(rule, "@import") {
				extra = " (fonts come from add_font; paste the CSS itself)"
			}
			return fail(fmt.Sprintf("%s isn't supported in the root CSS%s", rule, extra))
		}
		k := strings.IndexByte(decl, ':')
		if k < 1 {
			frag := decl
			if len(frag) > 40 {
				frag = frag[:40]
			}
			return fail(fmt.Sprintf(`Bad declaration "%s" (expected property: value;)`, frag))
		}
		prop := strings.TrimSpace(decl[:k])
		value := strings.TrimSpace(decl[k+1:])
		if !rePropName.MatchString(prop) {
			frag := prop
			if len(frag) > 40 {
				frag = frag[:40]
			}
			return fail(fmt.Sprintf(`Bad property name "%s"`, frag))
		}
		if strings.EqualFold(value, "null") {
			return fail(fmt.Sprintf(`"%s: null" isn't a CSS value (null removes a property only in the update_root_css vars / classes object params; delete the declaration from the text instead)`, prop))
		}
		if value == "" {
			return fail(fmt.Sprintf("%s has no value", prop))
		}
		run = append(run, declPair{key: prop, val: value})
	}
	return flush()
}

func nested(prelude, inner string, parents []string, media string, out *types.RootCss, depth int) error {
	if prelude == "" {
		return fail("A block needs a selector or @media in front of it")
	}
	if prelude[0] == '@' {
		m := reMediaAtPrefix.FindStringSubmatch(prelude)
		if m == nil {
			rule := reMediaSplit.Split(prelude, 2)[0]
			return fail(fmt.Sprintf("%s isn't supported in the root CSS (use @media)", rule))
		}
		checked, err := CheckMedia(m[1])
		if err != nil {
			return err
		}
		combined, err := combineMedia(media, checked)
		if err != nil {
			return err
		}
		return parseBlock(inner, parents, combined, out, depth+1)
	}
	if prelude == ":root" {
		if parents != nil {
			return fail(":root can't be nested inside a rule")
		}
		vars := types.RootCss{Vars: map[string]string{}, Rules: []types.RootCssRule{}}
		if err := parseBlock(inner, []string{":root"}, "", &vars, depth+1); err != nil {
			return err
		}
		for _, r := range vars.Rules {
			if r.Selector != ":root" {
				return fail(":root only holds variables, not nested rules")
			}
			keys := types.OrderedKeys(r.Styles, r.StyleOrder)
			for _, k := range keys {
				v := r.Styles[k]
				if !strings.HasPrefix(k, "--") {
					return fail(fmt.Sprintf(`:root only holds variables (--name: value); "%s" belongs in a class`, Kebab(k)))
				}
				if media != "" {
					if n := len(out.Rules); n > 0 && out.Rules[n-1].Selector == ":root" && out.Rules[n-1].Media == media {
						if _, exists := out.Rules[n-1].Styles[k]; !exists {
							out.Rules[n-1].StyleOrder = append(out.Rules[n-1].StyleOrder, k)
						}
						out.Rules[n-1].Styles[k] = v
					} else {
						out.Rules = append(out.Rules, types.RootCssRule{
							Selector:   ":root",
							Media:      media,
							Styles:     map[string]string{k: v},
							StyleOrder: []string{k},
						})
					}
				} else {
					if _, exists := out.Vars[k]; !exists {
						out.VarOrder = append(out.VarOrder, k)
					}
					out.Vars[k] = v
				}
			}
		}
		return nil
	}
	resolved, err := resolveSelectors(prelude, parents)
	if err != nil {
		return err
	}
	return parseBlock(inner, resolved, media, out, depth+1)
}

// Parse parses root CSS text into {Vars, Rules}.
func Parse(css string) (types.RootCss, error) {
	src := reBlockComment.ReplaceAllString(css, " ")
	if strings.Contains(src, "/*") {
		return types.RootCss{}, fail("Unclosed /* comment")
	}
	out := types.RootCss{
		Vars:  map[string]string{},
		Rules: []types.RootCssRule{},
	}
	if err := parseBlock(src, nil, "", &out, 0); err != nil {
		return types.RootCss{}, err
	}
	return out, nil
}

// ClassesIn returns all class names mentioned in a selector (including inside :not()/:is()/:has()).
func ClassesIn(selector string) []string {
	matches := reClassInSel.FindAllStringSubmatch(selector, -1)
	if len(matches) == 0 {
		return []string{}
	}
	out := make([]string, len(matches))
	for i, m := range matches {
		out[i] = m[1]
	}
	return out
}

// DefinedClasses returns every unique class name defined anywhere in root.Rules in first-seen order.
func DefinedClasses(root *types.RootCss) []string {
	if root == nil {
		return []string{}
	}
	seen := make(map[string]struct{})
	out := []string{}
	for _, r := range root.Rules {
		for _, c := range ClassesIn(r.Selector) {
			if _, ok := seen[c]; !ok {
				seen[c] = struct{}{}
				out = append(out, c)
			}
		}
	}
	return out
}

// IsBase reports whether r is a plain `.class { ... }` rule outside @media.
func IsBase(r types.RootCssRule) bool {
	return r.Media == "" && reBaseSelector.MatchString(r.Selector)
}

func anchorOf(selector string) (string, bool) {
	var anchor string
	for _, part := range SplitTop(selector, ',') {
		p := strings.TrimSpace(part)
		m := reAnchorPrefix.FindString(p)
		if m == "" {
			return "", false
		}
		rest := p[len(m):]
		if rest != "" {
			c := rest[0]
			if c != ':' && c != '.' && c != ' ' && c != '\t' && c != '\n' && c != '\r' {
				return "", false
			}
		}
		if anchor != "" && anchor != m {
			return "", false
		}
		anchor = m
	}
	if anchor == "" {
		return "", false
	}
	return anchor, true
}

func relativeTo(selector, anchor string) string {
	parts := SplitTop(selector, ',')
	out := make([]string, len(parts))
	for i, p := range parts {
		trimmed := strings.TrimSpace(p)
		out[i] = "&" + trimmed[len(anchor):]
	}
	return strings.Join(out, ", ")
}

func declLines(styles map[string]string, order []string, pad string) []string {
	keys := types.OrderedKeys(styles, order)
	lines := make([]string, len(keys))
	for i, k := range keys {
		lines[i] = fmt.Sprintf("%s%s: %s;", pad, Kebab(k), styles[k])
	}
	return lines
}

func nestedRule(r types.RootCssRule, anchor, pad string) []string {
	if r.Selector == anchor {
		return declLines(r.Styles, r.StyleOrder, pad)
	}
	lines := make([]string, 0, len(r.Styles)+2)
	lines = append(lines, fmt.Sprintf("%s%s {", pad, relativeTo(r.Selector, anchor)))
	lines = append(lines, declLines(r.Styles, r.StyleOrder, pad+"  ")...)
	lines = append(lines, pad+"}")
	return lines
}

// ToText serializes RootCss as readable nested CSS text that round-trips through Parse.
func ToText(root *types.RootCss) string {
	if root == nil {
		return ""
	}
	var parts []string
	if len(root.Vars) > 0 {
		keys := types.OrderedKeys(root.Vars, root.VarOrder)
		varLines := make([]string, len(keys))
		for i, k := range keys {
			varLines[i] = fmt.Sprintf("  %s: %s;", k, root.Vars[k])
		}
		parts = append(parts, fmt.Sprintf(":root {\n%s\n}", strings.Join(varLines, "\n")))
	}
	rules := SortWidthMedia(root.Rules)
	for i := 0; i < len(rules); {
		anchor, hasAnchor := anchorOf(rules[i].Selector)
		j := i + 1
		if hasAnchor {
			for j < len(rules) {
				a2, ok2 := anchorOf(rules[j].Selector)
				if !ok2 || a2 != anchor {
					break
				}
				j++
			}
			group := rules[i:j]
			var body []string
			for k := 0; k < len(group); {
				q := group[k].Media
				l := k + 1
				if q == "" {
					body = append(body, nestedRule(group[k], anchor, "  ")...)
					k = l
					continue
				}
				for l < len(group) && group[l].Media == q {
					l++
				}
				body = append(body, fmt.Sprintf("  @media %s {", q))
				for _, r := range group[k:l] {
					body = append(body, nestedRule(r, anchor, "    ")...)
				}
				body = append(body, "  }")
				k = l
			}
			parts = append(parts, fmt.Sprintf("%s {\n%s\n}", anchor, strings.Join(body, "\n")))
		} else {
			media := rules[i].Media
			for j < len(rules) {
				_, ok2 := anchorOf(rules[j].Selector)
				if ok2 || rules[j].Media != media {
					break
				}
				j++
			}
			pad := ""
			declPad := "  "
			if media != "" {
				pad = "  "
				declPad = "    "
			}
			blocks := make([]string, 0, j-i)
			for _, r := range rules[i:j] {
				blocks = append(blocks, fmt.Sprintf("%s%s {\n%s\n%s}", pad, r.Selector, strings.Join(declLines(r.Styles, r.StyleOrder, declPad), "\n"), pad))
			}
			joined := strings.Join(blocks, "\n\n")
			if media != "" {
				parts = append(parts, fmt.Sprintf("@media %s {\n%s\n}", media, joined))
			} else {
				parts = append(parts, joined)
			}
		}
		i = j
	}
	return strings.Join(parts, "\n\n")
}

// MaxWidthOf parses a single `(max-width: Npx)` clause from a @media query.
func MaxWidthOf(q string) (float64, bool) {
	feats := reParens.FindAllString(q, -1)
	if len(feats) != 1 {
		return 0, false
	}
	m := reWidthMax.FindStringSubmatch(strings.TrimSpace(feats[0]))
	if m == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// MinWidthOf parses a single `(min-width: Npx)` clause from a @media query.
func MinWidthOf(q string) (float64, bool) {
	feats := reParens.FindAllString(q, -1)
	if len(feats) != 1 {
		return 0, false
	}
	m := reWidthMin.FindStringSubmatch(strings.TrimSpace(feats[0]))
	if m == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// SortWidthMedia returns a new slice with base (no-@media) rules hoisted to the top
// of consecutive same-anchor groups while preserving relative source order otherwise.
func SortWidthMedia(rules []types.RootCssRule) []types.RootCssRule {
	type anchorKey struct {
		valid bool
		name  string
	}
	type group struct {
		anchor anchorKey
		rules  []types.RootCssRule
	}
	var groups []group
	for _, r := range rules {
		a, ok := anchorOf(r.Selector)
		ak := anchorKey{valid: ok, name: a}
		if n := len(groups); n > 0 && groups[n-1].anchor == ak {
			groups[n-1].rules = append(groups[n-1].rules, r)
		} else {
			groups = append(groups, group{anchor: ak, rules: []types.RootCssRule{r}})
		}
	}
	rank := func(media string) int {
		if media == "" {
			return -1
		}
		return 0
	}
	out := make([]types.RootCssRule, 0, len(rules))
	for _, g := range groups {
		slices.SortStableFunc(g.rules, func(a, b types.RootCssRule) int {
			return rank(a.Media) - rank(b.Media)
		})
		out = append(out, g.rules...)
	}
	return out
}

// FlatCSSOptions customizes FlatCSS selector and @media rendering.
type FlatCSSOptions struct {
	Selector func(string) string
	Media    func(string) string
}

// FlatCSS renders un-nested CSS for a list of rules, grouping consecutive rules sharing an @media.
func FlatCSS(rules []types.RootCssRule, opts FlatCSSOptions) string {
	selFn := opts.Selector
	if selFn == nil {
		selFn = func(s string) string { return s }
	}
	mediaFn := opts.Media
	if mediaFn == nil {
		mediaFn = func(q string) string { return "@media " + q }
	}
	sorted := SortWidthMedia(rules)
	var out []string
	for i := 0; i < len(sorted); {
		q := sorted[i].Media
		j := i + 1
		for j < len(sorted) && sorted[j].Media == q {
			j++
		}
		pad := ""
		declPad := "  "
		if q != "" {
			pad = "  "
			declPad = "    "
		}
		blocks := make([]string, 0, j-i)
		for _, r := range sorted[i:j] {
			blocks = append(blocks, fmt.Sprintf("%s%s {\n%s\n%s}", pad, selFn(r.Selector), strings.Join(declLines(r.Styles, r.StyleOrder, declPad), "\n"), pad))
		}
		joined := strings.Join(blocks, "\n\n")
		if q != "" {
			out = append(out, fmt.Sprintf("%s {\n%s\n}", mediaFn(q), joined))
		} else {
			out = append(out, joined)
		}
		i = j
	}
	return strings.Join(out, "\n\n")
}

func scopeSelector(sel, scope string) string {
	parts := SplitTop(sel, ',')
	out := make([]string, len(parts))
	for i, p := range parts {
		part := reClassInSel.ReplaceAllString(strings.TrimSpace(p), "."+CanvasPrefix+"$1")
		if part == ":root" {
			out[i] = scope
		} else {
			out[i] = scope + " " + part
		}
	}
	return strings.Join(out, ", ")
}

func widthOnly(q string) string {
	t := reWidthPrefix.ReplaceAllString(q, "")
	feats := reParens.FindAllString(t, -1)
	if len(feats) == 0 {
		return ""
	}
	leftover := reParens.ReplaceAllString(t, "")
	leftover = reAndOr.ReplaceAllString(leftover, "")
	if strings.TrimSpace(leftover) != "" {
		return ""
	}
	for _, f := range feats {
		if !reWidthFeature.MatchString(f) {
			return ""
		}
	}
	return t
}

// LayerStyleEntry pairs a layer ID with its inline style map for LayerCSS / CanvasCSS.
type LayerStyleEntry struct {
	ID         string
	Styles     map[string]string
	StyleOrder []string
}

// CanvasCSSParts returns the head (variables + base classes) and tail (states, @media, nested)
// stylesheets scoped to `scope` for canvas rendering.
func CanvasCSSParts(root *types.RootCss, scope string) (head, tail string) {
	var rules []types.RootCssRule
	var vars map[string]string
	var varOrder []string
	if root != nil {
		rules = root.Rules
		vars = root.Vars
		varOrder = root.VarOrder
	}
	var baseRules, contextual []types.RootCssRule
	hasContainerRules := false
	for _, r := range rules {
		if IsBase(r) {
			baseRules = append(baseRules, r)
		} else {
			contextual = append(contextual, r)
			if r.Media != "" && widthOnly(r.Media) != "" {
				hasContainerRules = true
			}
		}
	}
	sel := func(s string) string { return scopeSelector(s, scope) }

	var headParts []string
	if len(vars) > 0 {
		keys := types.OrderedKeys(vars, varOrder)
		varLines := make([]string, len(keys))
		for i, k := range keys {
			varLines[i] = fmt.Sprintf("  %s: %s;", k, vars[k])
		}
		headParts = append(headParts, fmt.Sprintf("%s {\n%s\n}", scope, strings.Join(varLines, "\n")))
	}
	if hasContainerRules {
		headParts = append(headParts, fmt.Sprintf("%s > [data-node-id] { container: weft-artboard / inline-size; }", scope))
	}
	if baseCSS := FlatCSS(baseRules, FlatCSSOptions{Selector: sel}); baseCSS != "" {
		headParts = append(headParts, baseCSS)
	}
	head = strings.Join(headParts, "\n\n")
	tail = FlatCSS(contextual, FlatCSSOptions{
		Selector: sel,
		Media: func(q string) string {
			if w := widthOnly(q); w != "" {
				return "@container weft-artboard " + w
			}
			return "@media " + q
		},
	})
	return head, tail
}

// LayerCSS formats layers' own inline styles as CSS rules scoped under `scope`.
func LayerCSS(layers []LayerStyleEntry, scope string, selectorOf func(string) string) string {
	if selectorOf == nil {
		selectorOf = func(id string) string { return fmt.Sprintf(`[data-node-id="%s"]`, id) }
	}
	var rules []types.RootCssRule
	for _, l := range layers {
		if len(l.Styles) == 0 {
			continue
		}
		rules = append(rules, types.RootCssRule{
			Selector:   scope + " " + selectorOf(l.ID),
			Styles:     l.Styles,
			StyleOrder: l.StyleOrder,
		})
	}
	return FlatCSS(rules, FlatCSSOptions{})
}

// CanvasCSS returns the combined head + layers + tail CSS for a canvas.
func CanvasCSS(root *types.RootCss, layers []LayerStyleEntry, scope string) string {
	head, tail := CanvasCSSParts(root, scope)
	mid := LayerCSS(layers, scope, nil)
	var parts []string
	for _, p := range []string{head, mid, tail} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "\n\n")
}
