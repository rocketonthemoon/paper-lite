# Weft MCP Agent Loading & Live Presence Plan

Design and implementation plan for Paper-style progressive agent loading and live MCP presence in `weft`.

Visual spec project in `weft`: **`Agent Loading UX`** (`5ee59ffb`, page **`Loading States Plan`**)
- `01 · Pre-Layer MCP Active` (`5ca7f779`)
- `02 · First Artboard + Shimmer` (`238b798a`)
- `03 · Refinement & Done` (`1302af06`)

---

## Problem Statement & Current Gaps

When a user asks an AI agent to design via MCP, the editor often appears frozen for 15–60 seconds:

1. **No UI feedback before a layer exists**
   - `server/presence.ts` (`setAgentCursor`) returns early unless `validIds.length > 0` (`layerExists(id) && !isPage(id)`).
   - `ui/src/editor/sync.ts` keeps `#top-agent-chip` hidden (`chip.hidden = ed.agentNodes.length === 0`) and `#agent-status` stuck on `"MCP · ready"` until a node is touched.
   - During `get_guide`, `get_basic_info`, `create_project`, `update_root_css`, and initial LLM planning, the user sees zero activity.

2. **Live cursor expires too quickly (`CURSOR_TTL_MS = 8_000`)**
   - In `server/presence.ts`, if the LLM takes more than 8 seconds between `create_artboard` and `write_html` to generate HTML/CSS, the agent cursor disappears mid-task.

3. **Empty artboards look dead while waiting for `write_html`**
   - `ui/src/components/canvas/AgentsLayer.svelte` only draws a static dashed `.agent-box` border (`ui/index.html`). An empty artboard waiting on content looks like a blank white box rather than an active generation.

4. **MCP guide doesn't encourage immediate scaffolding**
   - `SERVER_INSTRUCTIONS` and `get_guide` in `server/mcp-tools.ts` do not instruct agents to emit the first `create_artboard` shell immediately before authoring large `update_root_css` / `write_html` payloads.

---

## Target UX (3 Progressive States)

All loading skeletons, borders, and status badges must live strictly in **ephemeral UI/presence state** so saved project JSON, git checkpoints, screenshots, and exports remain untouched.

### 1. Pre-Layer Activity (`01 · Pre-Layer MCP Active`)
- **When:** Any `/mcp` tool call arrives (`get_guide`, `get_basic_info`, `list_projects`, `create_project`, `update_root_css`), before any artboard/layer exists.
- **Behavior:**
  - Topbar (`#top-agent-chip` + `#agent-status`) activates immediately (`MCP · Claude reading project…`) with the agent's avatar and live indicator.
  - When the active page has `0` artboards and an agent session is active, render a centered ephemeral ghost planning frame + shimmer bars + status pill (`Claude · Planning design`) in the canvas overlay.

### 2. First Artboard Scaffold + Paper-Style Shimmer (`02 · First Artboard + Shimmer`)
- **When:** Agent creates an artboard (`create_artboard`) first, then authors root CSS / HTML.
- **Behavior:**
  - Instruct agents via `SERVER_INSTRUCTIONS` / `get_guide` to call `create_artboard` up front (with final name, width, background) before spending 20–45s generating full HTML/CSS, and optionally stream large pages section-by-section.
  - While an artboard has `0` children and is owned by an active editing agent, render a Paper-style shimmer skeleton overlay (faux nav/hero/card placeholder rows + subtle animated terracotta border `#f2cfc1`/`#d96b43` + high-contrast cursor pill `#b84a27`) directly over that artboard.
  - Keep the cursor/building presence alive across LLM thinking gaps (e.g., 45–60s active TTL, cleared immediately on `finish_working_on_nodes` or `DELETE /mcp`).

### 3. Section Refinement & Completion (`03 · Refinement & Done`)
- **When:** `write_html` lands children on the artboard, followed by iterative style/layout tweaks.
- **Behavior:**
  - As soon as children exist, stop showing the opaque skeleton and switch to a localized dashed pulse + cursor tag on the targeted section (`Claude · update_styles`) so rendered layers remain legible underneath.
  - Calling `finish_working_on_nodes` clears all active overlays, cursors, and agent status back to `MCP · ready`.

---

## Proposed Implementation Workstreams

### 1. Server Presence & Session Activity (`server/presence.ts`, `server/routes/system.ts`, `server/types.ts`)
- Extend presence payload with session-level active agent status (`agents` / `activeAgents`) so tools without `nodeIds` (`get_guide`, `get_basic_info`, `create_project`, `update_root_css`) still broadcast live agent identity, tool, and human-readable phase over SSE.
- Separate short cursor idle vs active-work TTL (e.g., extend active session/building TTL to 45–60s while `finish_working_on_nodes` / `DELETE /mcp` clears immediately).
- Track `buildingArtboardIds` (or `empty && ownedByActiveAgent` signal) in presence state so empty artboards created during an active run automatically trigger the shimmer state until `write_html` inserts children.

### 2. MCP Tool Hooks & Prompting (`server/mcp-tools.ts`, `server/index.ts`)
- Emit pre-layer activity automatically in `/mcp` dispatch (`server/routes/system.ts`) for `tools/call` requests, with clean phase labels (e.g. `"Reading project"`, `"Setting tokens"`, `"Scaffolding screen"`, `"Writing layout"`).
- Update `SERVER_INSTRUCTIONS` and `get_guide` (`workflow` / `few-calls`) to recommend scaffolding the first artboard immediately via `create_artboard` before building full `update_root_css` + `write_html` payloads.

### 3. Editor UI & Canvas Overlays (`ui/src/editor/`, `ui/src/components/canvas/AgentsLayer.svelte`, `ui/index.html`)
- Update `ui/src/editor/state.ts` and `ui/src/editor/sync.ts` so `#top-agent-chip` and `#agent-status` reflect active MCP agents even when `ed.agentNodes.length === 0`.
- Update `ui/src/editor/render.ts` (`updateOverlay`) to compute:
  - Ghost canvas center card geometry when the page is empty and an agent is active.
  - Artboard shimmer overlay flags/rects when an artboard is empty and touched by an active agent.
  - Refinement pulse state for non-empty targeted layers.
- Update `ui/src/components/canvas/AgentsLayer.svelte` and `ui/index.html` CSS with shimmer keyframes, reduced-motion support (`@media (prefers-reduced-motion: reduce)`), and WCAG-passing `--agent-strong` (`#b84a27`) cursor tags.

### 4. Tests & Verification
- Unit tests (`test/unit.test.ts`): presence emitted for node-less MCP calls, longer working TTL expiry, cleanup on `finish_working_on_nodes` and `DELETE /mcp`, multiple concurrent agents with distinct colors/labels.
- UI interaction tests (`test/ui-interactions.test.ts`): topbar `#top-agent-chip` visibility before layers exist, ghost canvas overlay on empty page, shimmer overlay on empty artboard clearing automatically after `write_html`, and clean restoration on `finish_working_on_nodes`.
- Export/screenshot sanity: verify `/render/:id`, `get_screenshot`, and `audit_artboard` never render ephemeral overlays.

---

## Open Questions to Finalize Before Coding

- [ ] **Trigger for ghost frame on empty canvas:** Show ghost planning frame on *any* MCP tool call (including `get_guide` / `get_basic_info`), or show subtle topbar pill on read calls and ghost frame on write/design intent?
- [ ] **Shimmer scope on existing artboards:** Only when an artboard is empty (`children.length === 0`), or also when adding a new empty container/section inside an existing artboard?
- [ ] **TTL / Cancel UX:** Should active presence auto-expire after 45–60s of silence, and should the user be able to dismiss a stuck agent overlay manually from the topbar pill?
- [ ] **Optional explicit tool vs automatic inference:** Is automatic inference (`create_artboard` → shimmer → `write_html` clears shimmer) enough, or should we also expose a parameter/tool (e.g. `status: "building"`) for agents?
