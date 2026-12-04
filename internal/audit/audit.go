// Package audit provides pure WCAG contrast/font helpers and the Chrome DOM audit evaluation script.
package audit

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var GenericFontFamilies = map[string]struct{}{
	"system-ui": {}, "sans-serif": {}, "serif": {}, "monospace": {}, "cursive": {}, "fantasy": {},
	"ui-sans-serif": {}, "ui-serif": {}, "ui-monospace": {}, "ui-rounded": {},
	"emoji": {}, "math": {}, "fangsong": {}, "-apple-system": {}, "blinkmacsystemfont": {},
	"inherit": {}, "initial": {}, "unset": {}, "revert": {},
}

// Rgba represents an RGBA color with channels R, G, B in [0, 255] and alpha A in [0, 1].
type Rgba struct {
	R float64 `json:"r"`
	G float64 `json:"g"`
	B float64 `json:"b"`
	A float64 `json:"a"`
}

var reRgbaColor = regexp.MustCompile(`(?i)^rgba?\(\s*([\d.]+)\s*[,\s]\s*([\d.]+)\s*[,\s]\s*([\d.]+)(?:\s*[,/]\s*([\d.]+))?\s*\)$`)

// ExtractCustomFontFamilies extracts non-generic font family names in declaration order.
func ExtractCustomFontFamilies(fontFamilyCSS string) []string {
	out := []string{}
	seen := map[string]struct{}{}
	for _, raw := range strings.Split(fontFamilyCSS, ",") {
		clean := strings.TrimSpace(raw)
		if len(clean) >= 2 && ((clean[0] == '\'' && clean[len(clean)-1] == '\'') || (clean[0] == '"' && clean[len(clean)-1] == '"')) {
			clean = clean[1 : len(clean)-1]
		} else {
			clean = strings.Trim(clean, `'"`)
		}
		clean = strings.TrimSpace(clean)
		if clean == "" {
			continue
		}
		if _, isGen := GenericFontFamilies[strings.ToLower(clean)]; isGen {
			continue
		}
		if _, ok := seen[clean]; !ok {
			seen[clean] = struct{}{}
			out = append(out, clean)
		}
	}
	return out
}

// ParseRgbaColor parses an `rgb(...)` or `rgba(...)` CSS color string.
func ParseRgbaColor(css string) *Rgba {
	m := reRgbaColor.FindStringSubmatch(strings.TrimSpace(css))
	if m == nil {
		return nil
	}
	r, errR := strconv.ParseFloat(m[1], 64)
	g, errG := strconv.ParseFloat(m[2], 64)
	b, errB := strconv.ParseFloat(m[3], 64)
	if errR != nil || errG != nil || errB != nil {
		return nil
	}
	a := 1.0
	if m[4] != "" {
		parsedA, errA := strconv.ParseFloat(m[4], 64)
		if errA != nil {
			return nil
		}
		a = parsedA
	}
	clamp := func(v, lo, hi float64) float64 {
		return math.Max(lo, math.Min(hi, v))
	}
	return &Rgba{
		R: clamp(r, 0, 255),
		G: clamp(g, 0, 255),
		B: clamp(b, 0, 255),
		A: clamp(a, 0, 1),
	}
}

// BlendColor composites a foreground RGBA color over a background RGBA color.
func BlendColor(fg, bg Rgba) Rgba {
	a := fg.A
	if a >= 0.999 {
		return Rgba{R: fg.R, G: fg.G, B: fg.B, A: 1}
	}
	inv := 1 - a
	return Rgba{
		R: fg.R*a + bg.R*inv,
		G: fg.G*a + bg.G*inv,
		B: fg.B*a + bg.B*inv,
		A: a + bg.A*inv,
	}
}

// RelativeLuminance computes the WCAG relative luminance of an RGB color.
func RelativeLuminance(c Rgba) float64 {
	chanLum := func(val float64) float64 {
		v := val / 255.0
		if v <= 0.03928 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*chanLum(c.R) + 0.7152*chanLum(c.G) + 0.0722*chanLum(c.B)
}

func resolveRgba(v any) *Rgba {
	switch x := v.(type) {
	case string:
		return ParseRgbaColor(x)
	case Rgba:
		c := x
		return &c
	case *Rgba:
		return x
	default:
		return nil
	}
}

// ContrastRatio calculates the WCAG contrast ratio (rounded to 2 decimals) between fg and bg (string or Rgba).
func ContrastRatio(fgVal, bgVal any) *float64 {
	fg := resolveRgba(fgVal)
	bg := resolveRgba(bgVal)
	if fg == nil || bg == nil {
		return nil
	}
	composited := *fg
	if fg.A < 0.999 {
		composited = BlendColor(*fg, *bg)
	}
	l1 := RelativeLuminance(composited)
	l2 := RelativeLuminance(*bg)
	lighter := math.Max(l1, l2)
	darker := math.Min(l1, l2)
	ratio := math.Round(((lighter+0.05)/(darker+0.05))*100) / 100
	return &ratio
}

var reLeadingFloat = regexp.MustCompile(`^[+-]?(?:\d+\.?\d*|\.\d+)`)

func parseFloatPrefix(s string) float64 {
	m := reLeadingFloat.FindString(strings.TrimSpace(s))
	if m == "" {
		return 0
	}
	f, err := strconv.ParseFloat(m, 64)
	if err != nil {
		return 0
	}
	return f
}

// IsLargeText reports whether a font size & weight qualify as WCAG "large text".
func IsLargeText(fontSizePx, fontWeight string) bool {
	size := parseFloatPrefix(fontSizePx)
	weight := parseFloatPrefix(fontWeight)
	if weight == 0 {
		weight = 400
	}
	return size >= 24 || (size >= 18.66 && weight >= 700)
}

// DomAuditOptions configures BuildDomAuditScript.
type DomAuditOptions struct {
	ArtboardID      string
	Width           int
	CheckContrast   bool
	CheckTapTargets *bool
	// LayerAttr is the attribute holding each layer's id: "data-layer" on the render page (the default),
	// "data-node-id" on the editor canvas.
	LayerAttr string
}

// BuildDomAuditScript generates the browser-side evaluation script for auditing a rendered artboard inside headless Chrome.
func BuildDomAuditScript(opts DomAuditOptions) string {
	return "(" + BuildDomAuditFunction(opts) + ")(1)"
}

// BuildDomAuditFunction returns the audit as a JavaScript function expression taking the page's CSS scale.
// Headless Chrome calls it with 1. An editor tab calls it with its zoom, because the canvas is scaled by a
// transform and getBoundingClientRect reports scaled boxes; dividing by the zoom gives design pixels.
func BuildDomAuditFunction(opts DomAuditOptions) string {
	tapEnabled := opts.Width <= 480
	if opts.CheckTapTargets != nil {
		tapEnabled = *opts.CheckTapTargets
	}
	genericList := make([]string, 0, len(GenericFontFamilies))
	for k := range GenericFontFamilies {
		genericList = append(genericList, k)
	}
	sort.Strings(genericList)
	genericJSON, _ := json.Marshal(genericList)
	artboardJSON, _ := json.Marshal(opts.ArtboardID)
	attr := opts.LayerAttr
	if attr == "" {
		attr = "data-layer"
	}
	attrJSON, _ := json.Marshal(attr)
	sel := fmt.Sprintf(`[%s="%s"], .layer-%s`, attr, opts.ArtboardID, opts.ArtboardID)
	if attr != "data-layer" {
		sel = fmt.Sprintf(`[%s="%s"]`, attr, opts.ArtboardID)
	}
	selJSON, _ := json.Marshal(sel)

	return fmt.Sprintf(`((S) => {
    S = S > 0 ? S : 1;
    const rectOf = (el) => {
      const r = el.getBoundingClientRect();
      return { left: r.left / S, top: r.top / S, right: r.right / S, bottom: r.bottom / S, width: r.width / S, height: r.height / S };
    };
    const ATTR = %s;
    const GENERIC = new Set(%s);
    const parseRgba = (s) => {
      const m = /^rgba?\(\s*([\d.]+)\s*[,\s]\s*([\d.]+)\s*[,\s]\s*([\d.]+)(?:\s*[,\/]\s*([\d.]+))?\s*\)$/i.exec(String(s || "").trim());
      if (!m) return null;
      return { r: +m[1], g: +m[2], b: +m[3], a: m[4] === undefined ? 1 : +m[4] };
    };
    const blend = (fg, bg) => {
      const a = fg.a ?? 1;
      if (a >= 0.999) return { r: fg.r, g: fg.g, b: fg.b, a: 1 };
      const inv = 1 - a;
      return { r: fg.r * a + bg.r * inv, g: fg.g * a + bg.g * inv, b: fg.b * a + bg.b * inv, a: a + (bg.a ?? 1) * inv };
    };
    const lum = ({ r, g, b }) => {
      const ch = (c) => { const v = c / 255; return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4); };
      return 0.2126 * ch(r) + 0.7152 * ch(g) + 0.0722 * ch(b);
    };
    const ratioOf = (fg, bg) => {
      const c = fg.a < 0.999 ? blend(fg, bg) : fg;
      const l1 = lum(c), l2 = lum(bg);
      return Number(((Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05)).toFixed(2));
    };
    // A computed background-image's colors when it is only gradients (rgb()/rgba() stops), else null.
    const gradientStops = (img) => {
      if (/url\(/i.test(img) || !/gradient\(/i.test(img)) return null;
      const stops = [];
      for (const m of img.matchAll(/rgba?\([^)]*\)/gi)) {
        const c = parseRgba(m[0]);
        if (c) stops.push(c);
      }
      // Other color syntaxes (oklch(), color()) aren't parsed: unknown rather than wrong.
      const named = img.replace(/rgba?\([^)]*\)/gi, "").match(/\b(?:oklch|oklab|lab|lch|color|hsla?|hwb)\(/i);
      return stops.length && !named ? stops : null;
    };

    const AB_ID = %s;
    const root = document.querySelector(%s);
    if (!root) return { error: "Artboard not found in rendered DOM" };
    const rootRect = rectOf(root);
    const rootCs = getComputedStyle(root);
    const layers = [root, ...root.querySelectorAll("[" + ATTR + "]")];

    const brokenImages = [];
    const overflows = [];
    const missingGlyphs = [];
    const tapTargets = [];
    const lowContrast = [];
    const overlaps = [];
    const stacking = [];
    let overlapsTruncated = false;
    let stackingTruncated = false;
    const MAX_SIBS = 200;
    const MAX_FINDINGS = 25;
    const MAX_OVERLAP_LAYERS = 1000;
    const INTERACTIVE_SEL = "a,button,input,select,textarea,summary,[role=button],[role=link],[tabindex]";
    const fontRefs = new Map();
    const loadedFaces = new Map();
    const glyphCanvas = document.createElement("canvas");
    glyphCanvas.width = 64;
    glyphCanvas.height = 48;
    const glyphCtx = glyphCanvas.getContext("2d", { willReadFrequently: true });
    const notdefCache = new Map();
    const glyphCache = new Map();
    const segmenter = typeof Intl !== "undefined" && Intl.Segmenter ? new Intl.Segmenter("en", { granularity: "grapheme" }) : null;
    const SKIP_GLYPH_RE = /^(?:[\s\p{Z}\p{Cc}\p{Cf}\p{Cs}\uFE00-\uFE0F\u2800\u3164\uFFA0]|[\u{E0100}-\u{E01EF}])+$/u;
    const glyphSig = (fontSpec, ch) => {
      if (!glyphCtx) return null;
      glyphCtx.clearRect(0, 0, 64, 48);
      glyphCtx.font = fontSpec;
      glyphCtx.textBaseline = "middle";
      glyphCtx.fillStyle = "#000";
      glyphCtx.fillText(ch, 8, 24);
      const w = glyphCtx.measureText(ch).width;
      const data = glyphCtx.getImageData(0, 0, 64, 48).data;
      let nonZero = 0, hash = 2166136261;
      for (let i = 3; i < data.length; i += 4) {
        const a = data[i];
        if (a) nonZero++;
        hash = Math.imul(hash ^ a, 16777619) >>> 0;
      }
      return { w, nonZero, hash };
    };
    const getNotdef = (fontSpec) => {
      if (notdefCache.has(fontSpec)) return notdefCache.get(fontSpec);
      const s1 = glyphSig(fontSpec, "\uFFFF");
      const s2 = glyphSig(fontSpec, "\uFDD0");
      const valid = s1 && s2 && s1.nonZero > 0 && s1.nonZero === s2.nonZero && s1.hash === s2.hash && Math.abs(s1.w - s2.w) < 0.05 ? s1 : null;
      notdefCache.set(fontSpec, valid);
      return valid;
    };
    const forOverlap = [];
    const parentMeta = new Map();
    let domOrder = 0;
    for (const face of document.fonts) {
      const fam = String(face.family || "").replace(/^['"]|['"]$/g, "").trim().toLowerCase();
      if (!fam) continue;
      const prev = loadedFaces.get(fam);
      if (face.status === "loaded") loadedFaces.set(fam, "loaded");
      else if (!prev) loadedFaces.set(fam, face.status);
    }

    for (const el of layers) {
      const order = domOrder++;
      const nodeId = el.getAttribute(ATTR) || AB_ID;
      const tag = el.tagName.toLowerCase();
      if (el.closest("svg") && tag !== "svg") continue;

      if (tag === "img") {
        if (!el.complete || el.naturalWidth === 0) {
          brokenImages.push({ nodeId, src: el.getAttribute("src") || "", alt: el.getAttribute("alt") || "" });
        }
      }

      const rect = rectOf(el);
      const cs = getComputedStyle(el);
      if (rect.width >= 1 && rect.height >= 1 && cs.visibility !== "hidden" && Number(cs.opacity) > 0) {
        if (forOverlap.length >= MAX_OVERLAP_LAYERS) {
          overlapsTruncated = true;
          stackingTruncated = true;
        } else {
        const pe = el.parentElement;
        const parentId = pe?.getAttribute(ATTR) || null;
        if (parentId && pe && !parentMeta.has(parentId)) {
          const pRect = rectOf(pe);
          const pCs = getComputedStyle(pe);
          const isFlexOrGrid = pCs.display === "flex" || pCs.display === "inline-flex" || pCs.display === "grid" || pCs.display === "inline-grid";
          parentMeta.set(parentId, { width: pRect.width, height: pRect.height, isFlexOrGrid });
        }
        const isInteractive = el.matches(INTERACTIVE_SEL) || Boolean(el.querySelector(INTERACTIVE_SEL));
        const hasAnyText = Boolean((el.textContent || "").trim());
        forOverlap.push({
          nodeId,
          rect,
          zIndex: cs.zIndex,
          position: cs.position,
          parentId,
          domOrder: order,
          isInteractive,
          hasAnyText,
          ariaHidden: el.getAttribute("aria-hidden") === "true",
          pointerEvents: cs.pointerEvents,
        });
        }
      }
      if (rect.width >= 1 || rect.height >= 1) {
        const checkBox = cs.display !== "inline" && tag !== "svg";
        const truncatedX = (cs.overflowX === "hidden" || cs.overflowX === "clip") && /\bellipsis\b/.test(cs.textOverflow || "");
        const horizOverflow = checkBox && !truncatedX && cs.overflowX !== "auto" && cs.overflowX !== "scroll" && el.scrollWidth > el.clientWidth + 1;
        const clippedX = checkBox && !truncatedX && (cs.overflowX === "hidden" || cs.overflowX === "clip") && el.scrollWidth > el.clientWidth + 2;
        const clippedY = checkBox && (cs.overflowY === "hidden" || cs.overflowY === "clip") && el.scrollHeight > el.clientHeight + 2;
        const childOutOfArtboard = el !== root && rect.right > rootRect.right + 2 && (rootCs.overflowX === "hidden" || rootCs.overflowX === "clip");
        if (horizOverflow || clippedX || clippedY || childOutOfArtboard) {
          overflows.push({
            nodeId,
            tag,
            type: childOutOfArtboard ? "exceeds-artboard-width" : horizOverflow ? "horizontal-overflow" : "clipped",
            scrollWidth: Math.round(el.scrollWidth),
            clientWidth: Math.round(el.clientWidth),
            scrollHeight: Math.round(el.scrollHeight),
            clientHeight: Math.round(el.clientHeight),
          });
        }
      }

      const directText = [...el.childNodes].filter((c) => c.nodeType === 3).map((c) => c.nodeValue || "").join("");
      const hasDirectText = Boolean(directText.trim());
      if (hasDirectText || tag === "button" || tag === "a") {
        const rawFamilies = String(cs.fontFamily || "").split(",").map((f) => f.trim().replace(/^['"]|['"]$/g, "").trim()).filter(Boolean);
        for (const fam of rawFamilies) {
          const lower = fam.toLowerCase();
          if (GENERIC.has(lower)) break;
          if (!fontRefs.has(fam)) fontRefs.set(fam, new Set());
          fontRefs.get(fam).add(nodeId);
        }
      }

      if (hasDirectText && cs.visibility !== "hidden" && Number(cs.opacity) > 0 && glyphCtx && missingGlyphs.length < MAX_FINDINGS) {
        const fontSpec = `+"`${cs.fontStyle || \"normal\"} ${cs.fontWeight || \"400\"} 32px ${cs.fontFamily || \"sans-serif\"}`"+`;
        const seenG = new Set();
        const iter = segmenter ? [...segmenter.segment(directText)].map((s) => s.segment) : [...directText];
        for (const g of iter) {
          if (seenG.has(g) || SKIP_GLYPH_RE.test(g)) continue;
          seenG.add(g);
          const ck = fontSpec + "\0" + g;
          let isTofu = glyphCache.get(ck);
          if (isTofu === undefined) {
            const nd = getNotdef(fontSpec);
            if (!nd) {
              isTofu = false;
            } else {
              const gs = glyphSig(fontSpec, g);
              isTofu = Boolean(gs && gs.nonZero === nd.nonZero && gs.hash === nd.hash && Math.abs(gs.w - nd.w) < 0.05);
            }
            glyphCache.set(ck, isTofu);
          }
          if (isTofu) {
            const codepoint = [...g].map((ch) => "U+" + ch.codePointAt(0).toString(16).toUpperCase().padStart(4, "0")).join("+");
            missingGlyphs.push({
              nodeId,
              char: g,
              codepoint,
              fontFamily: cs.fontFamily,
              text: directText.trim().slice(0, 40),
            });
            if (missingGlyphs.length >= MAX_FINDINGS) break;
          }
        }
      }

      if (%t && (tag === "button" || tag === "a") && cs.visibility !== "hidden" && rect.width > 0 && rect.height > 0) {
        if (rect.width < 44 || rect.height < 44) {
          tapTargets.push({ nodeId, tag, width: Math.round(rect.width), height: Math.round(rect.height), minRecommended: 44 });
        }
      }

      if (%t && hasDirectText && cs.visibility !== "hidden" && Number(cs.opacity) > 0) {
        const fg = parseRgba(cs.color);
        // The backdrop behind the text, top layer first: each element's background-image above its
        // background-color. A gradient's color stops are all possible backdrops; an image (url) is unknown.
        const layers = [];
        if (fg) {
          for (let p = el; p && p.nodeType === 1; p = p.parentElement) {
            const pcs = getComputedStyle(p);
            const img = pcs.backgroundImage;
            if (img && img !== "none") layers.push(gradientStops(img));
            const bg = parseRgba(pcs.backgroundColor);
            if (bg && bg.a > 0) layers.push([bg]);
            if (p === root) break;
          }
        }
        // Compose from the bottom up; null while the backdrop is unknown (an image nothing opaque covers).
        let backdrops = [{ r: 255, g: 255, b: 255, a: 1 }];
        for (let i = layers.length - 1; i >= 0; i--) {
          const layer = layers[i];
          if (!layer) { backdrops = null; continue; }
          if (!backdrops) {
            if (layer.every((c) => c.a >= 0.999)) backdrops = [];
            else continue;
          }
          const next = new Map();
          for (const c of layer) {
            for (const b of backdrops.length ? backdrops : [c]) {
              const m = blend(c, b);
              next.set([m.r, m.g, m.b].map(Math.round).join(","), m);
            }
          }
          backdrops = [...next.values()].slice(0, 32);
        }
        if (fg && backdrops && backdrops.length) {
          // A gradient behind text: report the stop it reads worst against.
          const ratio = Math.min(...backdrops.map((b) => ratioOf(fg, b)));
          const fs = parseFloat(cs.fontSize) || 16;
          const fw = parseFloat(cs.fontWeight) || 400;
          const large = fs >= 24 || (fs >= 18.66 && fw >= 700);
          const required = large ? 3 : 4.5;
          if (ratio < required) {
            lowContrast.push({
              nodeId,
              ratio,
              required,
              fontSize: cs.fontSize,
              color: cs.color,
              ...(backdrops.length > 1 ? { onGradient: true } : {}),
              text: el.textContent.trim().slice(0, 40),
            });
          }
        }
      }
    }

    {
      const byParent = new Map();
      for (const r of forOverlap) {
        if (!r.parentId) continue;
        let arr = byParent.get(r.parentId);
        if (!arr) byParent.set(r.parentId, arr = []);
        arr.push(r);
      }
      const stackKey = (x, pm) => {
        const n = x.zIndex !== "auto" && (x.position !== "static" || pm.isFlexOrGrid) ? Number(x.zIndex) : NaN;
        const ez = Number.isFinite(n) ? n : null;
        if (ez !== null && ez < 0) return [0, ez, x.domOrder];
        if (x.position === "static" && ez === null) return [1, 0, x.domOrder];
        if (ez === null || ez === 0) return [2, 0, x.domOrder];
        return [3, ez, x.domOrder];
      };
      const paintsBehind = (back, front, pm) => {
        const bk = stackKey(back, pm);
        const fk = stackKey(front, pm);
        if (bk[0] !== fk[0]) return bk[0] < fk[0];
        if (bk[1] !== fk[1]) return bk[1] < fk[1];
        return bk[2] < fk[2];
      };
      const isBackdropLayer = (x, pm) => {
        if (x.isInteractive || x.hasAnyText) return false;
        const coversParent = pm && pm.width >= 1 && pm.height >= 1 && x.rect.width >= pm.width * 0.85 && x.rect.height >= pm.height * 0.85;
        if (coversParent) return true;
        return (x.position === "absolute" || x.position === "fixed") && (x.ariaHidden || x.pointerEvents === "none");
      };
      const OVERLAP_THRESHOLD = 100;
      let capped = false;
      for (const [parentId, sibs] of byParent) {
        if (capped) break;
        const pm = parentMeta.get(parentId) || { width: 0, height: 0, isFlexOrGrid: false };
        if (sibs.length > MAX_SIBS) { overlapsTruncated = true; stackingTruncated = true; }
        const n = Math.min(sibs.length, MAX_SIBS);
        for (let i = 0; i < n; i++) {
          if (capped) break;
          const a = sibs[i];
          for (let j = i + 1; j < n; j++) {
            if (overlaps.length >= MAX_FINDINGS) { overlapsTruncated = true; stackingTruncated = true; capped = true; break; }
            const b = sibs[j];
            const ax2 = a.rect.left + a.rect.width, ay2 = a.rect.top + a.rect.height;
            const bx2 = b.rect.left + b.rect.width, by2 = b.rect.top + b.rect.height;
            const ix1 = Math.max(a.rect.left, b.rect.left);
            const iy1 = Math.max(a.rect.top, b.rect.top);
            const ix2 = Math.min(ax2, bx2);
            const iy2 = Math.min(ay2, by2);
            const iw = Math.max(0, ix2 - ix1);
            const ih = Math.max(0, iy2 - iy1);
            const area = iw * ih;
            if (area < OVERLAP_THRESHOLD) continue;
            if ((isBackdropLayer(a, pm) && paintsBehind(a, b, pm)) || (isBackdropLayer(b, pm) && paintsBehind(b, a, pm))) {
              continue;
            }
            const fullyContained = (a.rect.width - iw < 0.5 && a.rect.height - ih < 0.5) || (b.rect.width - iw < 0.5 && b.rect.height - ih < 0.5);
            overlaps.push({ a: a.nodeId, b: b.nodeId, parentId, area: Math.round(area), type: fullyContained ? "fully-overlapped" : "partial" });
            if (a.zIndex !== "auto" || b.zIndex !== "auto") {
              stacking.push({ a: a.nodeId, b: b.nodeId, parentId, area: Math.round(area), aZ: a.zIndex, bZ: b.zIndex });
            }
          }
        }
      }
    }

    const missingFonts = [];
    if (fontRefs.size) {
      const ctx = document.createElement("canvas").getContext("2d");
      const sample = "mmmmmmmmmmlliWWii123456";
      const baseW = ctx ? ["monospace", "sans-serif", "serif"].map((g) => { ctx.font = `+"`72px ${g}`"+`; return ctx.measureText(sample).width; }) : [];
      for (const [fam, nodeSet] of fontRefs) {
        const lower = fam.toLowerCase();
        const faceStatus = loadedFaces.get(lower);
        let ok = faceStatus === "loaded";
        if (!ok && faceStatus === undefined) {
          const escaped = fam.replace(/"/g, "");
          const fontCheck = document.fonts.check(`+"`16px \"${escaped}\"`"+`);
          if (ctx && fontCheck) {
            const fallbacks = ["monospace", "sans-serif", "serif"];
            ok = fallbacks.some((g, idx) => {
              ctx.font = `+"`72px \"${escaped}\", ${g}`"+`;
              return Math.abs(ctx.measureText(sample).width - baseW[idx]) > 0.1;
            });
          }
        }
        if (!ok) {
          missingFonts.push({ family: fam, status: faceStatus || "not-loaded", nodeIds: [...nodeSet].slice(0, 10) });
        }
      }
    }

    const summary = {
      brokenImages: brokenImages.length,
      overflows: overflows.length,
      missingFonts: missingFonts.length,
      missingGlyphs: missingGlyphs.length,
      tapTargets: tapTargets.length,
      lowContrast: lowContrast.length,
      overlaps: overlaps.length,
      stacking: stacking.length,
    };
    const ok = brokenImages.length === 0 && overflows.length === 0 && missingFonts.length === 0 && missingGlyphs.length === 0 && tapTargets.length === 0 && lowContrast.length === 0;
    return {
      ok,
      width: Math.round(rootRect.width),
      height: Math.round(rootRect.height),
      summary,
      brokenImages: brokenImages.slice(0, 25),
      overflows: overflows.slice(0, 25),
      missingFonts: missingFonts.slice(0, 25),
      missingGlyphs: missingGlyphs.slice(0, 25),
      tapTargets: tapTargets.slice(0, 25),
      lowContrast: lowContrast.slice(0, 25),
      overlaps: overlaps.slice(0, 25),
      stacking: stacking.slice(0, 25),
      ...(overlapsTruncated ? { overlapsTruncated: true } : {}),
      ...(stackingTruncated ? { stackingTruncated: true } : {}),
    };
  })`,
		attrJSON, genericJSON, artboardJSON, selJSON, tapEnabled, opts.CheckContrast)
}
