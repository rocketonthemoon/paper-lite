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
        GetServerInfo?: () => Promise<{ publicUrl?: string, mcpUrl?: string, port?: number, dataDir?: string, needsWorkspace?: boolean }>;
        GetSyncSnapshot?: () => Promise<import("./lib/desktop.ts").DesktopSyncSnapshot>;
        SaveZipExport?: (projectId: string, format: string) => Promise<string>;
        OpenDataFolder?: () => Promise<void>;
        OpenFolderInOS?: (dir: string) => Promise<void>;
        GetDesktopSettings?: () => Promise<import("./lib/desktop.ts").DesktopSettings>;
        UpdateDesktopSettings?: (settings: import("./lib/desktop.ts").DesktopSettings) => Promise<import("./lib/desktop.ts").DesktopSettings>;
        RemoveRecentWorkspace?: (dir: string) => Promise<import("./lib/desktop.ts").DesktopSettings>;
        BrowseFolder?: (title: string, defaultDir: string) => Promise<string>;
        SelectWorkspace?: (dir: string) => Promise<{ publicUrl?: string, mcpUrl?: string, port?: number, dataDir?: string, needsWorkspace?: boolean }>;
      };
    };
  };
}
