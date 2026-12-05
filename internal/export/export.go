// Package export renders projects and layers as standalone HTML + CSS, JSX components,
// or full project ZIP archives (folders per page, files per artboard, shared stylesheets, tokens, icons, fonts, and assets).
package export

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/rocketonthemoon/weft/internal/cache"
	"github.com/rocketonthemoon/weft/internal/designtokens"
	"github.com/rocketonthemoon/weft/internal/fonts"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/rootcss"
	"github.com/rocketonthemoon/weft/internal/types"
)

const (
	exportCacheLimit = 32
	resetCSS         = "*, *::before, *::after { box-sizing: border-box; }\nbutton { font: inherit; color: inherit; }"
)

var (
	reVendorUpper     = regexp.MustCompile(`^(Webkit|Moz|ms)([A-Z])`)
	reUpper           = regexp.MustCompile(`[A-Z]`)
	reFontShorthand   = regexp.MustCompile(`(?i)(?:^|\s)(?:[\d.]+[a-z%]+|var\([^)]+\)|clamp\([^)]+\)|calc\([^)]+\))(?:\s*/\s*\S+)?\s+(.+)$`)
	reSlugNonAlnum    = regexp.MustCompile(`[^a-z0-9]+`)
	reSlugEdgeHyphens = regexp.MustCompile(`^-+|-+$`)
	reSVGSelector     = regexp.MustCompile(`(^|[\s>+~(,])(svg|g|path|circle|rect|ellipse|line|polyline|polygon|\*)(?:$|[^\w-])`)
	reLeadLower       = regexp.MustCompile(`^[a-z]`)
	reLeadUpper       = regexp.MustCompile(`^[A-Z]`)
	reLeadAlpha       = regexp.MustCompile(`^[A-Za-z]`)
	reLeadAlphaUnder  = regexp.MustCompile(`^[A-Za-z_]`)
	reTrailingNum     = regexp.MustCompile(`[\s\d_-]+$`)
	reTrailingNumSp   = regexp.MustCompile(`[\s\d]+$`)
	reSlotDash        = regexp.MustCompile(`[-_]+([a-zA-Z0-9])`)
	reNonAlnum        = regexp.MustCompile(`[^A-Za-z0-9]+`)
	reNonAlnumTight   = regexp.MustCompile(`[^A-Za-z0-9]`)
	reJSXDashes       = regexp.MustCompile(`-([a-z])`)
	reJSXUnsafeAttr   = regexp.MustCompile(`["\\\n&{}<>]`)
	reStyleToken      = regexp.MustCompile("\x00(\\d+)\x00")
)

var (
	placementProps = map[string]bool{
		"width": true, "height": true, "viewBox": true, "xmlns": true, "x": true, "y": true,
		"position": true, "left": true, "top": true, "right": true, "bottom": true,
		"margin": true, "display": true, "flexShrink": true, "flexGrow": true,
		"alignSelf": true, "order": true,
	}
	jsxReserved = map[string]bool{
		"class": true, "default": true, "function": true, "return": true, "new": true,
		"delete": true, "in": true, "if": true, "for": true, "var": true, "let": true,
		"const": true, "key": true, "children": true,
	}
	jsxAttrNames = map[string]string{
		"tabindex": "tabIndex",
	}
)

// Styled holds the minimal styling metadata extracted from a layer or component tree node.
type Styled struct {
	Name       string
	Tag        string
	Styles     types.StyleMap
	StyleOrder []string
	ParentID   *string
	Classes    []string
}

// Deps injects state, fonts, project reader, and paths into Service (no global state).
type Deps struct {
	GetState func() *types.Doc
	// GetSnapshot, when set, returns the immutable published snapshot. ExportProjectZIP reads it so the
	// archive can be built without holding the document lock.
	GetSnapshot func() *types.Doc
	GetFonts    func() *fonts.FontLibrary
	GetFontsRev func() int
	PublicURL   string
	ReadProject func(ctx context.Context, id string) (*types.Doc, error)
	DataDir     string
}

// Service performs HTML, JSX, render-page, and ZIP exports for one App instance.
type Service struct {
	deps    Deps
	cache   *cache.LRUCache[string]
	screens screenCache
}

// New constructs an export Service with a bounded LRU cache.
func New(deps Deps) *Service {
	return &Service{
		deps:  deps,
		cache: cache.NewStringCache(exportCacheLimit),
	}
}

// ClearCache flushes cached HTML/JSX/render outputs.
func (sv *Service) ClearCache() {
	sv.cache.Clear()
	sv.screens.clear()
}

// EscHtml escapes HTML text and attribute values.
func EscHtml(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

func kebab(k string) string {
	s := reVendorUpper.ReplaceAllStringFunc(k, func(m string) string {
		sub := reVendorUpper.FindStringSubmatch(m)
		return "-" + strings.ToLower(sub[1]) + "-" + strings.ToLower(sub[2])
	})
	return reUpper.ReplaceAllStringFunc(s, func(m string) string {
		return "-" + strings.ToLower(m)
	})
}

func formatCSSDecl(styles types.StyleMap, order []string) string {
	keys := types.OrderedKeys(styles, order)
	if len(keys) == 0 {
		return ""
	}
	lines := make([]string, len(keys))
	for i, k := range keys {
		lines[i] = fmt.Sprintf("  %s: %s;", kebab(k), styles[k])
	}
	return strings.Join(lines, "\n")
}

func (sv *Service) cacheKey(doc *types.Doc, format, nodeID, extra string) string {
	fontsRev := 0
	if sv.deps.GetFontsRev != nil {
		fontsRev = sv.deps.GetFontsRev()
	}
	target := nodeID
	if target == "" {
		target = "root:" + doc.RootID
	}
	return fmt.Sprintf("%s:%d:%d:%s:%s:%s", doc.ID, doc.Version, fontsRev, format, target, extra)
}

func exportStyles(node Styled, doc *types.Doc) (types.StyleMap, []string) {
	st := make(types.StyleMap, len(node.Styles))
	for k, v := range node.Styles {
		st[k] = v
	}
	order := types.OrderedKeys(node.Styles, node.StyleOrder)
	if node.ParentID != nil && slices.Contains(doc.Pages, *node.ParentID) {
		delete(st, "left")
		delete(st, "top")
		st["position"] = "relative"
		order = types.MergeKeyOrder(order, []string{"position"}, st)
	} else {
		order = types.MergeKeyOrder(order, nil, st)
	}
	return st, order
}

func styledFromLayer(n *types.Layer) Styled {
	return Styled{
		Name:       n.Name,
		Tag:        n.Tag,
		Styles:     n.Styles,
		StyleOrder: n.StyleOrder,
		ParentID:   n.ParentID,
		Classes:    n.Classes,
	}
}

func exportRoots(nodeID string, doc *types.Doc) ([]string, error) {
	if nodeID != "" {
		n := doc.Nodes[nodeID]
		if n == nil {
			return nil, model.NewHttpError(404, fmt.Sprintf(`Node "%s" not found`, nodeID))
		}
		if slices.Contains(doc.Pages, nodeID) {
			return slices.Clone(n.Children), nil
		}
		return []string{nodeID}, nil
	}
	root := doc.Nodes[doc.RootID]
	if root == nil {
		return []string{}, nil
	}
	return slices.Clone(root.Children), nil
}

func fontFamiliesOf(key, value string) []string {
	if key == "fontFamily" || strings.HasPrefix(key, "--") {
		return fonts.FamiliesIn(value)
	}
	if key != "font" {
		return nil
	}
	if m := reFontShorthand.FindStringSubmatch(value); len(m) > 1 {
		return fonts.FamiliesIn(m[1])
	}
	return nil
}

func usedRootCss(rootIDs []string, doc *types.Doc) types.RootCss {
	root := doc.RootCss
	if root.Vars == nil {
		root = model.EmptyRootCss()
	}
	used := map[string]bool{}
	vars := map[string]bool{}
	var addVars func(v string)
	addVars = func(v string) {
		for _, ref := range model.VarsIn(v) {
			if vars[ref] {
				continue
			}
			vars[ref] = true
			if rv, ok := root.Vars[ref]; ok {
				addVars(rv)
			}
			for _, r := range root.Rules {
				if r.Selector == ":root" {
					if rv, ok := r.Styles[ref]; ok {
						addVars(rv)
					}
				}
			}
		}
	}
	seen := map[string]bool{}
	var walk func(id string)
	walk = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		n := doc.Nodes[id]
		if n == nil {
			return
		}
		for _, c := range n.Classes {
			used[c] = true
		}
		for _, k := range types.OrderedKeys(n.Styles, n.StyleOrder) {
			addVars(n.Styles[k])
		}
		for _, cid := range n.Children {
			walk(cid)
		}
	}
	for _, id := range rootIDs {
		walk(id)
	}

	applies := func(r types.RootCssRule) bool {
		if r.Selector == ":root" {
			return false
		}
		for _, part := range strings.Split(r.Selector, ",") {
			allUsed := true
			for _, c := range rootcss.ClassesIn(part) {
				if !used[c] {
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

	matchingIdx := map[int]bool{}
	for i, r := range root.Rules {
		if applies(r) {
			matchingIdx[i] = true
			for _, k := range types.OrderedKeys(r.Styles, r.StyleOrder) {
				if strings.HasPrefix(k, "--") {
					vars[k] = true
				}
				addVars(r.Styles[k])
			}
		}
	}

	keepVars := func(st map[string]string, order []string) (map[string]string, []string) {
		out := map[string]string{}
		for k, v := range st {
			if vars[k] {
				out[k] = v
			}
		}
		return out, types.MergeKeyOrder(order, nil, out)
	}

	outRules := make([]types.RootCssRule, 0)
	for i, r := range root.Rules {
		if r.Selector != ":root" {
			if matchingIdx[i] {
				outRules = append(outRules, r)
			}
			continue
		}
		styles, sOrder := keepVars(r.Styles, r.StyleOrder)
		if len(styles) > 0 {
			cp := r
			cp.Styles = styles
			cp.StyleOrder = sOrder
			outRules = append(outRules, cp)
		}
	}
	varsOut, varOrder := keepVars(root.Vars, root.VarOrder)
	return types.RootCss{Vars: varsOut, VarOrder: varOrder, Rules: outRules}
}

func (sv *Service) usedFonts(rootIDs []string, doc *types.Doc) []string {
	var usedOrder []string
	usedSet := map[string]bool{}
	add := func(styles map[string]string, order []string) {
		for _, k := range types.OrderedKeys(styles, order) {
			for _, f := range fontFamiliesOf(k, styles[k]) {
				if !usedSet[f] {
					usedSet[f] = true
					usedOrder = append(usedOrder, f)
				}
			}
		}
	}
	seen := map[string]bool{}
	var walk func(id string)
	walk = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		n := doc.Nodes[id]
		if n == nil {
			return
		}
		add(n.Styles, n.StyleOrder)
		for _, cid := range n.Children {
			walk(cid)
		}
	}
	for _, id := range rootIDs {
		walk(id)
	}
	root := usedRootCss(rootIDs, doc)
	add(root.Vars, root.VarOrder)
	for _, r := range root.Rules {
		add(r.Styles, r.StyleOrder)
	}

	if sv.deps.GetFonts == nil {
		return nil
	}
	library := map[string]bool{}
	for _, f := range sv.deps.GetFonts().Families() {
		library[strings.ToLower(f)] = true
	}
	var res []string
	for _, f := range usedOrder {
		if library[strings.ToLower(f)] {
			res = append(res, f)
		}
	}
	return res
}

func layerClasses(classes []string, doc *types.Doc) []string {
	defined := map[string]bool{}
	for _, c := range rootcss.DefinedClasses(&doc.RootCss) {
		defined[c] = true
	}
	var out []string
	for _, c := range classes {
		if defined[c] {
			out = append(out, c)
		}
	}
	return out
}

type layeredCSS struct {
	vars       string
	base       string
	own        string
	contextual string
}

func cssLayers(root types.RootCss, ownCSS string) layeredCSS {
	varsStr := ""
	if len(root.Vars) > 0 {
		keys := types.OrderedKeys(root.Vars, root.VarOrder)
		lines := make([]string, len(keys))
		for i, k := range keys {
			lines[i] = fmt.Sprintf("  %s: %s;", k, root.Vars[k])
		}
		varsStr = fmt.Sprintf(":root {\n%s\n}", strings.Join(lines, "\n"))
	}
	var baseRules, ctxRules []types.RootCssRule
	for _, r := range root.Rules {
		if rootcss.IsBase(r) {
			baseRules = append(baseRules, r)
		} else {
			ctxRules = append(ctxRules, r)
		}
	}
	return layeredCSS{
		vars:       varsStr,
		base:       rootcss.FlatCSS(baseRules, rootcss.FlatCSSOptions{}),
		own:        ownCSS,
		contextual: rootcss.FlatCSS(ctxRules, rootcss.FlatCSSOptions{}),
	}
}

func slugName(raw, fallback string) string {
	s := reSlugNonAlnum.ReplaceAllString(strings.ToLower(raw), "-")
	s = reSlugEdgeHyphens.ReplaceAllString(s, "")
	if len(s) > 60 {
		s = s[:60]
	}
	if s == "" {
		return fallback
	}
	return s
}

func uniqueSlug(used map[string]bool, raw, fallback string) string {
	base := slugName(raw, fallback)
	name := base
	i := 2
	for used[name] {
		name = fmt.Sprintf("%s-%d", base, i)
		i++
	}
	used[name] = true
	return name
}

// SharedSheet accumulates deduplicated class overrides across an entire multi-screen export.
type SharedSheet struct {
	doc        *types.Doc
	byDecl     map[string]string
	classNames map[string]bool
	rules      []string
	rec        *[]classCall // while set, every class lookup is recorded (see screenCache)
}

func newSharedSheet(doc *types.Doc) *SharedSheet {
	names := map[string]bool{}
	for _, c := range rootcss.DefinedClasses(&doc.RootCss) {
		names[c] = true
	}
	return &SharedSheet{
		doc:        doc,
		byDecl:     map[string]string{},
		classNames: names,
	}
}

// ClassFor returns the shared CSS class name for a styled element's overrides, or "" if unstyled.
func (sh *SharedSheet) ClassFor(n Styled) string {
	decl := formatCSSDecl(exportStyles(n, sh.doc))
	cls := sh.classForDecl(decl, n.Name, n.Tag)
	if sh.rec != nil {
		*sh.rec = append(*sh.rec, classCall{decl: decl, name: n.Name, tag: n.Tag, cls: cls})
	}
	return cls
}

// classForDecl returns the class for a declaration block, naming it after the layer the first time it's seen.
func (sh *SharedSheet) classForDecl(decl, name, tag string) string {
	if decl == "" {
		return ""
	}
	if cls, ok := sh.byDecl[decl]; ok {
		return cls
	}
	raw := name
	if !reLeadLower.MatchString(slugName(name, "")) {
		raw = "layer " + name
	}
	cls := uniqueSlug(sh.classNames, raw, tag)
	sh.byDecl[decl] = cls
	sh.rules = append(sh.rules, fmt.Sprintf(".%s {\n%s\n}", cls, decl))
	return cls
}

// TokensCSS builds tokens.css containing font rules and :root variables.
func (sh *SharedSheet) TokensCSS(fontCSS string) string {
	root := sh.doc.RootCss
	if root.Vars == nil {
		root = model.EmptyRootCss()
	}
	l := cssLayers(root, "")
	var parts []string
	if fontCSS != "" {
		parts = append(parts, fontCSS)
	}
	if l.vars != "" {
		parts = append(parts, "/* Root CSS variables */\n"+l.vars)
	}
	if len(parts) == 0 {
		return "/* No fonts or root CSS variables in this project yet. */\n"
	}
	return strings.Join(parts, "\n\n") + "\n"
}

// ComponentsCSS builds components.css containing base root classes, reset, overrides, and contextual rules.
func (sh *SharedSheet) ComponentsCSS() string {
	root := sh.doc.RootCss
	if root.Vars == nil {
		root = model.EmptyRootCss()
	}
	l := cssLayers(root, strings.Join(sh.rules, "\n\n"))
	var parts []string
	if l.base != "" {
		parts = append(parts, "/* Root CSS: shared classes */\n"+l.base)
	}
	parts = append(parts, resetCSS+"\nbody { margin: 0; }")
	if l.own != "" {
		parts = append(parts, "/* Layer overrides */\n"+l.own)
	}
	if l.contextual != "" {
		parts = append(parts, "/* Root CSS: states, breakpoints and nested rules (they apply over layer overrides) */\n"+l.contextual)
	}
	return strings.Join(parts, "\n\n") + "\n"
}

func subtreeKeyFunc(doc *types.Doc) func(string) string {
	memo := map[string]string{}
	visiting := map[string]bool{}
	var keyOf func(id string) string
	keyOf = func(id string) string {
		if hit, ok := memo[id]; ok {
			return hit
		}
		n := doc.Nodes[id]
		if n == nil || visiting[id] {
			b, _ := json.Marshal([]any{nil, map[string]string{}, "", map[string]string{}, []string{}, []string{}})
			return string(b)
		}
		visiting[id] = true
		classes := n.Classes
		if classes == nil {
			classes = []string{}
		}
		attrs := n.Attrs
		if attrs == nil {
			attrs = types.StyleMap{}
		}
		kidKeys := make([]string, len(n.Children))
		for i, cid := range n.Children {
			kidKeys[i] = keyOf(cid)
		}
		delete(visiting, id)
		exStyles, _ := exportStyles(styledFromLayer(n), doc)
		b, _ := json.Marshal([]any{n.Tag, attrs, n.Text, exStyles, classes, kidKeys})
		key := string(b)
		memo[id] = key
		return key
	}
	return keyOf
}

func canShareSVGs(doc *types.Doc) bool {
	for _, r := range doc.RootCss.Rules {
		if reSVGSelector.MatchString(r.Selector) {
			return false
		}
	}
	return true
}

// ToHTMLOptions configures Service.ToHTML.
type ToHTMLOptions struct {
	NodeID    string
	FontBase  *string
	FilesBase *string
	Doc       *types.Doc
	Sheet     *SharedSheet
	MarkIds   bool
}

// ToHTML renders nodeID (or the active page's artboards when empty) to HTML (+ inline <style> unless Sheet is provided).
func (sv *Service) ToHTML(opts ToHTMLOptions) (string, error) {
	fontBase := sv.deps.PublicURL
	if opts.FontBase != nil {
		fontBase = *opts.FontBase
	}
	filesBase := ""
	if opts.FilesBase != nil {
		filesBase = *opts.FilesBase
	}
	state := sv.deps.GetState()
	doc := opts.Doc
	if doc == nil {
		doc = state
	}
	cacheKey := ""
	if opts.Sheet == nil && doc == state {
		kind := "html"
		if opts.MarkIds {
			kind = "html-marked"
		}
		cacheKey = sv.cacheKey(doc, kind, opts.NodeID, fontBase+"|"+filesBase)
		if hit, ok := sv.cache.Get(cacheKey); ok {
			return hit, nil
		}
	}

	roots, err := exportRoots(opts.NodeID, doc)
	if err != nil {
		return "", err
	}

	var cssRules []string
	byDecl := map[string]string{}
	ownClass := func(n *types.Layer, id string) string {
		if opts.Sheet != nil {
			return opts.Sheet.ClassFor(styledFromLayer(n))
		}
		decl := formatCSSDecl(exportStyles(styledFromLayer(n), doc))
		if decl == "" {
			return ""
		}
		if cls, ok := byDecl[decl]; ok {
			return cls
		}
		cls := "layer-" + id
		byDecl[decl] = cls
		safeName := strings.NewReplacer("*/", "", "<", "", ">", "").Replace(n.Name)
		cssRules = append(cssRules, fmt.Sprintf("/* %s */\n.layer-%s {\n%s\n}", safeName, id, decl))
		return cls
	}

	keyOf := subtreeKeyFunc(doc)
	svgCount := map[string]int{}
	if !opts.MarkIds && canShareSVGs(doc) {
		var walkSVG func(id string)
		walkSVG = func(id string) {
			n := doc.Nodes[id]
			if n == nil {
				return
			}
			if n.Tag == "svg" {
				k := keyOf(id)
				svgCount[k]++
			} else {
				for _, cid := range n.Children {
					walkSVG(cid)
				}
			}
		}
		for _, r := range roots {
			walkSVG(r)
		}
	}

	type symbolDef struct {
		id     string
		markup string
	}
	symbols := map[string]symbolDef{}
	var symbolOrder []string

	var markup func(id string, depth int) string
	markup = func(id string, depth int) string {
		n := doc.Nodes[id]
		if n == nil {
			return ""
		}
		pad := strings.Repeat("  ", depth)
		var clsParts []string
		clsParts = append(clsParts, layerClasses(n.Classes, doc)...)
		if oc := ownClass(n, id); oc != "" {
			clsParts = append(clsParts, oc)
		}
		cls := strings.Join(clsParts, " ")

		var attrBuf strings.Builder
		for _, k := range types.OrderedKeys(n.Attrs, n.AttrOrder) {
			fmt.Fprintf(&attrBuf, ` %s="%s"`, k, EscHtml(n.Attrs[k]))
		}
		clsAttr := ""
		if cls != "" {
			clsAttr = fmt.Sprintf(` class="%s"`, cls)
		}
		dataAttr := ""
		if opts.MarkIds {
			dataAttr = fmt.Sprintf(` data-layer="%s"`, id)
		}
		open := fmt.Sprintf("%s<%s%s%s%s>", pad, n.Tag, clsAttr, dataAttr, attrBuf.String())
		if _, ok := model.VoidTags[n.Tag]; ok {
			return open
		}
		if n.Tag == "svg" && len(n.Children) > 0 && svgCount[keyOf(id)] > 1 {
			key := keyOf(id)
			sym, ok := symbols[key]
			if !ok {
				vb := ""
				if v, has := n.Attrs["viewBox"]; has && v != "" {
					vb = fmt.Sprintf(` viewBox="%s"`, EscHtml(v))
				}
				inner := make([]string, len(n.Children))
				for i, cid := range n.Children {
					inner[i] = markup(cid, 2)
				}
				symID := fmt.Sprintf("icon-%d", len(symbols)+1)
				sym = symbolDef{
					id:     symID,
					markup: fmt.Sprintf("  <symbol id=\"%s\"%s>\n%s\n  </symbol>", symID, vb, strings.Join(inner, "\n")),
				}
				symbols[key] = sym
				symbolOrder = append(symbolOrder, key)
			}
			return fmt.Sprintf(`%s<use href="#%s"/></svg>`, open, sym.id)
		}
		kids := make([]string, len(n.Children))
		for i, cid := range n.Children {
			kids[i] = markup(cid, depth+1)
		}
		if len(kids) == 0 {
			return fmt.Sprintf("%s%s</%s>", open, EscHtml(n.Text), n.Tag)
		}
		parts := []string{open}
		if n.Text != "" {
			parts = append(parts, pad+"  "+EscHtml(n.Text))
		}
		parts = append(parts, kids...)
		parts = append(parts, fmt.Sprintf("%s</%s>", pad, n.Tag))
		return strings.Join(parts, "\n")
	}

	rootChunks := make([]string, len(roots))
	for i, id := range roots {
		rootChunks[i] = markup(id, 0)
	}
	body := strings.Join(rootChunks, "\n\n")
	if len(symbols) > 0 {
		spriteLines := make([]string, len(symbolOrder))
		for i, k := range symbolOrder {
			spriteLines[i] = symbols[k].markup
		}
		body = fmt.Sprintf("<svg width=\"0\" height=\"0\" style=\"position:absolute\" aria-hidden=\"true\">\n%s\n</svg>\n\n%s",
			strings.Join(spriteLines, "\n"), body)
	}
	if opts.Sheet != nil {
		return body + "\n", nil
	}

	fam := sv.usedFonts(roots, doc)
	fontCSS := ""
	if len(fam) > 0 && sv.deps.GetFonts != nil {
		fontCSS = sv.deps.GetFonts().CSS(fonts.CSSOptions{
			Families:  fam,
			BaseURL:   fontBase,
			FilesBase: opts.FilesBase,
		}) + "\n\n"
	}
	l := cssLayers(usedRootCss(roots, doc), strings.Join(cssRules, "\n\n"))
	var stParts []string
	for _, p := range []string{l.vars, l.base, resetCSS, l.own, l.contextual} {
		if p != "" {
			stParts = append(stParts, p)
		}
	}
	out := fmt.Sprintf("<style>\n%s%s\n</style>\n\n%s\n", fontCSS, strings.Join(stParts, "\n\n"), body)
	if cacheKey != "" {
		sv.cache.Set(cacheKey, out)
	}
	return out, nil
}

type spriteShape struct {
	tag        string
	attrs      types.StyleMap
	attrOrder  []string
	styles     types.StyleMap
	styleOrder []string
	text       string
	kids       []spriteShape
}

func iconSprite(doc *types.Doc) string {
	var fromIconNode func(sp types.IconNode) spriteShape
	fromIconNode = func(sp types.IconNode) spriteShape {
		kids := make([]spriteShape, len(sp.Children))
		for i, ch := range sp.Children {
			kids[i] = fromIconNode(ch)
		}
		return spriteShape{tag: sp.Tag, attrs: sp.Attrs, attrOrder: sp.AttrOrder, styles: sp.Styles, styleOrder: sp.StyleOrder, kids: kids}
	}
	var fromNode func(id string) spriteShape
	fromNode = func(id string) spriteShape {
		n := doc.Nodes[id]
		if n == nil {
			return spriteShape{tag: "div"}
		}
		var kids []spriteShape
		for _, cid := range n.Children {
			if doc.Nodes[cid] != nil {
				kids = append(kids, fromNode(cid))
			}
		}
		exSt, exOrder := exportStyles(styledFromLayer(n), doc)
		return spriteShape{
			tag:        n.Tag,
			attrs:      n.Attrs,
			attrOrder:  n.AttrOrder,
			styles:     exSt,
			styleOrder: exOrder,
			text:       n.Text,
			kids:       kids,
		}
	}

	var shapeToTuple func(x spriteShape) []any
	shapeToTuple = func(x spriteShape) []any {
		attrs := x.attrs
		if attrs == nil {
			attrs = types.StyleMap{}
		}
		styles := x.styles
		if styles == nil {
			styles = types.StyleMap{}
		}
		kids := make([][]any, len(x.kids))
		for i, k := range x.kids {
			kids[i] = shapeToTuple(k)
		}
		return []any{x.tag, attrs, styles, x.text, kids}
	}
	shapesKey := func(kids []spriteShape) string {
		arr := make([][]any, len(kids))
		for i, k := range kids {
			arr[i] = shapeToTuple(k)
		}
		b, _ := json.Marshal(arr)
		return string(b)
	}
	attrsOf := func(x spriteShape, skip map[string]bool) string {
		var stParts []string
		for _, k := range types.OrderedKeys(x.styles, x.styleOrder) {
			if skip[k] {
				continue
			}
			stParts = append(stParts, fmt.Sprintf("%s: %s", kebab(k), x.styles[k]))
		}
		var b strings.Builder
		for _, k := range types.OrderedKeys(x.attrs, x.attrOrder) {
			if skip[k] {
				continue
			}
			fmt.Fprintf(&b, ` %s="%s"`, k, EscHtml(x.attrs[k]))
		}
		if len(stParts) > 0 {
			fmt.Fprintf(&b, ` style="%s"`, EscHtml(strings.Join(stParts, "; ")))
		}
		return b.String()
	}

	var element func(x spriteShape, depth int) string
	element = func(x spriteShape, depth int) string {
		pad := strings.Repeat("  ", depth)
		if len(x.kids) == 0 {
			if x.text != "" {
				return fmt.Sprintf("%s<%s%s>%s</%s>", pad, x.tag, attrsOf(x, nil), EscHtml(x.text), x.tag)
			}
			return fmt.Sprintf("%s<%s%s/>", pad, x.tag, attrsOf(x, nil))
		}
		lines := []string{fmt.Sprintf("%s<%s%s>", pad, x.tag, attrsOf(x, nil))}
		for _, ch := range x.kids {
			lines = append(lines, element(ch, depth+1))
		}
		lines = append(lines, fmt.Sprintf("%s</%s>", pad, x.tag))
		return strings.Join(lines, "\n")
	}

	seen := map[string]bool{}
	var symbols []string
	ids := map[string]bool{}
	add := func(svg spriteShape, name string) {
		if len(svg.kids) == 0 {
			return
		}
		key := shapesKey(svg.kids)
		if seen[key] {
			return
		}
		seen[key] = true
		vb := ""
		if v := svg.attrs["viewBox"]; v != "" {
			vb = fmt.Sprintf(` viewBox="%s"`, EscHtml(v))
		}
		symID := uniqueSlug(ids, "icon "+name, "icon")
		kidLines := make([]string, len(svg.kids))
		for i, k := range svg.kids {
			kidLines[i] = element(k, 2)
		}
		symbols = append(symbols, fmt.Sprintf("  <symbol id=\"%s\"%s%s>\n%s\n  </symbol>",
			symID, vb, attrsOf(svg, placementProps), strings.Join(kidLines, "\n")))
	}

	iconNames := make([]string, 0, len(doc.Icons))
	for _, ic := range doc.Icons {
		iconNames = append(iconNames, ic.Name)
	}
	slices.Sort(iconNames)
	// Map name -> Icon (keys might equal ic.Name)
	byName := map[string]types.Icon{}
	for _, ic := range doc.Icons {
		byName[ic.Name] = ic
	}
	for _, name := range iconNames {
		ic := byName[name]
		kids := make([]spriteShape, len(ic.Children))
		for i, ch := range ic.Children {
			kids[i] = fromIconNode(ch)
		}
		add(spriteShape{tag: "svg", attrs: ic.Attrs, attrOrder: ic.AttrOrder, styles: ic.Styles, styleOrder: ic.StyleOrder, kids: kids}, ic.Name)
	}

	var walk func(id string)
	walk = func(id string) {
		n := doc.Nodes[id]
		if n == nil {
			return
		}
		if n.Tag == "svg" {
			add(fromNode(id), n.Name)
		} else {
			for _, cid := range n.Children {
				walk(cid)
			}
		}
	}
	for _, pid := range doc.Pages {
		walk(pid)
	}
	if len(symbols) == 0 {
		return ""
	}
	return fmt.Sprintf("<svg xmlns=\"http://www.w3.org/2000/svg\">\n%s\n</svg>\n", strings.Join(symbols, "\n"))
}

func componentName(name string) string {
	cleaned := strings.TrimSpace(reNonAlnum.ReplaceAllString(name, " "))
	var b strings.Builder
	for _, w := range strings.Fields(cleaned) {
		b.WriteString(strings.ToUpper(w[:1]) + w[1:])
	}
	base := b.String()
	if reLeadUpper.MatchString(base) {
		return base
	}
	return "Layer" + base
}

type jsxComp struct {
	name      string
	id        string
	comp      *types.Component
	body      string
	rendering bool
	deps      []*jsxComp
	depsSet   map[*jsxComp]bool
	params    string
}

func (c *jsxComp) addDep(d *jsxComp) {
	if d == nil || c.depsSet[d] {
		return
	}
	c.depsSet[d] = true
	c.deps = append(c.deps, d)
}

type jsxStyleEntry struct {
	inline string
	count  int
	hint   string
	name   string
}

type jsxBuilder struct {
	doc      *types.Doc
	roots    []string
	sheet    *SharedSheet
	keyOf    func(string) string
	declared map[string]struct {
		comp  types.Component
		props map[string]string
	}
	slotProps    map[string]map[string]string
	slotOrder    map[string][]string
	compsMap     map[string]*jsxComp
	compsList    []*jsxComp
	styleEntries []*jsxStyleEntry
	styleIdx     map[string]int
}

func newJSXBuilder(doc *types.Doc, roots []string, sheet *SharedSheet) *jsxBuilder {
	jb := &jsxBuilder{
		doc:   doc,
		roots: roots,
		sheet: sheet,
		keyOf: subtreeKeyFunc(doc),
		declared: map[string]struct {
			comp  types.Component
			props map[string]string
		}{},
		slotProps: map[string]map[string]string{},
		slotOrder: map[string][]string{},
		compsMap:  map[string]*jsxComp{},
		styleIdx:  map[string]int{},
	}

	definedClasses := map[string]bool{}
	for _, c := range rootcss.DefinedClasses(&doc.RootCss) {
		definedClasses[c] = true
	}

	propsOf := func(comp types.Component) (map[string]string, []string) {
		if m, ok := jb.slotProps[comp.ID]; ok {
			return m, jb.slotOrder[comp.ID]
		}
		m := map[string]string{}
		var order []string
		used := map[string]bool{}
		var walk func(sp types.ComponentTree)
		walk = func(sp types.ComponentTree) {
			if sp.Slot != "" && !isSetMember(model.SVGTags, sp.Tag) && !isSetMember(model.VoidTags, sp.Tag) {
				name := reSlotDash.ReplaceAllStringFunc(sp.Slot, func(s string) string {
					sub := reSlotDash.FindStringSubmatch(s)
					return strings.ToUpper(sub[1])
				})
				name = reNonAlnumTight.ReplaceAllString(name, "")
				if !reLeadAlpha.MatchString(name) || jsxReserved[name] {
					if name != "" {
						name = "slot" + strings.ToUpper(name[:1]) + name[1:] + "Text"
					} else {
						name = "slotText"
					}
				}
				unique := name
				i := 2
				for used[unique] {
					unique = fmt.Sprintf("%s%d", name, i)
					i++
				}
				used[unique] = true
				m[sp.Key] = unique
				order = append(order, sp.Key)
			}
			for _, ch := range sp.Children {
				walk(ch)
			}
		}
		walk(comp.Tree)
		jb.slotProps[comp.ID] = m
		jb.slotOrder[comp.ID] = order
		return m, order
	}

	sameMap := func(a, b types.StyleMap) bool {
		if len(a) != len(b) {
			return false
		}
		for k, v := range a {
			if bv, ok := b[k]; !ok || bv != v {
				return false
			}
		}
		return true
	}

	var matchInstance func(id string, sp types.ComponentTree, props map[string]string, out map[string]string) bool
	matchInstance = func(id string, sp types.ComponentTree, props map[string]string, out map[string]string) bool {
		n := doc.Nodes[id]
		if n == nil || n.Tag != sp.Tag || !sameMap(n.Styles, sp.Styles) || !sameMap(n.Attrs, sp.Attrs) {
			return false
		}
		var spCls []string
		for _, c := range sp.Classes {
			if definedClasses[c] {
				spCls = append(spCls, c)
			}
		}
		if !slices.Equal(n.Classes, spCls) {
			return false
		}
		if prop, ok := props[sp.Key]; ok {
			if n.Text != sp.Text {
				out[prop] = n.Text
			}
		} else if n.Text != sp.Text {
			return false
		}
		if len(n.Children) != len(sp.Children) {
			return false
		}
		for i, cid := range n.Children {
			if !matchInstance(cid, sp.Children[i], props, out) {
				return false
			}
		}
		return true
	}

	instanceOf := func(id string) (*types.Component, map[string]string) {
		n := doc.Nodes[id]
		if n == nil || n.ComponentID == "" || n.ComponentRootID != "" || slices.Contains(roots, id) {
			return nil, nil
		}
		comp, ok := doc.Components[n.ComponentID]
		if !ok || comp.Tree.Key == "" {
			return nil, nil
		}
		pMap, _ := propsOf(comp)
		out := map[string]string{}
		if !matchInstance(id, comp.Tree, pMap, out) {
			return nil, nil
		}
		return &comp, out
	}

	var scan func(id string)
	scan = func(id string) {
		n := doc.Nodes[id]
		if n == nil {
			return
		}
		if comp, p := instanceOf(id); comp != nil {
			jb.declared[id] = struct {
				comp  types.Component
				props map[string]string
			}{comp: *comp, props: p}
			return
		}
		for _, cid := range n.Children {
			scan(cid)
		}
	}
	for _, r := range roots {
		if rn := doc.Nodes[r]; rn != nil {
			for _, cid := range rn.Children {
				scan(cid)
			}
		}
	}

	rawCounts := map[string]int{}
	var countAll func(id string)
	countAll = func(id string) {
		if _, ok := jb.declared[id]; ok {
			return
		}
		n := doc.Nodes[id]
		if n == nil {
			return
		}
		k := jb.keyOf(id)
		rawCounts[k]++
		for _, cid := range n.Children {
			countAll(cid)
		}
	}
	for _, r := range roots {
		if rn := doc.Nodes[r]; rn != nil {
			for _, cid := range rn.Children {
				countAll(cid)
			}
		}
	}

	uses := map[string]int{}
	var useOrder []string
	firstID := map[string]string{}
	var visit func(id string)
	visit = func(id string) {
		if _, ok := jb.declared[id]; ok {
			return
		}
		n := doc.Nodes[id]
		if n == nil {
			return
		}
		k := jb.keyOf(id)
		if rawCounts[k] > 1 && len(n.Children) > 0 {
			uses[k]++
			if uses[k] > 1 {
				return
			}
			firstID[k] = id
			useOrder = append(useOrder, k)
		}
		for _, cid := range n.Children {
			visit(cid)
		}
	}
	for _, r := range roots {
		if rn := doc.Nodes[r]; rn != nil {
			for _, cid := range rn.Children {
				visit(cid)
			}
		}
	}

	names := map[string]bool{}
	for _, r := range roots {
		if rn := doc.Nodes[r]; rn != nil {
			names[componentName(rn.Name)] = true
		}
	}

	// Preserve deterministic order across declared components
	declaredIDs := map[string]bool{}
	for _, r := range roots {
		if rn := doc.Nodes[r]; rn != nil {
			var addDecl func(id string)
			addDecl = func(id string) {
				if d, ok := jb.declared[id]; ok {
					k := "declared:" + d.comp.ID
					if !declaredIDs[k] {
						declaredIDs[k] = true
						base := componentName(d.comp.Name)
						name := base
						i := 2
						for names[name] {
							name = fmt.Sprintf("%s%d", base, i)
							i++
						}
						names[name] = true
						cp := d.comp
						jc := &jsxComp{name: name, comp: &cp, depsSet: map[*jsxComp]bool{}}
						jb.compsMap[k] = jc
						jb.compsList = append(jb.compsList, jc)
					}
					return
				}
				if n := doc.Nodes[id]; n != nil {
					for _, cid := range n.Children {
						addDecl(cid)
					}
				}
			}
			for _, cid := range rn.Children {
				addDecl(cid)
			}
		}
	}

	compBase := func(n *types.Layer) string {
		if n.Tag == "svg" && (n.Name == "" || strings.EqualFold(n.Name, "svg")) {
			return "Icon"
		}
		trimmed := reTrailingNum.ReplaceAllString(n.Name, "")
		if trimmed == "" {
			trimmed = n.Name
		}
		return componentName(trimmed)
	}
	for _, k := range useOrder {
		if uses[k] < 2 {
			continue
		}
		first := firstID[k]
		firstNode := doc.Nodes[first]
		if firstNode == nil {
			continue
		}
		base := compBase(firstNode)
		name := base
		i := 2
		for names[name] {
			name = fmt.Sprintf("%s%d", base, i)
			i++
		}
		names[name] = true
		jc := &jsxComp{name: name, id: first, depsSet: map[*jsxComp]bool{}}
		jb.compsMap[k] = jc
		jb.compsList = append(jb.compsList, jc)
	}

	return jb
}

func jsonString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}

func jsxAttrName(k string) string {
	if mapped, ok := jsxAttrNames[k]; ok {
		return mapped
	}
	if strings.HasPrefix(k, "aria-") {
		return k
	}
	return reJSXDashes.ReplaceAllStringFunc(k, func(s string) string {
		return strings.ToUpper(s[1:])
	})
}

func (jb *jsxBuilder) styleToken(n Styled) string {
	styles, order := exportStyles(n, jb.doc)
	if jb.sheet != nil || len(styles) == 0 {
		return ""
	}
	keys := types.OrderedKeys(styles, order)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s: %s", k, jsonString(styles[k]))
	}
	inline := strings.Join(parts, ", ")
	idx, ok := jb.styleIdx[inline]
	if !ok {
		idx = len(jb.styleEntries)
		jb.styleIdx[inline] = idx
		jb.styleEntries = append(jb.styleEntries, &jsxStyleEntry{inline: inline, hint: n.Name})
	}
	jb.styleEntries[idx].count++
	return fmt.Sprintf(" style={\x00%d\x00}", idx)
}

func (jb *jsxBuilder) formatAttrs(attrs types.StyleMap, attrOrder []string) string {
	if len(attrs) == 0 {
		return ""
	}
	var b strings.Builder
	for _, k := range types.OrderedKeys(attrs, attrOrder) {
		fmt.Fprintf(&b, " %s=%s", jsxAttrName(k), jsonString(attrs[k]))
	}
	return b.String()
}

func (jb *jsxBuilder) renderSpec(sp types.ComponentTree, depth int, props map[string]string) string {
	pad := strings.Repeat("  ", depth)
	var clsParts []string
	clsParts = append(clsParts, layerClasses(sp.Classes, jb.doc)...)
	if jb.sheet != nil {
		if sc := jb.sheet.ClassFor(Styled{Name: sp.Name, Tag: sp.Tag, Styles: sp.Styles, StyleOrder: sp.StyleOrder, Classes: sp.Classes}); sc != "" {
			clsParts = append(clsParts, sc)
		}
	}
	clsProp := ""
	if len(clsParts) > 0 {
		clsProp = fmt.Sprintf(` className="%s"`, strings.Join(clsParts, " "))
	}
	open := fmt.Sprintf("%s<%s%s%s%s", pad, sp.Tag, clsProp, jb.formatAttrs(sp.Attrs, sp.AttrOrder), jb.styleToken(Styled{Name: sp.Name, Tag: sp.Tag, Styles: sp.Styles, StyleOrder: sp.StyleOrder}))
	if _, ok := model.VoidTags[sp.Tag]; ok {
		return open + " />"
	}
	text := ""
	if prop, ok := props[sp.Key]; ok {
		text = "{" + prop + "}"
	} else if sp.Text != "" {
		text = "{" + jsonString(sp.Text) + "}"
	}
	if len(sp.Children) == 0 {
		if text != "" {
			return fmt.Sprintf("%s>%s</%s>", open, text, sp.Tag)
		}
		return open + " />"
	}
	lines := []string{open + ">"}
	if text != "" {
		lines = append(lines, pad+"  "+text)
	}
	for _, ch := range sp.Children {
		lines = append(lines, jb.renderSpec(ch, depth+1, props))
	}
	lines = append(lines, fmt.Sprintf("%s</%s>", pad, sp.Tag))
	return strings.Join(lines, "\n")
}

func findComponentNode(t types.ComponentTree, key string) *types.ComponentTree {
	if t.Key == key {
		return &t
	}
	for _, ch := range t.Children {
		if found := findComponentNode(ch, key); found != nil {
			return found
		}
	}
	return nil
}

func (jb *jsxBuilder) render(id string, depth int, addDep func(*jsxComp), self string) string {
	n := jb.doc.Nodes[id]
	if n == nil {
		return ""
	}
	pad := strings.Repeat("  ", depth)
	if inst, ok := jb.declared[id]; ok {
		c := jb.compsMap["declared:"+inst.comp.ID]
		if addDep != nil {
			addDep(c)
		}
		if c.body == "" {
			pMap := jb.slotProps[inst.comp.ID]
			pOrder := jb.slotOrder[inst.comp.ID]
			if len(pOrder) > 0 {
				paramsParts := make([]string, len(pOrder))
				for i, key := range pOrder {
					sp := findComponentNode(inst.comp.Tree, key)
					defText := ""
					if sp != nil {
						defText = sp.Text
					}
					paramsParts[i] = fmt.Sprintf("%s = %s", pMap[key], jsonString(defText))
				}
				c.params = "{ " + strings.Join(paramsParts, ", ") + " }"
			}
			c.body = jb.renderSpec(inst.comp.Tree, 2, pMap)
		}
		var passedBuf strings.Builder
		// Preserve slot order for deterministic prop emission
		for _, key := range jb.slotOrder[inst.comp.ID] {
			pName := jb.slotProps[inst.comp.ID][key]
			if val, has := inst.props[pName]; has {
				if reJSXUnsafeAttr.MatchString(val) {
					fmt.Fprintf(&passedBuf, " %s={%s}", pName, jsonString(val))
				} else {
					fmt.Fprintf(&passedBuf, ` %s="%s"`, pName, val)
				}
			}
		}
		return fmt.Sprintf("%s<%s%s />", pad, c.name, passedBuf.String())
	}

	if id != self && !slices.Contains(jb.roots, id) {
		if comp, ok := jb.compsMap[jb.keyOf(id)]; ok {
			if addDep != nil {
				addDep(comp)
			}
			if comp.body == "" && !comp.rendering && comp.id != "" {
				comp.rendering = true
				comp.body = jb.render(comp.id, 2, comp.addDep, comp.id)
				comp.rendering = false
			}
			return fmt.Sprintf("%s<%s />", pad, comp.name)
		}
	}

	var clsParts []string
	clsParts = append(clsParts, layerClasses(n.Classes, jb.doc)...)
	if jb.sheet != nil {
		if sc := jb.sheet.ClassFor(styledFromLayer(n)); sc != "" {
			clsParts = append(clsParts, sc)
		}
	}
	clsProp := ""
	if len(clsParts) > 0 {
		clsProp = fmt.Sprintf(` className="%s"`, strings.Join(clsParts, " "))
	}
	open := fmt.Sprintf("%s<%s%s%s%s", pad, n.Tag, clsProp, jb.formatAttrs(n.Attrs, n.AttrOrder), jb.styleToken(styledFromLayer(n)))
	if _, ok := model.VoidTags[n.Tag]; ok {
		return open + " />"
	}
	if len(n.Children) == 0 {
		if n.Text != "" {
			return fmt.Sprintf("%s>{%s}</%s>", open, jsonString(n.Text), n.Tag)
		}
		return open + " />"
	}
	lines := []string{open + ">"}
	if n.Text != "" {
		lines = append(lines, pad+"  {"+jsonString(n.Text)+"}")
	}
	for _, cid := range n.Children {
		lines = append(lines, jb.render(cid, depth+1, addDep, self))
	}
	lines = append(lines, fmt.Sprintf("%s</%s>", pad, n.Tag))
	return strings.Join(lines, "\n")
}

func jsxFn(name, body string, exported bool, params string) string {
	prefix := ""
	if exported {
		prefix = "export "
	}
	return fmt.Sprintf("%sfunction %s(%s) {\n  return (\n%s\n  );\n}", prefix, name, params, body)
}

func (jb *jsxBuilder) screen(id string) (string, []*jsxComp) {
	var used []*jsxComp
	usedSet := map[*jsxComp]bool{}
	body := jb.render(id, 2, func(c *jsxComp) {
		if c != nil && !usedSet[c] {
			usedSet[c] = true
			used = append(used, c)
		}
	}, id)
	n := jb.doc.Nodes[id]
	if n == nil {
		return "", used
	}
	return jsxFn(componentName(n.Name), body, true, ""), used
}

func (jb *jsxBuilder) components() []*jsxComp {
	var out []*jsxComp
	for _, c := range jb.compsList {
		if c.body != "" {
			out = append(out, c)
		}
	}
	return out
}

func (jb *jsxBuilder) finishStyles(chunks []string) (string, []string) {
	used := map[string]bool{"styles": true}
	for _, e := range jb.styleEntries {
		if e.count < 2 {
			continue
		}
		hint := reNonAlnum.ReplaceAllString(e.hint, " ")
		hint = reTrailingNumSp.ReplaceAllString(hint, "")
		words := strings.Fields(strings.TrimSpace(hint))
		var camelBuf strings.Builder
		for j, w := range words {
			if j > 0 {
				camelBuf.WriteString(strings.ToUpper(w[:1]) + w[1:])
			} else {
				camelBuf.WriteString(strings.ToLower(w[:1]) + w[1:])
			}
		}
		camel := camelBuf.String()
		base := "style"
		if reLeadAlphaUnder.MatchString(camel) {
			base = camel
		}
		name := base
		i := 2
		for used[name] {
			name = fmt.Sprintf("%s%d", base, i)
			i++
		}
		used[name] = true
		e.name = name
	}
	var sharedLines []string
	for _, e := range jb.styleEntries {
		if e.name != "" {
			sharedLines = append(sharedLines, fmt.Sprintf("  %s: { %s },", e.name, e.inline))
		}
	}
	decl := ""
	if len(sharedLines) > 0 {
		decl = fmt.Sprintf("const styles = {\n%s\n};\n\n", strings.Join(sharedLines, "\n"))
	}
	filled := make([]string, len(chunks))
	for ci, chunk := range chunks {
		filled[ci] = reStyleToken.ReplaceAllStringFunc(chunk, func(tok string) string {
			sub := reStyleToken.FindStringSubmatch(tok)
			idx, _ := strconv.Atoi(sub[1])
			e := jb.styleEntries[idx]
			if e.name != "" {
				return "styles." + e.name
			}
			return "{ " + e.inline + " }"
		})
	}
	return decl, filled
}

// ToJSXOptions configures Service.ToJSX.
type ToJSXOptions struct {
	NodeID    string
	FilesBase *string
	Doc       *types.Doc
	Sheet     *SharedSheet
}

// ToJSX exports nodeID (or active page artboards) as React JSX components.
func (sv *Service) ToJSX(opts ToJSXOptions) (string, error) {
	filesBase := ""
	if opts.FilesBase != nil {
		filesBase = *opts.FilesBase
	}
	state := sv.deps.GetState()
	doc := opts.Doc
	if doc == nil {
		doc = state
	}
	cacheKey := ""
	if opts.Sheet == nil && doc == state {
		cacheKey = sv.cacheKey(doc, "jsx", opts.NodeID, filesBase)
		if hit, ok := sv.cache.Get(cacheKey); ok {
			return hit, nil
		}
	}
	roots, err := exportRoots(opts.NodeID, doc)
	if err != nil {
		return "", err
	}
	jb := newJSXBuilder(doc, roots, opts.Sheet)
	screens := make([]string, len(roots))
	for i, id := range roots {
		screens[i], _ = jb.screen(id)
	}
	comps := jb.components()
	compCodes := make([]string, len(comps))
	for i, c := range comps {
		compCodes[i] = jsxFn(c.name, c.body, false, c.params)
	}
	allChunks := append(compCodes, screens...)
	decl, filled := jb.finishStyles(allChunks)

	header := ""
	if opts.Sheet != nil {
		header = "import \"../tokens.css\";\nimport \"../components.css\";\n\n"
	} else {
		fam := sv.usedFonts(roots, doc)
		usedRoot := usedRootCss(roots, doc)
		rootTxt := strings.ReplaceAll(rootcss.ToText(&usedRoot), "*/", "* /")
		if rootTxt != "" {
			header += fmt.Sprintf("/* Root CSS used by these components; put it in your global stylesheet:\n%s\n*/\n\n", rootTxt)
		}
		if len(fam) > 0 && sv.deps.GetFonts != nil {
			fontCSS := sv.deps.GetFonts().CSS(fonts.CSSOptions{
				Families:  fam,
				BaseURL:   sv.deps.PublicURL,
				FilesBase: opts.FilesBase,
			})
			header += fmt.Sprintf("/* Fonts used: %s. Load them with:\n%s\n*/\n\n", strings.Join(fam, ", "), fontCSS)
		}
	}

	out := header + decl + strings.Join(filled, "\n\n") + "\n"
	if cacheKey != "" {
		sv.cache.Set(cacheKey, out)
	}
	return out, nil
}

// CachedRenderPage returns a cached full render HTML page built via build(bodyHTML, widthCSS).
func (sv *Service) CachedRenderPage(ab string, width *int, build func(bodyHTML, widthCSS string) string) (string, error) {
	doc := sv.deps.GetState()
	cleanW := ""
	if width != nil && *width > 0 {
		cleanW = strconv.Itoa(*width)
	}
	cacheKey := sv.cacheKey(doc, "render", ab, cleanW)
	if hit, ok := sv.cache.Get(cacheKey); ok {
		return hit, nil
	}
	widthCSS := ""
	if cleanW != "" {
		widthCSS = fmt.Sprintf(`body>[data-layer="%s"]{width:%spx!important}`, ab, cleanW)
	}
	empty := ""
	bodyHTML, err := sv.ToHTML(ToHTMLOptions{
		NodeID:   ab,
		FontBase: &empty,
		MarkIds:  true,
	})
	if err != nil {
		return "", err
	}
	out := build(bodyHTML, widthCSS)
	sv.cache.Set(cacheKey, out)
	return out, nil
}

// ExportCode exports either "html" or "jsx" for nodeID.
func (sv *Service) ExportCode(format, nodeID string) (string, error) {
	if format == "" {
		format = "html"
	}
	switch format {
	case "jsx":
		return sv.ToJSX(ToJSXOptions{NodeID: nodeID})
	case "html":
		return sv.ToHTML(ToHTMLOptions{NodeID: nodeID})
	default:
		return "", model.NewHttpError(400, fmt.Sprintf(`Unknown format "%s" (use html or jsx)`, format))
	}
}

// ZipEntry represents one file or directory entry inside an exported zip archive.
type ZipEntry struct {
	Name   string
	Data   []byte
	Text   string
	IsText bool
}

func buildZip(entries []ZipEntry) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		isDir := strings.HasSuffix(e.Name, "/")
		if isDir {
			fh := &zip.FileHeader{
				Name:   e.Name,
				Method: zip.Store,
				Flags:  0,
			}
			fh.SetMode(0o755)
			if _, err := zw.CreateRaw(fh); err != nil {
				return nil, err
			}
			continue
		}
		payload := e.Data
		if e.IsText {
			payload = []byte(e.Text)
		}
		var comp bytes.Buffer
		fw, err := flate.NewWriter(&comp, flate.DefaultCompression)
		if err != nil {
			return nil, err
		}
		if _, err := fw.Write(payload); err != nil {
			_ = fw.Close()
			return nil, err
		}
		if err := fw.Close(); err != nil {
			return nil, err
		}
		fh := &zip.FileHeader{
			Name:               e.Name,
			Method:             zip.Deflate,
			Flags:              0,
			CRC32:              crc32.ChecksumIEEE(payload),
			CompressedSize64:   uint64(comp.Len()),
			UncompressedSize64: uint64(len(payload)),
		}
		fh.SetMode(0o644)
		w, err := zw.CreateRaw(fh)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(comp.Bytes()); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ZipResult holds the downloaded ZIP archive fileName and raw PKZIP bytes.
type ZipResult struct {
	FileName string
	Buffer   []byte
}

type manifestItem struct {
	name     string
	fileBase string
	width    string
	height   string
}

type manifestPage struct {
	name  string
	dir   string
	items []manifestItem
}

// projectEntries builds the files of a project export: per page a folder with one HTML and/or JSX file per
// artboard, shared stylesheets, design tokens, the icon sprite, used uploaded fonts and the assets (only the ones
// the files use when onlyReferencedAssets is set), plus a manifest of the pages for an index.
func (sv *Service) projectEntries(doc *types.Doc, wantHTML, wantJSX, onlyReferencedAssets bool) ([]ZipEntry, []manifestPage, error) {
	var entries []ZipEntry
	usedPageDirs := map[string]bool{"fonts": true, "components": true, "assets": true}
	sheet := newSharedSheet(doc)
	allFamilies := map[string]bool{}
	var allFamilyOrder []string
	var manifest []manifestPage
	docKey := ""
	if wantHTML {
		docKey = screenDocKey(doc)
	}

	var jsx *jsxBuilder
	if wantJSX {
		var allScreenIDs []string
		for _, pid := range doc.Pages {
			if p := doc.Nodes[pid]; p != nil {
				allScreenIDs = append(allScreenIDs, p.Children...)
			}
		}
		jsx = newJSXBuilder(doc, allScreenIDs, sheet)
	}

	for pi, pid := range doc.Pages {
		page := doc.Nodes[pid]
		if page == nil {
			continue
		}
		pageDir := uniqueSlug(usedPageDirs, page.Name, fmt.Sprintf("page-%d", pi+1))
		entries = append(entries, ZipEntry{Name: pageDir + "/"})
		usedFiles := map[string]bool{}
		var items []manifestItem

		for ai, abID := range page.Children {
			ab := doc.Nodes[abID]
			if ab == nil {
				continue
			}
			var body string
			var screenFonts []string
			if wantHTML {
				var err error
				body, screenFonts, err = sv.screens.render(sv, doc, abID, sheet, docKey)
				if err != nil {
					return nil, nil, err
				}
			} else {
				screenFonts = sv.usedFonts([]string{abID}, doc)
			}
			for _, f := range screenFonts {
				if !allFamilies[f] {
					allFamilies[f] = true
					allFamilyOrder = append(allFamilyOrder, f)
				}
			}
			slug := uniqueSlug(usedFiles, ab.Name, fmt.Sprintf("screen-%d", ai+1))
			if wantHTML {
				htmlDoc := fmt.Sprintf(
					"<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>%s · %s</title>\n<link rel=\"stylesheet\" href=\"../tokens.css\">\n<link rel=\"stylesheet\" href=\"../components.css\">\n</head>\n<body>\n%s</body>\n</html>\n",
					EscHtml(ab.Name), EscHtml(doc.Name), body,
				)
				entries = append(entries, ZipEntry{Name: fmt.Sprintf("%s/%s.html", pageDir, slug), Text: htmlDoc, IsText: true})
			}
			if jsx != nil {
				code, screenDeps := jsx.screen(abID)
				var impBuf strings.Builder
				for _, c := range screenDeps {
					fmt.Fprintf(&impBuf, "import { %s } from \"../components/%s.jsx\";\n", c.name, c.name)
				}
				jsxDoc := fmt.Sprintf("import \"../tokens.css\";\nimport \"../components.css\";\n%s\n%s\n", impBuf.String(), code)
				entries = append(entries, ZipEntry{Name: fmt.Sprintf("%s/%s.jsx", pageDir, slug), Text: jsxDoc, IsText: true})
			}
			w := ab.Styles["width"]
			if w == "" {
				w = "auto"
			}
			h := ab.Styles["height"]
			if h == "" {
				h = "auto"
			}
			items = append(items, manifestItem{
				name:     ab.Name,
				fileBase: fmt.Sprintf("%s/%s", pageDir, slug),
				width:    w,
				height:   h,
			})
		}
		manifest = append(manifest, manifestPage{name: page.Name, dir: pageDir, items: items})
	}

	if jsx != nil {
		comps := jsx.components()
		if len(comps) > 0 {
			entries = append(entries, ZipEntry{Name: "components/"})
			for _, c := range comps {
				var impBuf strings.Builder
				for _, d := range c.deps {
					fmt.Fprintf(&impBuf, "import { %s } from \"./%s.jsx\";\n", d.name, d.name)
				}
				sep := ""
				if impBuf.Len() > 0 {
					sep = "\n"
				}
				entries = append(entries, ZipEntry{
					Name:   fmt.Sprintf("components/%s.jsx", c.name),
					Text:   impBuf.String() + sep + jsxFn(c.name, c.body, true, c.params) + "\n",
					IsText: true,
				})
			}
		}
	}

	fontCSS := ""
	if len(allFamilyOrder) > 0 && sv.deps.GetFonts != nil {
		filesBase := "fonts"
		fontCSS = sv.deps.GetFonts().CSS(fonts.CSSOptions{
			Families:  allFamilyOrder,
			FilesBase: &filesBase,
		})
	}
	entries = append(entries, ZipEntry{Name: "tokens.css", Text: sheet.TokensCSS(fontCSS), IsText: true})
	entries = append(entries, ZipEntry{Name: "components.css", Text: sheet.ComponentsCSS(), IsText: true})

	tokensBytes, _ := json.MarshalIndent(designtokens.ExportDesignTokens(doc), "", "  ")
	entries = append(entries, ZipEntry{Name: "tokens.json", Text: string(tokensBytes) + "\n", IsText: true})

	if sprite := iconSprite(doc); sprite != "" {
		entries = append(entries, ZipEntry{Name: "icons.svg", Text: sprite, IsText: true})
	}

	if len(allFamilyOrder) > 0 && sv.deps.GetFonts != nil {
		fontFiles := sv.deps.GetFonts().UploadedFor(allFamilyOrder)
		if len(fontFiles) > 0 {
			entries = append(entries, ZipEntry{Name: "fonts/"})
			for _, f := range fontFiles {
				if data, err := os.ReadFile(f.Path); err == nil {
					entries = append(entries, ZipEntry{Name: "fonts/" + f.File, Data: data})
				}
			}
		}
	}

	// Rewrite /api/assets/<file> (including PUBLIC_URL/api/assets/<file> or localhost/127.0.0.1) to ../assets/<file>
	originAlts := []string{`https?://(?:localhost|127\.0\.0\.1)(?::\d+)?`}
	if pub := strings.TrimRight(sv.deps.PublicURL, "/"); pub != "" {
		originAlts = append([]string{regexp.QuoteMeta(pub)}, originAlts...)
	}
	assetURLRe := regexp.MustCompile(`(^|["'(\s,=])(?:` + strings.Join(originAlts, "|") + `)?/api/assets/([\w.-]+)`)
	referenced := map[string]bool{}
	for i := range entries {
		// Every match contains "/api/assets/", so files without it (most screens) skip the regex.
		if entries[i].IsText && strings.Contains(entries[i].Text, "/api/assets/") {
			entries[i].Text = assetURLRe.ReplaceAllStringFunc(entries[i].Text, func(m string) string {
				sub := assetURLRe.FindStringSubmatch(m)
				referenced[sub[2]] = true
				return sub[1] + "../assets/" + sub[2]
			})
		}
	}

	if sv.deps.DataDir != "" {
		assetDir := filepath.Join(sv.deps.DataDir, "assets", "files")
		if dirEntries, err := os.ReadDir(assetDir); err == nil {
			var names []string
			for _, de := range dirEntries {
				if !de.IsDir() && (!onlyReferencedAssets || referenced[de.Name()]) {
					names = append(names, de.Name())
				}
			}
			slices.Sort(names)
			if len(names) > 0 {
				entries = append(entries, ZipEntry{Name: "assets/"})
				for _, n := range names {
					if data, err := os.ReadFile(filepath.Join(assetDir, n)); err == nil {
						entries = append(entries, ZipEntry{Name: "assets/" + n, Data: data})
					}
				}
			}
		}
	}

	return entries, manifest, nil
}

// ExportProjectZIP exports projectID ("html", "jsx", or "both") as a complete ZIP bundle.
func (sv *Service) ExportProjectZIP(ctx context.Context, projectID, format string) (ZipResult, error) {
	if format == "" {
		format = "html"
	}
	if format != "html" && format != "jsx" && format != "both" {
		return ZipResult{}, model.NewHttpError(400, fmt.Sprintf(`Unknown format "%s" (use html, jsx, or both)`, format))
	}
	getOpen := sv.deps.GetState
	if sv.deps.GetSnapshot != nil {
		getOpen = sv.deps.GetSnapshot
	}
	open := getOpen()
	var doc *types.Doc
	if open != nil && open.ID == projectID {
		doc = open
	} else {
		var err error
		doc, err = sv.deps.ReadProject(ctx, projectID)
		if err != nil {
			return ZipResult{}, err
		}
	}

	wantHTML := format == "html" || format == "both"
	wantJSX := format == "jsx" || format == "both"
	entries, manifest, err := sv.projectEntries(doc, wantHTML, wantJSX, false)
	if err != nil {
		return ZipResult{}, err
	}

	var indexSections []string
	for _, pg := range manifest {
		var listHTML string
		if len(pg.items) > 0 {
			var lis []string
			for _, it := range pg.items {
				linkPart := fmt.Sprintf("<strong>%s</strong>", EscHtml(it.name))
				if wantHTML {
					linkPart = fmt.Sprintf(`<a href="%s.html">%s</a>`, EscHtml(it.fileBase), EscHtml(it.name))
				}
				jsxPart := ""
				if wantJSX {
					jsxPart = fmt.Sprintf(` <a class="jsx" href="%s.jsx">JSX</a>`, EscHtml(it.fileBase))
				}
				lis = append(lis, fmt.Sprintf(`      <li>%s%s <span>%s × %s</span></li>`,
					linkPart, jsxPart, EscHtml(it.width), EscHtml(it.height)))
			}
			listHTML = "<ul>\n" + strings.Join(lis, "\n") + "\n    </ul>"
		} else {
			listHTML = `<p class="empty">No artboards on this page.</p>`
		}
		indexSections = append(indexSections, fmt.Sprintf("  <section>\n    <h2>%s <small>/%s/</small></h2>\n    %s\n  </section>",
			EscHtml(pg.name), EscHtml(pg.dir), listHTML))
	}

	pagePlural := "s"
	if len(manifest) == 1 {
		pagePlural = ""
	}
	indexHTML := fmt.Sprintf(
		"<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n<title>%s — Export</title>\n<style>body{font:14px/1.5 system-ui,sans-serif;max-width:860px;margin:40px auto;padding:0 20px;color:#1d1d1f;background:#fff}h1{margin:0 0 6px;font-size:24px}h2{margin:28px 0 10px;font-size:16px;border-bottom:1px solid #ebebea;padding-bottom:6px}h2 small{color:#8a8a87;font-weight:400;font-family:ui-monospace,monospace;font-size:12px}ul{list-style:none;padding:0;margin:0;display:grid;gap:6px}li{display:flex;align-items:center;gap:10px;padding:8px 12px;border:1px solid #ebebea;border-radius:8px}a{color:#2f5bd3;text-decoration:none;font-weight:500}a:hover{text-decoration:underline}a.jsx{font-family:ui-monospace,monospace;font-size:12px;background:#f4f4f2;padding:2px 6px;border-radius:4px}li span{margin-left:auto;color:#8a8a87;font-family:ui-monospace,monospace;font-size:12px}.empty{color:#8a8a87}</style>\n</head>\n<body>\n<h1>%s</h1>\n<p style=\"color:#8a8a87;margin:0\">%d page%s exported</p>\n%s\n</body>\n</html>\n",
		EscHtml(doc.Name), EscHtml(doc.Name), len(manifest), pagePlural, strings.Join(indexSections, "\n"),
	)
	entries = append([]ZipEntry{{Name: "index.html", Text: indexHTML, IsText: true}}, entries...)

	zipBytes, err := buildZip(entries)
	if err != nil {
		return ZipResult{}, err
	}
	return ZipResult{
		FileName: slugName(doc.Name, "project") + ".zip",
		Buffer:   zipBytes,
	}, nil
}

func isSetMember(m map[string]struct{}, k string) bool {
	_, ok := m[k]
	return ok
}

// RepoFiles returns the readable files a checkpoint commit carries next to the design data, so a project pushed
// to GitHub reads like a project: README.md, one HTML file per artboard in a folder per page, tokens.css,
// components.css, tokens.json, icons.svg, and the fonts and assets those files use. The README names no
// checkpoint or time (the commit carries both), so it only changes when the screens do.
func (sv *Service) RepoFiles(doc *types.Doc) ([]ZipEntry, error) {
	entries, manifest, err := sv.projectEntries(doc, true, false, true)
	if err != nil {
		return nil, err
	}
	out := make([]ZipEntry, 0, len(entries)+1)
	hasIcons := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name, "/") {
			continue
		}
		if e.Name == "icons.svg" {
			hasIcons = true
		}
		out = append(out, e)
	}
	return append([]ZipEntry{{Name: "README.md", Text: repoReadme(doc.Name, manifest, hasIcons), IsText: true}}, out...), nil
}

// mdText escapes the characters that would turn a design name into Markdown or HTML.
func mdText(s string) string {
	r := strings.NewReplacer("\\", "\\\\", "|", "\\|", "*", "\\*", "_", "\\_", "`", "\\`", "[", "\\[", "]", "\\]", "<", "&lt;", ">", "&gt;", "#", "\\#", "\n", " ")
	return r.Replace(s)
}

// mdPath percent-encodes a relative path for a Markdown link.
func mdPath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func repoReadme(project string, manifest []manifestPage, hasIcons bool) string {
	var b strings.Builder
	name := strings.TrimSpace(project)
	if name == "" {
		name = "Untitled"
	}
	fmt.Fprintf(&b, "# %s\n\n", mdText(name))
	b.WriteString("Design files saved by weft. Every checkpoint is a commit, and this folder is kept up to date with the latest one; see the commit history for when each was saved.\n\n")
	b.WriteString("## Screens\n\nOpen any screen's HTML file in a browser to see it.\n")
	for _, pg := range manifest {
		fmt.Fprintf(&b, "\n### %s\n\n", mdText(pg.name))
		if len(pg.items) == 0 {
			b.WriteString("No artboards on this page.\n")
			continue
		}
		b.WriteString("| Screen | Size | File |\n| --- | --- | --- |\n")
		for _, it := range pg.items {
			file := it.fileBase + ".html"
			fmt.Fprintf(&b, "| %s | %s × %s | [%s](%s) |\n", mdText(it.name), mdText(it.width), mdText(it.height), mdText(file), mdPath(file))
		}
	}
	b.WriteString("\n## What's in here\n\n")
	b.WriteString("- **One folder per page**, with an HTML file per screen.\n")
	b.WriteString("- **`tokens.css`**: colours, fonts and other variables. **`components.css`**: the shared classes. **`tokens.json`**: the same tokens as JSON.\n")
	if hasIcons {
		b.WriteString("- **`icons.svg`**: every icon, as one SVG sprite.\n")
	}
	b.WriteString("- **`assets/`** and **`fonts/`**: the images and uploaded fonts the screens use, when there are any.\n")
	b.WriteString("- **`.weft/`**: the editable design data weft reads back when you pull (`project.json` and one file per layer). Edit the design in weft, not these files: the HTML and CSS here are regenerated at every checkpoint.\n")
	return b.String()
}
