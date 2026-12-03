// Per-artboard content fingerprinting and bounded audit caching so edits to one artboard
// don't force headless Chrome reloads or duplicate DOM audits on untouched artboards.
import crypto from "node:crypto";
import type { Doc, Layer } from "./types.ts";

export function createArtboardContentHasher() {
  let lastDocId = "";
  let lastVersion = -1;
  let lastRootCssHash = "";
  const subtreeCache = new Map<string, string>();

  const rootCssDigest = (doc: Doc): string => {
    if (doc.id === lastDocId && doc.version === lastVersion && lastRootCssHash) {
      return lastRootCssHash;
    }
    lastDocId = doc.id;
    lastVersion = doc.version;
    subtreeCache.clear();
    lastRootCssHash = crypto.createHash("sha1").update(JSON.stringify(doc.rootCss || {})).digest("hex").slice(0, 16);
    return lastRootCssHash;
  };

  const subtreeDigest = (doc: Doc, artboardId: string): string => {
    rootCssDigest(doc);
    const cached = subtreeCache.get(artboardId);
    if (cached) return cached;
    const h = crypto.createHash("sha1");
    const seen = new Set<string>();
    const walk = (id: string) => {
      if (seen.has(id)) return;
      seen.add(id);
      const n: Layer | undefined = doc.nodes[id];
      if (!n) {
        h.update(`!${id}\0`);
        return;
      }
      h.update(JSON.stringify([
        n.id,
        n.name,
        n.tag,
        n.text || "",
        n.classes || null,
        n.styles,
        n.attrs,
        n.children,
      ]));
      h.update("\0");
      for (const c of n.children || []) walk(c);
    };
    walk(artboardId);
    const digest = h.digest("hex").slice(0, 16);
    subtreeCache.set(artboardId, digest);
    return digest;
  };

  const keyFor = (doc: Doc, artboardId: string, fontsRev: number, assetsRev: number = 0): string =>
    `${doc.id}:${fontsRev}:${assetsRev}:${rootCssDigest(doc)}:${subtreeDigest(doc, artboardId)}`;

  return { keyFor };
}

export function createAuditCache<T = any>(limit: number = 32) {
  const entries = new Map<string, T>();

  const get = (key: string): T | undefined => {
    const val = entries.get(key);
    if (val === undefined) return undefined;
    entries.delete(key);
    entries.set(key, val);
    return structuredClone(val);
  };

  const set = (key: string, value: T) => {
    if (entries.has(key)) entries.delete(key);
    else if (entries.size >= limit) {
      const oldest = entries.keys().next().value;
      if (oldest !== undefined) entries.delete(oldest);
    }
    entries.set(key, structuredClone(value));
  };

  const clear = () => entries.clear();

  return { get, set, clear };
}

export function createStringCache(limit: number = 32) {
  const entries = new Map<string, string>();

  const get = (key: string): string | undefined => {
    const val = entries.get(key);
    if (val === undefined) return undefined;
    entries.delete(key);
    entries.set(key, val);
    return val;
  };

  const set = (key: string, value: string) => {
    if (entries.has(key)) entries.delete(key);
    else if (entries.size >= limit) {
      const oldest = entries.keys().next().value;
      if (oldest !== undefined) entries.delete(oldest);
    }
    entries.set(key, value);
  };

  const clear = () => entries.clear();

  return { get, set, clear, size: () => entries.size };
}
