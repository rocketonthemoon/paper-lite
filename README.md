# weft

A self-hosted HTML/CSS design canvas with a built-in MCP server. AI agents build designs out of real HTML and CSS while you watch, comment, review history, and edit live in the browser.

**Discover website & documentation:** [weftdesign.vercel.app](https://weftdesign.vercel.app/)

![The weft studio: pages and layers on the left, the live canvas with a floating prompt card selected and floating context bar, and the Design inspector with Smart guides on the right](assets/images/weft-studio.png)

## Why weft

Most design tools store vectors that your coding agent has to guess how to rebuild. In weft the design file is the code:

| | Canvas design tools | weft |
| --- | --- | --- |
| File format | Proprietary vectors and frames | Real HTML elements styled by one root CSS |
| Agent access | Screenshots, plugins or read-only exports | 68 MCP tools to write, inspect, audit and export |
| Handoff | Redlines, then someone rebuilds it in code | React JSX, HTML, or a ZIP with `tokens.css` and `icons.svg` |
| Design tokens | Styles kept in sync by hand | CSS variables, exported as W3C `tokens.json` |
| History | Cloud version history | Checkpoints as git commits, pushable to any remote |
| Where it lives | Someone else's servers | Your machine: plain JSON files, Apache 2.0 |

![The weft dashboard: live project thumbnails, an Open badge, search/sort controls, and the MCP server connection card](assets/images/weft-dashboard.png)

## Features

- **Real HTML layers.** Artboards are plain DOM elements (`div`, `section`, `button`, `svg`, …) styled by the shared root CSS plus their own camelCase styles, not a proprietary vector format.
- **Canvas editing.** Draw frames, rectangles and text; drag, resize and nudge layers with magnetic smart guides, alignment/distribution controls, and tidy-up spacing (`Alt+Shift+G` for guides, `Shift+G` for the 8px snap grid). Select several by dragging a box over them (from empty canvas for artboards, from an artboard's background for its layers), Shift+click, or Ctrl/Cmd+A, then move, nudge, duplicate or delete them together as one undo step. Drop, paste, pick, or URL-fetch images directly onto the canvas (stored in the project asset library and bundled into `.zip` exports).
- **One root CSS per project.** Variables, classes, states (`:hover`, `:focus-visible`, …), `@media` and nesting (`&:hover`, `& .title`, `&--primary`) live in one shared stylesheet. Layers use `class="card"` and `var(--color-primary)` and keep only their own overrides. On the canvas, width `@media` queries follow each artboard's width; the ZIP export links every screen to `tokens.css` (fonts and variables) and `components.css` (classes and layer styles), with the same tokens in `tokens.json` (W3C Design Tokens format) for design tools, and adds `icons.svg`, a sprite with every icon in the project (registered icons under their names).
- **Live collaboration & progressive agent loading.** Pre-layer MCP activity updates the top bar immediately, blank pages display a centered planning card, and empty artboards scaffolded via `create_artboard` render a shimmer skeleton overlay while content is being generated. Active edits, live cursors, selections, comments, checkpoints, and labelled undo history sync to the browser over SSE.

![A comment thread pinned to a layer: threaded user feedback, live MCP agent reply with View/Undo step link, and Resolve toggle](assets/images/weft-comment-thread.png)

- **Screenshots & design audits.** Headless Chrome renders artboards for `get_screenshot` (multi-viewport captures with a compact one-line diagnostic summary by default, or full JSON on request), `get_computed_styles`, and `audit_artboard` (overflow, broken images, missing fonts and `.notdef` glyphs, contrast, tap targets, and sibling overlap/stacking checks).
- **Export.** Export to React JSX, standalone HTML, or a ZIP bundle (comments are excluded from all exports). Exports stay compact: identical styles share one rule, repeated icons are one SVG `<symbol>`, and in JSX repeated parts (a sidebar on every screen) become one component, in `components/` in the ZIP.
- **Plain files on disk.** Projects and activity sessions are JSON files in `DATA_DIR` (uploaded assets live under `DATA_DIR/assets/files/`); each project's checkpoints are commits in its own git repo (`projects/<id>.git`), one file per layer, so unchanged layers are stored once.
- **Small build.** The editor UI is Svelte 5 + Vite; `npm start` builds it automatically when the sources change.

## Quickstart

**Docker / Podman** (includes Node 22 and headless Chrome):

```bash
docker compose up -d --build    # or: podman compose up -d --build
```

**Node.js 22.18+** (runs the `.ts` server files directly, with no build step):

```bash
npm ci
npm start      # builds the editor UI into public/ first if needed
```

Open [http://localhost:3000](http://localhost:3000). When running with Node, install Chrome, Chromium, or Edge for screenshots, or set `CHROME_PATH`.

## Connect an MCP client

Add this with Claude Code CLI:

```bash
claude mcp add --transport http weft http://localhost:3000/mcp
```

Or add this to your client config (Claude Code, Cursor, Windsurf, …):

```json
{
  "mcpServers": {
    "weft": { "url": "http://localhost:3000/mcp" }
  }
}
```

(`/paper-lite/mcp` is no longer accepted; use `/mcp`.)

If your client only supports stdio, start the server first, then use the relay:

```json
{
  "mcpServers": {
    "weft": {
      "command": "node",
      "args": ["/absolute/path/to/weft/server/mcp-stdio.ts"],
      "env": { "WEFT_URL": "http://localhost:3000/mcp" }
    }
  }
}
```

## MCP tools (68)

Browse the interactive tool reference and guides at [weftdesign.vercel.app](https://weftdesign.vercel.app/).

| Category | Tools |
| --- | --- |
| Projects & pages | `list_projects`, `create_project`, `open_project`, `rename_project`, `duplicate_project`, `delete_project`, `create_page`, `switch_page`, `update_page`, `delete_page` |
| Authoring | `create_artboard`, `delete_artboard`, `write_html`, `create_node`, `update_styles`, `update_node`, `update_nodes_matching`, `set_text_content`, `rename_nodes`, `duplicate_nodes`, `move_nodes`, `delete_nodes` |
| Inspection & selection | `get_guide` (`topic` filter), `get_basic_info`, `get_selection`, `set_selection`, `get_tree_summary`, `get_children`, `get_node_info`, `find_nodes` (`name`, `text`, `component`, `class`, `tag`), `get_computed_styles` |
| Review | `get_screenshot` (one or many widths, compact diagnostics or full JSON), `audit_artboard` (broken images, overflow, missing fonts & glyphs, tap targets, contrast, sibling overlap & stacking), `get_last_step` (per-node field diff for any past history step) |
| Components | `list_components`, `create_component`, `instantiate_component`, `update_component`, `delete_component` |
| Root CSS & design tokens | `get_root_css`, `update_root_css`, `import_root_css`, `export_design_tokens`, `import_design_tokens` |
| Icons | `register_icons`, `list_icons`, `delete_icon` |
| Assets | `list_assets`, `upload_asset` (`url`, `filePath`, or `<= 4 KB` `dataBase64`; larger local files via `POST /api/assets` multipart/binary), `remove_asset` |
| Comments & collaboration | `get_comments`, `reply_to_comment`, `resolve_comment`, `finish_working_on_nodes`, `set_session_title` |
| Checkpoints & history | `save_checkpoint`, `list_checkpoints`, `restore_checkpoint`, `list_history`, `undo`, `redo` |
| Git remote | `git_status`, `git_push`, `git_pull` |
| Fonts & export | `list_fonts`, `add_font`, `remove_font`, `get_jsx` |

Tool arguments are checked strictly: a misspelt or unknown argument is refused with the closest valid name, rather
than ignored.

## Project structure

| File | Role |
| --- | --- |
| [`server/index.ts`](server/index.ts) | Express 5 server: document state, JSON persistence, SSE (`/events`), and startup/shutdown |
| [`server/routes/`](server/routes/) | Modular Express route handlers (`canvas`, `projects`, `history`, `system`) including `/mcp` |
| [`server/mcp-tools.ts`](server/mcp-tools.ts) | Zod schemas and handlers for all 68 MCP tools |
| [`server/mcp-stdio.ts`](server/mcp-stdio.ts) | stdio ↔ HTTP relay for stdio-only clients |
| [`server/presence.ts`](server/presence.ts) | Agent session tracking, pre-layer MCP activity, layer presence outlines, live cursors, and selection sync |
| [`server/tracking.ts`](server/tracking.ts) | Copy-on-write metadata refs, structural equality checks, and transactional node patch tracking |
| [`server/model.ts`](server/model.ts) | Project/node/comment normalization, CSS and attribute validation |
| [`server/html-import.ts`](server/html-import.ts) | `parse5`-based HTML → node converter used by `write_html` |
| [`server/renderer.ts`](server/renderer.ts) | Chrome DevTools Protocol client for screenshots and computed styles |
| [`server/render-cache.ts`](server/render-cache.ts) | Per-artboard content fingerprinting and bounded audit caching |
| [`server/preview.ts`](server/preview.ts) | Standalone live screen preview (`/preview/:id`) and headless renderer page (`/render/:id`) |
| [`server/checkpoint-store.ts`](server/checkpoint-store.ts) | Checkpoints as commits in a per-project bare git repo ([isomorphic-git](https://isomorphic-git.org)) |
| [`server/fonts.ts`](server/fonts.ts) | Uploaded fonts (WOFF2/WOFF/TTF/OTF), Google Fonts, and `/fonts.css` |
| [`server/assets.ts`](server/assets.ts) | Project asset library: file/base64 uploads and SSRF-checked URL fetching (`/api/assets`) |
| [`server/components.ts`](server/components.ts) | Reusable components: definitions, instances and overrides |
| [`server/linked.ts`](server/linked.ts) | Indexed lookup of linked artboards (`linkedGroupId`) |
| [`server/selective-revert.ts`](server/selective-revert.ts) | Takes back one author's history steps while keeping everyone else's later changes (agent `undo`, Revert session) |
| [`server/design-system.ts`](server/design-system.ts) | Shared root CSS operations, design token workflows, and icon registry helpers |
| [`server/icons.ts`](server/icons.ts) | Icon registry (`<icon name>` in `write_html`) and SVG import |
| [`server/design-tokens.ts`](server/design-tokens.ts) | Design tokens (W3C DTCG `tokens.json`) import/export and design lint |
| [`server/audit.ts`](server/audit.ts) | Overflow, broken-image, contrast, font/glyph, tap-target, and sibling overlap checks run in the renderer (`audit_artboard`) |
| [`ui/`](ui/) | Browser canvas UI source (Vite + Svelte 5; `npm run build` writes `public/`). [`ui/index.html`](ui/index.html) is the page (markup and CSS); [`ui/src/editor/`](ui/src/editor/) is the canvas engine, smart guides, alignment, and editor state; panels and menus are Svelte components in [`ui/src/components/`](ui/src/components/) |
| [`shared/root-css.ts`](shared/root-css.ts) | Root CSS parser/serialiser used by both the server and the editor (served at `/root-css.ts`) |
| [`shared/css-properties.ts`](shared/css-properties.ts) | Every CSS property Chrome knows, for "isn't a CSS property" hints (`npm run gen:css-properties`) |
| [`scripts/`](scripts/) | UI build check before `npm start` (`ensure-ui-build.ts`, run automatically via `prestart`), the undo fuzzer (`npm run fuzz:undo`), and the CSS property list generator (`npm run gen:css-properties`) |
| [`test/`](test/) | `node:test` suites (`npm test`) and the linter (`npm run lint`) |

## HTTP endpoints

| Endpoint | Purpose |
| --- | --- |
| `POST /mcp` | MCP Streamable HTTP (JSON-RPC 2.0) |
| `GET /events` | SSE stream: `state` (full document on connect / project switch), `patch` (changed nodes after each edit), `projects`, `selection`, `presence`, `fonts`, `history`, `comments`, `activity` |
| `/api/projects` | List/create projects; `:id/open`, `:id/preview`, `:id/duplicate` |
| `/api/state`, `/api/nodes`, `/api/pages` | Active project, node and page CRUD |
| `/api/root-css`, `/api/icons`, `/api/tokens` | Root CSS rules & import, icon registry, W3C `tokens.json` import/export |
| `/api/assets` | Project asset library (`GET`, `POST` file/URL upload, `DELETE :id`, `GET /api/assets/:file`) |
| `/api/history` | Undo timeline (`GET /api/history`, `POST /api/history/jump`, `POST /api/history/undo-agent-run`) |
| `GET /api/history/search` | Edit log search, newest first: `?nodeId=&after=&before=&source=mcp\|you&limit=` (ISO dates; no patches) |
| `/api/checkpoints` | Named checkpoints (`GET`, `POST`, `POST :id/restore`) |
| `/api/git` | Git remote for the open project's checkpoints (`GET`, `PUT /remote`, `DELETE /remote`, `POST /push`, `POST /pull`) |
| `/api/comments` | Layer comments (`GET`, `POST`, `POST :id/reply`, `PATCH :id`, `DELETE :id`) |
| `/api/activity` | Dashboard activity sessions (`GET`, `POST :id/revert`) |
| `POST /api/undo`, `POST /api/redo` | History step |
| `GET /api/export`, `GET /api/export/zip` | Node HTML/JSX export, full-project ZIP |
| `GET /api/fonts`, `GET /fonts.css` | Font library and stylesheet |
| `GET /preview/:id` | Standalone live screen preview in a browser tab |
| `GET /render/:id` | Clean page that headless Chrome renders |

Requests are restricted by `Host`/`Origin` checks (see `ALLOWED_HOSTS`).

## History, edit log and checkpoints

- **Undo history** is in memory: the last 60 steps of the open project, cleared on restart or project switch. It powers Undo / Redo and the History panel.
- **Edit log** (`DATA_DIR/projects/<id>.history.jsonl`) records every step's time, source, tool, label and layer ids, without the changes themselves, and survives restarts (newest 5,000 lines kept). It answers "when did this layer change?" through `GET /api/history/search`, but it is an audit trail only: it cannot restore anything.
- **Checkpoints** are the long-term way to go back: save one before a big change, and restore it later.

## Several agents at once

Any number of agents can work on the same canvas alongside you.

- **Each MCP connection is its own agent**, with its own cursor color and label ("Claude", "Claude 2", …). The server
  gives every connection a session id when it connects (the endpoint itself stays stateless); the stdio relay sends
  its own id per process.
- **Progressive loading & ephemeral presence.** Any MCP tool call emits live phase activity to the top bar even before layers exist, blank pages show a centered planning card, and empty artboards created via `create_artboard` display a shimmer skeleton until `write_html` populates them. Active cursor/presence indicators stay alive for 45 seconds across generation steps, clear immediately on `finish_working_on_nodes` or `DELETE /mcp`, and never appear in saved JSON, checkpoints, screenshots, or exports.
- **Undo never takes back anyone else's work.** An agent's `undo` reverts that agent's own latest step. If you or
  another agent edited afterwards, only the agent's own changes are reverted, field by field, like `git revert`:
  whatever someone else changed since is kept, and the result lists it under `kept`. `redo` reapplies the change.
- **Revert session** on the dashboard's Agent activity feed works the same way for a whole agent session. When that
  session's steps are no longer in the undo history (after a restart, or more than 60 steps ago), it offers to
  restore the whole project to before the session instead, and says whose later edits that would discard.
- **`restore_checkpoint`** rolls back everyone's work, so over MCP it is refused while you or another agent edited
  since the checkpoint, unless the agent passes `force: true`.
- **The History panel and the activity feed** show which agent made each step, and each agent's run gets its own
  session and its own "Before agent run" checkpoint.

`npm run fuzz:undo` (also run in CI) checks these rules against random interleaved edits.

![Three agents (Claude Opus, Google Gemini, OpenAI Codex) editing on the same canvas with distinct cursor colors, tool labels, and top-bar presence avatars](assets/images/weft-multi-agent.png)

## Syncing checkpoints to a git host

Each project's checkpoints are commits in a git repo (`DATA_DIR/projects/<id>.git`). To back them up or share them, open **History → Git remote → Connect**, paste an HTTPS repository URL and an access token, and use **Push** / **Pull**. Turn on **Push after each checkpoint** to sync automatically.

- Works with any host that serves git over HTTPS: GitHub, GitLab, Bitbucket, Gitea, self-hosted. The username sent with the token defaults per host (`x-access-token` for GitHub, `oauth2` for GitLab, `x-token-auth` for Bitbucket, `git` otherwise) and can be changed.
- The token needs read and write access to the repository contents (on GitHub, a fine-grained token with *Contents: Read and write* on that one repo).
- The token is stored on the server only, in `projects/<id>.remote.json` (mode 600, outside the repo), and is never sent to the browser or to agents.
- **Pull never changes your design.** It adds the remote's checkpoints to the list; restore one to apply it. If both sides have new checkpoints, a merge commit keeps both sets, so nothing is lost.
- Agents can call `git_status`, `git_push` and `git_pull`; only a person can connect a remote.

![The History panel in the studio: saved Before agent run checkpoints, Git remote connect action, and per-agent undo history](assets/images/weft-git-workflow.png)

## Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `HOST` | `127.0.0.1` (`0.0.0.0` in Docker) | Bind address |
| `PORT` | `3000` | HTTP port |
| `DATA_DIR` | `./data` (`/app/data` in Docker) | Stores `workspace.json`, `projects/*.json`, `projects/*.git`, `fonts/` |
| `PUBLIC_URL` | `http://localhost:<PORT>` | URL reported by `get_basic_info` |
| `ALLOWED_HOSTS` | `localhost,127.0.0.1,[::1]` | Extra allowed `Host`/`Origin` hostnames, comma-separated (e.g. `host.docker.internal`) |
| `CHROME_PATH` | auto-detected | Chrome/Chromium/`chrome-headless-shell` binary |
| `RENDER_IDLE_MS` | `900000` (15 min) | How long headless Chrome stays running after the last screenshot / computed-styles call; starting it again takes ~0.5–1 s |
| `CHROME_FLAGS` | empty (`--no-sandbox --disable-dev-shm-usage --disable-gpu` in Docker) | Extra Chrome flags, space-separated |
| `TAB_MEASURE_MS` | `500` | `get_computed_styles` first asks open editor tabs, which already have the artboard laid out (a few ms, and no headless Chrome start). A tab answers only if it shows that artboard at the current version; otherwise, or after this long, headless Chrome measures. `0` always uses headless Chrome |
| `PERSIST_THROTTLE_MS` | `300` | Edits apply in memory at once; disk writes are coalesced to at most one per this interval (`0` writes immediately). Pending writes are flushed on shutdown |
| `WEFT_URL` | `http://localhost:3000/mcp` | Server URL used by `server/mcp-stdio.ts` |

## Development

```bash
npm run build  # build the editor UI: ui/ -> public/ (not committed)
npm run dev:ui # editor with hot reload on :5173; run `npm start` alongside for the API on :3000
npm run lint   # syntax, CSS/DOM checks, ESLint
npm run typecheck  # tsc for the server, shared code and scripts (strict) and the tests, svelte-check for the editor UI (strict). See CONTRIBUTING.md
npm test       # builds the UI, then unit, MCP tool coverage, integration, stdio relay, browser E2E
npm run fuzz:undo           # random edits by two agents and the user, checking undo / session revert keep the
                            # document consistent (SEEDS=1,2,3 N=500 for longer runs)
npm run gen:css-properties  # regenerate shared/css-properties.ts after upgrading Chrome
```

Browser tests need Chrome or Chromium installed and are skipped if none is found.

CI ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)) runs `npm audit`, `lint`, `typecheck`, `npm test`, and `fuzz:undo` on Node 22, then builds the Docker image, smoke-tests a screenshot over MCP, and runs Trivy scans.

## Links & License

- **Website & documentation:** [weftdesign.vercel.app](https://weftdesign.vercel.app/)
- **License:** [Apache 2.0](LICENSE)
