// Declare window.weft, defined in ui/src/editor/sync.ts after Svelte components mount.
interface Window {
  // The bridge between the editor engine (src/editor) and the Svelte components, set up by sync.ts.
  weft: ReturnType<typeof import("./editor/sync.ts").weftBridge>;
  // Optional Wails v2 runtime globals present when running inside the desktop WebView.
  runtime?: {
    BrowserOpenURL?: (url: string) => void;
    ClipboardSetText?: (text: string) => Promise<boolean>;
    EventsOn?: (eventName: string, callback: (...data: unknown[]) => void) => () => void;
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
