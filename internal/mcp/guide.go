package mcp

import (
	"fmt"
	"regexp"
	"strings"
)

// ServerInstructions matches SERVER_INSTRUCTIONS in server/mcp-tools.ts.
const ServerInstructions = `weft is a live HTML/CSS design canvas. Layers are real DOM nodes styled by the project's shared root CSS (variables + classes) plus camelCase inline overrides.
Start every session with get_guide (once) and get_basic_info (open project, pages, artboards, fonts, openComments). Use get_selection to see what the user is focused on, and get_comments to check reviewer notes (reply to them; only the user resolves them).
Style through the project's root CSS: get_root_css shows the shared variables, classes, states, @media and nested rules; update_root_css adds them (real CSS with nesting). Layers use class="card" and var(--color-primary); inline style="" only holds what differs.
Build section by section: call create_artboard first for a new screen (name, width, background) so the frame appears live, set up its root CSS in one update_root_css call, then write the screen one section per write_html call (nav, then hero, then features, about 10–40 layers each) back to back, calling start_section({ parentId, name, height }) right before each so the user sees where it will land while you write it: get_screenshot only the first section, to check the style, then once when the screen is done. Batch edits to existing layers: all style tweaks in one update_styles call, all text in one set_text_content call. save_checkpoint before major rewrites, set_session_title to label your run, reply_to_comment if responding to feedback, and call finish_working_on_nodes when done. All writes are undoable (undo).`

// Guide matches GUIDE in server/mcp-tools.ts.
const Guide = `# weft MCP guide

> Tip: pass ` + "`topic`" + ` to fetch one section instead of the whole doc (~1–2 KB instead of ~9 KB):
> "workspace" | "root-css" | "sections" | "workflow" | "html-rules" | "styling" | "quality".


## Workspace
- Projects (files) hold pages; pages hold artboards; artboards hold layers. One project is open at a time and the user's UI
  shows the same project and page you work on. list_projects / create_project / open_project / rename_project /
  duplicate_project / delete_project manage files; create_page / switch_page / update_page / delete_page manage pages.
- Tools act on the open project and the current page unless you pass ids from elsewhere.
- Fonts: list_fonts shows the font library (Geist + Geist Mono built in, plus user-uploaded files and Google Fonts).
  Use the returned cssFamily as fontFamily. add_font adds a Google family or a local .woff2/.woff/.ttf/.otf file.
- Assets / Images: NEVER base64-encode local or generated images into upload_asset (it burns LLM tokens and > 4 KB is refused). Use upload_asset({ url }) for remote URLs, or upload local/generated files directly over HTTP with zero tokens: curl -sS -F "file=@/path/to/image.jpg" <canvas>/api/assets (returns { url } for <img src="…">).

## Root CSS (shared styles)
- Every project has one root CSS: variables in :root and shared classes. It is the single source of truth for
  colours, type, spacing, radii and repeated components. get_root_css reads it (vars, classes, css text, usage).
- Before building screens, set up the tokens and components you need with update_root_css, e.g.
  update_root_css({ css: ":root { --color-primary: #0000ff; --space-4: 16px; --radius-md: 12px; } .card { padding: var(--space-4); border-radius: var(--radius-md); }" })
  or { vars: { "--color-primary": "#0000ff" }, classes: { card: { padding: "var(--space-4)" } } }. null removes one.
- Layers share it: <div class="card" style="gap: 8px">. Use var(--name) for every colour, font, size and spacing that
  has a variable, never the raw value.
- It is real CSS with nesting: states, breakpoints and descendants belong in the root CSS, not on layers:
    .card { padding: var(--space-4);
      &:hover { box-shadow: var(--shadow-1); }        /* :hover :focus-visible :active :disabled :first-child … */
      & .card-title { font-size: 20px; }              /* also > + ~, :not() :is() :has() :nth-child() */
      &--featured { border-color: var(--color-primary); }   /* & concatenates, like Sass: .card--featured */
      @media (max-width: 640px) { padding: var(--space-2); & .card-title { font-size: 16px; } }
    }
    @media (prefers-color-scheme: dark) { :root { --color-bg: #0a0b0d; } }
  Selectors may use classes, canvas tags and * (no ids or [attributes]). Only @media at-rules are supported.
- Cascade everywhere (canvas, screenshots, exports): :root variables → plain .class rules → the layer's own styles →
  states, @media and nested rules. So a layer's own style beats its base class, and :hover / breakpoints still apply.
- Breakpoints: screenshots render at the artboard's width; on the canvas, width queries follow each artboard's width.
  Design the mobile artboard (390px) and desktop artboard (1280px+) from the same classes.
- Inline styles are for layout and one-off overrides only. If two layers repeat the same styles, make a class.
- Changing a variable or class restyles every layer that uses it, on every screen. Removing a class removes it from
  the layers that use it. write_html and update_styles warn when a raw value duplicates a variable.
- update_root_css({ css }) merges each rule into the rule with the same selector and @media (or appends it);
  replace: true makes the text the whole root CSS, in order. get_root_css returns the nested text as css.
- Removing a property: in the vars / classes object params, set its value to null (e.g. classes: { card: { fontSize: null } }).
  Inside the css text, null is not a value — either delete the declaration or use the structured params.
- Cross-project design systems: import_root_css imports variables, classes and @media rules from another project;
  export_design_tokens / import_design_tokens convert between :root CSS variables and W3C Design Tokens (tokens.json).

## Build section by section
Write a screen in sections, one write_html per section, back to back. A section is
one idea: a nav, a hero, a card grid, a footer, about 10–40 layers. Smaller pieces appear on the canvas sooner, are
easier to get right, and each is its own undo step. A whole screen in one call (80+ layers) is slow to show up and
hard to fix: write_html warns when a call is that big.
- Set up all the root CSS a screen needs in one update_root_css call before its first section.
- Before each section's write_html, call start_section({ parentId, name, height }): the user sees a wireframe
  of it in the layout, where it will land, while you compose it, and your write_html replaces it. Only the next
  section, never the whole screen; it changes nothing in the design and adds no undo step.
- Don't screenshot between sections: each capture is a render plus an image in your context, and doing it per
  section costs more time than it saves. Screenshot the first section once, to confirm the root CSS and type look
  right, then write the rest and take one get_screenshot + audit_artboard of the finished screen. Fix what's off
  in one update_styles / set_text_content call.
- Repeated parts (cards, list rows): write one, check it, then write the rest, or register a component.
- Edits to existing layers still go in one call each: update_styles / set_text_content / rename_nodes / move_nodes /
  delete_nodes take lists, so collect every change and send one call, not one per layer.
- undo takes back only your own latest step, even after the user or another agent edited: their changes stay, and
  whatever you couldn't revert without overwriting them is listed under kept. restore_checkpoint rolls back
  everyone's work, so prefer undo to fix your own mistakes.
- Fonts: only families from list_fonts (or system-ui / serif / monospace) render. Use px for font sizes, em for letter-spacing.
- Artboards are top-level frames placed with left/top in world space. Exported code starts them at 0,0.
- Long text: give the text layer a width (or a flex parent) so it wraps.
- get_computed_styles reads several layers at once.
- Read once, then act: get_tree_summary or get_basic_info gives the ids you need for a batch of edits.

## Workflow
1. get_basic_info: project, pages, artboards on the current page (id, name, position, size), fonts, root CSS names, the user's selection, openComments count.
1b. get_root_css: the variables and classes to build with; add missing ones with update_root_css before writing layers.
2. get_selection / get_tree_summary / find_nodes / get_node_info / get_comments: read before you write. Ids are short hex strings.
3. Safety & runs: save_checkpoint before big rewrites; set_session_title("Short run summary") to name your activity session.
4. Create:
   - create_artboard first for a new screen (default 390×844; use height "fit-content" to grow with content) — this shows the screen shell + loading state immediately on the canvas while you prepare update_root_css and write_html.
   - start_section({ parentId, name, height }) then write_html({ parentId, html }) to add content: one section per call, back to back (see above).
   - write_html({ targetNodeId, mode: "replace", html }) to rebuild a layer in place.
5. Edit: update_styles, set_text_content, rename_nodes, move_nodes, duplicate_nodes, delete_nodes: one call each with every change in its list.
6. Review & collaborate: get_screenshot({ nodeIds }) after the first section and when the screen is done, audit_artboard({ nodeIds }) once the screen is done (broken images, overflows, missing fonts, missing glyphs, tap targets, contrast, **sibling overlap, z-index stacking**); get_node_info({ nodeIds: [id] }) for one layer (includes box when measurable); get_computed_styles for exact values across many layers; pass viewport: {x, y, width, height} to get_screenshot for a region-only capture; **get_last_step({ historyId }) to confirm exactly which fields a batched edit touched (every write tool's response includes the historyId)**; reply_to_comment on user notes when you have addressed them: only the user resolves a thread. Fix a commented layer in place (update_styles, set_text_content) rather than deleting it; write_html mode "replace" carries its comments over to the new layers.
7. Finish: finish_working_on_nodes. Use set_selection to point the user at the result.
8. Code: get_jsx({ nodeId, format: "jsx" | "html" }).

## HTML rules (write_html)
- class="card primary" applies shared classes from the root CSS (undefined ones are dropped with a warning).
  style="" holds the layer's own styles. id / <style> / scripts are ignored; put shared CSS in update_root_css.
- Allowed tags: div section header footer nav main article aside h1–h6 p span strong em small label a button img ul ol li
  figure figcaption hr br, plus svg g path circle rect ellipse line polyline polygon. Others are mapped: b→strong, i→em
  quietly; table/form/input→div with a warning.
- Nesting: SVG shapes only inside <svg>/<g>; no HTML inside SVG; nothing inside <img>/<hr>/<br>; artboards stay at
  the top level. A misplaced top-level element fails the call; a misplaced nested one is skipped with a warning.
- Name layers with data-name="Card". Text-only elements become text layers; mixed text becomes span layers.
- Reusable components: create_component({ name, html|nodeId }), instantiate_component / <div data-component="nf-card"> with data-slot="..." overrides, and update_component to propagate changes across every artboard.
- SVG: presentation attributes only (viewBox, d, fill, stroke, stroke-width, cx, cy, r, …). No url() or href.
  For repeated icons, register them once with register_icons and reference <icon name="nf-n" /> in write_html (exported HTML deduplicates repeated icons with <symbol>/<use>).
- Images: <img src="https://…" alt="…"> or an uploaded asset URL from list_assets / upload_asset / POST <canvas>/api/assets (upload generated/local files via ` + "`curl -sS -F \"file=@/path/to/img.jpg\" <canvas>/api/assets`" + `, never base64).
- Attributes: src / href / alt, title, role, aria-* (plain text, no < >, max 200 chars), tabindex (-999…999), type on <button> (button | submit | reset), target (_blank | _self) and rel on <a>. aria-label also names the layer when there is no data-name. Event handlers (on*) are dropped with a warning; id, style and data-* are dropped.

## Styling
- Colours, fonts and spacing come from root CSS variables: color: var(--color-text).
- Prefer flexbox (display:flex; flexDirection; gap; padding) over absolute positioning.
- Numbers in update_styles become px (except opacity, zIndex, fontWeight, lineHeight, flexGrow…). null removes a property.
- Fonts: only families from list_fonts (or system-ui / serif / monospace) render. Use px for font sizes, em for letter-spacing.
- Artboards are top-level frames placed with left/top in world space. Exported code starts them at 0,0.
- Long text: give the text layer a width (or a flex parent) so it wraps.

## Quality
- One idea per write_html call keeps diffs reviewable and undo granular.
- Repeated rows (lists, nav): give icon and trailing-action slots fixed widths (flexShrink: 0) so columns align.
- If content clips, set the artboard height to "fit-content" instead of guessing a fixed height.
`

var (
	reGuideParens   = regexp.MustCompile(`\s*\([^)]*\)\s*`)
	reGuideNonAlnum = regexp.MustCompile(`[^a-z0-9]+`)
)

func guideSlug(header string) string {
	s := reGuideParens.ReplaceAllString(header, "")
	s = strings.ToLower(strings.TrimSpace(s))
	s = reGuideNonAlnum.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

// GetGuide returns either the full guide or a single section matching topic.
func GetGuide(topic string) (string, error) {
	if topic == "" {
		return Guide, nil
	}
	want := topic
	if topic == "sections" || topic == "few-calls" { // few-calls: the section's old name
		want = "build-section-by-section"
	}
	parts := strings.Split(Guide, "\n## ")
	if len(parts) < 2 {
		return Guide, nil
	}
	blocks := parts[1:]
	var slugs []string
	for _, b := range blocks {
		firstLine := b
		if idx := strings.IndexByte(b, '\n'); idx >= 0 {
			firstLine = b[:idx]
		}
		s := guideSlug(firstLine)
		slugs = append(slugs, s)
		if s == want {
			return "## " + b, nil
		}
	}
	return "", fmt.Errorf(`Unknown topic %q — sections: %s`, topic, strings.Join(slugs, ", "))
}
