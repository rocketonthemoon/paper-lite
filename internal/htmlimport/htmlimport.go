// Package htmlimport parses agent-written HTML fragments with inline styles into weft LayerSpec trees.
package htmlimport

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/rocketonthemoon/weft/internal/types"
)

const maxWarnings = 50

var tagAliases = map[string]string{
	"b":          "strong",
	"i":          "em",
	"u":          "span",
	"code":       "span",
	"mark":       "span",
	"time":       "span",
	"sub":        "small",
	"sup":        "small",
	"blockquote": "div",
	"form":       "div",
	"fieldset":   "div",
	"table":      "div",
	"thead":      "div",
	"tbody":      "div",
	"tr":         "div",
	"td":         "div",
	"th":         "div",
	"input":      "div",
	"textarea":   "div",
	"select":     "div",
	"option":     "span",
	"picture":    "figure",
	"body":       "div",
	"html":       "div",
	"defs":       "g",
	"text":       "g",
}

var lossyTags = map[string]struct{}{
	"form": {}, "fieldset": {}, "table": {}, "thead": {}, "tbody": {}, "tr": {}, "td": {}, "th": {},
	"input": {}, "textarea": {}, "select": {}, "option": {}, "text": {},
}

var skipTags = map[string]struct{}{
	"script": {}, "style": {}, "template": {}, "noscript": {}, "head": {}, "meta": {}, "link": {}, "title": {},
}

var defaultTagNames = map[string]string{
	"svg":    "SVG",
	"path":   "Path",
	"circle": "Circle",
	"rect":   "Rect",
	"img":    "Image",
	"button": "Button",
	"a":      "Link",
	"p":      "Paragraph",
	"h1":     "Heading",
	"h2":     "Heading",
	"h3":     "Heading",
	"h4":     "Heading",
	"h5":     "Heading",
	"h6":     "Heading",
	"li":     "Item",
	"ul":     "List",
	"ol":     "List",
}

var (
	reVendorPrefix = regexp.MustCompile(`^-(webkit|moz|ms)-`)
	reDashLetter   = regexp.MustCompile(`-([a-z])`)
	reImportant    = regexp.MustCompile(`(?i)!important`)
	reControl      = regexp.MustCompile("[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F-\u009F]")
	rePlainUnsafe  = regexp.MustCompile("[<>\u0000-\u001f\u007f]")
	reWhitespace   = regexp.MustCompile(`\s+`)
	reFlexOrGrid   = regexp.MustCompile(`flex|grid`)
)

func camel(prop string) string {
	p := strings.ToLower(strings.TrimSpace(prop))
	if p == "" || strings.HasPrefix(p, "--") {
		return ""
	}
	p = reVendorPrefix.ReplaceAllStringFunc(p, func(m string) string {
		v := m[1 : len(m)-1]
		return strings.ToUpper(v[:1]) + v[1:] + "-"
	})
	p = reDashLetter.ReplaceAllStringFunc(p, func(m string) string {
		return strings.ToUpper(m[1:])
	})
	return p
}

// ParseInlineStyle parses an HTML inline `style="..."` string into camelCase style pairs,
// ignoring `--*` custom properties and respecting semicolons inside quotes/parentheses.
func ParseInlineStyle(text string) map[string]string {
	out, _ := ParseInlineStyleOrdered(text)
	return out
}

// ParseInlineStyleOrdered parses an HTML inline `style="..."` string while preserving
// first-seen camelCase property order.
func ParseInlineStyleOrdered(text string) (map[string]string, []string) {
	out := map[string]string{}
	var order []string
	depth := 0
	var quote byte
	var buf strings.Builder
	flush := func() {
		s := buf.String()
		buf.Reset()
		i := strings.IndexByte(s, ':')
		if i <= 0 {
			return
		}
		key := camel(s[:i])
		if key == "" {
			return
		}
		val := strings.TrimSpace(reImportant.ReplaceAllString(s[i+1:], ""))
		if val != "" {
			if _, exists := out[key]; !exists {
				order = append(order, key)
			}
			out[key] = val
		}
	}
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			buf.WriteByte(ch)
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
			buf.WriteByte(ch)
		case '(':
			depth++
			buf.WriteByte(ch)
		case ')':
			if depth > 0 {
				depth--
			}
			buf.WriteByte(ch)
		case ';':
			if depth == 0 {
				flush()
				continue
			}
			buf.WriteByte(ch)
		default:
			buf.WriteByte(ch)
		}
	}
	flush()
	return out, order
}

func squash(t string) string {
	s := reControl.ReplaceAllString(t, "")
	return reWhitespace.ReplaceAllString(s, " ")
}

func plainName(v string) string {
	s := rePlainUnsafe.ReplaceAllString(v, " ")
	return strings.TrimSpace(squash(s))
}

func trimLeftSpace(s string) string {
	return strings.TrimLeftFunc(s, unicode.IsSpace)
}

func trimRightSpace(s string) string {
	return strings.TrimRightFunc(s, unicode.IsSpace)
}

func isASCIIWordCont(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

// expandSelfClosingIcons turns `<icon ... />` into `<icon ...></icon>` before HTML5 parsing,
// because HTML5 does not treat custom `<icon>` tags as void elements.
func expandSelfClosingIcons(s string) string {
	if !strings.Contains(strings.ToLower(s), "<icon") {
		return s
	}
	var out strings.Builder
	out.Grow(len(s))
	i := 0
	for i < len(s) {
		idx := strings.IndexByte(s[i:], '<')
		if idx < 0 {
			out.WriteString(s[i:])
			break
		}
		out.WriteString(s[i : i+idx])
		start := i + idx
		if start+5 <= len(s) && strings.EqualFold(s[start:start+5], "<icon") {
			if start+5 == len(s) || !isASCIIWordCont(s[start+5]) {
				j := start + 5
				var q byte
				closed := false
				for j < len(s) {
					ch := s[j]
					if q != 0 {
						if ch == q {
							q = 0
						}
						j++
						continue
					}
					if ch == '"' || ch == '\'' {
						q = ch
						j++
						continue
					}
					if ch == '>' {
						closed = true
						break
					}
					j++
				}
				if closed {
					attrsEnd := j
					for attrsEnd > start+5 && (s[attrsEnd-1] == ' ' || s[attrsEnd-1] == '\t' || s[attrsEnd-1] == '\n' || s[attrsEnd-1] == '\r' || s[attrsEnd-1] == '\f') {
						attrsEnd--
					}
					if attrsEnd > start+5 && s[attrsEnd-1] == '/' {
						attrs := strings.TrimRight(s[start+5:attrsEnd-1], " \t\n\r\f")
						out.WriteString("<icon")
						out.WriteString(attrs)
						out.WriteString("></icon>")
						i = j + 1
						continue
					}
				}
			}
		}
		out.WriteByte('<')
		i = start + 1
	}
	return out.String()
}

func defaultName(spec types.LayerSpec) string {
	if spec.Text != "" {
		if utf8.RuneCountInString(spec.Text) > 32 {
			runes := []rune(spec.Text)
			return string(runes[:29]) + "…"
		}
		return spec.Text
	}
	if name, ok := defaultTagNames[spec.Tag]; ok {
		return name
	}
	if spec.Styles["display"] == "flex" {
		if spec.Styles["flexDirection"] == "column" {
			return "Column"
		}
		return "Row"
	}
	return "Frame"
}

func isSkippedNode(n *html.Node) bool {
	if n.Type == html.CommentNode || n.Type == html.DoctypeNode {
		return true
	}
	if n.Type == html.ElementNode {
		_, skip := skipTags[strings.ToLower(n.Data)]
		return skip
	}
	return false
}

// HTMLToSpecs parses an HTML fragment into weft LayerSpec nodes and human-readable warnings.
func HTMLToSpecs(rawHTML string) ([]types.LayerSpec, []string) {
	warnings := []string{}
	normalized := expandSelfClosingIcons(rawHTML)
	ctx := &html.Node{
		Type:     html.ElementNode,
		Data:     "body",
		DataAtom: atom.Body,
	}
	nodes, err := html.ParseFragment(strings.NewReader(normalized), ctx)
	if err != nil {
		return []types.LayerSpec{}, []string{fmt.Sprintf("HTML parse error: %v", err)}
	}

	mapped := map[string]struct{}{}
	droppedHandlers := map[string]struct{}{}
	dropHandler := func(name string) {
		if _, seen := droppedHandlers[name]; seen || len(warnings) >= maxWarnings {
			return
		}
		droppedHandlers[name] = struct{}{}
		warnings = append(warnings, fmt.Sprintf(`Event handler attribute "%s" isn't allowed; dropped`, name))
	}

	addAttr := func(spec *types.LayerSpec, name, val string) {
		if _, exists := spec.Attrs[name]; !exists {
			spec.AttrOrder = append(spec.AttrOrder, name)
		}
		spec.Attrs[name] = val
	}

	var convert func(el *html.Node) types.LayerSpec
	convert = func(el *html.Node) types.LayerSpec {
		raw := el.Data
		svgNs := el.Namespace == "svg" || el.Namespace == "http://www.w3.org/2000/svg"
		tag := raw
		if !svgNs {
			tag = strings.ToLower(raw)
		}

		if tag == "icon" {
			spec := types.LayerSpec{
				Tag:      "icon",
				IconName: "",
				Name:     "",
				Text:     "",
				Styles:   map[string]any{},
				Attrs:    map[string]any{},
				Children: []types.LayerSpec{},
			}
			for _, a := range el.Attr {
				name, val := a.Key, a.Val
				switch {
				case name == "name":
					spec.IconName = val
				case name == "style":
					parsed, pOrder := ParseInlineStyleOrdered(val)
					for _, k := range pOrder {
						if _, exists := spec.Styles[k]; !exists {
							spec.StyleOrder = append(spec.StyleOrder, k)
						}
						spec.Styles[k] = parsed[k]
					}
				case name == "data-name" || name == "data-label":
					spec.Name = val
				case name == "aria-label":
					if spec.Name == "" {
						spec.Name = plainName(val)
					}
				case name == "class":
					spec.Classes = strings.Fields(val)
				case strings.HasPrefix(name, "on"):
					dropHandler(name)
				case name == "id" || strings.HasPrefix(name, "data-"):
					continue
				default:
					addAttr(&spec, name, val)
				}
			}
			hasChildContent := false
			for c := el.FirstChild; c != nil; c = c.NextSibling {
				if c.Type != html.TextNode || strings.TrimSpace(c.Data) != "" {
					hasChildContent = true
					break
				}
			}
			if hasChildContent && len(warnings) < maxWarnings {
				namePart := ""
				if spec.IconName != "" {
					namePart = fmt.Sprintf(` name="%s"`, spec.IconName)
				}
				warnings = append(warnings, fmt.Sprintf(`<icon%s> cannot hold child content; ignored`, namePart))
			}
			return spec
		}

		if alias, ok := tagAliases[tag]; ok {
			if _, isLossy := lossyTags[tag]; isLossy {
				if _, already := mapped[tag]; !already && len(warnings) < maxWarnings {
					mapped[tag] = struct{}{}
					warnings = append(warnings, fmt.Sprintf(`<%s> isn't supported on the canvas; built as <%s> (layout and behaviour may differ)`, tag, alias))
				}
			}
			tag = alias
		}

		spec := types.LayerSpec{
			Tag:      tag,
			Name:     "",
			Text:     "",
			Styles:   map[string]any{},
			Attrs:    map[string]any{},
			Children: []types.LayerSpec{},
		}
		for _, a := range el.Attr {
			name, val := a.Key, a.Val
			switch {
			case name == "style":
				parsed, pOrder := ParseInlineStyleOrdered(val)
				for _, k := range pOrder {
					if _, exists := spec.Styles[k]; !exists {
						spec.StyleOrder = append(spec.StyleOrder, k)
					}
					spec.Styles[k] = parsed[k]
				}
			case name == "data-name" || name == "data-label":
				spec.Name = val
			case name == "aria-label":
				if spec.Name == "" {
					spec.Name = plainName(val)
				}
				addAttr(&spec, name, val)
			case name == "class":
				spec.Classes = strings.Fields(val)
			case name == "data-component":
				if tr := strings.TrimSpace(val); tr != "" {
					spec.Component = tr
				}
			case name == "data-slot":
				if tr := strings.TrimSpace(val); tr != "" {
					spec.Slot = tr
				}
			case strings.HasPrefix(name, "on"):
				dropHandler(name)
			case name == "id" || strings.HasPrefix(name, "data-"):
				continue
			default:
				addAttr(&spec, name, val)
			}
		}

		var kids []*html.Node
		var texts strings.Builder
		elemCount := 0
		for c := el.FirstChild; c != nil; c = c.NextSibling {
			if isSkippedNode(c) {
				continue
			}
			kids = append(kids, c)
			if c.Type == html.TextNode {
				texts.WriteString(c.Data)
			} else if c.Type == html.ElementNode {
				elemCount++
			}
		}

		if elemCount == 0 {
			spec.Text = strings.TrimSpace(squash(texts.String()))
		} else {
			disp, _ := spec.Styles["display"].(string)
			isFlexOrGrid := reFlexOrGrid.MatchString(disp)
			for i, c := range kids {
				if c.Type == html.TextNode {
					t := squash(c.Data)
					if i == 0 {
						t = trimLeftSpace(t)
					}
					if i == len(kids)-1 {
						t = trimRightSpace(t)
					}
					if strings.TrimSpace(t) != "" {
						spec.Children = append(spec.Children, types.LayerSpec{
							Tag:      "span",
							Name:     "Text",
							Text:     t,
							Styles:   map[string]any{},
							Attrs:    map[string]any{},
							Children: []types.LayerSpec{},
						})
					} else if t != "" && i > 0 && i < len(kids)-1 && !isFlexOrGrid {
						if len(spec.Children) > 0 {
							prev := &spec.Children[len(spec.Children)-1]
							if len(prev.Children) == 0 {
								prev.Text += " "
							}
						}
					}
				} else if c.Type == html.ElementNode {
					spec.Children = append(spec.Children, convert(c))
				}
			}
		}

		if spec.Name == "" {
			spec.Name = defaultName(spec)
		}
		return spec
	}

	specs := []types.LayerSpec{}
	for _, c := range nodes {
		if isSkippedNode(c) {
			continue
		}
		if c.Type == html.TextNode {
			t := strings.TrimSpace(squash(c.Data))
			if t != "" {
				specs = append(specs, types.LayerSpec{
					Tag:      "span",
					Name:     "Text",
					Text:     t,
					Styles:   map[string]any{},
					Attrs:    map[string]any{},
					Children: []types.LayerSpec{},
				})
			}
			continue
		}
		if c.Type == html.ElementNode {
			specs = append(specs, convert(c))
		}
	}
	return specs, warnings
}
