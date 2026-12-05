// Checkpoints are commits in a per-project bare git repo. These tests check that saving, listing and restoring
// work across restarts, that old JSON checkpoint files are migrated, and that real `git` accepts the repo.
import test from "node:test";
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import fs from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { api, sleep, startServer } from "./helpers.ts";

const hasGit = (() => { try { execFileSync("git", ["--version"]); return true; } catch { return false; } })();

test("checkpoints are git commits that survive restarts and restore exactly", { timeout: 60_000 }, async (t) => {
  const dataDir = await fs.mkdtemp(path.join(os.tmpdir(), "weft-cp-"));
  t.after(() => fs.rm(dataDir, { recursive: true, force: true }));
  let srv = await startServer(dataDir);
  let call = api(srv.baseUrl);

  const s0 = await call("GET", "/api/state");
  const gitdir = path.join(dataDir, "projects", `${s0.id}.git`);
  const board = await call("POST", "/api/nodes", { parentId: s0.rootId, tag: "div", name: "Board" });
  for (let i = 0; i < 30; i++) await call("POST", "/api/nodes", { parentId: board.id, tag: "p", name: `Row ${i}`, text: `Row ${i}` });
  await call("PATCH", "/api/root-css", { classes: { muted: { color: "#777" } } });
  const cp = await call("POST", "/api/checkpoints", { name: "Thirty rows" });
  const saved = structuredClone(await call("GET", "/api/state"));

  // Change things, including root CSS, then make a second checkpoint that differs by one layer.
  await call("PATCH", `/api/nodes/${board.id}`, { name: "Renamed board" });
  const cp2 = await call("POST", "/api/checkpoints", { name: "Renamed" });
  await call("PATCH", "/api/root-css", { classes: { muted: null }, vars: { "--x": "1px" } });
  await call("DELETE", `/api/nodes/${board.id}`);
  await srv.stop("SIGTERM");

  srv = await startServer(dataDir);
  call = api(srv.baseUrl);
  // The history/MCP layer (internal/history) sorts newest-first, so the list comes back reversed
  // from the chronological order in which these were created.
  const list = await call("GET", "/api/checkpoints");
  assert.deepEqual(list.map((c) => c.name), ["Renamed", "Thirty rows", "Project created"]);
  assert.ok(list.every((c) => /^[0-9a-f]{40}$/.test(c.commit)), "every checkpoint has a commit");
  assert.equal(list[1].id, cp.id);
  assert.equal(list[1].layerCount, 31);

  await call("POST", `/api/checkpoints/${cp.id}/restore`);
  const restored = await call("GET", "/api/state");
  assert.deepEqual(restored.nodes, saved.nodes, "layers restored exactly");
  assert.deepEqual(restored.rootCss, saved.rootCss, "root CSS restored too");
  await call("POST", "/api/undo");
  assert.equal((await call("GET", "/api/state")).nodes[board.id], undefined, "restore is one undoable step");
  await assert.rejects(call("POST", "/api/checkpoints/nope/restore"), /404/);

  if (hasGit) {
    const g = (...args) => execFileSync("git", ["--git-dir", gitdir, ...args], { encoding: "utf8" });
    g("fsck", "--strict");
    assert.equal(g("rev-list", "--count", "main").trim(), "3");
    assert.match(g("log", "-1", "--format=%B", "main"), /Weft-Checkpoint: /);
    // Only the renamed board's file changed between the two checkpoints.
    // list[2] was "Project created" when the list came back oldest-first; under the new newest-first sort "Renamed"
    // is at index 0 and "Project created" at index 2.
    const changed = g("diff", "--name-only", "--no-renames", `${list[1].commit}`, `${cp2.commit || list[0].commit}`).trim().split("\n");
    assert.deepEqual(changed.filter((f) => f.startsWith(".weft/")), [`.weft/layers/${board.id}.json`], "only the renamed board's design data changed");
    // The readable side follows the rename: the screen's HTML file and the README.
    assert.deepEqual(changed.filter((f) => !f.startsWith(".weft/")).sort(), ["README.md", "components.css", "page-1/board.html", "page-1/renamed-board.html"].sort());

    // A checkpoint reads like a project on GitHub: README, HTML per screen and CSS at the top, design data in .weft/.
    const top = g("ls-tree", "--name-only", list[1].commit).trim().split("\n").sort();
    assert.deepEqual(top, [".weft", "README.md", "components.css", "page-1", "tokens.css", "tokens.json"]);
    assert.deepEqual(g("ls-tree", "--name-only", list[1].commit, ".weft/").trim().split("\n"), [".weft/layers", ".weft/project.json"]);
    const readme = g("show", `${list[1].commit}:README.md`);
    assert.doesNotMatch(readme, /Latest checkpoint|UTC/, "the README carries no checkpoint name or time");
    assert.match(readme, /\| Board \| [^|]+ × [^|]+ \| \[page-1\/board\.html\]\(page-1\/board\.html\) \|/);
    assert.match(g("show", `${list[1].commit}:page-1/board.html`), /Row 29/);

    // A checkpoint that leaves the screens alone leaves the README alone too: it names no checkpoint or time.
    await call("POST", "/api/checkpoints", { name: "Before tweak" });
    await call("PATCH", "/api/root-css", { vars: { "--x": "2px" } });
    await call("POST", "/api/checkpoints", { name: "Token tweak" });
    const byName = async (name) => { for (let i = 0; i < 100; i++) { const c = (await call("GET", "/api/checkpoints")).find((x) => x.name === name); if (c?.commit) return c.commit; await new Promise((r) => setTimeout(r, 50)); } throw new Error(`no commit for ${name}`); };
    const touched = g("diff", "--name-only", await byName("Before tweak"), await byName("Token tweak")).trim().split("\n");
    assert.ok(touched.includes("tokens.css") && !touched.includes("README.md"), `README unchanged: ${touched}`);
  }
  await srv.stop("SIGKILL");
});

test("old JSON checkpoint files migrate into git once", { timeout: 60_000 }, async (t) => {
  const dataDir = await fs.mkdtemp(path.join(os.tmpdir(), "weft-cpmig-"));
  t.after(() => fs.rm(dataDir, { recursive: true, force: true }));
  let srv = await startServer(dataDir);
  let call = api(srv.baseUrl);
  const s0 = await call("GET", "/api/state");
  const node = await call("POST", "/api/nodes", { parentId: s0.rootId, tag: "div", name: "Old layer" });
  const snap = await call("GET", "/api/state");
  await srv.stop("SIGTERM");

  // Recreate the pre-git layout: no repo, checkpoints with full snapshots in <id>.checkpoints.json.
  const projects = path.join(dataDir, "projects");
  await fs.rm(path.join(projects, `${s0.id}.git`), { recursive: true, force: true });
  const legacy = [
    { id: "legacy01", name: "Project created", auto: true, kind: "init", at: "2026-01-01T00:00:00.000Z", historyId: null, layerCount: 0, snapshot: { ...s0, comments: undefined } },
    { id: "legacy02", name: "With layer", auto: false, kind: "manual", at: "2026-01-02T00:00:00.000Z", historyId: "h1", layerCount: 1, snapshot: { ...snap, comments: undefined } },
  ];
  await fs.writeFile(path.join(projects, `${s0.id}.checkpoints.json`), JSON.stringify(legacy));

  srv = await startServer(dataDir);
  call = api(srv.baseUrl);
  // The MCP layer now sorts newest-first, so the newer "With layer" (2026-01-02) comes back before the older
  // "Project created" (2026-01-01).
  const list = await call("GET", "/api/checkpoints");
  assert.deepEqual(list.map((c) => [c.id, c.name, c.kind, c.auto, c.at, c.historyId, c.layerCount]), [
    ["legacy02", "With layer", "manual", false, "2026-01-02T00:00:00.000Z", "h1", 1],
    ["legacy01", "Project created", "init", true, "2026-01-01T00:00:00.000Z", null, 0],
  ]);
  await fs.access(path.join(projects, `${s0.id}.checkpoints.json.migrated`));
  await assert.rejects(fs.access(path.join(projects, `${s0.id}.checkpoints.json`)));

  await call("DELETE", `/api/nodes/${node.id}`);
  await call("POST", "/api/checkpoints/legacy02/restore");
  assert.equal((await call("GET", "/api/state")).nodes[node.id].name, "Old layer");
  await sleep(50);
  await srv.stop("SIGKILL");
});

test("deleting a project removes its repo; duplicating starts a fresh one", { timeout: 60_000 }, async (t) => {
  const dataDir = await fs.mkdtemp(path.join(os.tmpdir(), "weft-cpdel-"));
  t.after(() => fs.rm(dataDir, { recursive: true, force: true }));
  const srv = await startServer(dataDir);
  t.after(() => srv.stop("SIGKILL"));
  const call = api(srv.baseUrl);
  const s0 = await call("GET", "/api/state");
  await call("POST", "/api/checkpoints", { name: "One" });
  const copy = await call("POST", `/api/projects/${s0.id}/duplicate`, { name: "Copy" });
  await call("POST", `/api/projects/${copy.id}/open`);
  assert.deepEqual((await call("GET", "/api/checkpoints")).map((c) => c.name), ["Project created"]);
  await call("DELETE", `/api/projects/${s0.id}`);
  await assert.rejects(fs.access(path.join(dataDir, "projects", `${s0.id}.git`)));
  await fs.access(path.join(dataDir, "projects", `${copy.id}.git`, "HEAD"));
});
