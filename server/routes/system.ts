// Live SSE stream (/events) and Streamable HTTP MCP endpoints (/mcp).
import { randomUUID } from "node:crypto";
import { StreamableHTTPServerTransport } from "@modelcontextprotocol/sdk/server/streamableHttp.js";
import type { Request, Response } from "express";
import type { McpServer } from "@modelcontextprotocol/sdk/server/mcp.js";
import type { Doc, HistoryState, ProjectMeta } from "../types.ts";
import type { AgentSession } from "../presence.ts";

export type SystemRouteDeps = {
  getState: () => Doc,
  projectList: () => ProjectMeta[],
  fonts: import("../fonts.ts").FontLibrary,
  getFontsRev: () => number,
  presencePayload: () => unknown,
  historyPayload: () => HistoryState,
  allActivitySessions: () => Promise<unknown[]>,
  sseClients: Set<Response>,
  editorClients: Set<Response>,
  agentSessions: Map<string, AgentSession>,
  agentCursors: Map<string, unknown>,
  agentFromRequest: (req: Request, clientName: string | null, issuedKey?: string | null) => AgentSession,
  emitPresence: (includeNodes?: boolean) => void,
  noteMcpActivity?: (tool: string, detail?: string | null) => void,
  clearAgentActivity?: (agentId?: string | null) => void,
  mcpContextStore: import("node:async_hooks").AsyncLocalStorage<{ agent?: AgentSession, tool?: string, detail?: string, target?: string }>,
  acquireMcpServer: () => McpServer,
  releaseMcpServer: (server: McpServer, transport: StreamableHTTPServerTransport) => Promise<void>,
};

function mcpToolDetail(toolName: string, args: any) {
  if (!args || typeof args !== "object") return "";
  if (toolName === "update_styles" && Array.isArray(args.updates)) {
    const keys = [...new Set(args.updates.flatMap((u: any) => Object.keys(u.styles || {})))];
    return keys.slice(0, 3).join(", ");
  }
  if (toolName === "update_node" && args.styles) return Object.keys(args.styles).slice(0, 3).join(", ");
  if (toolName === "write_html") return args.mode === "replace" ? "replace" : "";
  if (toolName === "create_artboard" && args.name) return String(args.name).slice(0, 28);
  if (toolName === "create_project" && args.name) return String(args.name).slice(0, 28);
  if (toolName === "get_screenshot" && args.scale) return `${args.scale}x`;
  if (toolName === "audit_artboard" && args.width) return `${args.width}px`;
  if (toolName === "get_jsx" && args.format) return String(args.format);
  return "";
}

export function registerSystemRoutes(app: import("express").Express, d: SystemRouteDeps) {
  app.get("/events", async (req, res) => {
    let closed = false;
    let ping: ReturnType<typeof setInterval> | null = null;
    const cleanup = () => {
      closed = true;
      if (ping) { clearInterval(ping); ping = null; }
      d.sseClients.delete(res);
      d.editorClients.delete(res);
    };
    req.on("close", cleanup);
    res.on("close", cleanup);

    const state = d.getState();
    res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache", Connection: "keep-alive" });
    res.write(`event: state\ndata: ${JSON.stringify({ source: "init", state })}\n\n`);
    res.write(`event: projects\ndata: ${JSON.stringify({ projects: d.projectList() })}\n\n`);
    res.write(`event: fonts\ndata: ${JSON.stringify({ fonts: d.fonts.list(), v: 0, rev: d.getFontsRev() })}\n\n`);
    res.write(`event: presence\ndata: ${JSON.stringify(d.presencePayload())}\n\n`);
    res.write(`event: history\ndata: ${JSON.stringify(d.historyPayload())}\n\n`);
    res.write(`event: comments\ndata: ${JSON.stringify({ comments: state.comments || [] })}\n\n`);
    const sessions = await d.allActivitySessions().catch(() => []);
    if (closed || res.destroyed || res.closed || req.destroyed) return;
    res.write(`event: activity\ndata: ${JSON.stringify({ sessions })}\n\n`);
    d.sseClients.add(res);
    if (req.query.role === "editor") d.editorClients.add(res);
    ping = setInterval(() => {
      if (closed || res.destroyed || res.closed) return cleanup();
      res.write(": ping\n\n");
    }, 25000);
  });

  app.post("/mcp", async (req, res) => {
    const msgs = Array.isArray(req.body) ? req.body : [req.body];
    const initMsg = msgs.find((m) => m?.method === "initialize");
    // A new connection without its own client id gets a session id; the client returns it on every later request.
    let issuedKey = null;
    if (initMsg && !req.get("x-weft-client") && !req.get("mcp-session-id")) {
      issuedKey = `weft-${randomUUID()}`;
      res.setHeader("Mcp-Session-Id", issuedKey);
    }
    const agent = d.agentFromRequest(req, initMsg?.params?.clientInfo?.name || req.get("x-weft-client-name") || null, issuedKey);
    const callMsg = msgs.find((m) => m?.method === "tools/call");
    const tool = callMsg?.params?.name || "";
    const detail = tool ? mcpToolDetail(tool, callMsg?.params?.arguments) : "";

    const server = d.acquireMcpServer();
    const transport = new StreamableHTTPServerTransport({ sessionIdGenerator: undefined });
    res.on("close", () => { d.releaseMcpServer(server, transport); });
    try {
      await server.connect(transport);
      await d.mcpContextStore.run({ agent, tool, detail }, async () => {
        if (tool) d.noteMcpActivity?.(tool, detail);
        await transport.handleRequest(req, res, req.body);
      });
    } catch (err) {
      console.error("[weft] MCP error:", err);
      if (!res.headersSent) res.status(500).json({ jsonrpc: "2.0", error: { code: -32603, message: "Internal server error" }, id: null });
    }
  });

  const methodNotAllowed = (_req: Request, res: Response) =>
    res.status(405).json({ jsonrpc: "2.0", error: { code: -32000, message: "Method not allowed (stateless server)" }, id: null });
  app.get("/mcp", methodNotAllowed);

  // A client ending a session we issued: forget it and take its cursor and active indicator off the canvas.
  app.delete("/mcp", (req, res) => {
    const key = req.get("mcp-session-id");
    const sess = key?.startsWith("weft-") ? d.agentSessions.get(key) : null;
    if (!key || !sess) return methodNotAllowed(req, res);
    d.agentSessions.delete(key);
    d.agentCursors.delete(sess.id);
    d.clearAgentActivity?.(sess.id);
    d.emitPresence(false);
    res.status(200).end();
  });
}
