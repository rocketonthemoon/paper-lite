// Package preview renders the live browser preview shell (/preview/:id),
// inner preview frame (/preview/:id/frame), and headless renderer HTML page (/render/:id).
package preview

import (
	"encoding/json"
	"fmt"

	"github.com/rocketonthemoon/weft/internal/export"
)

// Service renders live preview and headless screenshot HTML documents.
type Service struct {
	exp *export.Service
}

// New constructs a preview Service backed by an export Service.
func New(exp *export.Service) *Service {
	return &Service{exp: exp}
}

// PreviewFrameHTML renders the inner /preview/:id/frame HTML containing just the screen markup and fonts.
func (sv *Service) PreviewFrameHTML(ab, name, projectName string, fill bool) (string, error) {
	empty := ""
	body, err := sv.exp.ToHTML(export.ToHTMLOptions{
		NodeID:   ab,
		FontBase: &empty,
		MarkIds:  true,
	})
	if err != nil {
		return "", err
	}
	fillCSS := ""
	if fill {
		fillCSS = "body>[data-layer]{width:100%!important;min-height:100vh}"
	}
	return fmt.Sprintf(
		"<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>%s · %s</title>\n<link rel=\"stylesheet\" href=\"/fonts.css\">\n<style>html,body{margin:0}%s</style></head>\n<body>%s</body></html>",
		export.EscHtml(name), export.EscHtml(projectName), fillCSS, body,
	), nil
}

// PreviewShellHTML renders the outer /preview/:id live-reloading iframe shell.
func (sv *Service) PreviewShellHTML(ab, name, projectName string, width int, pageBG string) string {
	title := fmt.Sprintf("%s · %s", export.EscHtml(name), export.EscHtml(projectName))
	abJSON, _ := json.Marshal(ab)
	escAB := export.EscHtml(ab)
	return fmt.Sprintf(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Preview · %s</title>
<link rel="icon" href="/favicon.svg">
<style>
  html, body { margin: 0; height: 100%%; }
  body { display: flex; flex-direction: column; background: %s; font: 13px/1.4 system-ui, -apple-system, sans-serif; color: #0a0b0d; }
  header { display: flex; align-items: center; gap: 10px; height: 44px; padding: 0 14px; background: #fff; border-bottom: 1px solid #dde3e9; flex-shrink: 0; }
  header b { font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; }
  header .muted { color: #787878; white-space: nowrap; }
  .live { display: inline-flex; align-items: center; gap: 6px; color: #787878; font-size: 12px; margin-left: auto; white-space: nowrap; }
  .live i { width: 7px; height: 7px; border-radius: 50%%; background: #c4c9cf; }
  .live.on i { background: #22a06b; }
  .seg { display: inline-flex; border: 1px solid #dde3e9; border-radius: 8px; overflow: hidden; flex-shrink: 0; }
  .seg button { border: 0; background: #fff; padding: 0 10px; height: 28px; font: inherit; color: #0a0b0d; cursor: pointer; }
  .seg button + button { border-left: 1px solid #dde3e9; }
  .seg button[aria-pressed="true"] { background: #f4f6f8; font-weight: 600; }
  a.raw { color: #0000ff; text-decoration: none; white-space: nowrap; }
  a.raw:hover { text-decoration: underline; }
  main { flex: 1; overflow: auto; display: flex; justify-content: center; align-items: flex-start; padding: 32px 16px; }
  main.fill { padding: 0; }
  iframe { border: 0; background: #fff; display: block; width: %dpx; max-width: none; height: 200px; box-shadow: 0 0 0 1px #dde3e9; }
  main.fill iframe { width: 100%%; box-shadow: none; }
  .gone { margin: auto; color: #787878; }
</style></head>
<body>
<header>
  <b>%s</b><span class="muted">%s · %dpx</span>
  <div class="seg" role="group" aria-label="Preview width">
    <button type="button" id="w-screen" aria-pressed="true">Screen width</button><button type="button" id="w-fill" aria-pressed="false">Fill window</button>
  </div>
  <a class="raw" id="raw" href="/preview/%s/frame" target="_blank" rel="noopener">Open page only ↗</a>
  <span class="live" id="live"><i></i><span>Connecting…</span></span>
</header>
<main id="main"><iframe id="frame" title="%s" src="/preview/%s/frame"></iframe></main>
<script>
"use strict";
const AB = %s;
const frame = document.getElementById("frame"), main = document.getElementById("main"), live = document.getElementById("live");
let fill = false, scroll = 0, timer = 0, lastKey = "", gone = false, fontsSeen = false;
const src = () => "/preview/" + encodeURIComponent(AB) + "/frame" + (fill ? "?fill=1" : "");
// Grow the frame to its content so the page scrolls like the real screen would.
function fit() {
  try {
    const doc = frame.contentDocument;
    if (!doc || !doc.body) return;
    if (fill) { frame.style.height = Math.max(main.clientHeight, doc.documentElement.scrollHeight) + "px"; return; }
    frame.style.height = doc.documentElement.scrollHeight + "px";
  } catch { /* cross-origin: keep the last height */ }
}
frame.addEventListener("load", () => {
  fit();
  main.scrollTop = scroll;
  try { new ResizeObserver(fit).observe(frame.contentDocument.documentElement); } catch {}
});
function reload() {
  scroll = main.scrollTop;
  frame.src = src();
}
function setFill(on) {
  fill = on;
  main.classList.toggle("fill", on);
  document.getElementById("w-fill").setAttribute("aria-pressed", String(on));
  document.getElementById("w-screen").setAttribute("aria-pressed", String(!on));
  document.getElementById("raw").href = src();
  reload();
}
document.getElementById("w-screen").onclick = () => setFill(false);
document.getElementById("w-fill").onclick = () => setFill(true);
window.addEventListener("resize", fit);
// Reload when this screen (or the root CSS / fonts) changes, not on every edit elsewhere.
function screenKey(s) {
  const out = [];
  const walk = (id) => { const n = s.nodes[id]; if (!n) return; out.push(id, n.tag, n.text, n.styles, n.attrs, n.classes); n.children.forEach(walk); };
  walk(AB);
  return out.length ? JSON.stringify([out, s.rootCss]) : "";
}
const es = new EventSource("/events");
es.addEventListener("open", () => { live.classList.add("on"); live.lastChild.textContent = "Live"; });
es.addEventListener("error", () => { live.classList.remove("on"); live.lastChild.textContent = "Reconnecting…"; });
// Keep a copy of the document: the full state on connect / project switch, then patches of changed nodes.
// A patch that doesn't follow on from this copy (a missed event) reloads the whole document.
let doc = null, chain = Promise.resolve();
es.addEventListener("state", (ev) => { chain = chain.then(() => { doc = JSON.parse(ev.data).state; onDoc(doc); }); });
es.addEventListener("patch", (ev) => { chain = chain.then(async () => {
  const p = JSON.parse(ev.data);
  if (!doc || doc.id !== p.id || doc.version !== p.baseVersion) {
    if (doc && doc.id === p.id && p.version <= doc.version) return;
    doc = await (await fetch("/api/state")).json();
  } else {
    for (const [id, n] of Object.entries(p.nodes)) { if (n) doc.nodes[id] = n; else delete doc.nodes[id]; }
    Object.assign(doc, { version: p.version, pages: p.pages, rootId: p.rootId }, p.rootCss ? { rootCss: p.rootCss } : {});
  }
  onDoc(doc);
}).catch(() => {}); });
function onDoc(state) {
  const key = state.nodes && state.nodes[AB] ? screenKey(state) : "";
  if (!key) { gone = true; main.innerHTML = '<p class="gone">This screen is no longer in the open project.</p>'; return; }
  if (gone) return location.reload(); // it came back (undo, or its project was reopened)
  if (key === lastKey) return;
  const first = !lastKey;
  lastKey = key;
  if (first) return;
  clearTimeout(timer);
  timer = setTimeout(reload, 120);
}
// The first fonts event is the snapshot sent on connect; later ones mean the library changed.
es.addEventListener("fonts", () => { if (!fontsSeen) { fontsSeen = true; return; } if (lastKey && !gone) { clearTimeout(timer); timer = setTimeout(reload, 120); } });
</script>
</body></html>`,
		title, export.EscHtml(pageBG), width, export.EscHtml(name), export.EscHtml(projectName), width,
		escAB, title, escAB, string(abJSON),
	)
}

// RenderPageHTML renders the cached headless screenshot page for artboard ab.
func (sv *Service) RenderPageHTML(ab string, width *int) (string, error) {
	return sv.exp.CachedRenderPage(ab, width, func(bodyHTML, widthCSS string) string {
		return fmt.Sprintf(
			"<!doctype html><html><head><meta charset=\"utf-8\"><link rel=\"stylesheet\" href=\"/fonts.css\">\n<style id=\"weft-render-style\">html,body{margin:0;background:transparent}%s</style></head><body>%s</body></html>",
			widthCSS, bodyHTML,
		)
	})
}
