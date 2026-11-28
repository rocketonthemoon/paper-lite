// Shared Express route wrappers and request metadata helpers.
import type { Response as Res } from "express";

/** (route params like :id are single strings) */
export type Req = import("express").Request<Record<string, string>>;

export const who = (req: import("express").Request<any>) => req.get("x-client-id") || "api";

// A route handler: what it returns is sent as JSON; an error becomes { error } with its status (500 when it has none).
export const wrap = (fn: (req: Req, res: Res) => unknown) => async (req: Req, res: Res) => {
  try {
    const out = await fn(req, res);
    if (out !== undefined && !res.headersSent) res.json(out);
  } catch (error) {
    const err = (error as Error & { status?: number, details?: Record<string, unknown> });
    if (!err.status) console.error("[weft]", err);
    res.status(err.status || 500).json({ error: err.message, ...(err.details || {}) });
  }
};
