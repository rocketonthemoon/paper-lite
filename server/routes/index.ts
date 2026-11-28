// Groups HTTP route registration by area so server/index.ts stays focused on startup, state, and wiring.
import { registerCanvasRoutes } from "./canvas.ts";
import { registerHistoryRoutes } from "./history.ts";
import { registerProjectRoutes } from "./projects.ts";
import { registerSystemRoutes } from "./system.ts";

export type RouteDeps = import("./projects.ts").ProjectRouteDeps & import("./canvas.ts").CanvasRouteDeps & import("./history.ts").HistoryRouteDeps & import("./system.ts").SystemRouteDeps;

export function registerRoutes(app: import("express").Express, deps: RouteDeps) {
  registerSystemRoutes(app, deps);
  registerCanvasRoutes(app, deps);
  registerHistoryRoutes(app, deps);
  registerProjectRoutes(app, deps);
}
