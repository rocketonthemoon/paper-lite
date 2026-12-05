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

- **Comments for your agent.** Press C and click a layer to pin a note. Agents read and reply to threads over MCP, but only you resolve them. When an agent rebuilds a commented layer (`write_html` with `mode: "replace"`) the thread moves to the new layer, and when an agent deletes one the thread moves to its parent; undo moves it back.

![A comment thread pinned to a layer: threaded user feedback, live MCP agent reply with View/Undo step link, and Resolve toggle](assets/images/weft-comment-thread.png)

- **Screenshots & design audits.** Headless Chrome renders artboards for `get_screenshot` (multi-viewport captures with a compact one-line diagnostic summary by default, or full JSON on request), `get_computed_styles`, and `audit_artboard` (overflow, broken images, missing fonts and `.notdef` glyphs, contrast, tap targets, and sibling overlap/stacking checks).
- **Export.** Export to React JSX, standalone HTML, or a ZIP bundle (comments are excluded from all exports). Exports stay compact: identical styles share one rule, repeated icons are one SVG `<symbol>`, and in JSX repeated parts (a sidebar on every screen) become one component, in `components/` in the ZIP.
- **Plain files on disk.** Projects and activity sessions are JSON files in `DATA_DIR` (uploaded assets live under `DATA_DIR/assets/files/`); each project's checkpoints are commits in its own git repo (`projects/<id>.git`), with one design-data file per layer under `.weft/`, so unchanged layers are stored once.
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

**Native Desktop App (Wails v2)** — bundles the studio UI with an embedded Go HTTP/MCP server (`http://127.0.0.1:3000`, with automatic fallback if busy) and stores projects in your OS user config directory (`~/Library/Application Support/weft` on macOS, `%AppData%/weft` on Windows, `~/.config/weft` on Linux; override via `WEFT_DATA_DIR`):

```bash
go install github.com/wailsapp/wails/v2/cmd/wails@latest
npm ci
npm run build:desktop    # outputs desktop/build/bin/weft.app (macOS) or desktop binary
```

The desktop app needs no Chrome: MCP screenshots, audits and computed styles render in the operating system's built-in web engine, in a hidden window: WebKit on macOS 11+ and Linux, WebView2 (Chromium) on Windows, the same engine that draws your canvas. Set `WEFT_RENDERER=chrome` to render with headless Chrome instead.

Installers come with every release: push a `v*` tag (or publish a GitHub release) and the [Release workflow](.github/workflows/release.yml) attaches a macOS `.dmg` (universal), a Windows `.msi` (x64) and a Linux `.deb` (amd64). Packaging sources are in [`desktop/packaging/`](desktop/packaging/). The installers are unsigned, so macOS Gatekeeper and Windows SmartScreen will warn on first launch.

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
      "command": "go",
      "args": ["run", "/absolute/path/to/weft/cmd/weft-stdio"],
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
| Authoring | `create_artboard`, `delete_artboard`, `start_section`, `write_html`, `create_node`, `update_styles`, `update_node`, `update_nodes_matching`, `set_text_content`, `rename_nodes`, `duplicate_nodes`, `move_nodes`, `delete_nodes` |
| Inspection & selection | `get_guide` (`topic` filter), `get_basic_info`, `get_selection`, `set_selection`, `get_tree_summary`, `get_children`, `get_node_info`, `find_nodes` (`name`, `text`, `component`, `class`, `tag`), `get_computed_styles` |
| Review | `get_screenshot` (one or many widths, compact diagnostics or full JSON), `audit_artboard` (broken images, overflow, missing fonts & glyphs, tap targets, contrast, sibling overlap & stacking), `get_last_step` (per-node field diff for any past history step) |
| Components | `list_components`, `create_component`, `instantiate_component`, `update_component`, `delete_component` |
| Root CSS & design tokens | `get_root_css`, `update_root_css`, `import_root_css`, `export_design_tokens`, `import_design_tokens` |
| Icons | `register_icons`, `list_icons`, `delete_icon` |
| Assets | `list_assets`, `upload_asset` (`url`, `filePath`, or `<= 4 KB` `dataBase64`; larger local files via `POST /api/assets` multipart/binary), `remove_asset` |
| Comments & collaboration | `get_comments`, `reply_to_comment`, `finish_working_on_nodes`, `set_session_title` |
| Checkpoints & history | `save_checkpoint`, `list_checkpoints`, `restore_checkpoint`, `list_history`, `undo`, `redo` |
| Git remote | `git_status`, `git_push`, `git_pull` |
| Fonts & export | `list_fonts`, `add_font`, `remove_font`, `get_jsx` |

Tool arguments are checked strictly: a misspelt or unknown argument is refused with the closest valid name, rather
than ignored.

## Project structure

| Path | Role |
| --- | --- |
| [`cmd/weft/`](cmd/weft/) | Standalone Go HTTP, SSE, and Streamable HTTP MCP server entrypoint (`npm start`) |
| [`desktop/`](desktop/) | Native desktop app shell ([Wails v2](https://wails.io)) embedding the UI alongside the local HTTP/MCP server |
| [`cmd/weft-stdio/`](cmd/weft-stdio/) | Go stdio ↔ HTTP relay for stdio-only MCP clients |
| [`cmd/fuzz-undo/`](cmd/fuzz-undo/) | Concurrent agent/user undo & selective-revert black-box fuzzer (`npm run fuzz:undo`) |
| [`cmd/gen-css-properties/`](cmd/gen-css-properties/) | Regenerates [`internal/model/css_properties.go`](internal/model/css_properties.go) from Chrome (`npm run gen:css-properties`) |
| [`internal/app/`](internal/app/) | Core embeddable document, canvas, page, and SSE engine |
| [`internal/httpapi/`](internal/httpapi/) | `net/http` router (`/mcp`, `/events`, `/api/*`, `/render/*`, `/preview/*`, static UI) |
| [`internal/mcp/`](internal/mcp/) | Typed JSON Schema definitions and handlers for all 68 MCP tools |
| [`internal/history/`](internal/history/) | CoW patch tracking, undo/redo, selective revert, sessions, and checkpoints |
| [`internal/checkpoint/`](internal/checkpoint/) | Checkpoints as commits in per-project bare git repos (`go-git` + direct loose-object fast path) |
| [`internal/projects/`](internal/projects/) | Workspace JSON, atomic persistence, write queue, `.history.jsonl`, and `.sessions.json` |
| [`internal/presence/`](internal/presence/) | Agent sessions, ephemeral activity, layer outlines, cursors, and selection sync |
| [`internal/model/`](internal/model/) | Project/node/comment normalization, CSS and attribute validation |
| [`internal/rootcss/`](internal/rootcss/) | Go root CSS parser/serializer matching [`ui/src/lib/root-css.ts`](ui/src/lib/root-css.ts) |
| [`internal/htmlimport/`](internal/htmlimport/) | `golang.org/x/net/html` HTML → node converter used by `write_html` |
| [`internal/renderer/`](internal/renderer/) | Pure-Go Chrome DevTools Protocol client for screenshots, styles, and DOM audit |
| [`internal/fonts/`](internal/fonts/) | Uploaded fonts (WOFF2/WOFF/TTF/OTF), Google Fonts, and `/fonts.css` |
| [`internal/assets/`](internal/assets/) | Project asset library: file/base64 uploads and SSRF-hardened URL fetching (`/api/assets`) |
| [`internal/components/`](internal/components/) | Reusable components: definitions, instances, and overrides |
| [`internal/designsystem/`](internal/designsystem/) | Shared root CSS operations, design token workflows, and icon registry helpers |
| [`internal/designtokens/`](internal/designtokens/) | Design tokens (W3C DTCG `tokens.json`) import/export and design lint |
| [`internal/icons/`](internal/icons/) | Icon registry (`<icon name>` in `write_html`) and SVG import |
| [`internal/audit/`](internal/audit/) | Overflow, broken-image, contrast, font/glyph, tap-target, and sibling overlap checks |
| [`internal/export/`](internal/export/) | HTML/CSS, JSX component extraction, and ZIP export |
| [`internal/preview/`](internal/preview/) | Standalone live screen preview (`/preview/:id`) and headless renderer page (`/render/:id`) |
| [`ui/`](ui/) | Browser canvas UI source (Vite + Svelte 5; `npm run build` writes `public/`). [`ui/index.html`](ui/index.html) is the page (markup and CSS); [`ui/src/editor/`](ui/src/editor/) is the canvas engine, smart guides, alignment, and editor state; panels and menus are Svelte components in [`ui/src/components/`](ui/src/components/) |
| [`test/`](test/) | `node:test` browser/E2E/UI suites (`npm test`) and the linter (`npm run lint`) |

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

- **The repository reads like a project.** Use an empty repository. Each checkpoint is a commit whose files are a `README.md` listing the screens, a folder per page with an HTML file per screen, `tokens.css`, `components.css`, `tokens.json`, `icons.svg`, and the images and uploaded fonts the screens use. The design data weft reads back on **Pull** is kept out of the way in `.weft/` (`project.json` and one file per layer). The HTML and CSS are regenerated at every checkpoint, so edit the design in weft. Checkpoints saved by older versions (`weft.json` and `nodes/` at the top) still restore.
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
| `WEFT_RENDERER` | on | `off` never starts headless Chrome. Screenshots then fail; `get_computed_styles`, layer boxes and `audit_artboard` are answered by an open editor tab when it shows the artboard. In the desktop app, `chrome` renders with headless Chrome instead of the built-in web engine |
| `TAB_MEASURE_MS` | `500` | `get_computed_styles` first asks open editor tabs, which already have the artboard laid out (a few ms, and no headless Chrome start). A tab answers only if it shows that artboard at the current version; otherwise, or after this long, headless Chrome measures. `0` always uses headless Chrome |
| `PERSIST_THROTTLE_MS` | `300` | Edits apply in memory at once; disk writes are coalesced to at most one per this interval (`0` writes immediately). Pending writes are flushed on shutdown |
| `WEFT_URL` | `http://localhost:3000/mcp` | Server URL used by `cmd/weft-stdio` |

## Development

```bash
npm run build          # build the editor UI: ui/ -> public/ (not committed)
npm run build:desktop  # build ui/ and package the Wails desktop app into desktop/build/bin/
npm run dev:ui # editor with hot reload on :5173; run `npm start` alongside for the API on :3000
npm run lint   # syntax, CSS/DOM checks, ESLint
npm run typecheck  # tsc (root & test/) + svelte-check (ui/). See CONTRIBUTING.md
npm test       # builds the UI, then unit, MCP tool coverage, integration, stdio relay, browser E2E
npm run fuzz:undo           # random edits by two agents and the user, checking undo / session revert keep the
                            # document consistent (SEEDS=1,2,3 N=500 for longer runs)
npm run gen:css-properties  # regenerate internal/model/css_properties.go after upgrading Chrome
```

Browser tests need Chrome or Chromium installed and are skipped if none is found.

CI ([`.github/workflows/ci.yml`](.github/workflows/ci.yml)) runs `go vet`, `go test -race`, `fuzz-undo`, `govulncheck`, UI lint/typecheck, browser/Go E2E tests, Docker build & MCP screenshot smoke test, and Trivy scans.

## Links & License

- **Website & documentation:** [weftdesign.vercel.app](https://weftdesign.vercel.app/)
- **License:** [Apache 2.0](LICENSE)
