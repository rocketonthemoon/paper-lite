// Live SSE stream (/events) and Streamable HTTP MCP endpoints (/mcp, /paper-lite/mcp).
import { randomUUID } from "node:crypto";
import { StreamableHTTPServerTransport } from "@modelcontextprotocol/sdk/server/streamableHttp.js";

/**
 * @typedef {import("express").Request} Request
 * @typedef {import("express").Response} Response
 * @typedef {import("@modelcontextprotocol/sdk/server/mcp.js").McpServer} McpServer
 * @typedef {import("../types.js").Doc} Doc
 * @typedef {import("../types.js").HistoryState} HistoryState
 * @typedef {import("../types.js").ProjectMeta} ProjectMeta
 * @typedef {import("../presence.js").AgentSession} AgentSession
 * @typedef {{
 *   getState: () => Doc,
 *   projectList: () => ProjectMeta[],
 *   fonts: import("../fonts.js").FontLibrary,
 *   getFontsRev: () => number,
 *   presencePayload: () => unknown,
 *   historyPayload: () => HistoryState,
 *   allActivitySessions: () => Promise<unknown[]>,
 *   sseClients: Set<Response>,
 *   editorClients: Set<Response>,
 *   agentSessions: Map<string, AgentSession>,
 *   agentCursors: Map<string, unknown>,
 *   agentFromRequest: (req: Request, clientName: string | null, issuedKey?: string | null) => AgentSession,
 *   emitPresence: (includeNodes?: boolean) => void,
 *   mcpContextStore: import("node:async_hooks").AsyncLocalStorage<{ agent?: AgentSession, tool?: string, detail?: string, target?: string }>,
 *   acquireMcpServer: () => McpServer,
 *   releaseMcpServer: (server: McpServer, transport: StreamableHTTPServerTransport) => Promise<void>,
 * }} SystemRouteDeps
 */

/** @param {string} toolName @param {any} args */
function mcpToolDetail(toolName, args) {
  if (!args || typeof args !== "object") return "";
  if (toolName === "update_styles" && Array.isArray(args.updates)) {
    const keys = [...new Set(args.updates.flatMap((/** @type {any} */ u) => Object.keys(u.styles || {})))];
    return keys.slice(0, 3).join(", ");
  }
  if (toolName === "update_node" && args.styles) return Object.keys(args.styles).slice(0, 3).join(", ");
  if (toolName === "write_html") return args.mode === "replace" ? "replace" : "";
  if (toolName === "create_artboard" && args.name) return String(args.name).slice(0, 28);
  if (toolName === "get_screenshot" && args.scale) return `${args.scale}x`;
  if (toolName === "audit_artboard" && args.width) return `${args.width}px`;
  if (toolName === "get_jsx" && args.format) return String(args.format);
  return "";
}

/** @param {import("express").Express} app @param {SystemRouteDeps} d */
export function registerSystemRoutes(app, d) {
  app.get("/events", async (req, res) => {
    const state = d.getState();
    res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache", Connection: "keep-alive" });
    res.write(`event: state\ndata: ${JSON.stringify({ source: "init", state })}\n\n`);
    res.write(`event: projects\ndata: ${JSON.stringify({ projects: d.projectList() })}\n\n`);
    res.write(`event: fonts\ndata: ${JSON.stringify({ fonts: d.fonts.list(), v: 0, rev: d.getFontsRev() })}\n\n`);
    res.write(`event: presence\ndata: ${JSON.stringify(d.presencePayload())}\n\n`);
    res.write(`event: history\ndata: ${JSON.stringify(d.historyPayload())}\n\n`);
    res.write(`event: comments\ndata: ${JSON.stringify({ comments: state.comments || [] })}\n\n`);
    const sessions = await d.allActivitySessions().catch(() => []);
    if (!res.destroyed && !res.closed) {
      res.write(`event: activity\ndata: ${JSON.stringify({ sessions })}\n\n`);
    }
    d.sseClients.add(res);
    if (req.query.role === "editor") d.editorClients.add(res);
    const ping = setInterval(() => res.write(": ping\n\n"), 25000);
    req.on("close", () => { clearInterval(ping); d.sseClients.delete(res); d.editorClients.delete(res); });
  });

  app.post(["/mcp", "/paper-lite/mcp"], async (req, res) => {
    const msgs = Array.isArray(req.body) ? req.body : [req.body];
    const initMsg = msgs.find((m) => m?.method === "initialize");
    // A new connection without its own client id gets a session id; the client returns it on every later request.
    let issuedKey = null;
    if (initMsg && !req.get("x-weft-client") && !req.get("mcp-session-id")) {
      issuedKey = `weft-${randomUUID()}`;
      res.setHeader("Mcp-Session-Id", issuedKey);
    }
    const agent = d.agentFromRequest(req, initMsg?.params?.clientInfo?.name || null, issuedKey);
    const callMsg = msgs.find((m) => m?.method === "tools/call");
    const tool = callMsg?.params?.name || "";
    const detail = tool ? mcpToolDetail(tool, callMsg?.params?.arguments) : "";

    const server = d.acquireMcpServer();
    const transport = new StreamableHTTPServerTransport({ sessionIdGenerator: undefined });
    res.on("close", () => { d.releaseMcpServer(server, transport); });
    try {
      await server.connect(transport);
      await d.mcpContextStore.run({ agent, tool, detail }, () => transport.handleRequest(req, res, req.body));
    } catch (err) {
      console.error("[weft] MCP error:", err);
      if (!res.headersSent) res.status(500).json({ jsonrpc: "2.0", error: { code: -32603, message: "Internal server error" }, id: null });
    }
  });

  /** @param {Request} _req @param {Response} res */
  const methodNotAllowed = (_req, res) =>
    res.status(405).json({ jsonrpc: "2.0", error: { code: -32000, message: "Method not allowed (stateless server)" }, id: null });
  app.get(["/mcp", "/paper-lite/mcp"], methodNotAllowed);

  // A client ending a session we issued: forget it and take its cursor off the canvas.
  app.delete(["/mcp", "/paper-lite/mcp"], (req, res) => {
    const key = req.get("mcp-session-id");
    const sess = key?.startsWith("weft-") ? d.agentSessions.get(key) : null;
    if (!key || !sess) return methodNotAllowed(req, res);
    d.agentSessions.delete(key);
    d.agentCursors.delete(sess.id);
    d.emitPresence(false);
    res.status(200).end();
  });
}
