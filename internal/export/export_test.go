package export

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rocketonthemoon/weft/internal/assets"
	"github.com/rocketonthemoon/weft/internal/components"
	"github.com/rocketonthemoon/weft/internal/designsystem"
	"github.com/rocketonthemoon/weft/internal/fonts"
	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/htmlimport"
	"github.com/rocketonthemoon/weft/internal/icons"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

func verifySequentialLocalHeaders(t *testing.T, data []byte) {
	t.Helper()
	o := 0
	count := 0
	for o+4 <= len(data) && binary.LittleEndian.Uint32(data[o:o+4]) == 0x04034b50 {
		flags := binary.LittleEndian.Uint16(data[o+6 : o+8])
		if flags&0x8 != 0 {
			t.Fatalf("local header bit 3 data descriptor flag set at offset %d", o)
		}
		method := binary.LittleEndian.Uint16(data[o+8 : o+10])
		size := int(binary.LittleEndian.Uint32(data[o+18 : o+22]))
		nameLen := int(binary.LittleEndian.Uint16(data[o+26 : o+28]))
		extraLen := int(binary.LittleEndian.Uint16(data[o+28 : o+30]))
		start := o + 30 + nameLen + extraLen
		if start+size > len(data) {
			t.Fatalf("sequential local header overrun at offset %d (size=%d)", o, size)
		}
		payload := data[start : start+size]
		if method == 8 {
			rc := flate.NewReader(bytes.NewReader(payload))
			if _, err := io.ReadAll(rc); err != nil {
				_ = rc.Close()
				t.Fatalf("flate.NewReader failed at offset %d: %v", o, err)
			}
			_ = rc.Close()
		}
		o = start + size
		count++
	}
	if count == 0 {
		t.Fatalf("expected at least one local file header")
	}
}

func unzipToMap(t *testing.T, data []byte) map[string]string {
	verifySequentialLocalHeaders(t, data)
	t.Helper()
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("zip.NewReader failed: %v", err)
	}
	out := map[string]string{}
	for _, f := range r.File {
		if strings.HasSuffix(f.Name, "/") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		out[f.Name] = string(b)
	}
	return out
}

func iconSVG(d string) string {
	return fmt.Sprintf(`<svg viewBox="0 0 24 24" width="18" height="18" fill="none"><path d="%s" stroke="#333" stroke-width="2"/></svg>`, d)
}

func TestExportsShareRulesIconsComponentsAndAssets(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	fontLib := fonts.NewLibrary(tmp + "/fonts")
	_ = fontLib.Load()
	assetLib := assets.NewLibrary(tmp + "/assets")
	_ = assetLib.Load()

	doc := model.EmptyProject("p1", "Export Parity")
	tr := history.NewTracker(func() *types.Doc { return &doc })

	mutate := func(_ context.Context, source string, fn func(*types.Doc) (any, error), meta map[string]any) (any, error) {
		tk := tr.BeginTracking()
		res, err := fn(&doc)
		if err != nil {
			tr.RollbackTracking(tk)
			return nil, err
		}
		tr.EndTracking(tk)
		doc.Version++
		return res, nil
	}

	compEng := components.New(components.Deps{
		GetState:  func() *types.Doc { return &doc },
		PeekNodes: tr.PeekNodes,
		TouchNode: tr.Touch,
		GetNode: func(id string) (*types.Layer, error) {
			n := doc.Nodes[id]
			if n == nil {
				return nil, model.NewHttpError(404, "Not found")
			}
			return n, nil
		},
		IsPage:     func(id string) bool { return slices.Contains(doc.Pages, id) },
		SafePageOf: func(id string) string { return doc.RootID },
		NestError:  func(parent *types.Layer, childTag string, artboard bool) string { return "" },
		InsertChild: func(parent *types.Layer, id string, index *int) {
			tr.Touch(parent.ID)
			parent.Children = append(parent.Children, id)
		},
		NextArtboardPosition: func(pageID string) (int, int) { return 0, 0 },
		DefinedClasses:       func(list []string) ([]string, error) { return list, nil },
		Mutate:               mutate,
	})

	ds := designsystem.New(designsystem.Deps{
		GetState:        func() *types.Doc { return &doc },
		TouchNode:       tr.Touch,
		TouchIcons:      tr.TouchIcons,
		TouchComponents: tr.TouchComponents,
		Mutate:          mutate,
	})

	sv := New(Deps{
		GetState:  func() *types.Doc { return &doc },
		GetFonts:  func() *fonts.FontLibrary { return fontLib },
		PublicURL: "http://127.0.0.1:3000",
		DataDir:   tmp,
	})

	addSpec := func(parentID string, sp types.LayerSpec) string {
		sp = icons.ExpandIconSpecs([]types.LayerSpec{sp}, doc.Icons, nil)[0]
		id := model.NewID()
		styles, err := model.MergeStyles(nil, sp.Styles)
		if err != nil {
			t.Fatalf("MergeStyles: %v", err)
		}
		attrs, err := model.MergeAttrs(nil, sp.Attrs, sp.Tag)
		if err != nil {
			t.Fatalf("MergeAttrs: %v", err)
		}
		p := parentID
		doc.Nodes[id] = &types.Layer{
			ID:       id,
			Name:     model.CleanName(sp.Name, sp.Tag),
			Tag:      sp.Tag,
			ParentID: &p,
			Text:     sp.Text,
			Styles:   styles,
			Attrs:    attrs,
			Classes:  sp.Classes,
		}
		doc.Nodes[parentID].Children = append(doc.Nodes[parentID].Children, id)
		return id
	}

	var writeTree func(parentID string, specs []types.LayerSpec)
	writeTree = func(parentID string, specs []types.LayerSpec) {
		for _, sp := range specs {
			nid := addSpec(parentID, sp)
			if len(sp.Children) > 0 {
				writeTree(nid, sp.Children)
			}
		}
	}

	sidebar := fmt.Sprintf(`<aside data-name="Sidebar" style="width:200px;display:flex;flex-direction:column;gap:4px">%s%s%s</aside>`,
		fmt.Sprintf(`<div data-name="Nav item 0" style="display:flex;gap:8px;padding:8px">%s<span style="font-size:14px">Item 0</span></div>`, iconSVG("M0 0L24 24")),
		fmt.Sprintf(`<div data-name="Nav item 1" style="display:flex;gap:8px;padding:8px">%s<span style="font-size:14px">Item 1</span></div>`, iconSVG("M1 0L24 24")),
		fmt.Sprintf(`<div data-name="Nav item 2" style="display:flex;gap:8px;padding:8px">%s<span style="font-size:14px">Item 2</span></div>`, iconSVG("M2 0L24 24")),
	)

	var abIDs []string
	for _, name := range []string{"Home", "Billing"} {
		abID := model.NewID()
		p := doc.RootID
		doc.Nodes[abID] = &types.Layer{
			ID:       abID,
			Name:     name,
			Tag:      "div",
			ParentID: &p,
			Styles:   types.StyleMap{"width": "800px", "height": "600px", "position": "absolute", "left": "0px", "top": "0px"},
			Attrs:    types.StyleMap{},
		}
		doc.Nodes[doc.RootID].Children = append(doc.Nodes[doc.RootID].Children, abID)
		specs, _ := htmlimport.HTMLToSpecs(fmt.Sprintf(`%s<main data-name="Main" style="padding:24px"><h1 style="font-size:24px">%s</h1>%s</main>`,
			sidebar, name, iconSVG("M0 0L24 24")))
		writeTree(abID, specs)
		abIDs = append(abIDs, abID)
	}

	// 1. HTML export deduplicates rules & <symbol> sprites
	html, err := sv.ExportCode("html", doc.RootID)
	if err != nil {
		t.Fatalf("ExportCode html: %v", err)
	}
	navRe := regexp.MustCompile(`\{\n {2}display: flex;\n {2}gap: 8px;\n {2}padding: 8px;\n\}`)
	if got := len(navRe.FindAllString(html, -1)); got != 1 {
		t.Fatalf("expected 1 shared nav rule, got %d\n%s", got, html)
	}
	if strings.Count(html, "<symbol ") != 3 || strings.Count(html, "M0 0L24 24") != 1 {
		t.Fatalf("expected 3 symbols and M0 path once:\n%s", html)
	}
	if got := len(regexp.MustCompile(`<use href="#icon-\d+"/>`).FindAllString(html, -1)); got != 8 {
		t.Fatalf("expected 8 <use> refs, got %d", got)
	}

	// 2. Render page never uses <use> / <symbol>
	renderPage, err := sv.CachedRenderPage(abIDs[0], nil, func(bodyHTML, widthCSS string) string {
		return bodyHTML
	})
	if err != nil || strings.Contains(renderPage, "<use ") || strings.Contains(renderPage, "<symbol ") || !strings.Contains(renderPage, `data-layer="`) {
		t.Fatalf("unexpected renderPage (err=%v):\n%s", err, renderPage)
	}

	// 3. JSX export extracts shared Sidebar + Icon components and styles.navItem
	jsx, err := sv.ExportCode("jsx", doc.RootID)
	if err != nil {
		t.Fatalf("ExportCode jsx: %v", err)
	}
	if !strings.HasPrefix(jsx, "const styles = {\n") ||
		!strings.Contains(jsx, `navItem: { display: "flex", gap: "8px", padding: "8px" },`) ||
		strings.Count(jsx, "style={styles.navItem}") != 3 ||
		strings.Count(jsx, "function Sidebar()") != 1 ||
		strings.Count(jsx, "<Sidebar />") != 2 ||
		!strings.Contains(jsx, "function Icon()") ||
		!strings.Contains(jsx, "export function Home()") ||
		!strings.Contains(jsx, "export function Billing()") {
		t.Fatalf("unexpected JSX:\n%s", jsx)
	}

	// 4. ZIP bundle + registered icons + declared PromoCard component + asset rewrite
	if _, err := ds.RegisterIcons(context.Background(), designsystem.RegisterIconsOptions{
		Name: "bell",
		SVG:  `<svg viewBox="0 0 16 16" fill="none"><path d="M8 2a4 4 0 00-4 4v3l-1 2h10l-1-2V6a4 4 0 00-4-4z" stroke="#444"/></svg>`,
	}, "mcp"); err != nil {
		t.Fatalf("RegisterIcons: %v", err)
	}
	if _, err := compEng.Create(context.Background(), components.CreateOptions{
		Name: "promo-card",
		HTML: `<div style="padding:12px;border:1px solid #ddd"><h3 data-slot="title" style="margin:0">Title</h3><p data-slot="body-copy">Body text</p></div>`,
	}, "mcp"); err != nil {
		t.Fatalf("Create component: %v", err)
	}
	promoAB := model.NewID()
	pRoot := doc.RootID
	doc.Nodes[promoAB] = &types.Layer{
		ID:       promoAB,
		Name:     "Promos",
		Tag:      "div",
		ParentID: &pRoot,
		Styles:   types.StyleMap{"width": "400px", "height": "600px"},
		Attrs:    types.StyleMap{},
	}
	doc.Nodes[doc.RootID].Children = append(doc.Nodes[doc.RootID].Children, promoAB)
	for _, ov := range []components.Overrides{
		{"title": "First"},
		nil,
		{"body-copy": `Say "hi" & bye`},
		{"root": map[string]any{"styles": map[string]any{"padding": "20px"}}},
	} {
		if _, err := compEng.Instantiate(context.Background(), components.InstantiateOptions{
			Component: "promo-card",
			ParentID:  promoAB,
			Overrides: ov,
		}, "mcp"); err != nil {
			t.Fatalf("Instantiate component: %v", err)
		}
	}

	promoJSX, err := sv.ExportCode("jsx", promoAB)
	if err != nil {
		t.Fatalf("ExportCode promo jsx: %v", err)
	}
	if !strings.Contains(promoJSX, `function PromoCard({ title = "Title", bodyCopy = "Body text" })`) ||
		!strings.Contains(promoJSX, `<PromoCard title="First" />`) ||
		!strings.Contains(promoJSX, `<PromoCard />`) ||
		!strings.Contains(promoJSX, `<PromoCard bodyCopy={"Say \"hi\" & bye"} />`) ||
		strings.Count(promoJSX, "<PromoCard") != 3 {
		t.Fatalf("unexpected PromoCard JSX:\n%s", promoJSX)
	}

	// Upload asset and verify URL rewrite in ZIP
	asset, err := assetLib.AddUpload(assets.AddUploadOptions{
		FileName: "bg.png",
		Data:     []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a},
	})
	if err != nil {
		t.Fatalf("AddUpload asset: %v", err)
	}
	addSpec(promoAB, types.LayerSpec{
		Tag:   "img",
		Attrs: map[string]any{"src": "http://127.0.0.1:3000/api/assets/" + asset.File, "alt": "full"},
	})

	zipRes, err := sv.ExportProjectZIP(ctx, doc.ID, "both")
	if err != nil {
		t.Fatalf("ExportProjectZIP: %v", err)
	}
	files := unzipToMap(t, zipRes.Buffer)
	if !strings.HasPrefix(files["components/Sidebar.jsx"], `import { Icon } from "./Icon.jsx";`) ||
		!strings.Contains(files["components/PromoCard.jsx"], `export function PromoCard({ title = "Title", bodyCopy = "Body text" })`) ||
		!strings.Contains(files["icons.svg"], `id="icon-bell"`) ||
		files["tokens.json"] == "" ||
		!strings.Contains(files["page-1/promos.html"], `src="../assets/`+asset.File+`"`) ||
		files["assets/"+asset.File] == "" {
		t.Fatalf("ZIP verification failed; keys=%v", func() []string {
			var ks []string
			for k := range files {
				ks = append(ks, k)
			}
			return ks
		}())
	}

	// Root CSS targeting SVG disables <use> sharing
	doc.RootCss.Rules = append(doc.RootCss.Rules, types.RootCssRule{
		Selector: ".nav:hover path",
		Styles:   map[string]string{"stroke": "red"},
	})
	doc.Version++
	htmlNoUse, err := sv.ExportCode("html", doc.RootID)
	if err != nil {
		t.Fatalf("ExportCode noUse: %v", err)
	}
	if strings.Contains(htmlNoUse, "<use ") || strings.Contains(htmlNoUse, "<symbol ") || strings.Count(htmlNoUse, "M0 0L24 24") != 4 {
		t.Fatalf("expected SVG sprite disabled when root CSS targets path")
	}
}
