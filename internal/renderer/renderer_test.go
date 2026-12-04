package renderer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func requireChrome(t *testing.T) {
	t.Helper()
	probe := New("http://127.0.0.1:1", Opts{})
	if !probe.Available() {
		t.Skip("no Chrome/Chromium available")
	}
}

func TestRendererAvailabilityAndMissingBinary(t *testing.T) {
	r := New("http://127.0.0.1:1", Opts{
		Candidates: []string{"/definitely/nonexistent/chrome-bin-weft-test"},
	})
	if r.Available() {
		t.Fatalf("expected Available=false for missing binary")
	}
	if err := r.Start(context.Background()); err == nil {
		t.Fatalf("expected Start error when no Chrome candidate exists")
	}
	if r.Connected() {
		t.Fatalf("expected Connected=false")
	}
}

func TestRendererRecoversAfterChromeExitsBetweenAndDuringJobs(t *testing.T) {
	requireChrome(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><body style="margin:0"><div class="layer-board" style="width:300px;height:200px;background:#0000ff">
			<div class="layer-box" style="width:100px;height:50px;background:#fff"></div></div></body></html>`))
	}))
	defer srv.Close()

	r := New(srv.URL, Opts{})
	defer r.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	shot := func() (ScreenshotResult, error) {
		return r.Screenshot(ctx, ScreenshotOpts{
			ArtboardID: "board",
			NodeID:     "box",
			Width:      300,
			Height:     200,
		})
	}

	first, err := shot()
	if err != nil {
		t.Fatalf("first screenshot: %v", err)
	}
	if first.Width != 100 || first.Height != 50 {
		t.Fatalf("unexpected dims: %dx%d", first.Width, first.Height)
	}

	// Kill Chrome while idle: next job starts a fresh browser.
	if pid := r.Pid(); pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	time.Sleep(400 * time.Millisecond)

	second, err := shot()
	if err != nil {
		t.Fatalf("screenshot after Chrome exited: %v", err)
	}
	if second.Width != 100 || second.Height != 50 {
		t.Fatalf("unexpected second dims: %dx%d", second.Width, second.Height)
	}

	// Kill Chrome mid-job: either finishes fast or errors cleanly, and queue keeps working.
	errCh := make(chan error, 1)
	go func() {
		_, e := shot()
		errCh <- e
	}()
	time.Sleep(25 * time.Millisecond)
	if pid := r.Pid(); pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
	<-errCh

	third, err := shot()
	if err != nil {
		t.Fatalf("screenshot after mid-job crash: %v", err)
	}
	if third.Width != 100 {
		t.Fatalf("expected width 100, got %d", third.Width)
	}

	computed, err := r.Computed(ctx, ComputedOpts{
		ArtboardID: "board",
		NodeIDs:    []string{"box"},
		Width:      300,
		Height:     200,
		Properties: []string{"width"},
	})
	if err != nil {
		t.Fatalf("computed: %v", err)
	}
	if computed["box"] == nil || computed["box"].Box != (ComputedBox{X: 0, Y: 0, Width: 100, Height: 50}) {
		t.Fatalf("unexpected computed box: %+v", computed["box"])
	}
}

func TestRendererFallbackWhenFirstCandidateFails(t *testing.T) {
	requireChrome(t)

	selfExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<div class="layer-board" style="width:120px;height:80px;background:#0000ff"></div>`))
	}))
	defer srv.Close()

	candidates := append([]string{selfExe}, DefaultCandidates(os.Getenv("CHROME_PATH"))...)
	r := New(srv.URL, Opts{
		Candidates: candidates,
	})
	defer r.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	shot, err := r.Screenshot(ctx, ScreenshotOpts{
		ArtboardID: "board",
		NodeID:     "board",
		Width:      120,
		Height:     80,
	})
	if err != nil {
		t.Fatalf("screenshot with broken first candidate: %v", err)
	}
	if shot.Width != 120 || r.Executable() == selfExe {
		t.Fatalf("expected fallback browser, got exe=%q width=%d", r.Executable(), shot.Width)
	}
}

func TestRendererReusesPageOnlyWhileKeyAndSizeUnchanged(t *testing.T) {
	requireChrome(t)

	var loads atomic.Int32
	var color atomic.Value
	color.Store("#0000ff")
	var version atomic.Int32
	version.Store(1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.HasPrefix(req.URL.Path, "/render/") {
			w.WriteHeader(404)
			return
		}
		loads.Add(1)
		w.Header().Set("Content-Type", "text/html")
		id := strings.TrimPrefix(req.URL.Path, "/render/")
		widthPx := 300
		if strings.Contains(req.URL.Path, "wide") {
			widthPx = 400
		}
		_, _ = fmt.Fprintf(w, `<!doctype html><html><body style="margin:0"><div data-layer="%s" style="width:%dpx;height:200px;background:%s"></div></body></html>`,
			id, widthPx, color.Load().(string))
	}))
	defer srv.Close()

	r := New(srv.URL, Opts{
		ContentKey: func(string) (string, bool) {
			return fmt.Sprintf("v%d", version.Load()), true
		},
	})
	defer r.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	bg := func(id string, w float64) map[string]string {
		t.Helper()
		res, err := r.Computed(ctx, ComputedOpts{
			ArtboardID: id,
			NodeIDs:    []string{id},
			Width:      w,
			Height:     200,
			Properties: []string{"background-color", "width"},
		})
		if err != nil {
			t.Fatalf("computed(%s): %v", id, err)
		}
		return res[id].Styles
	}

	if got := bg("board", 300)["background-color"]; got != "rgb(0, 0, 255)" {
		t.Fatalf("expected blue, got %q", got)
	}
	if loads.Load() != 1 {
		t.Fatalf("expected 1 load, got %d", loads.Load())
	}
	_ = bg("board", 300)
	if _, err := r.Screenshot(ctx, ScreenshotOpts{ArtboardID: "board", NodeID: "board", Width: 300, Height: 200}); err != nil {
		t.Fatal(err)
	}
	if loads.Load() != 1 {
		t.Fatalf("unchanged content should not reload; got loads=%d", loads.Load())
	}

	color.Store("#ff0000")
	version.Store(2)
	if got := bg("board", 300)["background-color"]; got != "rgb(255, 0, 0)" {
		t.Fatalf("expected red after edit, got %q", got)
	}
	if loads.Load() != 2 {
		t.Fatalf("expected 2 loads, got %d", loads.Load())
	}

	if got := bg("wide", 400)["width"]; got != "400px" {
		t.Fatalf("expected 400px for wide, got %q", got)
	}
	if loads.Load() != 3 {
		t.Fatalf("expected 3 loads, got %d", loads.Load())
	}
	_ = bg("wide", 500)
	if loads.Load() != 4 {
		t.Fatalf("expected 4 loads after size change, got %d", loads.Load())
	}

	r.Stop()
	_ = bg("wide", 500)
	if loads.Load() != 5 {
		t.Fatalf("expected 5 loads after restart, got %d", loads.Load())
	}
}

func TestRendererAuditDiagnosticsAndGlyphsAndWidthReuse(t *testing.T) {
	requireChrome(t)

	const png1x1 = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
	var loads atomic.Int32
	var versions atomic.Int32
	versions.Store(1)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/broken.png" {
			w.WriteHeader(404)
			return
		}
		if !strings.HasPrefix(req.URL.Path, "/render/") {
			w.WriteHeader(404)
			return
		}
		loads.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		ab := strings.TrimPrefix(req.URL.Path, "/render/")
		switch ab {
		case "ab1":
			widthQ := req.URL.Query().Get("width")
			if widthQ == "" {
				widthQ = "390"
			}
			_, _ = fmt.Fprintf(w, `<!doctype html><html><body style="margin:0;background:#fff">
				<div data-layer="ab1" style="width:%spx;height:600px;overflow:hidden;background:#ffffff">
					<img data-layer="img1" src="/broken.png" alt="Missing" style="width:40px;height:40px;display:block">
					<div data-layer="over1" style="width:200px;white-space:nowrap;font-family:Arial,sans-serif">This text intentionally overflows a 200px wide box without wrapping at all in the viewport</div>
					<div data-layer="clip1" style="width:120px;height:20px;overflow:hidden;font-family:Arial,sans-serif">Line 1<br>Line 2<br>Line 3</div>
					<p data-layer="font1" style="font-family:'NonExistentTestFont',sans-serif;color:#111111;margin:0">Unloaded font</p>
					<p data-layer="lowc1" style="font-family:Arial,sans-serif;font-size:14px;color:#b0b0b0;margin:0">Faint copy</p>
					<button data-layer="btn1" style="width:28px;height:28px;font-family:Arial,sans-serif">Ok</button>
				</div></body></html>`, widthQ)
		case "overlap":
			_, _ = w.Write([]byte(`<!doctype html><html><body style="margin:0;background:#fff">
				<div data-layer="overlap" style="width:600px;height:400px;position:relative;background:#ffffff">
					<div data-layer="overlap-a" style="position:absolute;left:50px;top:50px;width:120px;height:80px;background:#eee"></div>
					<div data-layer="overlap-b" style="position:absolute;left:50px;top:50px;width:120px;height:80px;background:#ddd;z-index:5"></div>
				</div></body></html>`))
		case "tofu":
			_, _ = w.Write([]byte("<!doctype html><html><head><meta charset=\"utf-8\"></head><body style=\"margin:0;background:#fff\"><div data-layer=\"tofu\" style=\"width:400px;height:200px;background:#fff\"><p data-layer=\"glyph1\" style=\"margin:0;font-family:Arial,sans-serif;color:#111\">Missing \uE999 glyph</p></div></body></html>"))
		case "hero-ok":
			_, _ = fmt.Fprintf(w, `<!doctype html><html><body style="margin:0;background:#fff">
				<div data-layer="hero-ok" style="width:600px;height:400px;position:relative;background:#fff">
					<img data-layer="hero-bg" src="%s" alt="bg" style="position:absolute;inset:0;width:100%%;height:100%%;object-fit:cover;display:block">
					<div data-layer="hero-scrim" style="position:absolute;inset:0;background:rgba(0,0,0,0.18)"></div>
					<div data-layer="hero-card" style="position:relative;width:320px;margin:80px auto;padding:20px;background:#fff">Floating card</div>
				</div></body></html>`, png1x1)
		case "resp":
			wCss := ""
			if q := req.URL.Query().Get("width"); q != "" {
				wCss = fmt.Sprintf(`body>[data-layer="resp"]{width:%spx!important}`, q)
			}
			_, _ = fmt.Fprintf(w, `<!doctype html><html><head>
				<style>html,body{margin:0}[data-layer="box"]{height:60px;background:#00f}</style>
				<style id="weft-width-override">%s</style>
			</head><body><div data-layer="resp" style="width:1000px;height:120px"><div data-layer="box">hi</div></div></body></html>`, wCss)
		}
	}))
	defer srv.Close()

	r := New(srv.URL, Opts{
		ContentKey: func(ab string) (string, bool) {
			return fmt.Sprintf("%s:%d", ab, versions.Load()), true
		},
	})
	defer r.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	auditRes, err := r.Audit(ctx, AuditOpts{
		ArtboardID:    "ab1",
		Width:         800,
		Height:        600,
		WidthOverride: 390,
		CheckContrast: true,
	})
	if err != nil {
		t.Fatalf("audit ab1: %v", err)
	}
	if okVal, _ := auditRes["ok"].(bool); okVal {
		t.Fatalf("expected ok=false for broken ab1")
	}
	if wVal, _ := auditRes["width"].(float64); int(wVal) != 390 {
		t.Fatalf("expected audit width=390, got %v", auditRes["width"])
	}
	summary, _ := auditRes["summary"].(map[string]any)
	if int(summary["brokenImages"].(float64)) != 1 {
		t.Fatalf("expected 1 broken image, got %v", summary)
	}

	shot, err := r.Screenshot(ctx, ScreenshotOpts{
		ArtboardID:    "ab1",
		NodeID:        "ab1",
		Width:         390,
		Height:        600,
		Diagnostics:   true,
		CheckContrast: true,
	})
	if err != nil {
		t.Fatalf("screenshot with diagnostics: %v", err)
	}
	if len(shot.PNG) == 0 || shot.Diagnostics == nil || shot.Diagnostics["ok"] != false {
		t.Fatalf("expected non-empty PNG + failed diagnostics, got png=%d diag=%v", len(shot.PNG), shot.Diagnostics)
	}

	cropped, err := r.Screenshot(ctx, ScreenshotOpts{
		ArtboardID: "ab1",
		NodeID:     "ab1",
		Width:      390,
		Height:     600,
		Viewport:   &Viewport{X: 0, Y: 0, Width: 200, Height: 150},
	})
	if err != nil || cropped.Width != 200 || cropped.Height != 150 {
		t.Fatalf("unexpected cropped screenshot: %+v err=%v", cropped, err)
	}

	overlapAudit, err := r.Audit(ctx, AuditOpts{ArtboardID: "overlap", Width: 600, Height: 400})
	if err != nil {
		t.Fatal(err)
	}
	ovSum := overlapAudit["summary"].(map[string]any)
	if int(ovSum["overlaps"].(float64)) != 1 || int(ovSum["stacking"].(float64)) != 1 {
		t.Fatalf("expected 1 overlap and 1 stacking finding, got %v", ovSum)
	}

	tofuAudit, err := r.Audit(ctx, AuditOpts{ArtboardID: "tofu", Width: 400, Height: 200})
	if err != nil {
		t.Fatal(err)
	}
	if int(tofuAudit["summary"].(map[string]any)["missingGlyphs"].(float64)) != 1 {
		t.Fatalf("expected 1 missing glyph, got %v", tofuAudit)
	}

	heroAudit, err := r.Audit(ctx, AuditOpts{ArtboardID: "hero-ok", Width: 600, Height: 400})
	if err != nil {
		t.Fatal(err)
	}
	heroSum := heroAudit["summary"].(map[string]any)
	if int(heroSum["overlaps"].(float64)) != 0 {
		t.Fatalf("expected intentional backdrop overlaps suppressed, got %v", heroSum)
	}

	// Responsive widthOverride DOM reuse test.
	beforeResp := loads.Load()
	s1, err := r.Screenshot(ctx, ScreenshotOpts{ArtboardID: "resp", NodeID: "resp", Width: 390, Height: 120, WidthOverride: 390, ReuseDOM: true})
	if err != nil || s1.Width != 390 {
		t.Fatalf("resp 390 failed: %+v err=%v", s1, err)
	}
	s2, err := r.Screenshot(ctx, ScreenshotOpts{ArtboardID: "resp", NodeID: "resp", Width: 834, Height: 120, WidthOverride: 834, ReuseDOM: true})
	if err != nil || s2.Width != 834 {
		t.Fatalf("resp 834 failed: %+v err=%v", s2, err)
	}
	s3, err := r.Screenshot(ctx, ScreenshotOpts{ArtboardID: "resp", NodeID: "resp", Width: 1000, Height: 120, ReuseDOM: true})
	if err != nil || s3.Width != 1000 {
		t.Fatalf("resp 1000 failed: %+v err=%v", s3, err)
	}
	if loads.Load()-beforeResp != 1 {
		t.Fatalf("expected only 1 Page.navigate across resp width reuse, got %d", loads.Load()-beforeResp)
	}
}

func TestRendererStopRemovesTempProfileDir(t *testing.T) {
	requireChrome(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<!doctype html><html><body style="margin:0"><div class="layer-board" style="width:120px;height:80px;background:#0000ff"></div></body></html>`))
	}))
	defer srv.Close()

	r := New(srv.URL, Opts{})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	if _, err := r.Screenshot(ctx, ScreenshotOpts{ArtboardID: "board", NodeID: "board", Width: 120, Height: 80}); err != nil {
		t.Fatalf("screenshot: %v", err)
	}
	r.stateMu.Lock()
	profile := r.profile
	r.stateMu.Unlock()
	if profile == "" {
		t.Fatalf("expected non-empty profile dir while renderer is live")
	}
	if _, err := os.Stat(profile); err != nil {
		t.Fatalf("expected profile dir %q to exist: %v", profile, err)
	}

	r.Stop()
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("expected Stop() to remove profile dir %q immediately, stat err=%v", profile, err)
	}
}

func TestDisabledRendererNeverStarts(t *testing.T) {
	r := New("http://127.0.0.1:1", Opts{Disabled: true, Candidates: []string{os.Args[0]}})
	if r.Available() {
		t.Fatal("a disabled renderer must not report itself available")
	}
	if _, err := r.Audit(context.Background(), AuditOpts{ArtboardID: "x", Width: 10, Height: 10}); !errors.Is(err, errDisabled) {
		t.Fatalf("Audit on a disabled renderer = %v, want errDisabled", err)
	}
	t.Setenv("WEFT_RENDERER", "off")
	if New("http://127.0.0.1:1", Opts{Candidates: []string{os.Args[0]}}).Available() {
		t.Fatal("WEFT_RENDERER=off must disable the renderer")
	}
}

func TestEvaluateResult(t *testing.T) {
	for _, tc := range []struct{ raw, want, err string }{
		{`{"result":{"type":"object","value":{"a":1}}}`, `{"a":1}`, ""},
		{`{"result":{"type":"undefined"}}`, `null`, ""},
		{`{"result":{"type":"object","subtype":"error"},"exceptionDetails":{"text":"Uncaught","exception":{"description":"Error: boom"}}}`, "", "Error: boom"},
		{`{"result":{},"exceptionDetails":{"text":"Uncaught"}}`, "", "evaluate failed"},
	} {
		got, err := EvaluateResult(json.RawMessage(tc.raw))
		if tc.err != "" {
			if err == nil || err.Error() != tc.err {
				t.Fatalf("EvaluateResult(%s) error = %v, want %q", tc.raw, err, tc.err)
			}
			continue
		}
		if err != nil || string(got) != tc.want {
			t.Fatalf("EvaluateResult(%s) = %s, %v; want %s", tc.raw, got, err, tc.want)
		}
	}
}

// Text over a gradient is checked against the gradient's colors, not the white page behind it; text over an
// image can't be judged and isn't reported.
func TestRendererAuditContrastOnGradientsAndImages(t *testing.T) {
	requireChrome(t)
	const png1x1 = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprint(w, `<!doctype html><html><body style="margin:0;background:#fff">
			<div data-layer="ab" style="width:600px;height:600px;font-family:Arial,sans-serif;font-size:14px">
				<div data-layer="dark" style="background:linear-gradient(135deg,#0f172a,#4c1d95)"><p data-layer="on-dark" style="color:#fff;margin:0">White on a dark gradient</p></div>
				<div data-layer="mixed" style="background:linear-gradient(90deg,#000000,#ffffff)"><p data-layer="on-mixed" style="color:#fff;margin:0">White on black to white</p></div>
				<div data-layer="photo" style="background-image:url(`+png1x1+`)"><p data-layer="on-photo" style="color:#fff;margin:0">White on a photo</p></div>
				<div data-layer="covered" style="background:linear-gradient(#000,#111)"><div style="background:#f5f5f5"><p data-layer="on-light" style="color:#fff;margin:0">White on light gray over a gradient</p></div></div>
				<div data-layer="fade" style="background:#0f172a"><div style="background:linear-gradient(rgba(0,0,0,0),rgba(0,0,0,0.5))"><p data-layer="on-fade" style="color:#fff;margin:0">White on a fade over navy</p></div></div>
			</div></body></html>`)
	}))
	defer srv.Close()
	r := New(srv.URL, Opts{})
	defer r.Stop()
	report, err := r.Audit(context.Background(), AuditOpts{ArtboardID: "ab", Width: 600, Height: 600, CheckContrast: true})
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]map[string]any{}
	for _, f := range report["lowContrast"].([]any) {
		m := f.(map[string]any)
		found[m["nodeId"].(string)] = m
	}
	if len(found) != 2 || found["on-mixed"] == nil || found["on-light"] == nil {
		t.Fatalf("lowContrast = %v, want only on-mixed (worst stop) and on-light", report["lowContrast"])
	}
	if found["on-mixed"]["onGradient"] != true || found["on-mixed"]["ratio"].(float64) > 1.01 {
		t.Fatalf("on-mixed = %v, want onGradient with the white stop's ratio 1", found["on-mixed"])
	}
	if _, ok := found["on-light"]["onGradient"]; ok {
		t.Fatalf("on-light sits on an opaque color, not a gradient: %v", found["on-light"])
	}
}
