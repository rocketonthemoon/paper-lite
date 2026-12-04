// Package renderer drives a single headless Chrome/Chromium instance over CDP WebSocket
// (no external browser automation daemon) for screenshots, DOM audits, and computed styles.
package renderer

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/rocketonthemoon/weft/internal/audit"
)

const (
	defaultStartTimeout = 15 * time.Second
	defaultSendTimeout  = 30 * time.Second
	defaultIdleDuration = 15 * time.Minute
	pagePollAttempts    = 40
	pagePollInterval    = 150 * time.Millisecond
	pageLoadTimeout     = 8 * time.Second
	maxWSMessageBytes   = 64 * 1024 * 1024
)

var reDevToolsListening = regexp.MustCompile(`DevTools listening on (ws://\S+)`)

// ConnectionLostError signals that Chrome exited or the CDP WebSocket dropped;
// a queued job receiving this on its first attempt may safely retry on a fresh browser.
type ConnectionLostError struct {
	Msg string
}

func (e *ConnectionLostError) Error() string {
	if e.Msg != "" {
		return e.Msg
	}
	return "connection lost to Chrome"
}

// Retryable implements retry classification for ConnectionLostError.
func (e *ConnectionLostError) Retryable() bool { return true }

func isConnectionLost(err error) bool {
	var cl *ConnectionLostError
	return errors.As(err, &cl)
}

// DefaultCandidates returns Chrome/Chromium/Edge binary paths in priority order.
func DefaultCandidates(chromePathEnv string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add(chromePathEnv)
	add(`C:/Program Files/Google/Chrome/Application/chrome.exe`)
	add(`C:/Program Files (x86)/Google/Chrome/Application/chrome.exe`)
	add(`C:/Program Files (x86)/Microsoft/Edge/Application/msedge.exe`)
	add(`C:/Program Files/Microsoft/Edge/Application/msedge.exe`)
	add(`/usr/local/bin/chrome-headless-shell`)
	add(`/usr/bin/chromium-headless-shell`)
	add(`/usr/bin/google-chrome`)
	add(`/usr/bin/google-chrome-stable`)
	add(`/usr/bin/chromium`)
	add(`/usr/bin/chromium-browser`)
	add(`/Applications/Google Chrome.app/Contents/MacOS/Google Chrome`)
	return out
}

// Opts configures a Renderer instance. Zero globals are used.
type Opts struct {
	// ContentKey returns a cache key for artboardID and whether caching is enabled.
	// Returning ok=false disables page reuse (equivalent to returning null in JS).
	ContentKey func(artboardID string) (key string, ok bool)
	// Candidates overrides the browser binary search list when non-empty.
	Candidates []string
	// ChromePath is prepended to Candidates (falls back to CHROME_PATH env when empty and Candidates is nil).
	ChromePath string
	// ChromeFlags appends extra CLI flags to the Chrome invocation.
	ChromeFlags []string
	// IdleDuration shuts down an idle Chrome process after no jobs (defaults to 15m or RENDER_IDLE_MS).
	IdleDuration time.Duration
	// StartTimeout bounds Chrome startup and CDP connection (defaults to 15s).
	StartTimeout time.Duration
	// SendTimeout bounds individual CDP commands (defaults to 30s).
	SendTimeout time.Duration
	// LogWarn optionally logs non-fatal warnings such as browser fallback.
	LogWarn func(msg string)
	// Disabled turns headless rendering off (also WEFT_RENDERER=off): Available reports false and jobs fail.
	Disabled bool
	// NewPage, when set, opens the page to render in instead of launching headless Chrome (the desktop app's
	// built-in web engine). The page is opened on the first job and closed by Stop or after IdleDuration.
	NewPage func(ctx context.Context) (Page, error)
}

type shownPage struct {
	key           string
	artboardID    string
	url           string
	width         int
	height        int
	widthOverride int
}

type cdpResponse struct {
	id     int64
	result json.RawMessage
	err    error
}

// Viewport defines an artboard-relative crop rectangle for Screenshot.
type Viewport struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// ScreenshotOpts configures Renderer.Screenshot.
type ScreenshotOpts struct {
	ArtboardID      string
	NodeID          string
	Width           float64
	Height          float64
	Scale           float64 // defaults to 1 when <= 0
	MaxSize         float64 // defaults to 1600 when <= 0
	WidthOverride   int
	UseWidthQuery   bool
	ReuseDOM        bool
	Diagnostics     bool
	CheckContrast   bool
	CheckTapTargets *bool
	Viewport        *Viewport
}

// ScreenshotResult contains the rendered PNG bytes, pixel dimensions, effective scale, and optional audit diagnostics.
type ScreenshotResult struct {
	PNG         []byte         `json:"-"`
	Width       int            `json:"width"`
	Height      int            `json:"height"`
	Scale       float64        `json:"scale"`
	Diagnostics map[string]any `json:"diagnostics,omitempty"`
}

// AuditOpts configures Renderer.Audit.
type AuditOpts struct {
	ArtboardID      string
	Width           float64
	Height          float64
	WidthOverride   int
	CheckContrast   bool
	CheckTapTargets *bool
}

// ComputedOpts configures Renderer.Computed.
type ComputedOpts struct {
	ArtboardID string
	NodeIDs    []string
	Width      float64
	Height     float64
	Properties []string
}

// ComputedBox holds pixel coordinates relative to the artboard root.
type ComputedBox struct {
	X      int `json:"x"`
	Y      int `json:"y"`
	Width  int `json:"width"`
	Height int `json:"height"`
}

// ComputedNode contains measured bounding box and non-default computed CSS properties for a layer.
type ComputedNode struct {
	Box    ComputedBox       `json:"box"`
	Styles map[string]string `json:"styles"`
}

// Renderer manages one persistent headless Chrome process + tab and serializes CDP jobs onto it.
type Renderer struct {
	baseURL      string
	contentKey   func(string) (string, bool)
	candidates   []string
	chromeFlags  []string
	idleDuration time.Duration
	startTimeout time.Duration
	sendTimeout  time.Duration
	logWarn      func(string)

	jobMu sync.Mutex

	stateMu   sync.Mutex
	proc      *exec.Cmd
	procDone  chan struct{}
	procAlive bool
	cleanups  map[chan struct{}]struct{}
	conn      *websocket.Conn
	seq       atomic.Int64
	pending   map[int64]chan cdpResponse
	loadWait  chan struct{}
	shown     *shownPage
	profile   string
	idleTimer *time.Timer
	exe       string
	disabled  bool
	newPage   func(context.Context) (Page, error)
	page      Page // open page from newPage
}

// errDisabled is returned by every job while headless rendering is turned off.
var errDisabled = errors.New("headless rendering is turned off (WEFT_RENDERER=off)")

// New constructs a Renderer targeting baseURL (e.g. "http://127.0.0.1:4123").
func New(baseURL string, opts Opts) *Renderer {
	candidates := opts.Candidates
	if len(candidates) == 0 {
		chromeEnv := opts.ChromePath
		if chromeEnv == "" {
			chromeEnv = os.Getenv("CHROME_PATH")
		}
		candidates = DefaultCandidates(chromeEnv)
	}
	flags := opts.ChromeFlags
	if len(flags) == 0 {
		if raw := strings.TrimSpace(os.Getenv("CHROME_FLAGS")); raw != "" {
			flags = strings.Fields(raw)
		}
	}
	idle := opts.IdleDuration
	if idle <= 0 {
		if raw := strings.TrimSpace(os.Getenv("RENDER_IDLE_MS")); raw != "" {
			if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
				idle = time.Duration(ms) * time.Millisecond
			}
		}
		if idle <= 0 {
			idle = defaultIdleDuration
		}
	}
	startTimeout := opts.StartTimeout
	if startTimeout <= 0 {
		startTimeout = defaultStartTimeout
	}
	sendTimeout := opts.SendTimeout
	if sendTimeout <= 0 {
		sendTimeout = defaultSendTimeout
	}
	return &Renderer{
		baseURL:      strings.TrimRight(baseURL, "/"),
		contentKey:   opts.ContentKey,
		candidates:   append([]string(nil), candidates...),
		chromeFlags:  append([]string(nil), flags...),
		idleDuration: idle,
		startTimeout: startTimeout,
		sendTimeout:  sendTimeout,
		logWarn:      opts.LogWarn,
		pending:      map[int64]chan cdpResponse{},
		cleanups:     map[chan struct{}]struct{}{},
		disabled:     opts.Disabled || strings.EqualFold(strings.TrimSpace(os.Getenv("WEFT_RENDERER")), "off"),
		newPage:      opts.NewPage,
	}
}

// Available reports whether at least one candidate browser executable exists on disk.
func (r *Renderer) Available() bool {
	if r.disabled {
		return false
	}
	if r.newPage != nil {
		return true
	}
	for _, p := range r.candidates {
		if fileExists(p) {
			return true
		}
	}
	return false
}

// Executable returns the resolved browser executable path once one has launched, or "".
func (r *Renderer) Executable() string {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	return r.exe
}

// Connected reports whether both the Chrome process and CDP WebSocket are currently live.
func (r *Renderer) Connected() bool {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	return r.page != nil || (r.conn != nil && r.proc != nil && r.procAlive)
}

// Pid returns the running Chrome process PID, or 0 if no process is live (used for diagnostics/tests).
func (r *Renderer) Pid() int {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	if r.proc != nil && r.proc.Process != nil && r.procAlive {
		return r.proc.Process.Pid
	}
	return 0
}

func fileExists(p string) bool {
	if p == "" {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// Start ensures a Chrome browser is running and CDP-connected.
func (r *Renderer) Start(ctx context.Context) error {
	if r.disabled {
		return errDisabled
	}
	if r.Connected() {
		return nil
	}
	if r.newPage != nil {
		pg, err := r.newPage(ctx)
		if err != nil {
			return err
		}
		r.stateMu.Lock()
		r.page = pg
		r.shown = nil
		r.stateMu.Unlock()
		return nil
	}
	r.stateMu.Lock()
	remembered := r.exe
	r.stateMu.Unlock()

	var exes []string
	if remembered != "" && fileExists(remembered) {
		exes = []string{remembered}
	} else {
		seen := map[string]bool{}
		for _, p := range r.candidates {
			if !seen[p] && fileExists(p) {
				seen[p] = true
				exes = append(exes, p)
			}
		}
	}
	if len(exes) == 0 {
		return errors.New("no Chrome/Chromium/Edge found for rendering — set CHROME_PATH")
	}

	var lastErr error
	for i, exe := range exes {
		err := r.launch(ctx, exe)
		if err == nil {
			r.stateMu.Lock()
			prevExe := r.exe
			r.exe = exe
			r.stateMu.Unlock()
			if prevExe != exe && len(exes) > 1 && i > 0 && r.logWarn != nil {
				r.logWarn(fmt.Sprintf("[weft renderer] using %s (%s did not start)", exe, exes[0]))
			}
			return nil
		}
		lastErr = err
		if remembered != "" {
			r.stateMu.Lock()
			r.exe = ""
			r.stateMu.Unlock()
			return r.Start(ctx)
		}
	}
	return fmt.Errorf("%v (tried: %s; set CHROME_PATH to a working Chrome/Chromium)", lastErr, strings.Join(exes, ", "))
}

func (r *Renderer) launch(ctx context.Context, exe string) error {
	r.Stop()
	profile, err := os.MkdirTemp("", "weft-render-")
	if err != nil {
		return err
	}

	args := make([]string, 0, 12+len(r.chromeFlags))
	if !strings.Contains(filepath.Base(exe), "headless") {
		args = append(args, "--headless=new")
	}
	args = append(args,
		"--remote-debugging-port=0",
		"--user-data-dir="+profile,
		"--hide-scrollbars",
		"--force-device-scale-factor=1",
		"--no-first-run",
		"--no-default-browser-check",
		"about:blank",
	)
	args = append(args, r.chromeFlags...)

	cmd := exec.Command(exe, args...)
	configureProcAttr(cmd)
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = os.RemoveAll(profile)
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(profile)
		return err
	}

	procDone := make(chan struct{})
	r.stateMu.Lock()
	r.proc = cmd
	r.procDone = procDone
	r.procAlive = true
	r.profile = profile
	r.shown = nil
	r.stateMu.Unlock()

	wsCh := make(chan string, 1)
	errCh := make(chan error, 2)

	go func() {
		scanner := bufio.NewScanner(stderrPipe)
		scanner.Buffer(make([]byte, 4096), 256*1024)
		for scanner.Scan() {
			if m := reDevToolsListening.FindStringSubmatch(scanner.Text()); m != nil {
				select {
				case wsCh <- m[1]:
				default:
				}
				// Drain remaining stderr so child never blocks writing to stderr.
				_, _ = io.Copy(io.Discard, stderrPipe)
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case errCh <- err:
			default:
			}
		}
	}()

	go func() {
		waitErr := cmd.Wait()
		var cleanupDone chan struct{}
		r.stateMu.Lock()
		isCurrent := r.proc == cmd
		if isCurrent {
			r.proc = nil
			r.procDone = nil
			r.procAlive = false
			if r.conn != nil {
				_ = r.conn.CloseNow()
				r.conn = nil
			}
			if r.profile == profile {
				r.profile = ""
				cleanupDone = make(chan struct{})
				r.cleanups[cleanupDone] = struct{}{}
			}
		}
		r.stateMu.Unlock()
		close(procDone)

		if isCurrent {
			r.failPending(&ConnectionLostError{Msg: "Chrome exited while rendering"})
		}
		select {
		case errCh <- fmt.Errorf("Chrome exited during startup: %w", waitErr):
		default:
		}
		if cleanupDone != nil {
			removeProfileDir(profile)
			r.stateMu.Lock()
			delete(r.cleanups, cleanupDone)
			r.stateMu.Unlock()
			close(cleanupDone)
		}
	}()

	startTimer := time.NewTimer(r.startTimeout)
	defer startTimer.Stop()

	var wsURL string
	select {
	case wsURL = <-wsCh:
	case e := <-errCh:
		r.Stop()
		return e
	case <-startTimer.C:
		r.Stop()
		return fmt.Errorf("Chrome did not start within %v", r.startTimeout)
	case <-ctx.Done():
		r.Stop()
		return ctx.Err()
	}

	parsed, err := url.Parse(wsURL)
	if err != nil || parsed.Port() == "" {
		r.Stop()
		return fmt.Errorf("invalid DevTools URL %q", wsURL)
	}
	port := parsed.Port()

	debuggerURL, err := r.waitForPageTarget(ctx, port)
	if err != nil {
		r.Stop()
		return err
	}

	dialCtx, dialCancel := context.WithTimeout(ctx, r.startTimeout)
	defer dialCancel()
	conn, _, err := websocket.Dial(dialCtx, debuggerURL, nil)
	if err != nil {
		r.Stop()
		return fmt.Errorf("CDP connect failed: %w", err)
	}
	conn.SetReadLimit(maxWSMessageBytes)

	r.stateMu.Lock()
	// Make sure Stop() didn't run while we were dialing.
	if r.proc != cmd || !r.procAlive {
		r.stateMu.Unlock()
		_ = conn.CloseNow()
		return &ConnectionLostError{Msg: "Chrome stopped during connect"}
	}
	r.conn = conn
	r.stateMu.Unlock()

	go r.readLoop(conn)

	if _, err := r.send(ctx, "Page.enable", nil); err != nil {
		r.Stop()
		return err
	}
	return nil
}

func (r *Renderer) waitForPageTarget(ctx context.Context, port string) (string, error) {
	endpoint := fmt.Sprintf("http://127.0.0.1:%s/json/list", port)
	client := &http.Client{Timeout: 2 * time.Second}

	for i := 0; i < pagePollAttempts; i++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		resp, err := client.Do(req)
		if err == nil {
			var targets []struct {
				Type                 string `json:"type"`
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			decErr := json.NewDecoder(resp.Body).Decode(&targets)
			_ = resp.Body.Close()
			if decErr == nil {
				for _, t := range targets {
					if t.Type == "page" && t.WebSocketDebuggerURL != "" {
						return t.WebSocketDebuggerURL, nil
					}
				}
			}
		}
		if i < pagePollAttempts-1 {
			select {
			case <-time.After(pagePollInterval):
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
	}
	return "", errors.New("Chrome page target not found")
}

func (r *Renderer) readLoop(conn *websocket.Conn) {
	for {
		_, data, err := conn.Read(context.Background())
		if err != nil {
			r.stateMu.Lock()
			isCurrent := r.conn == conn
			if isCurrent {
				r.conn = nil
			}
			r.stateMu.Unlock()
			if isCurrent {
				r.failPending(&ConnectionLostError{Msg: "Lost connection to Chrome"})
			}
			return
		}
		var msg struct {
			ID     int64           `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if jsonErr := json.Unmarshal(data, &msg); jsonErr != nil {
			continue
		}
		if msg.ID > 0 {
			r.stateMu.Lock()
			ch, ok := r.pending[msg.ID]
			if ok {
				delete(r.pending, msg.ID)
			}
			r.stateMu.Unlock()
			if ok {
				var cErr error
				if msg.Error != nil {
					cErr = errors.New(msg.Error.Message)
				}
				ch <- cdpResponse{id: msg.ID, result: msg.Result, err: cErr}
			}
		} else if msg.Method == "Page.loadEventFired" {
			r.stateMu.Lock()
			lw := r.loadWait
			if lw != nil {
				r.loadWait = nil
			}
			r.stateMu.Unlock()
			if lw != nil {
				close(lw)
			}
		}
	}
}

func (r *Renderer) failPending(err error) {
	r.stateMu.Lock()
	all := make([]chan cdpResponse, 0, len(r.pending))
	for _, ch := range r.pending {
		all = append(all, ch)
	}
	clear(r.pending)
	lw := r.loadWait
	r.loadWait = nil
	r.stateMu.Unlock()

	if lw != nil {
		close(lw)
	}
	for _, ch := range all {
		select {
		case ch <- cdpResponse{err: err}:
		default:
		}
	}
}

func (r *Renderer) send(ctx context.Context, method string, params map[string]any) (json.RawMessage, error) {
	if params == nil {
		params = map[string]any{}
	}
	id := r.seq.Add(1)
	ch := make(chan cdpResponse, 1)

	r.stateMu.Lock()
	if r.conn == nil || r.proc == nil || !r.procAlive {
		r.stateMu.Unlock()
		return nil, &ConnectionLostError{Msg: "Chrome is not connected"}
	}
	conn := r.conn
	r.pending[id] = ch
	r.stateMu.Unlock()

	payload, err := json.Marshal(map[string]any{
		"id":     id,
		"method": method,
		"params": params,
	})
	if err != nil {
		r.stateMu.Lock()
		delete(r.pending, id)
		r.stateMu.Unlock()
		return nil, err
	}

	writeCtx, cancelWrite := context.WithTimeout(ctx, r.sendTimeout)
	err = conn.Write(writeCtx, websocket.MessageText, payload)
	cancelWrite()
	if err != nil {
		r.stateMu.Lock()
		delete(r.pending, id)
		r.stateMu.Unlock()
		return nil, &ConnectionLostError{Msg: fmt.Sprintf("CDP write failed: %v", err)}
	}

	timer := time.NewTimer(r.sendTimeout)
	defer timer.Stop()

	select {
	case resp := <-ch:
		return resp.result, resp.err
	case <-timer.C:
		r.stateMu.Lock()
		delete(r.pending, id)
		r.stateMu.Unlock()
		r.Stop()
		return nil, fmt.Errorf("Chrome did not answer %s within %v", method, r.sendTimeout)
	case <-ctx.Done():
		r.stateMu.Lock()
		delete(r.pending, id)
		r.stateMu.Unlock()
		return nil, ctx.Err()
	}
}

func (r *Renderer) evaluate(ctx context.Context, expression string, out any) error {
	if pg := r.openPage(); pg != nil {
		val, err := pg.Eval(ctx, expression)
		if err != nil {
			return err
		}
		if out == nil || len(val) == 0 || string(val) == "null" {
			return nil
		}
		return json.Unmarshal(val, out)
	}
	raw, err := r.send(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expression,
		"awaitPromise":  true,
		"returnByValue": true,
	})
	if err != nil {
		return err
	}
	val, err := EvaluateResult(raw)
	if err != nil {
		return err
	}
	if out == nil || string(val) == "null" {
		return nil
	}
	return json.Unmarshal(val, out)
}

// EvaluateResult turns a DevTools Runtime.evaluate result (returnByValue) into the value's JSON ("null" for
// undefined), or the thrown exception's description as an error. Shared with Chromium-based Page engines.
func EvaluateResult(raw json.RawMessage) (json.RawMessage, error) {
	var res struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	if res.ExceptionDetails != nil {
		msg := "evaluate failed"
		if res.ExceptionDetails.Exception != nil && res.ExceptionDetails.Exception.Description != "" {
			msg = res.ExceptionDetails.Exception.Description
		}
		return nil, errors.New(msg)
	}
	if len(res.Result.Value) == 0 {
		return json.RawMessage("null"), nil
	}
	return res.Result.Value, nil
}

func (r *Renderer) run(ctx context.Context, job func() error) error {
	r.jobMu.Lock()
	defer r.jobMu.Unlock()

	r.stateMu.Lock()
	if r.idleTimer != nil {
		r.idleTimer.Stop()
		r.idleTimer = nil
	}
	r.stateMu.Unlock()

	defer func() {
		r.stateMu.Lock()
		if r.idleTimer != nil {
			r.idleTimer.Stop()
		}
		r.idleTimer = time.AfterFunc(r.idleDuration, func() {
			r.Stop()
		})
		r.stateMu.Unlock()
	}()

	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := r.Start(ctx); err != nil {
			return err
		}
		err := job()
		if err == nil {
			return nil
		}
		if !isConnectionLost(err) || attempt > 0 || ctx.Err() != nil {
			return err
		}
		r.Stop()
	}
}

// openPage returns the page from Opts.NewPage while one is open, else nil (headless Chrome over CDP).
func (r *Renderer) openPage() Page {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	return r.page
}

func (r *Renderer) setViewport(ctx context.Context, w, h int) error {
	if pg := r.openPage(); pg != nil {
		return pg.SetViewport(ctx, w, h)
	}
	_, err := r.send(ctx, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             w,
		"height":            h,
		"deviceScaleFactor": 1,
		"mobile":            false,
	})
	return err
}

// navigate loads url and waits for its load event, or pageLoadTimeout, whichever comes first.
func (r *Renderer) navigate(ctx context.Context, url string) error {
	if pg := r.openPage(); pg != nil {
		return pg.Navigate(ctx, url)
	}
	r.stateMu.Lock()
	lw := make(chan struct{})
	r.loadWait = lw
	r.stateMu.Unlock()

	if _, err := r.send(ctx, "Page.navigate", map[string]any{"url": url}); err != nil {
		return err
	}
	loadTimer := time.NewTimer(pageLoadTimeout)
	defer loadTimer.Stop()
	select {
	case <-lw:
	case <-loadTimer.C:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

func (r *Renderer) capture(ctx context.Context, clip Clip, scale float64) ([]byte, error) {
	if pg := r.openPage(); pg != nil {
		return pg.Capture(ctx, clip, scale)
	}
	rawShot, err := r.send(ctx, "Page.captureScreenshot", map[string]any{
		"format":                "png",
		"captureBeyondViewport": true,
		"clip": map[string]any{
			"x":      clip.X,
			"y":      clip.Y,
			"width":  clip.Width,
			"height": clip.Height,
			"scale":  scale,
		},
	})
	if err != nil {
		return nil, err
	}
	var shotData struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(rawShot, &shotData); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(shotData.Data)
}

type loadOpts struct {
	widthOverride int
	useWidthQuery bool
	reuseDOM      bool
}

func (r *Renderer) load(ctx context.Context, artboardID string, width, height float64, opts loadOpts) error {
	useWidthQuery := opts.widthOverride > 0 || opts.useWidthQuery
	effectiveWidth := width
	if opts.widthOverride > 0 {
		effectiveWidth = float64(opts.widthOverride)
	}
	w := int(math.Max(1, math.Ceil(effectiveWidth)))
	h := int(math.Max(1, math.Ceil(height)))

	renderURL := fmt.Sprintf("%s/render/%s", r.baseURL, url.PathEscape(artboardID))
	if useWidthQuery {
		renderURL += fmt.Sprintf("?width=%d", w)
	}

	var key string
	var hasKey bool
	if r.contentKey != nil {
		key, hasKey = r.contentKey(artboardID)
	}

	r.stateMu.Lock()
	prev := r.shown
	r.stateMu.Unlock()

	if hasKey && prev != nil && prev.key == key && prev.url == renderURL && prev.width == w && prev.height == h {
		return nil
	}

	if hasKey && prev != nil && prev.key == key && prev.artboardID == artboardID &&
		(opts.reuseDOM || opts.widthOverride > 0 || prev.widthOverride > 0) {
		r.stateMu.Lock()
		r.shown = nil
		r.stateMu.Unlock()

		if err := r.setViewport(ctx, w, h); err != nil {
			return err
		}

		widthCSS := ""
		if useWidthQuery {
			widthCSS = fmt.Sprintf(`body>[data-layer="%s"]{width:%dpx!important}`, artboardID, w)
		}
		fullCSS := "html,body{margin:0;background:transparent}" + widthCSS
		fullCSSJSON, _ := json.Marshal(fullCSS)
		widthCSSJSON, _ := json.Marshal(widthCSS)
		expr := fmt.Sprintf(`(() => {
			const renderSt = document.getElementById("weft-render-style");
			if (renderSt) {
				renderSt.textContent = %s;
			} else {
				let st = document.getElementById("weft-width-override");
				if (!st) {
					st = document.createElement("style");
					st.id = "weft-width-override";
					document.head.appendChild(st);
				}
				st.textContent = %s;
			}
			return new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
		})()`, string(fullCSSJSON), string(widthCSSJSON))
		if err := r.evaluate(ctx, expr, nil); err != nil {
			return err
		}
		r.stateMu.Lock()
		r.shown = &shownPage{
			key:           key,
			artboardID:    artboardID,
			url:           renderURL,
			width:         w,
			height:        h,
			widthOverride: opts.widthOverride,
		}
		r.stateMu.Unlock()
		return nil
	}

	r.stateMu.Lock()
	r.shown = nil
	r.stateMu.Unlock()

	if err := r.setViewport(ctx, w, h); err != nil {
		return err
	}
	if err := r.navigate(ctx, renderURL); err != nil {
		return err
	}

	if err := r.evaluate(ctx, `document.fonts.ready.then(() => true)`, nil); err != nil {
		return err
	}

	r.stateMu.Lock()
	r.shown = &shownPage{
		key:           key,
		artboardID:    artboardID,
		url:           renderURL,
		width:         w,
		height:        h,
		widthOverride: opts.widthOverride,
	}
	r.stateMu.Unlock()
	return nil
}

// Screenshot renders an artboard or node inside headless Chrome and returns a PNG + metadata.
func (r *Renderer) Screenshot(ctx context.Context, opts ScreenshotOpts) (ScreenshotResult, error) {
	var out ScreenshotResult
	err := r.run(ctx, func() error {
		if err := r.load(ctx, opts.ArtboardID, opts.Width, opts.Height, loadOpts{
			widthOverride: opts.WidthOverride,
			useWidthQuery: opts.UseWidthQuery,
			reuseDOM:      opts.ReuseDOM,
		}); err != nil {
			return err
		}

		type clipRect struct {
			X float64 `json:"x"`
			Y float64 `json:"y"`
			W float64 `json:"w"`
			H float64 `json:"h"`
		}
		var clip clipRect
		if opts.Viewport != nil {
			abJSON, _ := json.Marshal(opts.ArtboardID)
			expr := fmt.Sprintf(`(() => {
				const ab = %s;
				const r = document.querySelector('[data-layer="' + ab + '"], .layer-' + ab).getBoundingClientRect();
				return { x: r.left + scrollX, y: r.top + scrollY };
			})()`, string(abJSON))
			var offset struct {
				X float64 `json:"x"`
				Y float64 `json:"y"`
			}
			if err := r.evaluate(ctx, expr, &offset); err != nil {
				return err
			}
			clip = clipRect{
				X: offset.X + opts.Viewport.X,
				Y: offset.Y + opts.Viewport.Y,
				W: opts.Viewport.Width,
				H: opts.Viewport.Height,
			}
		} else {
			nodeID := opts.NodeID
			if nodeID == "" {
				nodeID = opts.ArtboardID
			}
			idJSON, _ := json.Marshal(nodeID)
			expr := fmt.Sprintf(`(() => {
				const id = %s;
				const el = document.querySelector('[data-layer="' + id + '"], .layer-' + id);
				if (!el) return null;
				const r = el.getBoundingClientRect();
				return { x: r.left + scrollX, y: r.top + scrollY, w: r.width, h: r.height };
			})()`, string(idJSON))
			var got *clipRect
			if err := r.evaluate(ctx, expr, &got); err != nil {
				return err
			}
			if got == nil || got.W < 1 || got.H < 1 {
				return errors.New("Node has no visible box to capture")
			}
			clip = *got
		}

		scale := opts.Scale
		if scale <= 0 {
			scale = 1
		}
		maxSize := opts.MaxSize
		if maxSize <= 0 {
			maxSize = 1600
		}
		dimMax := math.Max(clip.W, clip.H)
		if dimMax > 0 {
			scale = math.Min(scale, maxSize/dimMax)
		}

		pngBytes, err := r.capture(ctx, Clip{X: clip.X, Y: clip.Y, Width: clip.W, Height: clip.H}, scale)
		if err != nil {
			return err
		}

		var diag map[string]any
		if opts.Diagnostics {
			effectiveWidth := int(math.Round(opts.Width))
			if opts.WidthOverride > 0 {
				effectiveWidth = opts.WidthOverride
			}
			script := audit.BuildDomAuditScript(audit.DomAuditOptions{
				ArtboardID:      opts.ArtboardID,
				Width:           effectiveWidth,
				CheckContrast:   opts.CheckContrast,
				CheckTapTargets: opts.CheckTapTargets,
			})
			if err := r.evaluate(ctx, script, &diag); err != nil {
				return err
			}
		}

		out = ScreenshotResult{
			PNG:         pngBytes,
			Width:       int(math.Round(clip.W * scale)),
			Height:      int(math.Round(clip.H * scale)),
			Scale:       math.Round(scale*1000) / 1000,
			Diagnostics: diag,
		}
		return nil
	})
	return out, err
}

// Audit executes DOM and visual health checks on an artboard in headless Chrome.
func (r *Renderer) Audit(ctx context.Context, opts AuditOpts) (map[string]any, error) {
	var out map[string]any
	err := r.run(ctx, func() error {
		if err := r.load(ctx, opts.ArtboardID, opts.Width, opts.Height, loadOpts{
			widthOverride: opts.WidthOverride,
		}); err != nil {
			return err
		}
		effectiveWidth := int(math.Round(opts.Width))
		if opts.WidthOverride > 0 {
			effectiveWidth = opts.WidthOverride
		}
		script := audit.BuildDomAuditScript(audit.DomAuditOptions{
			ArtboardID:      opts.ArtboardID,
			Width:           effectiveWidth,
			CheckContrast:   opts.CheckContrast,
			CheckTapTargets: opts.CheckTapTargets,
		})
		return r.evaluate(ctx, script, &out)
	})
	return out, err
}

// Computed returns measured layout boxes (artboard-relative) and non-default CSS property values for nodeIDs.
func (r *Renderer) Computed(ctx context.Context, opts ComputedOpts) (map[string]*ComputedNode, error) {
	var out map[string]*ComputedNode
	err := r.run(ctx, func() error {
		if err := r.load(ctx, opts.ArtboardID, opts.Width, opts.Height, loadOpts{}); err != nil {
			return err
		}
		abJSON, _ := json.Marshal(opts.ArtboardID)
		idsJSON, _ := json.Marshal(opts.NodeIDs)
		propsJSON, _ := json.Marshal(opts.Properties)
		script := fmt.Sprintf(`(() => {
			const ab = %s;
			const root = document.querySelector('[data-layer="' + ab + '"], .layer-' + ab).getBoundingClientRect();
			const out = {};
			for (const id of %s) {
				const el = document.querySelector('[data-layer="' + id + '"], .layer-' + id);
				if (!el) { out[id] = null; continue; }
				const cs = getComputedStyle(el), r = el.getBoundingClientRect(), styles = {};
				for (const p of %s) {
					const v = cs.getPropertyValue(p);
					if (v && v !== 'none' && v !== 'normal' && v !== 'auto' && v !== '0px' && v !== 'rgba(0, 0, 0, 0)') styles[p] = v;
				}
				out[id] = {
					box: { x: Math.round(r.left - root.left), y: Math.round(r.top - root.top), width: Math.round(r.width), height: Math.round(r.height) },
					styles
				};
			}
			return out;
		})()`, string(abJSON), string(idsJSON), string(propsJSON))
		return r.evaluate(ctx, script, &out)
	})
	return out, err
}

// Stop terminates Chrome immediately, closes the CDP socket, fails pending RPCs, and removes temp profiles before returning.
func (r *Renderer) Stop() {
	r.stateMu.Lock()
	if pg := r.page; pg != nil {
		r.page = nil
		r.shown = nil
		if r.idleTimer != nil {
			r.idleTimer.Stop()
			r.idleTimer = nil
		}
		r.stateMu.Unlock()
		pg.Close()
		return
	}
	conn := r.conn
	proc := r.proc
	procDone := r.procDone
	alive := r.procAlive
	profile := r.profile
	var stopCleanup chan struct{}
	if r.idleTimer != nil {
		r.idleTimer.Stop()
		r.idleTimer = nil
	}
	r.conn = nil
	r.proc = nil
	r.procDone = nil
	r.procAlive = false
	r.profile = ""
	r.shown = nil
	if profile != "" {
		stopCleanup = make(chan struct{})
		r.cleanups[stopCleanup] = struct{}{}
	}
	r.stateMu.Unlock()

	if conn != nil {
		_ = conn.CloseNow()
	}
	if proc != nil && alive {
		killProcessTree(proc)
	}
	r.failPending(&ConnectionLostError{Msg: "Renderer stopped"})
	if procDone != nil {
		select {
		case <-procDone:
		case <-time.After(2 * time.Second):
		}
	}
	if stopCleanup != nil {
		removeProfileDir(profile)
		r.stateMu.Lock()
		delete(r.cleanups, stopCleanup)
		r.stateMu.Unlock()
		close(stopCleanup)
	}
	r.stateMu.Lock()
	var waits []chan struct{}
	for ch := range r.cleanups {
		waits = append(waits, ch)
	}
	r.stateMu.Unlock()
	for _, ch := range waits {
		<-ch
	}
}

func removeProfileDir(dir string) {
	if dir == "" {
		return
	}
	for _, delay := range []time.Duration{0, 25 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond} {
		if delay > 0 {
			time.Sleep(delay)
		}
		if err := os.RemoveAll(dir); err == nil {
			return
		}
	}
}
