// Shared helpers for tests that run a real weft Go server in a child process.
import { execFileSync, spawn } from "node:child_process";
import fsSync from "node:fs";
import net from "node:net";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const EXE = process.platform === "win32" ? ".exe" : "";

let builtServerBin: string | null = null;
let builtStdioBin: string | null = null;

function buildGoBin(pkg: string, prefix: string): string {
  const out = path.join(os.tmpdir(), `${prefix}-${process.pid}${EXE}`);
  execFileSync("go", ["build", "-o", out, pkg], { cwd: ROOT, stdio: "inherit" });
  process.once("exit", () => { try { fsSync.rmSync(out, { force: true }); } catch {} });
  return out;
}

export function resolveServerBin(): string {
  const env = process.env.WEFT_SERVER_BIN?.trim();
  if (env) return env;
  if (!builtServerBin) builtServerBin = buildGoBin("./cmd/weft", "weft-test-server");
  return builtServerBin;
}

export function resolveStdioBin(): string {
  const env = process.env.WEFT_STDIO_BIN?.trim();
  if (env) return env;
  if (!builtStdioBin) builtStdioBin = buildGoBin("./cmd/weft-stdio", "weft-test-stdio");
  return builtStdioBin;
}

async function freePort() {
  return new Promise<number>((resolve, reject) => {
    const srv = net.createServer();
    srv.unref();
    srv.on("error", reject);
    srv.listen(0, "127.0.0.1", () => {
      const { port } = (srv.address() as import("node:net").AddressInfo);
      srv.close(() => resolve(port));
    });
  });
}

export async function startServer(dataDir: string, extraEnv: Record<string, string> = {}) {
  const port = await freePort();
  const baseUrl = `http://127.0.0.1:${port}`;
  const serverBin = resolveServerBin();
  const child = spawn(serverBin, [], {
    cwd: ROOT,
    env: { ...process.env, HOST: "127.0.0.1", PORT: String(port), PUBLIC_URL: baseUrl, DATA_DIR: dataDir, CHROME_PATH: "", ...extraEnv },
    stdio: ["ignore", "pipe", "pipe"],
  });
  let logs = "";
  child.stdout?.on("data", (d) => { logs += d; });
  child.stderr?.on("data", (d) => { logs += d; });
  const deadline = Date.now() + 10_000;
  for (;;) {
    if (child.exitCode !== null) throw new Error(`Server exited early:\n${logs}`);
    try { if ((await fetch(`${baseUrl}/api/projects`)).ok) break; } catch {}
    if (Date.now() > deadline) throw new Error(`Server did not start:\n${logs}`);
    await new Promise<void>((r) => setTimeout(r, 60));
  }
  const stop = (signal: NodeJS.Signals = "SIGTERM") => new Promise<void>((r) => {
    if (child.exitCode !== null) return r();
    const t = signal === "SIGKILL" ? null : setTimeout(() => { try { child.kill("SIGKILL"); } catch {} }, 5000);
    child.once("exit", () => { if (t) clearTimeout(t); r(); });
    child.kill(signal);
  });
  return { baseUrl, child, stop };
}

export const api = (base: string) => async (method: string, url: string, body?: Record<string, unknown>): Promise<any> => {
  const res = await fetch(base + url, { method, headers: { "content-type": "application/json" }, body: body && JSON.stringify(body) });
  const data = await res.json();
  if (!res.ok) throw new Error(`${method} ${url} → ${res.status} ${JSON.stringify(data)}`);
  return data;
};

export const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms));

// Call an MCP tool over the stateless HTTP endpoint and return the parsed JSON result (or text).
export async function mcpCall(baseUrl: string, name: string, args: Record<string, any> = {}, headers: Record<string, string> = {}): Promise<any> {
  const res = await fetch(`${baseUrl}/mcp`, {
    method: "POST",
    headers: { "content-type": "application/json", accept: "application/json, text/event-stream", ...headers },
    body: JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/call", params: { name, arguments: args } }),
  });
  const raw = await res.text();
  const line = raw.split(/\r?\n/).find((l) => l.startsWith("data: "));
  const body = JSON.parse(line ? line.slice(6) : raw);
  if (body.error) throw new Error(body.error.message);
  const text = body.result.content?.[0]?.text ?? "";
  if (body.result.isError) throw new Error(text);
  try { return JSON.parse(text); } catch { return text; }
}
