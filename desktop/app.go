package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	goRuntime "runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/rocketonthemoon/weft/desktop/nativerender"
	"github.com/rocketonthemoon/weft/internal/app"
	"github.com/rocketonthemoon/weft/internal/httpapi"
	"github.com/rocketonthemoon/weft/internal/renderer"
	"github.com/rocketonthemoon/weft/internal/types"
	"github.com/rocketonthemoon/weft/internal/wslock"
)

const weftDesktopVersion = "0.3.0"

// ServerInfo describes the embedded weft backend exposed to the desktop UI and user.
type ServerInfo struct {
	PublicURL      string `json:"publicUrl"`
	MCPURL         string `json:"mcpUrl"`
	Port           int    `json:"port"`
	DataDir        string `json:"dataDir"`
	NeedsWorkspace bool   `json:"needsWorkspace"`
}

// ChromeStatus reports whether a Chromium/Chrome binary is available for headless screenshots/audits.
type ChromeStatus struct {
	Available bool   `json:"available"`
	Path      string `json:"path,omitempty"`
}

// BackendOptions configures DesktopApp initialization (env vars fill zero values).
type BackendOptions struct {
	DataDir       string
	SettingsPath  string
	Host          string
	PreferredPort *int
	ChromePath    string
	AllowedHosts  []string
}

// DesktopApp bridges the embedded weft App/HTTP/MCP server to the Wails v2 runtime.
type DesktopApp struct {
	staticFS fs.FS

	switchMu sync.Mutex
	mu       sync.Mutex

	ctx           context.Context
	appCtx        context.Context
	appCancel     context.CancelFunc
	app           *app.App
	appHandler    http.Handler
	httpSrv       *http.Server
	ln            net.Listener
	errCh         chan error
	dataDir       string
	publicURL     string
	host          string
	port          int
	preferredPort int
	chromePath    string
	allowedHosts  map[string]struct{}
	allowedList   []string
	settingsPath  string
	settings      DesktopSettings
}

// NewDesktopApp creates a DesktopApp serving staticFS inside both Wails and the loopback server.
func NewDesktopApp(staticFS fs.FS) *DesktopApp {
	return &DesktopApp{staticFS: staticFS}
}

// AssetsFS returns the embedded UI asset filesystem for Wails AssetServer.
func (d *DesktopApp) AssetsFS() fs.FS {
	return d.staticFS
}

// Handler returns an HTTP handler that enforces host/origin rules, serves /api/runtime,
// and delegates to the active workspace backend once selected.
func (d *DesktopApp) Handler() http.Handler {
	var staticHandler http.Handler
	if d.staticFS != nil {
		fileServer := http.FileServerFS(d.staticFS)
		staticHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.NotFound(w, r)
				return
			}
			clean := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
			if clean == "" {
				clean = "index.html"
			}
			if _, err := fs.Stat(d.staticFS, clean); err != nil {
				http.NotFound(w, r)
				return
			}
			fileServer.ServeHTTP(w, r)
		})
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		srvRunning := d.httpSrv != nil
		appH := d.appHandler
		publicURL := d.publicURL
		dataDir := d.dataDir
		needsWS := d.app == nil
		settings := cloneDesktopSettings(d.settings)
		d.mu.Unlock()

		if !srvRunning {
			http.Error(w, "weft backend is still starting", http.StatusServiceUnavailable)
			return
		}

		if !d.hostAllowed(r.Host) {
			writeDesktopJSON(w, http.StatusForbidden, map[string]any{"error": "Host not allowed"})
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != "null" {
			allowed, badOrigin := d.originAllowed(origin)
			if badOrigin {
				writeDesktopJSON(w, http.StatusForbidden, map[string]any{"error": "Bad origin"})
				return
			}
			if !allowed {
				writeDesktopJSON(w, http.StatusForbidden, map[string]any{"error": "Origin not allowed"})
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
		}
		if status, msg := httpapi.CrossSiteStatus(r); status != 0 {
			writeDesktopJSON(w, status, map[string]any{"error": msg})
			return
		}

		if r.Method == http.MethodGet && r.URL.Path == "/api/runtime" {
			writeDesktopJSON(w, http.StatusOK, map[string]any{
				"publicUrl":      publicURL,
				"mcpUrl":         publicURL + "/mcp",
				"version":        weftDesktopVersion,
				"desktop":        true,
				"needsWorkspace": needsWS,
				"dataDir":        dataDir,
				"settings":       settings,
			})
			return
		}

		if appH != nil {
			appH.ServeHTTP(w, r)
			return
		}

		if isBackendEndpointPath(r.URL.Path) {
			writeDesktopJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error":          "Choose a workspace folder to start",
				"needsWorkspace": true,
			})
			return
		}

		if staticHandler != nil {
			staticHandler.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})
}

func isBackendEndpointPath(p string) bool {
	return strings.HasPrefix(p, "/api/") ||
		p == "/mcp" ||
		p == "/events" ||
		strings.HasPrefix(p, "/assets/") ||
		strings.HasPrefix(p, "/preview/") ||
		p == "/fonts.css"
}

func writeDesktopJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// Init initializes the embedded weft backend using environment/desktop defaults.
func (d *DesktopApp) Init() error {
	return d.InitWithOptions(BackendOptions{})
}

// InitWithOptions starts the loopback HTTP/MCP listener and optionally mounts an initial workspace.
func (d *DesktopApp) InitWithOptions(opts BackendOptions) error {
	d.switchMu.Lock()
	defer d.switchMu.Unlock()

	d.mu.Lock()
	if d.httpSrv != nil {
		d.mu.Unlock()
		return nil
	}
	d.mu.Unlock()

	explicitDataDir := strings.TrimSpace(opts.DataDir)
	envDataDir := explicitEnvDataDir()

	settingsPath := strings.TrimSpace(opts.SettingsPath)
	if settingsPath == "" && explicitDataDir == "" {
		settingsPath = defaultSettingsPath()
	}

	var settings DesktopSettings
	if settingsPath != "" {
		loaded, err := loadDesktopSettings(settingsPath)
		if err != nil {
			log.Printf("[weft-desktop] could not load settings from %s: %v", settingsPath, err)
		}
		settings = loaded
	} else {
		settings = defaultDesktopSettings()
	}

	host := strings.TrimSpace(opts.Host)
	if host == "" {
		host = "127.0.0.1"
	}

	preferredPort := 3000
	if opts.PreferredPort != nil {
		preferredPort = *opts.PreferredPort
	} else if rawPort := strings.TrimSpace(os.Getenv("PORT")); rawPort != "" {
		if p, err := strconv.Atoi(rawPort); err == nil && p >= 0 {
			preferredPort = p
		}
	}

	ln, actualPort, err := listenLoopback(host, preferredPort)
	if err != nil {
		return err
	}

	publicURL := "http://" + net.JoinHostPort(host, strconv.Itoa(actualPort))
	allowedList := []string{"wails.localhost"}
	allowedList = append(allowedList, opts.AllowedHosts...)
	if rawAllowed := os.Getenv("ALLOWED_HOSTS"); rawAllowed != "" {
		for _, part := range strings.Split(rawAllowed, ",") {
			if clean := strings.TrimSpace(part); clean != "" {
				allowedList = append(allowedList, clean)
			}
		}
	}
	allowedMap := buildAllowedHostsMap(allowedList)

	chromePath := opts.ChromePath
	if chromePath == "" {
		chromePath = os.Getenv("CHROME_PATH")
	}

	srv := &http.Server{Handler: d.Handler()}
	httpapi.ConfigureServer(srv) // read/idle timeouts and a header size limit
	errCh := make(chan error, 1)

	d.mu.Lock()
	d.httpSrv = srv
	d.ln = ln
	d.errCh = errCh
	d.publicURL = publicURL
	d.host = host
	d.port = actualPort
	d.preferredPort = preferredPort
	d.chromePath = chromePath
	d.allowedList = allowedList
	d.allowedHosts = allowedMap
	d.settingsPath = settingsPath
	d.settings = settings
	d.mu.Unlock()

	go func() {
		log.Printf("[weft-desktop] UI & MCP listening at %s", publicURL)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	initialDir := explicitDataDir
	strictInitial := true
	if initialDir == "" {
		initialDir = envDataDir
	}
	if initialDir == "" && settings.AutoOpenDefault && settings.DefaultWorkspaceDir != "" {
		initialDir = settings.DefaultWorkspaceDir
		strictInitial = false
	}

	if initialDir != "" {
		if _, err := d.selectWorkspaceLocked(initialDir); err != nil {
			if strictInitial {
				d.shutdownLocked()
				return err
			}
			log.Printf("[weft-desktop] auto-open default workspace %s failed: %v", initialDir, err)
			d.emitToast(fmt.Sprintf("Could not open default folder: %v", err))
		}
	}
	return nil
}

// Startup is called by Wails once the desktop runtime context is ready.
func (d *DesktopApp) Startup(ctx context.Context) {
	d.mu.Lock()
	d.ctx = ctx
	d.mu.Unlock()
	if err := d.Init(); err != nil {
		log.Printf("[weft-desktop] startup failed: %v", err)
	}
}

// DomReady is called by Wails once the WebView DOM has finished loading.
func (d *DesktopApp) DomReady(ctx context.Context) {
	d.mu.Lock()
	if d.ctx == nil {
		d.ctx = ctx
	}
	preferred := d.preferredPort
	actual := d.port
	publicURL := d.publicURL
	d.mu.Unlock()

	if preferred != 0 && actual != 0 && actual != preferred {
		d.emitToast(fmt.Sprintf("Port %d was busy — Weft MCP is listening on %s", preferred, publicURL))
	}
	go func() {
		if useNativeRenderer() {
			return
		}
		if !d.DetectChromeStatus().Available {
			d.emitToast("Chrome/Chromium not found — MCP screenshots & audits need Chrome or CHROME_PATH")
		}
	}()
}

// CurrentProjectID returns the active project id, or "" if none is loaded.
func (d *DesktopApp) CurrentProjectID() string {
	d.mu.Lock()
	a := d.app
	d.mu.Unlock()
	if a == nil {
		return ""
	}
	if doc := a.PublishedState(); doc != nil {
		return doc.ID
	}
	return ""
}

func (d *DesktopApp) emitEvent(name string, args ...any) {
	d.mu.Lock()
	ctx := d.ctx
	d.mu.Unlock()
	if ctx != nil {
		runtime.EventsEmit(ctx, name, args...)
	}
}

func (d *DesktopApp) emitToast(msg string) {
	if msg != "" {
		d.emitEvent("desktop:toast", msg)
	}
}

// Shutdown flushes pending edits, stops headless Chrome, and closes the HTTP/SSE server cleanly.
func (d *DesktopApp) Shutdown(_ context.Context) {
	d.switchMu.Lock()
	defer d.switchMu.Unlock()
	d.shutdownLocked()
}

func (d *DesktopApp) shutdownLocked() {
	d.mu.Lock()
	a := d.app
	appCancel := d.appCancel
	srv := d.httpSrv
	errCh := d.errCh
	d.app = nil
	d.appCtx = nil
	d.appCancel = nil
	d.appHandler = nil
	d.httpSrv = nil
	d.ln = nil
	d.dataDir = ""
	d.mu.Unlock()

	shutdownEmbeddedApp(a, appCancel)
	if srv != nil {
		httpCtx, httpCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer httpCancel()
		if err := srv.Shutdown(httpCtx); err != nil {
			_ = srv.Close()
		}
		if errCh != nil {
			<-errCh
		}
	}
}

func shutdownEmbeddedApp(a *app.App, appCancel context.CancelFunc) {
	if appCancel != nil {
		appCancel()
	}
	if a == nil {
		return
	}
	a.SSE.CloseAll()
	a.Renderer.Stop()
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := a.Shutdown(shutCtx); err != nil {
		log.Printf("[weft-desktop] app shutdown failed: %v", err)
	}
}

// GetServerInfo returns the loopback URL, MCP URL, port, active workspace directory, and workspace status.
func (d *DesktopApp) GetServerInfo() ServerInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.serverInfoLocked()
}

func (d *DesktopApp) serverInfoLocked() ServerInfo {
	mcpURL := ""
	if d.publicURL != "" {
		mcpURL = d.publicURL + "/mcp"
	}
	return ServerInfo{
		PublicURL:      d.publicURL,
		MCPURL:         mcpURL,
		Port:           d.port,
		DataDir:        d.dataDir,
		NeedsWorkspace: d.app == nil,
	}
}

// GetSyncSnapshot returns the initial state/projects/fonts/presence/history/comments/activity payload
// for the active workspace, matching the initial SSE handshake frames.
func (d *DesktopApp) GetSyncSnapshot() (map[string]any, error) {
	d.mu.Lock()
	a := d.app
	d.mu.Unlock()
	if a == nil {
		return nil, errors.New("no workspace folder selected")
	}
	doc := a.StateSnapshot()
	commentsList := []types.Comment{}
	if doc != nil && doc.Comments != nil {
		commentsList = doc.Comments
	}
	sessions := a.AllActivitySessions()
	if sessions == nil {
		sessions = []types.ActivitySession{}
	}
	fontsList := a.Fonts.List()
	if fontsList == nil {
		fontsList = []types.Font{}
	}
	return map[string]any{
		"state":    map[string]any{"source": "init", "state": doc},
		"projects": map[string]any{"projects": a.Projects.ProjectList()},
		"fonts":    map[string]any{"fonts": fontsList, "v": 0, "rev": a.FontsRev()},
		"presence": a.Presence.Payload(),
		"history":  a.HistoryPayload(),
		"comments": map[string]any{"comments": commentsList},
		"activity": map[string]any{"sessions": sessions},
	}, nil
}

// GetDesktopSettings returns the persisted desktop workspace preferences.
func (d *DesktopApp) GetDesktopSettings() DesktopSettings {
	d.mu.Lock()
	s := cloneDesktopSettings(d.settings)
	d.mu.Unlock()
	return withMissing(s)
}

// UpdateDesktopSettings validates and persists desktop workspace settings (default location & auto-open).
func (d *DesktopApp) UpdateDesktopSettings(next DesktopSettings) (DesktopSettings, error) {
	d.switchMu.Lock()
	defer d.switchMu.Unlock()

	defDir := strings.TrimSpace(next.DefaultWorkspaceDir)
	if defDir == "" {
		defDir = defaultWorkspaceLocation()
	}
	cleanDef, err := validateWorkspaceDir(defDir)
	if err != nil {
		return d.GetDesktopSettings(), err
	}
	if err := ensureDirExists(cleanDef); err != nil {
		return d.GetDesktopSettings(), fmt.Errorf("create default folder %s: %w", cleanDef, err)
	}

	d.mu.Lock()
	updated := cloneDesktopSettings(d.settings)
	updated.DefaultWorkspaceDir = cleanDef
	updated.AutoOpenDefault = next.AutoOpenDefault
	settingsPath := d.settingsPath
	if settingsPath != "" {
		if err := saveDesktopSettings(settingsPath, updated); err != nil {
			d.mu.Unlock()
			return d.GetDesktopSettings(), err
		}
	}
	d.settings = updated
	d.mu.Unlock()

	out := withMissing(cloneDesktopSettings(updated))
	d.emitEvent("desktop:settings-changed", out)
	return out, nil
}

// RemoveRecentWorkspace removes a path from the recent workspaces list.
func (d *DesktopApp) RemoveRecentWorkspace(dir string) (DesktopSettings, error) {
	d.switchMu.Lock()
	defer d.switchMu.Unlock()

	d.mu.Lock()
	updated := cloneDesktopSettings(d.settings)
	removeRecentWorkspaceEntry(&updated, dir)
	settingsPath := d.settingsPath
	if settingsPath != "" {
		if err := saveDesktopSettings(settingsPath, updated); err != nil {
			d.mu.Unlock()
			return d.GetDesktopSettings(), err
		}
	}
	d.settings = updated
	d.mu.Unlock()

	out := withMissing(cloneDesktopSettings(updated))
	d.emitEvent("desktop:settings-changed", out)
	return out, nil
}

// BrowseFolder opens the native OS directory picker dialog and returns the selected path, or "" if canceled.
func (d *DesktopApp) BrowseFolder(title, defaultDir string) (string, error) {
	d.mu.Lock()
	ctx := d.ctx
	curDir := d.dataDir
	defSetting := d.settings.DefaultWorkspaceDir
	d.mu.Unlock()

	if ctx == nil {
		return "", errors.New("native folder dialog requires active desktop window")
	}
	if strings.TrimSpace(title) == "" {
		title = "Choose Workspace Folder"
	}

	startDir := strings.TrimSpace(defaultDir)
	if startDir == "" {
		startDir = curDir
	}
	if startDir == "" {
		startDir = defSetting
	}
	if norm, err := normalizeDirPath(startDir); err == nil && norm != "" {
		if info, statErr := os.Stat(norm); statErr == nil && info.IsDir() {
			startDir = norm
		} else {
			parent := filepath.Dir(norm)
			if pInfo, pErr := os.Stat(parent); pErr == nil && pInfo.IsDir() {
				startDir = parent
			} else {
				startDir = ""
			}
		}
	} else {
		startDir = ""
	}

	chosen, err := runtime.OpenDirectoryDialog(ctx, runtime.OpenDialogOptions{
		Title:                title,
		DefaultDirectory:     startDir,
		CanCreateDirectories: true,
	})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(chosen), nil
}

// SelectWorkspace mounts dir as the active weft workspace, hot-swapping any previously open workspace.
// Folders the user picks are checked first (not the top of a drive, the home folder, a folder inside another
// workspace, or one full of other files); the folder weft was started with (DATA_DIR, the default) isn't.
func (d *DesktopApp) SelectWorkspace(dir string) (ServerInfo, error) {
	d.switchMu.Lock()
	defer d.switchMu.Unlock()
	cleanDir, err := validateWorkspaceDir(dir)
	if err != nil {
		return d.GetServerInfo(), err
	}
	d.mu.Lock()
	current := d.app != nil && d.dataDir == cleanDir
	d.mu.Unlock()
	if !current {
		if err := checkWorkspaceChoice(cleanDir); err != nil {
			return d.GetServerInfo(), err
		}
	}
	return d.selectWorkspaceLocked(cleanDir)
}

func (d *DesktopApp) selectWorkspaceLocked(dir string) (ServerInfo, error) {
	cleanDir, err := validateWorkspaceDir(dir)
	if err != nil {
		return d.GetServerInfo(), err
	}
	if err := ensureDirExists(cleanDir); err != nil {
		return d.GetServerInfo(), fmt.Errorf("create workspace folder %s: %w", cleanDir, err)
	}
	if err := checkWritable(cleanDir); err != nil {
		return d.GetServerInfo(), err
	}

	d.mu.Lock()
	if d.httpSrv == nil {
		d.mu.Unlock()
		return ServerInfo{}, errors.New("desktop server is not initialized")
	}
	if d.app != nil && d.dataDir == cleanDir {
		updated := cloneDesktopSettings(d.settings)
		recordWorkspace(&updated, cleanDir)
		if d.settingsPath != "" {
			if err := saveDesktopSettings(d.settingsPath, updated); err != nil {
				log.Printf("[weft-desktop] save settings failed: %v", err)
			}
		}
		d.settings = updated
		info := d.serverInfoLocked()
		d.mu.Unlock()
		return info, nil
	}

	publicURL := d.publicURL
	host := d.host
	port := d.port
	chromePath := d.chromePath
	allowedList := append([]string(nil), d.allowedList...)
	d.mu.Unlock()

	// The new workspace is started before the open one is closed: if it can't start (unreadable files, another
	// weft window has it open), the user keeps the workspace they had instead of being left with none.
	var mounted atomic.Bool
	var createdApp *app.App
	newApp, err := app.New(app.Config{
		DataDir:       cleanDir,
		PublicURL:     publicURL,
		Host:          host,
		Port:          port,
		Version:       weftDesktopVersion,
		AllowedHosts:  allowedList,
		ChromePath:    chromePath,
		StaticFS:      d.staticFS,
		NewRenderPage: nativeRenderPage(),
		OnEvent: func(event string, data any) {
			if !mounted.Load() {
				return
			}
			d.mu.Lock()
			active := d.app == createdApp
			d.mu.Unlock()
			if !active {
				return
			}
			d.emitEvent("desktop:sse", map[string]any{
				"event": event,
				"data":  data,
			})
		},
	})
	if err != nil {
		return d.GetServerInfo(), err
	}
	createdApp = newApp

	appCtx, appCancel := context.WithCancel(context.Background())
	if err := newApp.Start(appCtx); err != nil {
		appCancel() // Start released what it took; nothing was written
		if errors.Is(err, wslock.ErrLocked) {
			err = fmt.Errorf("%s is open in another weft window. Close it there first", cleanDir)
		}
		return d.GetServerInfo(), err
	}
	newHandler := httpapi.NewHandler(newApp)

	d.mu.Lock()
	oldApp := d.app
	oldCancel := d.appCancel
	d.app = newApp
	d.appCtx = appCtx
	d.appCancel = appCancel
	d.appHandler = newHandler
	d.dataDir = cleanDir

	updated := cloneDesktopSettings(d.settings)
	recordWorkspace(&updated, cleanDir)
	if d.settingsPath != "" {
		if err := saveDesktopSettings(d.settingsPath, updated); err != nil {
			log.Printf("[weft-desktop] save settings failed: %v", err)
		}
	}
	d.settings = updated
	info := d.serverInfoLocked()
	settingsCopy := cloneDesktopSettings(d.settings)
	d.mu.Unlock()

	mounted.Store(true)
	if oldApp != nil {
		shutdownEmbeddedApp(oldApp, oldCancel)
	}
	settingsCopy = withMissing(settingsCopy)

	log.Printf("[weft-desktop] workspace mounted at %s (MCP=%s)", cleanDir, info.MCPURL)
	d.emitEvent("desktop:workspace-changed", map[string]any{
		"server":   info,
		"settings": settingsCopy,
	})
	return info, nil
}

// SaveZipExport builds a project ZIP archive and opens the native OS Save dialog.
// Returns the chosen file path, or "" if the user canceled.
func (d *DesktopApp) SaveZipExport(projectID, format string) (string, error) {
	d.mu.Lock()
	a := d.app
	ctx := d.ctx
	d.mu.Unlock()
	if a == nil {
		return "", errors.New("no workspace folder selected")
	}

	res, err := a.ExportProjectZIP(context.Background(), projectID, format)
	if err != nil {
		return "", err
	}
	if ctx == nil {
		return "", errors.New("native save dialog requires active desktop window")
	}

	targetPath, err := runtime.SaveFileDialog(ctx, runtime.SaveDialogOptions{
		Title:           "Export Project ZIP",
		DefaultFilename: res.FileName,
		Filters: []runtime.FileFilter{
			{DisplayName: "ZIP Archives (*.zip)", Pattern: "*.zip"},
		},
	})
	if err != nil {
		return "", err
	}
	if targetPath == "" {
		return "", nil
	}
	if err := os.WriteFile(targetPath, res.Buffer, 0o644); err != nil {
		return "", err
	}
	return targetPath, nil
}

// OpenDataFolder reveals the active workspace folder in the OS file manager.
func (d *DesktopApp) OpenDataFolder() error {
	d.mu.Lock()
	dir := d.dataDir
	d.mu.Unlock()
	if dir == "" {
		return errors.New("no workspace folder selected")
	}
	return openPathInOS(dir)
}

// OpenFolderInOS reveals a folder path in the OS file manager (creating default dir if needed is not done silently unless it exists).
func (d *DesktopApp) OpenFolderInOS(dir string) error {
	norm, err := validateWorkspaceDir(dir)
	if err != nil {
		return err
	}
	info, statErr := os.Stat(norm)
	if statErr != nil {
		return fmt.Errorf("folder does not exist yet: %s", norm)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a folder", norm)
	}
	return openPathInOS(norm)
}

// CopyMCPCommand copies the Claude Code MCP add command to the OS clipboard and returns it.
func (d *DesktopApp) CopyMCPCommand() (string, error) {
	info := d.GetServerInfo()
	if info.MCPURL == "" {
		return "", errors.New("server is not running")
	}
	cmd := "claude mcp add --transport http weft " + info.MCPURL
	d.mu.Lock()
	ctx := d.ctx
	d.mu.Unlock()
	if ctx != nil {
		if err := runtime.ClipboardSetText(ctx, cmd); err != nil {
			return cmd, err
		}
	}
	return cmd, nil
}

// useNativeRenderer reports whether MCP screenshots, audits and computed styles render in the built-in web
// engine (the default where there is one) rather than headless Chrome (WEFT_RENDERER=chrome).
func useNativeRenderer() bool {
	return nativerender.Available() && !strings.EqualFold(strings.TrimSpace(os.Getenv("WEFT_RENDERER")), "chrome")
}

// nativeRenderPage is app.Config.NewRenderPage: the built-in web engine, or nil for headless Chrome.
func nativeRenderPage() func(context.Context) (renderer.Page, error) {
	if !useNativeRenderer() {
		return nil
	}
	return nativerender.NewPage
}

// RendererStatus describes what MCP screenshots render with, for the Tools menu.
func (d *DesktopApp) RendererStatus() string {
	if useNativeRenderer() {
		return "Screenshots render in the built-in " + nativerender.Engine() + " engine (no Chrome needed)"
	}
	if status := d.DetectChromeStatus(); status.Available {
		return "Screenshots render in headless Chrome: " + filepath.Base(status.Path)
	}
	return "Chrome/Chromium not found — install Chrome or set CHROME_PATH for screenshots"
}

// DetectChromeStatus checks whether a supported Chrome/Chromium binary is installed for MCP rendering.
func (d *DesktopApp) DetectChromeStatus() ChromeStatus {
	return detectChrome(os.Getenv("CHROME_PATH"))
}

func buildAllowedHostsMap(extra []string) map[string]struct{} {
	allowed := map[string]struct{}{
		"localhost": {},
		"127.0.0.1": {},
		"[::1]":     {},
	}
	for _, h := range extra {
		clean := strings.TrimSpace(strings.ToLower(h))
		if clean != "" {
			allowed[clean] = struct{}{}
		}
	}
	return allowed
}

func (d *DesktopApp) hostAllowed(host string) bool {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "" {
		return false
	}
	if strings.HasPrefix(h, "[") {
		if idx := strings.LastIndex(h, "]"); idx != -1 {
			h = h[:idx+1]
		}
	} else if idx := strings.LastIndex(h, ":"); idx != -1 {
		h = h[:idx]
	}
	d.mu.Lock()
	allowed := d.allowedHosts
	d.mu.Unlock()
	_, ok := allowed[h]
	return ok
}

func (d *DesktopApp) originAllowed(origin string) (allowed bool, badOrigin bool) {
	if origin == "" || origin == "null" {
		return true, false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false, true
	}
	return d.hostAllowed(u.Host), false
}

func listenLoopback(host string, preferredPort int) (net.Listener, int, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(preferredPort))
	ln, err := net.Listen("tcp", addr)
	if err != nil && preferredPort != 0 {
		ln, err = net.Listen("tcp", net.JoinHostPort(host, "0"))
	}
	if err != nil {
		return nil, 0, fmt.Errorf("listen %s: %w", host, err)
	}
	actualPort := preferredPort
	if tcpAddr, ok := ln.Addr().(*net.TCPAddr); ok {
		actualPort = tcpAddr.Port
	}
	return ln, actualPort, nil
}

func detectChrome(chromeEnv string) ChromeStatus {
	for _, candidate := range renderer.DefaultCandidates(chromeEnv) {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			return ChromeStatus{Available: true, Path: candidate}
		}
	}
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil && p != "" {
			return ChromeStatus{Available: true, Path: p}
		}
	}
	return ChromeStatus{Available: false}
}

func openPathInOS(path string) error {
	var cmd *exec.Cmd
	switch goRuntime.GOOS {
	case "darwin":
		cmd = exec.Command("open", path)
	case "windows":
		cmd = exec.Command("explorer", path)
	default:
		cmd = exec.Command("xdg-open", path)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
