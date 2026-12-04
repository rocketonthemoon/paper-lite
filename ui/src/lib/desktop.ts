// Desktop (Wails v2 WebView) capability detection and origin resolution.
//
// In standard browsers and automated E2E tests, isDesktop() is false and the UI uses
// native location.origin. Inside the Wails desktop app, origin is wails://wails.localhost
// (or http://wails.localhost), so URLs meant for external MCP clients and the system
// browser resolve via GET /api/runtime.

export type RuntimeInfo = {
  publicUrl: string;
  mcpUrl: string;
  version?: string;
};

export type DesktopWindowLike = {
  runtime?: {
    BrowserOpenURL?: (url: string) => void;
    ClipboardSetText?: (text: string) => Promise<boolean>;
  };
  go?: {
    main?: {
      DesktopApp?: {
        GetServerInfo?: () => Promise<{ publicUrl?: string, mcpUrl?: string, port?: number, dataDir?: string }>;
        SaveZipExport?: (projectId: string, format: string) => Promise<string>;
      };
    };
  };
  location?: { hostname?: string, origin?: string };
};

let runtimePublicUrl = "";

function defaultWindow(): DesktopWindowLike | undefined {
  const g = globalThis as unknown as {
    window?: DesktopWindowLike;
    location?: { hostname?: string, origin?: string };
  };
  return g.window ?? (g.location ? { location: g.location } : undefined);
}

export function isDesktop(win?: DesktopWindowLike): boolean {
  const w = win ?? defaultWindow();
  if (!w) return false;
  const host = w.location?.hostname ?? "";
  return Boolean(w.runtime || w.go || host === "wails.localhost");
}

export function setRuntimePublicUrl(url: string): void {
  runtimePublicUrl = String(url || "").trim().replace(/\/+$/, "");
}

export function publicOrigin(win?: DesktopWindowLike): string {
  const w = win ?? defaultWindow();
  if (!isDesktop(w)) {
    return w?.location?.origin || "http://localhost:3000";
  }
  return runtimePublicUrl || "http://127.0.0.1:3000";
}

export async function initRuntime(fetchFn: typeof fetch = fetch, win?: DesktopWindowLike): Promise<RuntimeInfo | null> {
  try {
    const res = await fetchFn("/api/runtime");
    if (res.ok) {
      const data = (await res.json()) as Partial<RuntimeInfo>;
      if (data?.publicUrl) {
        setRuntimePublicUrl(data.publicUrl);
        return {
          publicUrl: runtimePublicUrl,
          mcpUrl: data.mcpUrl || `${runtimePublicUrl}/mcp`,
          version: data.version,
        };
      }
    }
  } catch {
    // Fall through to Wails Go binding fallback when in desktop WebView.
  }

  const w = win ?? defaultWindow();
  if (isDesktop(w)) {
    try {
      const info = await w?.go?.main?.DesktopApp?.GetServerInfo?.();
      if (info?.publicUrl) {
        setRuntimePublicUrl(info.publicUrl);
        return {
          publicUrl: runtimePublicUrl,
          mcpUrl: info.mcpUrl || `${runtimePublicUrl}/mcp`,
        };
      }
    } catch {
      // Best-effort fallback; keep default 127.0.0.1:3000.
    }
  }
  return null;
}
