// Shared Express route wrappers and request metadata helpers.

/** @typedef {import("express").Request<Record<string, string>>} Req (route params like :id are single strings) */
/** @typedef {import("express").Response} Res */

/** @param {import("express").Request<any>} req */
export const who = (req) => req.get("x-client-id") || "api";

// A route handler: what it returns is sent as JSON; an error becomes { error } with its status (500 when it has none).
/** @param {(req: Req, res: Res) => unknown} fn */
export const wrap = (fn) => async (/** @type {Req} */ req, /** @type {Res} */ res) => {
  try {
    const out = await fn(req, res);
    if (out !== undefined && !res.headersSent) res.json(out);
  } catch (error) {
    const err = /** @type {Error & { status?: number, details?: Record<string, unknown> }} */ (error);
    if (!err.status) console.error("[weft]", err);
    res.status(err.status || 500).json({ error: err.message, ...(err.details || {}) });
  }
};
