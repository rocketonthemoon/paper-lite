// Selective revert: take back what some history steps did (one agent's undo, one session) while keeping every
// change anyone else made since, like `git revert`. Each step is a patch { before, after } holding only the nodes it
// changed (node | null) and, when they changed, the document meta (pages, rootCss, icons, components).
//
// Per field, three-way: a value goes back to `before` only while it still equals the step's `after` (nobody changed
// it since). A value someone else changed is left alone and reported as skipped. Children and page order are not
// merged as values; they are rebuilt from each node's parentId at the end, keeping the step's original order where
// it can, so moves, creations and deletions stay consistent.

/**
 * @typedef {import("./types.js").Layer} Layer
 * @typedef {import("./types.js").Doc} Doc
 * @typedef {import("./types.js").Patch} Patch
 * @typedef {import("./types.js").PatchMeta} Meta
 * @typedef {{ id: string, name: string, fields: string[] }} Skipped
 */

/** @param {unknown} a @param {unknown} b */
const same = (a, b) => JSON.stringify(a ?? null) === JSON.stringify(b ?? null);
const SKIP_FIELDS = new Set(["id", "children"]);
// A layer's component link is one unit: reverting only some of these would leave it half-linked.
const LINK_FIELDS = /** @type {const} */ (["componentId", "componentKey", "componentRootId", "componentOverrides"]);
/** @param {Layer | null | undefined} n */
const linkOf = (n) => Object.fromEntries(LINK_FIELDS.map((k) => [k, n?.[k]]));

/**
 * @param {Doc} doc  the live document; mutated in place
 * @param {Patch[]} patches  oldest first
 * @returns {{ reverted: string[], skipped: Skipped[], metaSkipped: string[] }}
 */
export function revertPatches(doc, patches) {
  /** @type {Set<string>} */
  const reverted = new Set();
  /** @type {Map<string, { id: string, name: string, fields: Set<string> }>} */
  const skipped = new Map();
  /** @type {Set<string>} */
  const metaSkipped = new Set();
  /** @param {string} id @param {string} name @param {string} field */
  const skip = (id, name, field) => {
    let entry = skipped.get(id);
    if (!entry) skipped.set(id, (entry = { id, name, fields: new Set() }));
    entry.fields.add(field);
  };

  for (const patch of [...patches].reverse()) {
    const { before, after } = patch;
    /** @type {Set<string>} parents whose child lists need rebuilding */
    const parents = new Set();
    /** @type {Map<string, string[]>} parentId -> children order before the step */
    const beforeOrder = new Map();
    /** @type {[string, Layer][]} layers deleted by the step, to bring back */
    const restore = [];

    // Layers the step created that must stay: someone edited them since or put their own layers inside. Whatever
    // the step created inside those stays too, so a kept layer doesn't lose its contents.
    /** @type {Set<string>} */
    const keptCreated = new Set();
    for (const [id, b] of Object.entries(before.nodes)) {
      const a = after.nodes[id], cur = doc.nodes[id];
      if (b || !a || !cur) continue;
      const othersInside = cur.children.some((c) => !(a.children || []).includes(c) && doc.nodes[c]);
      if (!same({ ...cur, children: [] }, { ...a, children: [] }) || othersInside) {
        keptCreated.add(id);
        skip(id, cur.name, "created layer was edited since");
      }
    }
    // …and whatever the step created around a kept layer stays too, so it never loses its parent.
    for (const id of [...keptCreated]) {
      for (let p = doc.nodes[id]?.parentId; p && before.nodes[p] === null && after.nodes[p]; p = doc.nodes[p]?.parentId) {
        if (keptCreated.has(p)) break;
        keptCreated.add(p);
        skip(p, doc.nodes[p]?.name ?? p, "keeps a layer that was edited since");
      }
    }
    /** @param {string} id */
    const insideKept = (id) => {
      for (let p = doc.nodes[id]?.parentId; p; p = doc.nodes[p]?.parentId) if (keptCreated.has(p)) return true;
      return false;
    };

    for (const [id, b] of Object.entries(before.nodes)) {
      const a = after.nodes[id] ?? null;
      const cur = doc.nodes[id] ?? null;
      if (b?.children) beforeOrder.set(id, b.children);
      // Only structural changes (created, deleted, moved) touch a parent's child list; a style change doesn't.
      const structural = !b || !a || !same(b.parentId, a.parentId) || (cur && !same(cur.parentId, a.parentId));
      if (structural) for (const n of [b, a, cur]) if (n?.parentId) parents.add(n.parentId);
      if (isPageNode(doc, id, b, a) || !same(b?.children, a?.children)) parents.add(id); // its own child list changed

      if (!b) {
        // Created by the step: remove it, unless someone changed it since or put their own layers inside it.
        if (!cur || keptCreated.has(id) || insideKept(id)) continue;
        // A project always keeps at least one page.
        if (doc.pages.includes(id) && !doc.pages.some((p) => p !== id && doc.nodes[p])) { skip(id, cur.name, "it is the only page left"); continue; }
        delete doc.nodes[id];
        reverted.add(id);
        continue;
      }
      if (!a) {
        // Deleted by the step: bring it back (parents are checked below, once all restorable nodes are known).
        if (!cur) restore.push([id, b]);
        continue;
      }
      if (!cur) { skip(id, b.name, "deleted since"); continue; }

      // Changed by the step: field by field.
      const br = /** @type {Record<string, unknown>} */ (b);
      const ar = /** @type {Record<string, unknown>} */ (a);
      const cr = /** @type {Record<string, unknown>} */ (cur);
      const keys = new Set([...Object.keys(b), ...Object.keys(a), ...Object.keys(cur)]);
      let changed = false;
      if (!same(linkOf(b), linkOf(a))) {
        if (!same(linkOf(cur), linkOf(a))) skip(id, cur.name, "component link");
        else {
          for (const k of LINK_FIELDS) { if (br[k] === undefined) delete cr[k]; else cr[k] = structuredClone(br[k]); }
          changed = true;
        }
      }
      for (const k of keys) {
        if (SKIP_FIELDS.has(k) || /** @type {readonly string[]} */ (LINK_FIELDS).includes(k)) continue;
        if (k === "styles" || k === "attrs") {
          const bo = b[k] || {}, ao = a[k] || {}, co = { ...(cur[k] || {}) };
          for (const p of new Set([...Object.keys(bo), ...Object.keys(ao)])) {
            if (same(bo[p], ao[p])) continue;
            if (!same(co[p], ao[p])) { skip(id, cur.name, `${k}.${p}`); continue; }
            if (bo[p] === undefined) delete co[p]; else co[p] = structuredClone(bo[p]);
            changed = true;
          }
          if (Object.keys(co).length || b[k] !== undefined) cur[k] = co; else delete cr[k];
          continue;
        }
        if (same(br[k], ar[k])) continue;
        if (!same(cr[k], ar[k])) { skip(id, cur.name, k); continue; }
        // Moving back into a parent that no longer exists would orphan the layer: leave it where it is.
        if (k === "parentId" && b.parentId && !doc.nodes[b.parentId]) { skip(id, cur.name, "parentId: its old parent was deleted since"); continue; }
        if (br[k] === undefined) delete cr[k]; else cr[k] = structuredClone(br[k]);
        changed = true;
      }
      // A pure reorder of children by the step goes back too, when nobody reordered them since.
      if (!same(b.children, a.children) && same(cur.children, a.children)) changed = true;
      if (changed) reverted.add(id);
    }

    // Restore deleted nodes whose parent exists (or is restored in this pass); repeat for nested ones.
    let pending = restore;
    for (let progress = true; pending.length && progress;) {
      progress = false;
      /** @type {[string, Layer][]} */
      const next = [];
      for (const [id, node] of pending) {
        const parentOk = !node.parentId || doc.nodes[node.parentId] || doc.pages.includes(id);
        if (parentOk) {
          doc.nodes[id] = structuredClone(node);
          reverted.add(id);
          progress = true;
        } else next.push([id, node]);
      }
      pending = next;
    }
    for (const [id, node] of pending) skip(id, node.name, "its parent was deleted since");

    // Document meta.
    if (before.meta && after.meta) revertMeta(doc, before.meta, after.meta, metaSkipped, reverted);

    // Rebuild the child lists of every parent involved from parentId, in the step's original order.
    // Only layers in this step can be missing from a child list (everything else was consistent before), so index
    // those by parent once instead of scanning the whole document for every parent.
    /** @type {Map<string, string[]>} */
    const byParent = new Map();
    for (const id of Object.keys(before.nodes)) {
      const pid = doc.nodes[id]?.parentId;
      if (pid && parents.has(pid)) byParent.set(pid, [...(byParent.get(pid) || []), id]);
    }
    for (const pid of parents) rebuildChildren(doc, pid, beforeOrder.get(pid), after.nodes[pid]?.children, byParent.get(pid) || []);

    // A restored or reverted layer must not link to a component (or instance root) that no longer exists: detach it.
    for (const id of Object.keys(before.nodes)) {
      const n = doc.nodes[id];
      if (!n?.componentId) continue;
      const rootOk = !n.componentRootId || doc.nodes[n.componentRootId]?.componentId === n.componentId;
      if (doc.components?.[n.componentId] && rootOk) continue;
      delete n.componentId; delete n.componentKey; delete n.componentRootId; delete n.componentOverrides;
      skip(id, n.name, "component link: the component or instance no longer exists");
    }
  }

  if (!doc.pages.includes(doc.rootId)) doc.rootId = doc.pages[0];
  return {
    reverted: [...reverted],
    skipped: [...skipped.values()].map((s) => ({ ...s, fields: [...s.fields] })),
    metaSkipped: [...metaSkipped],
  };
}

/** @param {Doc} doc @param {string} id @param {Layer | null} b @param {Layer | null} a */
function isPageNode(doc, id, b, a) {
  return doc.pages.includes(id) || (b && !b.parentId) || (a && !a.parentId);
}

/**
 * @param {Doc} doc @param {string} pid @param {string[] | undefined} beforeList @param {string[] | undefined} afterList
 * @param {string[]} candidates
 */
function rebuildChildren(doc, pid, beforeList, afterList, candidates) {
  const parent = doc.nodes[pid];
  if (!parent) return;
  /** @param {string} c */
  const belongs = (c) => doc.nodes[c] && doc.nodes[c].parentId === pid;
  // When nobody reordered since the step, start from the order before it; otherwise keep today's order.
  const base = beforeList && same(parent.children, afterList) ? beforeList : parent.children;
  const list = [...new Set(base)].filter(belongs);
  const listed = new Set(list);
  // Children that now point here but aren't listed (restored, or moved back): place them after the sibling they
  // followed before the step.
  const order = beforeList || [];
  for (const id of candidates) {
    if (doc.nodes[id]?.parentId !== pid || listed.has(id)) continue;
    listed.add(id);
    const i = order.indexOf(id);
    let at = list.length;
    if (i > 0) {
      for (let j = i - 1; j >= 0; j--) { const k = list.indexOf(order[j]); if (k !== -1) { at = k + 1; break; } }
    } else if (i === 0) at = 0;
    list.splice(at, 0, id);
  }
  parent.children = list;
}

/** @param {Doc} doc @param {Meta} b @param {Meta} a @param {Set<string>} metaSkipped @param {Set<string>} reverted */
function revertMeta(doc, b, a, metaSkipped, reverted) {
  // Pages: like child lists, keep the ones that still exist; restored pages go back to their old position.
  if (!same(b.pages, a.pages)) {
    const base = same(doc.pages, a.pages) ? b.pages : doc.pages;
    const list = [...new Set(base)].filter((id) => doc.nodes[id]);
    b.pages.forEach((id, i) => { if (doc.nodes[id] && !list.includes(id)) list.splice(Math.min(i, list.length), 0, id); });
    // A page the step created but someone else has since filled stays (its node was kept), so it stays listed too.
    for (const id of doc.pages) if (doc.nodes[id] && !list.includes(id)) list.push(id);
    doc.pages = list;
  }
  // Root CSS variables one by one; rules as a whole.
  /** @type {Partial<import("./types.js").RootCss>} */
  const bc = b.rootCss || {};
  /** @type {Partial<import("./types.js").RootCss>} */
  const ac = a.rootCss || {};
  const cc = doc.rootCss;
  cc.vars ||= {};
  for (const v of new Set([...Object.keys(bc.vars || {}), ...Object.keys(ac.vars || {})])) {
    if (same(bc.vars?.[v], ac.vars?.[v])) continue;
    if (!same(cc.vars?.[v], ac.vars?.[v])) { metaSkipped.add(`root CSS ${v}`); continue; }
    if (bc.vars?.[v] === undefined) delete cc.vars[v]; else cc.vars[v] = bc.vars[v];
    reverted.add(`rootCss:${v}`);
  }
  if (!same(bc.rules, ac.rules)) {
    if (same(cc.rules, ac.rules)) { cc.rules = structuredClone(bc.rules || []); reverted.add("rootCss:rules"); } else metaSkipped.add("root CSS rules");
  }
  // Icons and components one by one.
  for (const key of /** @type {const} */ (["icons", "components"])) {
    const bo = b[key] || {}, ao = a[key] || {};
    doc[key] ||= {};
    for (const k of new Set([...Object.keys(bo), ...Object.keys(ao)])) {
      if (same(bo[k], ao[k])) continue;
      if (!same(doc[key][k], ao[k])) { metaSkipped.add(`${key === "icons" ? "icon" : "component"} ${k}`); continue; }
      // A component some layer still links to (one kept because it was edited since) can't go away.
      if (key === "components" && bo[k] === undefined && Object.values(doc.nodes).some((n) => n.componentId === k)) {
        metaSkipped.add(`component ${k} (still used)`);
        continue;
      }
      if (bo[k] === undefined) delete doc[key][k]; else doc[key][k] = structuredClone(bo[k]);
      reverted.add(`${key}:${k}`);
    }
  }
}
