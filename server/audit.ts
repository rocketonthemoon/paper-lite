// Artboard rendering & DOM health diagnostics: pure WCAG contrast/font helpers + Chrome DOM audit script.

export const GENERIC_FONT_FAMILIES = new Set([
  "system-ui", "sans-serif", "serif", "monospace", "cursive", "fantasy",
  "ui-sans-serif", "ui-serif", "ui-monospace", "ui-rounded",
  "emoji", "math", "fangsong", "-apple-system", "blinkmacsystemfont",
  "inherit", "initial", "unset", "revert",
]);

export type Rgba = { r: number, g: number, b: number, a: number };

export function extractCustomFontFamilies(fontFamilyCss: unknown): string[] {
  const out: string[] = [];
  for (const raw of String(fontFamilyCss || "").split(",")) {
    const clean = raw.trim().replace(/^['"]|['"]$/g, "").trim();
    if (!clean) continue;
    if (GENERIC_FONT_FAMILIES.has(clean.toLowerCase())) continue;
    if (!out.includes(clean)) out.push(clean);
  }
  return out;
}

export function parseRgbaColor(css: unknown): Rgba | null {
  const m = /^rgba?\(\s*([\d.]+)\s*[,\s]\s*([\d.]+)\s*[,\s]\s*([\d.]+)(?:\s*[,/]\s*([\d.]+))?\s*\)$/i.exec(String(css || "").trim());
  if (!m) return null;
  return {
    r: Math.max(0, Math.min(255, Number(m[1]))),
    g: Math.max(0, Math.min(255, Number(m[2]))),
    b: Math.max(0, Math.min(255, Number(m[3]))),
    a: m[4] === undefined ? 1 : Math.max(0, Math.min(1, Number(m[4]))),
  };
}

export function blendColor(fg: Rgba, bg: Rgba): Rgba {
  const a = fg.a ?? 1;
  if (a >= 0.999) return { r: fg.r, g: fg.g, b: fg.b, a: 1 };
  const inv = 1 - a;
  return {
    r: fg.r * a + bg.r * inv,
    g: fg.g * a + bg.g * inv,
    b: fg.b * a + bg.b * inv,
    a: a + (bg.a ?? 1) * inv,
  };
}

export function relativeLuminance({ r, g, b }: { r: number, g: number, b: number }) {
  const chan = (c: number) => {
    const v = c / 255;
    return v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4);
  };
  return 0.2126 * chan(r) + 0.7152 * chan(g) + 0.0722 * chan(b);
}

export function contrastRatio(fgCss: string | Rgba, bgCss: string | Rgba) {
  const fg = typeof fgCss === "string" ? parseRgbaColor(fgCss) : fgCss;
  const bg = typeof bgCss === "string" ? parseRgbaColor(bgCss) : bgCss;
  if (!fg || !bg) return null;
  const composited = fg.a < 0.999 ? blendColor(fg, bg) : fg;
  const l1 = relativeLuminance(composited);
  const l2 = relativeLuminance(bg);
  const lighter = Math.max(l1, l2);
  const darker = Math.min(l1, l2);
  return Number(((lighter + 0.05) / (darker + 0.05)).toFixed(2));
}

export function isLargeText(fontSizePx: string | number, fontWeight: string | number) {
  const size = parseFloat(String(fontSizePx)) || 0;
  const weight = parseFloat(String(fontWeight)) || 400;
  return size >= 24 || (size >= 18.66 && weight >= 700);
}

/**
 * Browser-side evaluation script for auditing a rendered artboard inside headless Chrome.
 */
export function buildDomAuditScript({ artboardId, width, checkContrast = false, checkTapTargets }: { artboardId: string, width: number, checkContrast?: boolean, checkTapTargets?: boolean }) {
  const tapEnabled = checkTapTargets === undefined ? width <= 480 : Boolean(checkTapTargets);
  return `(() => {
    const GENERIC = new Set(${JSON.stringify([...GENERIC_FONT_FAMILIES])});
    const parseRgba = (s) => {
      const m = /^rgba?\\(\\s*([\\d.]+)\\s*[,\\s]\\s*([\\d.]+)\\s*[,\\s]\\s*([\\d.]+)(?:\\s*[,/]\\s*([\\d.]+))?\\s*\\)$/i.exec(String(s || "").trim());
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

    const root = document.querySelector('[data-layer="${artboardId}"], .layer-${artboardId}');
    if (!root) return { error: "Artboard not found in rendered DOM" };
    const rootRect = root.getBoundingClientRect();
    const rootCs = getComputedStyle(root);
    const layers = [root, ...root.querySelectorAll("[data-layer]")];

    const brokenImages = [];
    const overflows = [];
    const missingGlyphs = [];
    const tapTargets = [];
    const lowContrast = [];
    const overlaps = [];
    const stacking = [];
    let overlapsTruncated = false;
    let stackingTruncated = false;
    // Caps live here (not next to the pairwise pass) because the forOverlap-collection loop references
    // MAX_OVERLAP_LAYERS — a const declared after its first reference is a temporal dead zone error in
    // headless Chrome.
    const MAX_SIBS = 200;
    const MAX_FINDINGS = 25;
    const MAX_OVERLAP_LAYERS = 1000;
    const INTERACTIVE_SEL = "a,button,input,select,textarea,summary,[role=button],[role=link],[tabindex]";
    const fontRefs = new Map();
    const loadedFaces = new Map();
    // Offscreen 2D canvas used to compare rendered graphemes against Chrome's .notdef ("tofu") box so
    // unmapped characters (e.g. ✓ when missing in the server's fallback fonts) are flagged even when
    // document.fonts reports the custom font family as "loaded".
    const glyphCanvas = document.createElement("canvas");
    glyphCanvas.width = 64;
    glyphCanvas.height = 48;
    const glyphCtx = glyphCanvas.getContext("2d", { willReadFrequently: true });
    const notdefCache = new Map();
    const glyphCache = new Map();
    const segmenter = typeof Intl !== "undefined" && Intl.Segmenter ? new Intl.Segmenter("en", { granularity: "grapheme" }) : null;
    const SKIP_GLYPH_RE = /^(?:[\\s\\p{Z}\\p{Cc}\\p{Cf}\\p{Cs}\\uFE00-\\uFE0F\\u2800\\u3164\\uFFA0]|[\\u{E0100}-\\u{E01EF}])+$/u;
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
      const s1 = glyphSig(fontSpec, "\\uFFFF");
      const s2 = glyphSig(fontSpec, "\\uFDD0");
      const valid = s1 && s2 && s1.nonZero > 0 && s1.nonZero === s2.nonZero && s1.hash === s2.hash && Math.abs(s1.w - s2.w) < 0.05 ? s1 : null;
      notdefCache.set(fontSpec, valid);
      return valid;
    };
    // Collected during the main loop; reused for the sibling-overlap pass below.
    // Skips zero-area / fully transparent siblings.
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
      const nodeId = el.getAttribute("data-layer") || "${artboardId}";
      const tag = el.tagName.toLowerCase();
      if (el.closest("svg") && tag !== "svg") continue;

      if (tag === "img") {
        if (!el.complete || el.naturalWidth === 0) {
          brokenImages.push({ nodeId, src: el.getAttribute("src") || "", alt: el.getAttribute("alt") || "" });
        }
      }

      const rect = el.getBoundingClientRect();
      const cs = getComputedStyle(el);
      // Sibling-overlap needs every visible rect with its parent + z-index; collect now, pairwise check after the loop.
      // Skip transparent / zero-area elements so a single invisible placeholder can't report a phantom overlap.
      // getBoundingClientRect is layout-box, so a rotated or scaled element reports the axis-aligned bounding
      // rect — overlaps detected here are visual rect intersections, which is what an agent debugging a layout
      // actually wants to know about.
      // Cap forOverlap at MAX_OVERLAP_LAYERS so a 100K-layer artboard doesn't allocate 100K rect objects just to
      // skip most of them. Once the cap is hit we stop collecting and let the pairwise pass run on whatever we have.
      if (rect.width >= 1 && rect.height >= 1 && cs.visibility !== "hidden" && Number(cs.opacity) > 0) {
        if (forOverlap.length >= MAX_OVERLAP_LAYERS) {
          overlapsTruncated = true;
          stackingTruncated = true;
        } else {
        // Use the immediate parent's data-layer as the group key. If the immediate parent has no data-layer (rare
        // in weft, which always assigns one), the element belongs to no group and is skipped — we never fall back
        // to a higher ancestor, because that would mis-group an element with its grandparent's siblings rather
        // than its actual siblings.
        const pe = el.parentElement;
        const parentId = pe?.getAttribute("data-layer") || null;
        if (parentId && pe && !parentMeta.has(parentId)) {
          const pRect = pe.getBoundingClientRect();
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
        // Text deliberately truncated with text-overflow: ellipsis reports scrollWidth > clientWidth by design
        // (that's the truncation, not a bug). Skip it so a list of truncating rows doesn't keep ok: false forever.
        const truncatedX = (cs.overflowX === "hidden" || cs.overflowX === "clip") && /\\bellipsis\\b/.test(cs.textOverflow || "");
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
        const fontSpec = \`\${cs.fontStyle || "normal"} \${cs.fontWeight || "400"} 32px \${cs.fontFamily || "sans-serif"}\`;
        const seenG = new Set();
        const iter = segmenter ? [...segmenter.segment(directText)].map((s) => s.segment) : [...directText];
        for (const g of iter) {
          if (seenG.has(g) || SKIP_GLYPH_RE.test(g)) continue;
          seenG.add(g);
          const ck = fontSpec + "\\0" + g;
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

      if (${tapEnabled} && (tag === "button" || tag === "a") && cs.visibility !== "hidden" && rect.width > 0 && rect.height > 0) {
        if (rect.width < 44 || rect.height < 44) {
          tapTargets.push({ nodeId, tag, width: Math.round(rect.width), height: Math.round(rect.height), minRecommended: 44 });
        }
      }

      if (${Boolean(checkContrast)} && hasDirectText && cs.visibility !== "hidden" && Number(cs.opacity) > 0) {
        const fg = parseRgba(cs.color);
        if (fg) {
          const stack = [];
          for (let p = el; p && p.nodeType === 1; p = p.parentElement) {
            const bg = parseRgba(getComputedStyle(p).backgroundColor);
            if (bg && bg.a > 0) stack.push(bg);
            if (p === root) break;
          }
          let bg = { r: 255, g: 255, b: 255, a: 1 };
          for (let i = stack.length - 1; i >= 0; i--) bg = blend(stack[i], bg);
          const ratio = ratioOf(fg, bg);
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
              text: el.textContent.trim().slice(0, 40),
            });
          }
        }
      }
    }

    // Sibling overlap pass. Group by parent id and check each pair's rectangles. We compare against siblings only
    // (same parent in the DOM tree): a child intentionally overlapping its parent is nesting, not a bug. The
    // intersection area threshold (100 px²) skips tiny anti-alias seams — two cards whose borders touch by a
    // fraction of a pixel won't fire, but two cards whose bodies share any real estate will.
    //
    // Intentional backdrop / decorative layers (e.g. a full-bleed background <img> or gradient scrim painted behind
    // a centered card inside a position:relative container, or aria-hidden / pointer-events:none absolute art painted
    // behind content) are excluded so hero compositions don't emit noisy overlap/stacking alerts — unless the
    // backdrop mistakenly paints ON TOP of foreground content.
    //
    // The pairwise loop is O(n²) per parent. For an artboard with thousands of siblings (e.g. a procedurally
    // generated table) the audit can take seconds; we cap siblings considered per parent at MAX_SIBS and the
    // total findings at MAX_FINDINGS so a pathological canvas can't stall the page. When the cap fires we set
    // overlapsTruncated/stackingTruncated so the caller knows the count is a lower bound.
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
        // Once the global cap fires the remaining parents are wasted iterations: each short-circuits on its
        // first child, so the only remaining work is bookkeeping for parentId.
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
            // "fully-overlapped" = at least one of the two rectangles is entirely inside the other;
            // otherwise it's a partial intersection (corner / edge overlap).
            const fullyContained = (a.rect.width - iw < 0.5 && a.rect.height - ih < 0.5) || (b.rect.width - iw < 0.5 && b.rect.height - ih < 0.5);
            overlaps.push({ a: a.nodeId, b: b.nodeId, parentId, area: Math.round(area), type: fullyContained ? "fully-overlapped" : "partial" });
            // Stacking: only worth flagging when at least one sibling actually has a non-auto z-index, otherwise
            // it's just two transparent siblings coincidentally occupying the same cells.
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
      const baseW = ctx ? ["monospace", "sans-serif", "serif"].map((g) => { ctx.font = \`72px \${g}\`; return ctx.measureText(sample).width; }) : [];
      for (const [fam, nodeSet] of fontRefs) {
        const lower = fam.toLowerCase();
        const faceStatus = loadedFaces.get(lower);
        let ok = faceStatus === "loaded";
        if (!ok && faceStatus === undefined) {
          const escaped = fam.replace(/"/g, "");
          const fontCheck = document.fonts.check(\`16px "\${escaped}"\`);
          if (ctx && fontCheck) {
            const fallbacks = ["monospace", "sans-serif", "serif"];
            ok = fallbacks.some((g, idx) => {
              ctx.font = \`72px "\${escaped}", \${g}\`;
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
      // overlaps + stacking are reported for the agent to act on but do NOT flip ok — overlapping siblings
      // are sometimes intentional (decorative shapes, badges on top of cards, stacking-context z-index wars
      // that resolve correctly). The hard checks are overflow / image / font / glyph / tap / contrast.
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
  })()`;
}
