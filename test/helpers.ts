// Shared helpers for tests that run a real weft server in a child process.
import { spawn } from "node:child_process";
import net from "node:net";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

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
  const serverBin = process.env.WEFT_SERVER_BIN;
  const child = spawn(serverBin || process.execPath, serverBin ? [] : ["server/index.ts"], {
    cwd: ROOT,
    env: { ...process.env, HOST: "127.0.0.1", PORT: String(port), PUBLIC_URL: baseUrl, DATA_DIR: dataDir, CHROME_PATH: "", ...extraEnv },
    stdio: serverBin ? ["ignore", "pipe", "pipe"] : ["ignore", "pipe", "pipe", "ipc"],
  });
  child.channel?.unref(); // the IPC channel alone must not keep a failed test run alive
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
  // "SIGTERM" means a graceful stop (flush pending writes, then exit). It goes over IPC so it behaves the same on
  // Windows, where child.kill("SIGTERM") terminates the process without running its signal handlers.
  const stop = (signal: NodeJS.Signals = "SIGKILL") => new Promise<void>((r) => {
    if (child.exitCode !== null) return r();
    child.once("exit", () => r());
    if (!serverBin && signal === "SIGTERM" && child.connected) child.send("shutdown");
    else child.kill(signal);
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
