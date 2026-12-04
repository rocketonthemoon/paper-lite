// Globals the editor defines at startup, typed for `npm run typecheck:ui` (svelte-check).
interface Window {
  // The bridge between the editor engine (src/editor) and the Svelte components, set up by sync.ts.
  weft: ReturnType<typeof import("./editor/sync.ts").weftBridge>;
  // Optional Wails v2 runtime globals present when running inside the desktop WebView.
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
}
