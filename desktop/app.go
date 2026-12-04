package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	goRuntime "runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/rocketonthemoon/weft/internal/app"
	"github.com/rocketonthemoon/weft/internal/httpapi"
	"github.com/rocketonthemoon/weft/internal/renderer"
)

const weftDesktopVersion = "0.3.0"

// ServerInfo describes the embedded weft backend exposed to the desktop UI and user.
type ServerInfo struct {
	PublicURL string `json:"publicUrl"`
	MCPURL    string `json:"mcpUrl"`
	Port      int    `json:"port"`
	DataDir   string `json:"dataDir"`
}

// ChromeStatus reports whether a Chromium/Chrome binary is available for headless screenshots/audits.
type ChromeStatus struct {
	Available bool   `json:"available"`
	Path      string `json:"path,omitempty"`
}

// BackendOptions configures DesktopApp initialization (env vars fill zero values).
type BackendOptions struct {
	DataDir       string
	Host          string
	PreferredPort *int
	ChromePath    string
	AllowedHosts  []string
}

// DesktopApp bridges the embedded weft App/HTTP/MCP server to the Wails v2 runtime.
type DesktopApp struct {
	staticFS fs.FS

	mu        sync.Mutex
	ctx       context.Context
	appCtx    context.Context
	appCancel context.CancelFunc
	app       *app.App
	handler   http.Handler
	httpSrv   *http.Server
	ln        net.Listener
	errCh     chan error
	dataDir       string
	publicURL     string
	port          int
	preferredPort int
}

// NewDesktopApp creates a DesktopApp serving staticFS inside both Wails and the loopback server.
func NewDesktopApp(staticFS fs.FS) *DesktopApp {
	return &DesktopApp{staticFS: staticFS}
}

// AssetsFS returns the embedded UI asset filesystem for Wails AssetServer.
func (d *DesktopApp) AssetsFS() fs.FS {
	return d.staticFS
}

// Handler returns an HTTP handler that delegates to the embedded backend once started.
func (d *DesktopApp) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		h := d.handler
		d.mu.Unlock()
		if h == nil {
			http.Error(w, "weft backend is still starting", http.StatusServiceUnavailable)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// Init initializes the embedded weft backend using environment/desktop defaults.
func (d *DesktopApp) Init() error {
	return d.InitWithOptions(BackendOptions{})
}

// InitWithOptions initializes the embedded weft App and starts the loopback HTTP/MCP server.
func (d *DesktopApp) InitWithOptions(opts BackendOptions) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.app != nil {
		return nil
	}

	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = resolveDataDir()
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return fmt.Errorf("create data directory %s: %w", dataDir, err)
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
	allowed := []string{"wails.localhost"}
	allowed = append(allowed, opts.AllowedHosts...)
	if rawAllowed := os.Getenv("ALLOWED_HOSTS"); rawAllowed != "" {
		for _, part := range strings.Split(rawAllowed, ",") {
			if clean := strings.TrimSpace(part); clean != "" {
				allowed = append(allowed, clean)
			}
		}
	}

	chromePath := opts.ChromePath
	if chromePath == "" {
		chromePath = os.Getenv("CHROME_PATH")
	}

	a, err := app.New(app.Config{
		DataDir:      dataDir,
		PublicURL:    publicURL,
		Host:         host,
		Port:         actualPort,
		Version:      weftDesktopVersion,
		AllowedHosts: allowed,
		ChromePath:   chromePath,
		StaticFS:     d.staticFS,
	})
	if err != nil {
		_ = ln.Close()
		return err
	}

	appCtx, appCancel := context.WithCancel(context.Background())
	if err := a.Start(appCtx); err != nil {
		appCancel()
		_ = ln.Close()
		return err
	}

	handler := httpapi.NewHandler(a)
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		log.Printf("[weft-desktop] UI & MCP listening at %s (data=%s)", publicURL, dataDir)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	d.app = a
	d.appCtx = appCtx
	d.appCancel = appCancel
	d.handler = handler
	d.httpSrv = srv
	d.ln = ln
	d.errCh = errCh
	d.dataDir = dataDir
	d.publicURL = publicURL
	d.port = actualPort
	d.preferredPort = preferredPort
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
	d.mu.Lock()
	a := d.app
	appCancel := d.appCancel
	srv := d.httpSrv
	errCh := d.errCh
	d.app = nil
	d.httpSrv = nil
	d.ln = nil
	d.mu.Unlock()

	if appCancel != nil {
		appCancel()
	}
	if a != nil {
		a.SSE.CloseAll()
		a.Renderer.Stop()
	}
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
	if a != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.Shutdown(shutCtx); err != nil {
			log.Printf("[weft-desktop] app shutdown failed: %v", err)
		}
	}
}

// GetServerInfo returns the loopback URL, MCP URL, port, and data directory.
func (d *DesktopApp) GetServerInfo() ServerInfo {
	d.mu.Lock()
	defer d.mu.Unlock()
	mcpURL := ""
	if d.publicURL != "" {
		mcpURL = d.publicURL + "/mcp"
	}
	return ServerInfo{
		PublicURL: d.publicURL,
		MCPURL:    mcpURL,
		Port:      d.port,
		DataDir:   d.dataDir,
	}
}

// SaveZipExport builds a project ZIP archive and opens the native OS Save dialog.
// Returns the chosen file path, or "" if the user canceled.
func (d *DesktopApp) SaveZipExport(projectID, format string) (string, error) {
	d.mu.Lock()
	a := d.app
	ctx := d.ctx
	d.mu.Unlock()
	if a == nil {
		return "", errors.New("backend is not initialized")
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

// OpenDataFolder reveals the Weft data directory in the OS file manager.
func (d *DesktopApp) OpenDataFolder() error {
	d.mu.Lock()
	dir := d.dataDir
	d.mu.Unlock()
	if dir == "" {
		return errors.New("data directory is not initialized")
	}
	return openPathInOS(dir)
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

// DetectChromeStatus checks whether a supported Chrome/Chromium binary is installed for MCP rendering.
func (d *DesktopApp) DetectChromeStatus() ChromeStatus {
	return detectChrome(os.Getenv("CHROME_PATH"))
}

func resolveDataDir() string {
	for _, key := range []string{"WEFT_DATA_DIR", "DATA_DIR"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
	}
	if cfgDir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgDir) != "" {
		return filepath.Join(cfgDir, "weft")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".weft")
	}
	return "data"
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
