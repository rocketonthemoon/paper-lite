// Reusable Components / Symbol Instances engine for weft.
// Components live in `state.components[id] = { id, name, tree }`, where `tree` stores keys and optional slots
// (`data-slot="..."`). Instances materialize as real layers in `state.nodes` with `componentId`, `componentKey`,
// `componentRootId` (on descendants) and `componentOverrides`, so canvas rendering, chrome screenshots, CSS cascade,
// HTML/JSX exports and single-step undo all work automatically.
import {
  HttpError, COMPONENT_NAME_RE, SLOT_NAME_RE, SVG_TAGS, VOID_TAGS,
  cleanClassList, cleanName, cleanText, didYouMean, cleanTag, definedRootClasses, errorMessage, lenientMerge, mergeAttrs,
  mergeStyles, newId, normalizeComponentTree,
} from "./model.ts";
import { htmlToSpecs } from "./html-import.ts";
import { expandIconSpecs } from "./icons.ts";
import type { Doc, Layer, ComponentTree, Component, ComponentOverrides, LayerSpec } from "./types.ts";

export type SlotOverride = { text?: string, name?: string, tag?: string, styles?: Record<string, any>, attrs?: Record<string, any>,
  classes?: string[] | string };
export type Overrides = Record<string, SlotOverride | string | null | undefined>;
export type SlotInfo = { key: string, slot?: string, tag: string, name: string };
/** What the engine needs from the server (see createComponentEngine in index.ts). */
export type PropagateStats = { updatedInstances: number, createdNodes: number, removedNodes: number };
export type ComponentDeps = {
  getState: () => Doc,
  peekNodes?: () => Record<string, Layer>,
  getNode: (id: string) => Layer,
  isPage: (id: string | null | undefined) => boolean,
  safePageOf: (id: string) => string | null,
  nestError: (parent: { id: string, tag: string } | Layer | undefined, childTag: string, opts?: { artboard?: boolean }) => string | null | undefined,
  insertChild: (parent: Layer, id: string, index?: number) => void,
  nextArtboardPosition: (pageId: string) => { x: number, y: number },
  definedClasses: (classes: string[]) => string[],
  mutate: <T>(source: string, fn: (s: Doc) => T, opts?: Record<string, any>) => T,
  specTag: (spec: LayerSpec) => string,
};

export function validateComponentId(raw: unknown) {
  const id = String(raw ?? "").trim();
  if (!COMPONENT_NAME_RE.test(id)) {
    throw new HttpError(400, `Component names start with a letter and use letters, digits, - or _: "${id}"`);
  }
  return id;
}

export function collectComponentSlots(tree: ComponentTree | null | undefined, out: SlotInfo[] = []): SlotInfo[] {
  if (!tree) return out;
  out.push({ key: tree.key, ...(tree.slot ? { slot: tree.slot } : {}), tag: tree.tag, name: tree.name });
  for (const c of tree.children || []) collectComponentSlots(c, out);
  return out;
}

function collectTreeKeys(tree: ComponentTree | null | undefined, set: Set<string> = new Set()): Set<string> {
  if (!tree) return set;
  if (tree.key) set.add(tree.key);
  for (const c of tree.children || []) collectTreeKeys(c, set);
  return set;
}

function findTreeNode(tree: ComponentTree | null | undefined, slotOrKey: string | undefined): ComponentTree | null {
  if (!tree) return null;
  const target = String(slotOrKey || "root");
  if (tree.slot === target || tree.key === target || tree.name === target) return tree;
  for (const c of tree.children || []) {
    const hit = findTreeNode(c, target);
    if (hit) return hit;
  }
  return null;
}

export function extractComponentOverridesFromSpec(spec: LayerSpec): Overrides {
  const overrides: Record<string, SlotOverride> = {};
  const rootOv: SlotOverride = {};
  if (spec.text && String(spec.text).trim()) rootOv.text = spec.text;
  if (spec.styles && Object.keys(spec.styles).length) rootOv.styles = spec.styles;
  if (spec.attrs && Object.keys(spec.attrs).length) rootOv.attrs = spec.attrs;
  if (spec.classes && spec.classes.length) rootOv.classes = spec.classes;
  if (Object.keys(rootOv).length) overrides.root = rootOv;
  const walk = (children: LayerSpec[] | undefined): void => {
    for (const c of children || []) {
      if (c.slot) {
        const cov: SlotOverride = {};
        if (c.text !== undefined && c.text !== "") cov.text = c.text;
        if (c.styles && Object.keys(c.styles).length) cov.styles = c.styles;
        if (c.attrs && Object.keys(c.attrs).length) cov.attrs = c.attrs;
        if (c.classes && c.classes.length) cov.classes = c.classes;
        if (Object.keys(cov).length) overrides[c.slot] = cov;
      }
      if (c.children?.length) walk(c.children);
    }
  };
  walk(spec.children);
  return overrides;
}

export function trackNodeOverrides(node: Layer, patch: Record<string, any>, next: { styles?: Record<string, any> }): ComponentOverrides | undefined {
  const ov: ComponentOverrides = {
    ...(node.componentOverrides || {}),
    ...(node.componentOverrides?.styles ? { styles: [...node.componentOverrides.styles] } : {}),
    ...(node.componentOverrides?.attrs ? { attrs: [...node.componentOverrides.attrs] } : {}),
  };
  if (patch.name !== undefined) ov.name = true;
  if (patch.tag !== undefined) ov.tag = true;
  if (patch.text !== undefined) ov.text = true;
  if (patch.classes !== undefined) ov.classes = true;
  if (patch.styles !== undefined) {
    const sKeys = new Set(ov.styles || []);
    if (patch.replaceStyles) Object.keys(next.styles || {}).forEach((k) => sKeys.add(k));
    Object.keys(patch.styles || {}).forEach((k) => sKeys.add(k));
    if (sKeys.size) ov.styles = [...sKeys];
  }
  if (patch.attrs !== undefined) {
    const aKeys = new Set(ov.attrs || []);
    Object.keys(patch.attrs || {}).forEach((k) => aKeys.add(k));
    if (aKeys.size) ov.attrs = [...aKeys];
  }
  return Object.keys(ov).length ? ov : undefined;
}

export function createComponentEngine({
  getState, peekNodes = () => getState().nodes, getNode, isPage, safePageOf, nestError, insertChild, nextArtboardPosition, definedClasses, mutate, specTag,
}: ComponentDeps) {
  // Parse component HTML like write_html does, including <icon name="..." /> expansion from the project registry.
  function parseComponentHtml(html: string, warnings: string[]): LayerSpec[] {
    const parsed = htmlToSpecs(html);
    warnings.push(...parsed.warnings);
    return expandIconSpecs(parsed.specs, getState().icons, warnings);
  }

  function nodeToComponentTree(nodeId: string, doc: Doc = getState()): ComponentTree {
    const usedKeys = new Set(["root"]);
    const counter = { n: 0 };
    const build = (nid: string, isRoot: boolean): ComponentTree => {
      const n = doc.nodes[nid];
      if (!n) throw new HttpError(404, `Node "${nid}" not found`);
      let key: string;
      const slot = !isRoot && typeof n.slot === "string" && SLOT_NAME_RE.test(n.slot) && !usedKeys.has(n.slot) ? n.slot : undefined;
      if (isRoot) key = "root";
      else if (slot) key = slot; // data-slot="…" from write_html names the slot, as it does in component html
      else if (n.componentKey && SLOT_NAME_RE.test(n.componentKey) && !usedKeys.has(n.componentKey)) key = n.componentKey;
      else {
        do { counter.n += 1; key = `k${counter.n}`; } while (usedKeys.has(key));
      }
      usedKeys.add(key);
      const styles = { ...(n.styles || {}) };
      if (isRoot && doc.pages.includes(n.parentId ?? "")) {
        delete styles.left;
        delete styles.top;
        if (styles.position === "absolute") delete styles.position;
      }
      const children = VOID_TAGS.has(n.tag) ? [] : n.children.map((cid) => build(cid, false));
      return {
        key,
        ...(slot ? { slot } : {}),
        tag: n.tag,
        name: n.name,
        text: SVG_TAGS.has(n.tag) || VOID_TAGS.has(n.tag) ? "" : String(n.text ?? ""),
        styles,
        attrs: { ...(n.attrs || {}) },
        ...(n.classes?.length ? { classes: [...n.classes] } : {}),
        children,
      };
    };
    return build(nodeId, true);
  }

  function specToComponentTree(spec: LayerSpec, { prevTree = null, usedKeys = new Set(), counter = { n: 0 }, warnings = [], isRoot = true }: { prevTree?: ComponentTree | null, usedKeys?: Set<string>, counter?: { n: number }, warnings?: string[], isRoot?: boolean } = {}): ComponentTree {
    const s = getState();
    const label = cleanName(spec.name, spec.tag);
    let tag: string;
    try {
      tag = cleanTag(spec.tag);
    } catch (err) {
      warnings.push(`${label}: ${errorMessage(err)}; using div`);
      tag = "div";
    }
    const layerTag = tag;
    const slot = spec.slot && SLOT_NAME_RE.test(spec.slot) ? spec.slot : undefined;
    let key: string;
    if (isRoot) key = "root";
    else if (slot && !usedKeys.has(slot)) key = slot;
    else if (prevTree?.key && !usedKeys.has(prevTree.key)) key = prevTree.key;
    else {
      do { counter.n += 1; key = `k${counter.n}`; } while (usedKeys.has(key));
    }
    usedKeys.add(key);
    const styles = lenientMerge(mergeStyles, spec.styles, warnings, label);
    const attrs = lenientMerge((b, p) => mergeAttrs(b, p, layerTag), spec.attrs, warnings, label);
    let classes: string[] = [];
    for (const c of spec.classes || []) {
      try { classes = cleanClassList([...classes, c]); } catch (err) { warnings.push(`${label}: ${errorMessage(err)}`); }
    }
    const defined = new Set(definedRootClasses(s.rootCss));
    const missing = classes.filter((c) => !defined.has(c));
    if (missing.length) warnings.push(`${label}: ${missing.map((c) => `.${c}`).join(", ")} ${missing.length === 1 ? "isn't" : "aren't"} in root CSS; dropped`);
    classes = classes.filter((c) => !missing.includes(c));
    const noText = SVG_TAGS.has(tag) || VOID_TAGS.has(tag);
    const text = String(spec.text ?? "");
    if (noText && text.trim()) warnings.push(`${label}: <${tag}> can't hold text; dropped`);
    const prevChildren = prevTree?.children || [];
    const children: ComponentTree[] = [];
    if (!VOID_TAGS.has(tag)) {
      (spec.children || []).forEach((child, idx) => {
        const cTag = specTag(child);
        const why = nestError({ id: "comp", tag }, cTag);
        if (why) { warnings.push(`${cleanName(child.name, child.tag)}: ${why}; skipped`); return; }
        const matchedPrev = child.slot
          ? prevChildren.find((pc) => pc.slot === child.slot || pc.key === child.slot)
          : prevChildren[idx];
        children.push(specToComponentTree(child, { prevTree: matchedPrev, usedKeys, counter, warnings, isRoot: false }));
      });
    }
    return {
      key,
      ...(slot ? { slot } : {}),
      tag,
      name: label,
      text: noText ? "" : text,
      styles,
      attrs,
      ...(classes.length ? { classes } : {}),
      children,
    };
  }

  function linkNodeSubtreeToComponent(nodeId: string, comp: Component) {
    const s = getState();
    const walk = (nid: string, spec: ComponentTree | undefined, rootId: string): void => {
      const n = s.nodes[nid];
      if (!n || !spec) return;
      n.componentId = comp.id;
      n.componentKey = spec.key;
      if (nid !== rootId) n.componentRootId = rootId;
      else delete n.componentRootId;
      for (let i = 0; i < (spec.children || []).length && i < n.children.length; i++) {
        walk(n.children[i], spec.children[i], rootId);
      }
    };
    walk(nodeId, comp.tree, nodeId);
  }

  function resolveSpecOverride(spec: ComponentTree, overrides: Overrides | null | undefined): SlotOverride | null {
    if (!overrides || typeof overrides !== "object") return null;
    const raw = (spec.slot && overrides[spec.slot]) || overrides[spec.key] || overrides[spec.name];
    if (raw === undefined || raw === null) return null;
    if (typeof raw === "string") return { text: raw };
    return typeof raw === "object" ? raw : null;
  }

  /** @returns layers created */
  function createInstanceNodeFromSpec(spec: ComponentTree, compId: string, instanceRootId: string, parentId: string, index: number | undefined, overrides: Overrides | null, rootNameOverride: string | null, isRoot: boolean, warnings: string[]): number {
    const s = getState();
    const ovInput = resolveSpecOverride(spec, overrides);
    const label = isRoot && rootNameOverride
      ? cleanName(rootNameOverride, spec.name)
      : (ovInput?.name !== undefined ? cleanName(ovInput.name, spec.name) : spec.name);
    let tag = spec.tag;
    const ov: ComponentOverrides = {};
    if (isRoot && rootNameOverride && label !== spec.name) ov.name = true;
    if (ovInput?.name !== undefined) ov.name = true;
    if (ovInput?.tag !== undefined) {
      try { tag = cleanTag(ovInput.tag); ov.tag = true; } catch (err) { warnings.push(`${label}: ${errorMessage(err)}`); }
    }
    let styles: Record<string, string> = { ...(spec.styles || {}) };
    if (isRoot && isPage(parentId)) {
      const pos = nextArtboardPosition(parentId);
      styles = { left: `${pos.x}px`, top: `${pos.y}px`, width: "390px", height: "fit-content", backgroundColor: "#ffffff", overflow: "hidden", ...styles, position: "absolute" };
    }
    if (ovInput?.styles) {
      const merged = lenientMerge(mergeStyles, ovInput.styles, warnings, label);
      Object.assign(styles, merged);
      if (Object.keys(merged).length) ov.styles = Object.keys(merged);
    }
    const attrs = { ...(spec.attrs || {}) };
    if (ovInput?.attrs) {
      const attrTag = tag;
      const merged = lenientMerge((b, p) => mergeAttrs(b, p, attrTag), ovInput.attrs, warnings, label);
      for (const [k, v] of Object.entries(ovInput.attrs)) {
        if (v === null || v === "") delete attrs[k];
      }
      Object.assign(attrs, merged);
      if (Object.keys(ovInput.attrs).length) ov.attrs = Object.keys(ovInput.attrs);
    }
    const defined = new Set(definedRootClasses(s.rootCss));
    let classes = (spec.classes || []).filter((c) => defined.has(c));
    if (ovInput?.classes !== undefined) {
      try {
        classes = cleanClassList(ovInput.classes).filter((c) => defined.has(c));
        ov.classes = true;
      } catch (err) {
        warnings.push(`${label}: ${errorMessage(err)}`);
      }
    }
    const noText = SVG_TAGS.has(tag) || VOID_TAGS.has(tag);
    let text = noText ? "" : String(spec.text ?? "");
    if (!noText && ovInput?.text !== undefined) {
      text = cleanText(ovInput.text);
      ov.text = true;
    }
    const id = isRoot ? instanceRootId : newId();
    s.nodes[id] = {
      id,
      name: label,
      tag,
      parentId,
      children: [],
      text,
      styles,
      attrs,
      ...(classes.length ? { classes } : {}),
      componentId: compId,
      componentKey: spec.key,
      ...(!isRoot ? { componentRootId: instanceRootId } : {}),
      ...(Object.keys(ov).length ? { componentOverrides: ov } : {}),
    };
    insertChild(s.nodes[parentId], id, index);
    let createdCount = 1;
    if (!VOID_TAGS.has(tag)) {
      for (const childSpec of spec.children || []) {
        const why = nestError(s.nodes[id], childSpec.tag);
        if (why) { warnings.push(`${childSpec.name}: ${why}; skipped`); continue; }
        createdCount += createInstanceNodeFromSpec(childSpec, compId, instanceRootId, id, undefined, overrides, null, false, warnings);
      }
    }
    return createdCount;
  }

  function instantiateIntoState(comp: Component, parentId: string, index: number | undefined, overrides: Overrides = {}, rootNameOverride: string | null = null, warnings: string[] = []) {
    const rootId = newId();
    const count = createInstanceNodeFromSpec(comp.tree, comp.id, rootId, parentId, index, overrides, rootNameOverride, true, warnings);
    return { rootId, count };
  }

  function propagateComponent(comp: Component, warnings: string[] = []): PropagateStats {
    const s = getState();
    const readNodes = peekNodes();
    const rootIds = Object.values(readNodes)
      .filter((n) => n.componentId === comp.id && (!n.componentRootId || n.componentRootId === n.id))
      .map((n) => n.id);
    const defined = new Set(definedRootClasses(s.rootCss));
    let updatedInstances = 0;
    let createdNodes = 0;
    let removedNodes = 0;

    for (const instRootId of rootIds) {
      const rootNode = s.nodes[instRootId];
      if (!rootNode) continue;
      updatedInstances += 1;
      const byKey: Map<string, Layer> = new Map();
      const curReadNodes = peekNodes();
      for (const n of Object.values(curReadNodes)) {
        if (n.componentRootId === rootNode.id && n.componentKey) byKey.set(n.componentKey, s.nodes[n.id]);
      }
      const visited: Set<string> = new Set();

      const syncSpec = (spec: ComponentTree, parentId: string, isRoot: boolean): string | undefined => {
        const existing = isRoot ? rootNode : byKey.get(spec.key);
        if (!existing) {
          createdNodes += createInstanceNodeFromSpec(spec, comp.id, rootNode.id, parentId, undefined, null, null, false, warnings);
          const createdId = s.nodes[parentId].children[s.nodes[parentId].children.length - 1];
          const markVisited = (nid: string): void => {
            visited.add(nid);
            for (const c of s.nodes[nid]?.children || []) markVisited(c);
          };
          if (createdId) markVisited(createdId);
          return createdId;
        }

        visited.add(existing.id);
        // Someone moved this part elsewhere inside the instance: it goes back where the component puts it, so take
        // it out of the parent that lists it now (otherwise two parents would claim it).
        if (!isRoot && existing.parentId !== parentId) {
          const prev = existing.parentId ? s.nodes[existing.parentId] : undefined;
          if (prev) prev.children = prev.children.filter((c) => c !== existing.id);
        }
        existing.parentId = parentId;
        existing.componentId = comp.id;
        existing.componentKey = spec.key;
        if (isRoot) delete existing.componentRootId;
        else existing.componentRootId = rootNode.id;

        const ov = existing.componentOverrides || {};
        if (!ov.name) existing.name = spec.name;
        if (!ov.tag && existing.tag !== spec.tag) {
          const why = nestError(s.nodes[parentId], spec.tag, { artboard: isPage(parentId) });
          if (why) warnings.push(`${existing.name}: cannot switch tag to <${spec.tag}> (${why})`);
          else existing.tag = spec.tag;
        }
        const noText = SVG_TAGS.has(existing.tag) || VOID_TAGS.has(existing.tag);
        if (!ov.text) existing.text = noText ? "" : String(spec.text ?? "");
        else if (noText) existing.text = "";

        const nextStyles: Record<string, string> = { ...(spec.styles || {}) };
        if (isRoot && isPage(parentId)) {
          for (const k of ["left", "top", "position"]) {
            if (k in existing.styles) nextStyles[k] = existing.styles[k];
          }
        }
        for (const k of ov.styles || []) {
          if (k in existing.styles) nextStyles[k] = existing.styles[k];
          else delete nextStyles[k];
        }
        existing.styles = nextStyles;

        const nextAttrs: Record<string, string> = { ...(spec.attrs || {}) };
        for (const k of ov.attrs || []) {
          if (k in existing.attrs) nextAttrs[k] = existing.attrs[k];
          else delete nextAttrs[k];
        }
        existing.attrs = nextAttrs;

        if (!ov.classes) {
          const cls = (spec.classes || []).filter((c) => defined.has(c));
          if (cls.length) existing.classes = cls;
          else delete existing.classes;
        }

        const customChildren = existing.children.filter((cid) => s.nodes[cid] && s.nodes[cid].componentRootId !== rootNode.id);
        const nextChildren: string[] = [];
        if (!VOID_TAGS.has(existing.tag)) {
          for (const cSpec of spec.children || []) {
            const why = nestError(existing, cSpec.tag);
            if (why) { warnings.push(`${cSpec.name}: ${why}; skipped`); continue; }
            const cid = syncSpec(cSpec, existing.id, false);
            if (cid) nextChildren.push(cid);
          }
        }
        for (const cid of customChildren) nextChildren.push(cid);
        existing.children = nextChildren;
        return existing.id;
      };

      syncSpec(comp.tree, (rootNode.parentId as string), true);

      const pid = safePageOf(rootNode.id);
      // Layers of this instance the new tree no longer has. Anything inside them that isn't part of the instance
      // (a layer someone added or moved in) moves up to the nearest ancestor that stays, instead of being orphaned.
      const afterNodes = peekNodes();
      const stray = new Set(Object.keys(afterNodes).filter((nid) => afterNodes[nid].componentRootId === rootNode.id && !visited.has(nid)));
      for (const nid of stray) {
        for (const cid of [...(afterNodes[nid]?.children || [])]) {
          if (stray.has(cid) || !afterNodes[cid]) continue;
          let up = afterNodes[nid].parentId;
          while (up && stray.has(up)) up = afterNodes[up]?.parentId ?? null;
          if (!up || !afterNodes[up]) continue;
          s.nodes[cid].parentId = up;
          s.nodes[up].children.push(cid);
        }
      }
      for (const nid of stray) {
        const n = s.nodes[nid];
        if (!n) continue;
        for (const cm of s.comments || []) {
          if (cm.nodeId === nid) {
            if (!cm.layerName) cm.layerName = n.name;
            if (!cm.pageId && pid) cm.pageId = pid;
          }
        }
        // Take it out of whatever parent lists it now, so no child list points at a removed layer.
        const parent = n.parentId ? s.nodes[n.parentId] : undefined;
        if (parent) parent.children = parent.children.filter((c) => c !== nid);
        delete s.nodes[nid];
        removedNodes += 1;
      }
    }
    return { updatedInstances, createdNodes, removedNodes };
  }

  function listComponents(doc: Doc = getState()) {
    const counts: Record<string, number> = {};
    const perPage: Record<string, Record<string, number>> = {};
    for (const n of Object.values(doc.nodes)) {
      if (!n.componentId) continue;
      // Only roots count as "an instance" — descendants inside the tree share the same root and would inflate the
      // count by the slot count.
      if (n.componentRootId) continue;
      counts[n.componentId] = (counts[n.componentId] || 0) + 1;
      // pageId walk is cheap (parent chain until a page); group instances by the page they live on so an agent
      // answering "where is this component used?" doesn't have to call find_nodes and dedupe by hand.
      let pid = n.parentId;
      while (pid) {
        const p = doc.nodes[pid];
        if (!p) break;
        if (doc.pages.includes(pid)) break;
        pid = p.parentId;
      }
      pid = (pid && doc.pages.includes(pid)) ? pid : (doc.pages[0] || null);
      if (!pid) continue;
      (perPage[n.componentId] ||= {})[pid] = (perPage[n.componentId][pid] || 0) + 1;
    }
    return Object.values(doc.components || {}).map((c) => ({
      id: c.id,
      name: c.name,
      rootTag: c.tree.tag,
      classes: c.tree.classes || [],
      slots: collectComponentSlots(c.tree),
      instanceCount: counts[c.id] || 0,
      instanceCountByPage: perPage[c.id] || {},
    }));
  }

  function createComponent({ name, nodeId, html, linkSource = true, overwrite = false }: { name: string, nodeId?: string, html?: string, linkSource?: boolean, overwrite?: boolean }, source: string = "mcp") {
    const s0 = getState();
    const compId = validateComponentId(name);
    if (!nodeId && !html) throw new HttpError(400, "Provide either nodeId or html to create a component");
    if (s0.components?.[compId] && !overwrite) {
      throw new HttpError(409, `Component "${compId}" already exists (pass overwrite: true to replace it)`);
    }
    const warnings: string[] = [];
    let tree: ComponentTree;
    if (nodeId) {
      const src = getNode(nodeId);
      if (isPage(src.id)) throw new HttpError(400, "Pages cannot be converted into components");
      tree = nodeToComponentTree(src.id);
    } else {
      const specs = parseComponentHtml((html as string), warnings);
      if (specs.length !== 1) throw new HttpError(400, "Component HTML must have a single root element");
      tree = specToComponentTree(specs[0], { prevTree: s0.components?.[compId]?.tree || null, warnings });
    }
    const comp: Component = { id: compId, name: cleanName(name, compId), tree: normalizeComponentTree(tree, { warnings }) };
    let stats: PropagateStats = { updatedInstances: 0, createdNodes: 0, removedNodes: 0 };
    mutate(source, (s) => {
      s.components = { ...(s.components || {}), [compId]: comp };
      if (nodeId && linkSource) linkNodeSubtreeToComponent(nodeId, comp);
      if (overwrite) stats = propagateComponent(comp, warnings);
      return comp;
    }, { tool: "create_component", target: compId, nodeIds: nodeId ? [nodeId] : [] });
    return {
      id: comp.id,
      name: comp.name,
      slots: collectComponentSlots(comp.tree),
      linkedSource: Boolean(nodeId && linkSource),
      ...(overwrite ? stats : {}),
      ...(warnings.length ? { warnings } : {}),
    };
  }

  function instantiateComponent({ component, parentId, index, name, overrides }: { component: string, parentId?: string, index?: number, name?: string, overrides?: Overrides }, source: string = "mcp") {
    const s0 = getState();
    const comp = s0.components?.[component];
    if (!comp) throw new HttpError(404, `Component "${component}" not found${didYouMean("component", component, Object.values(getState().components || {}))}`);
    const parent = getNode((typeof parentId === "string" ? parentId.trim() : "") || s0.rootId);
    assertCanNest(parent, comp.tree.tag);
    const warnings: string[] = [];
    // An override whose key names no slot, key or layer would otherwise be dropped without a word.
    const unknown = Object.keys(overrides || {}).filter((k) => !findTreeNode(comp.tree, k));
    if (unknown.length) {
      const slots = collectComponentSlots(comp.tree).map((sl) => sl.slot || sl.key);
      warnings.push(`Override${unknown.length > 1 ? "s" : ""} ${unknown.map((k) => `"${k}"`).join(", ")} match${unknown.length > 1 ? "" : "es"} no slot in "${comp.id}" and ${unknown.length > 1 ? "were" : "was"} ignored (slots: ${slots.join(", ")})`);
    }
    const res = mutate(source, () => instantiateIntoState(comp, parent.id, index, overrides || {}, name || null, warnings), {
      tool: "instantiate_component",
      target: comp.id,
    });
    return {
      id: res.rootId,
      component: comp.id,
      name: getState().nodes[res.rootId].name,
      parentId: parent.id,
      layers: res.count,
      ...(warnings.length ? { warnings } : {}),
    };
  }

  function assertCanNest(parent: { id: string, tag: string } | Layer, childTag: string, opts?: { artboard?: boolean }) {
    const why = nestError(parent, childTag, opts);
    if (why) throw new HttpError(400, why);
  }

  function updateComponent({ component, html, slot = "root", patch, patches, appendHtml, removeSlot, verbose = false }: { component: string, html?: string, slot?: string, patch?: Record<string, any>,
  patches?: Array<{ slot?: string, patch: Record<string, any> }>,
  appendHtml?: { html?: string, parentSlot?: string, index?: number }, removeSlot?: string, verbose?: boolean }, source: string = "mcp") {
    const prevComp = getState().components?.[component];
    if (!prevComp) throw new HttpError(404, `Component "${component}" not found${didYouMean("component", component, Object.values(getState().components || {}))}`);
    if (html === undefined && !patch && !patches?.length && !appendHtml?.html && !removeSlot) throw new HttpError(400, "Nothing to update: pass html, patch, patches, appendHtml or removeSlot");
    const warnings: string[] = [];
    let nextTree: ComponentTree;
    if (html !== undefined) {
      const specs = parseComponentHtml(html, warnings);
      if (specs.length !== 1) throw new HttpError(400, "Component HTML must have a single root element");
      nextTree = specToComponentTree(specs[0], { prevTree: prevComp.tree, warnings });
    } else {
      nextTree = structuredClone(prevComp.tree);
      if (removeSlot) {
        if (removeSlot === "root" || removeSlot === nextTree.key) throw new HttpError(400, "Cannot remove the component root");
        let removed = false;
        const prune = (node: ComponentTree): void => {
          const before = node.children.length;
          node.children = node.children.filter((c) => {
            const match = c.slot === removeSlot || c.key === removeSlot || c.name === removeSlot;
            if (match) removed = true;
            return !match;
          });
          if (node.children.length === before || !removed) node.children.forEach(prune);
        };
        prune(nextTree);
        if (!removed) throw new HttpError(404, `Slot "${removeSlot}" not found in component "${component}"`);
      }
      if (appendHtml?.html) {
        const target = findTreeNode(nextTree, appendHtml.parentSlot || "root");
        if (!target) throw new HttpError(404, `Parent slot "${appendHtml.parentSlot}" not found`);
        const specs = parseComponentHtml(appendHtml.html, warnings);
        if (!specs.length) throw new HttpError(400, warnings.find((w) => w.startsWith("<icon")) || "No elements found in appendHtml.html");
        const usedKeys = collectTreeKeys(nextTree);
        const counter = { n: usedKeys.size };
        const idx = typeof appendHtml.index === "number" && Number.isInteger(appendHtml.index) ? Math.max(0, Math.min(appendHtml.index, target.children.length)) : target.children.length;
        const inserted = specs.map((sp) => {
          assertCanNest({ id: "comp", tag: target.tag }, specTag(sp));
          return specToComponentTree(sp, { usedKeys, counter, warnings, isRoot: false });
        });
        target.children.splice(idx, 0, ...inserted);
      }
      // A list of { slot, patch } items lets one call change many slots in a single undo step (a 6-slot edit
      // would otherwise return the full slots list six times).
      const patchList = patches?.length ? patches : patch ? [{ slot, patch }] : [];
      for (const item of patchList) {
        const targetSlot = item.slot || "root";
        const target = findTreeNode(nextTree, targetSlot);
        if (!target) throw new HttpError(404, `Slot "${targetSlot}" not found in component "${component}"`);
        const p = item.patch;
        if (p.name !== undefined) target.name = cleanName(p.name, target.name);
        if (p.tag !== undefined) {
          const nextTag = cleanTag(p.tag);
          if (target.children.length && VOID_TAGS.has(nextTag)) throw new HttpError(400, `<${nextTag}> can't contain child layers`);
          target.tag = nextTag;
        }
        if (p.text !== undefined) target.text = SVG_TAGS.has(target.tag) || VOID_TAGS.has(target.tag) ? "" : cleanText(p.text);
        if (p.styles !== undefined) target.styles = mergeStyles(p.replaceStyles ? {} : target.styles, p.styles);
        if (p.attrs !== undefined) target.attrs = mergeAttrs(target.attrs, p.attrs, target.tag);
        let nextClasses = target.classes ? [...target.classes] : [];
        if (p.classes !== undefined) nextClasses = definedClasses(cleanClassList(p.classes));
        if (p.addClasses !== undefined) nextClasses = definedClasses(cleanClassList([...nextClasses, ...p.addClasses]));
        if (p.removeClasses !== undefined) {
          const drop = new Set(cleanClassList(p.removeClasses));
          nextClasses = nextClasses.filter((c) => !drop.has(c));
        }
        if (nextClasses.length) target.classes = nextClasses;
        else delete target.classes;
      }
    }
    const updatedComp = { ...prevComp, tree: normalizeComponentTree(nextTree, { warnings }) };
    let stats: PropagateStats | undefined;
    mutate(source, (s) => {
      s.components = { ...(s.components || {}), [updatedComp.id]: updatedComp };
      stats = propagateComponent(updatedComp, warnings);
      return updatedComp;
    }, { tool: "update_component", target: updatedComp.id });
    const allSlots = collectComponentSlots(updatedComp.tree);
    return {
      component: updatedComp.id,
      ...(stats || {}),
      // The slot list can be 100+ entries for a detailed component; the count and changed slot names are enough
      // to confirm the call landed. Pass verbose: true to get the full list (slot, key, tag, name per entry).
      slotCount: allSlots.length,
      changedSlots: (patches?.length ? patches.map((p) => p.slot || "root") : patch ? [slot || "root"] : []),
      ...(verbose ? { slots: allSlots } : {}),
      ...(warnings.length ? { warnings } : {}),
    };
  }

  function deleteComponent({ component, detach = true }: { component: string, detach?: boolean }, source: string = "mcp") {
    const comp = getState().components?.[component];
    if (!comp) throw new HttpError(404, `Component "${component}" not found${didYouMean("component", component, Object.values(getState().components || {}))}`);
    let detachedInstances = 0;
    mutate(source, (s) => {
      const nextComponents = { ...(s.components || {}) };
      delete nextComponents[comp.id];
      s.components = nextComponents;
      if (detach) {
        for (const [nid, n] of Object.entries(peekNodes())) {
          if (n.componentId !== comp.id) continue;
          if (!n.componentRootId) detachedInstances += 1;
          const live = s.nodes[nid];
          delete live.componentId;
          delete live.componentRootId;
          delete live.componentKey;
          delete live.componentOverrides;
        }
      }
    }, { tool: "delete_component", target: comp.id });
    return { deleted: comp.id, detachedInstances };
  }

  return {
    list: listComponents,
    create: createComponent,
    instantiate: instantiateComponent,
    instantiateIntoState,
    update: updateComponent,
    remove: deleteComponent,
    propagate: propagateComponent,
  };
}
