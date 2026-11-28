// Groups HTTP route registration by area so server/index.js stays focused on startup, state, and wiring.
import { registerCanvasRoutes } from "./canvas.js";
import { registerHistoryRoutes } from "./history.js";
import { registerProjectRoutes } from "./projects.js";
import { registerSystemRoutes } from "./system.js";

/** @typedef {import("./projects.js").ProjectRouteDeps & import("./canvas.js").CanvasRouteDeps & import("./history.js").HistoryRouteDeps & import("./system.js").SystemRouteDeps} RouteDeps */

/** @param {import("express").Express} app @param {RouteDeps} deps */
export function registerRoutes(app, deps) {
  registerSystemRoutes(app, deps);
  registerCanvasRoutes(app, deps);
  registerHistoryRoutes(app, deps);
  registerProjectRoutes(app, deps);
}
