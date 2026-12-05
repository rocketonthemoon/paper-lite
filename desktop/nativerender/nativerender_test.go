package nativerender

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/rocketonthemoon/weft/internal/renderer"
)

// The web view lives on the UI thread, which must be the main one.
func init() { runtime.LockOSThread() }

// The tests start before the UI loop runs (RunLoop starts them first); hold the loop back a moment so the first
// page is always created before it does. WebKit calls made then must still run on the UI thread: run at once on
// a test goroutine instead, WebKitGTK aborted on its first load about one run in ten.
func TestMain(m *testing.M) {
	beforeLoop = func() { time.Sleep(300 * time.Millisecond) }
	os.Exit(RunLoop(m.Run))
}

// A page with a red 100×50 box at (10, 20) on white, and a blue box below the 200×100 viewport.
const testHTML = `<!doctype html><html><head><style>
html,body{margin:0;background:#fff}
#red{position:absolute;left:10px;top:20px;width:100px;height:50px;background:#ff0000}
#blue{position:absolute;left:0;top:150px;width:40px;height:40px;background:#0000ff}
</style></head><body><div id="red"></div><div id="blue"></div></body></html>`

func openTestPage(t *testing.T) (renderer.Page, string) {
	t.Helper()
	if !Available() {
		skipUnlessRequired(t, "no built-in web engine here")
	}
	if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" && runtime.GOOS == "linux" {
		skipUnlessRequired(t, "no display (run under xvfb-run)")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("content-type", "text/html")
		fmt.Fprint(w, testHTML)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pg, err := NewPage(ctx)
	if err != nil {
		t.Fatalf("NewPage: %v", err)
	}
	t.Cleanup(pg.Close)
	if err := pg.SetViewport(ctx, 200, 100); err != nil {
		t.Fatalf("SetViewport: %v", err)
	}
	if err := pg.Navigate(ctx, srv.URL); err != nil {
		t.Fatalf("Navigate: %v", err)
	}
	return pg, srv.URL
}

// skipUnlessRequired skips, or fails where CI sets WEFT_REQUIRE_NATIVE_RENDERER so a missing engine can't pass.
func skipUnlessRequired(t *testing.T, why string) {
	t.Helper()
	if os.Getenv("WEFT_REQUIRE_NATIVE_RENDERER") != "" {
		t.Fatal(why + ", but WEFT_REQUIRE_NATIVE_RENDERER is set")
	}
	t.Skip(why)
}

func evalJSON(t *testing.T, pg renderer.Page, expr string, out any) {
	t.Helper()
	raw, err := pg.Eval(context.Background(), expr)
	if err != nil {
		t.Fatalf("Eval(%s): %v", expr, err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("Eval(%s) = %s: %v", expr, raw, err)
	}
}

func decodePNG(t *testing.T, b []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("not a PNG (%d bytes): %v", len(b), err)
	}
	return img
}

func near(c color.Color, r, g, b uint8) bool {
	cr, cg, cb, _ := c.RGBA()
	d := func(x uint32, y uint8) bool { v := int(x>>8) - int(y); return v > -24 && v < 24 }
	return d(cr, r) && d(cg, g) && d(cb, b)
}

func TestEval(t *testing.T) {
	pg, _ := openTestPage(t)
	var size [2]int
	evalJSON(t, pg, `[innerWidth, innerHeight]`, &size)
	if size != [2]int{200, 100} {
		t.Fatalf("viewport = %v, want [200 100]", size)
	}
	var obj struct{ A int }
	evalJSON(t, pg, `new Promise((r) => setTimeout(() => r({ a: 7 }), 20))`, &obj)
	if obj.A != 7 {
		t.Fatalf("awaited promise = %+v", obj)
	}
	raw, err := pg.Eval(context.Background(), `undefined`)
	if err != nil || string(raw) != "null" {
		t.Fatalf("undefined = %s, %v; want null", raw, err)
	}
	if _, err := pg.Eval(context.Background(), `(() => { throw new Error("boom") })()`); err == nil || !bytes.Contains([]byte(err.Error()), []byte("boom")) {
		t.Fatalf("a thrown error should come back as an error, got %v", err)
	}
	var lost *renderer.ConnectionLostError
	if errors.As(err, &lost) {
		t.Fatal("a script error must not look like a crashed page")
	}

	if err := pg.SetViewport(context.Background(), 320, 240); err != nil {
		t.Fatal(err)
	}
	evalJSON(t, pg, `[innerWidth, innerHeight]`, &size)
	if size != [2]int{320, 240} {
		t.Fatalf("after SetViewport the page sees %v, want [320 240]", size)
	}
}

func TestCapture(t *testing.T) {
	pg, _ := openTestPage(t)
	ctx := context.Background()

	shot, err := pg.Capture(ctx, renderer.Clip{X: 10, Y: 20, Width: 100, Height: 50}, 1)
	if err != nil {
		t.Fatal(err)
	}
	img := decodePNG(t, shot)
	if b := img.Bounds(); b.Dx() != 100 || b.Dy() != 50 {
		t.Fatalf("PNG is %v, want 100×50", b)
	}
	for _, p := range []image.Point{{1, 1}, {50, 25}, {98, 48}} {
		if c := img.At(p.X, p.Y); !near(c, 255, 0, 0) {
			t.Fatalf("pixel %v = %v, want red", p, c)
		}
	}

	shot, err = pg.Capture(ctx, renderer.Clip{X: 0, Y: 0, Width: 120, Height: 80}, 2)
	if err != nil {
		t.Fatal(err)
	}
	img = decodePNG(t, shot)
	if b := img.Bounds(); b.Dx() != 240 || b.Dy() != 160 {
		t.Fatalf("2x PNG is %v, want 240×160", b)
	}
	if c := img.At(4, 4); !near(c, 255, 255, 255) {
		t.Fatalf("top-left = %v, want white background", c)
	}
	if c := img.At(60*2, 45*2); !near(c, 255, 0, 0) {
		t.Fatalf("(60,45) at 2x = %v, want red", c)
	}

	// Below the 200×100 viewport, like captureBeyondViewport in Chrome.
	shot, err = pg.Capture(ctx, renderer.Clip{X: 0, Y: 150, Width: 40, Height: 40}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if c := decodePNG(t, shot).At(20, 20); !near(c, 0, 0, 255) {
		t.Fatalf("beyond the viewport = %v, want blue", c)
	}
	var size [2]int
	evalJSON(t, pg, `[innerWidth, innerHeight]`, &size)
	if size != [2]int{200, 100} {
		t.Fatalf("viewport after a capture beyond it = %v, want it restored to [200 100]", size)
	}
}

func TestNavigateAgain(t *testing.T) {
	pg, url := openTestPage(t)
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if err := pg.Navigate(ctx, fmt.Sprintf("%s/?n=%d", url, i)); err != nil {
			t.Fatal(err)
		}
		var href string
		evalJSON(t, pg, `location.search`, &href)
		if href != fmt.Sprintf("?n=%d", i) {
			t.Fatalf("after navigation %d the page is at %q", i, href)
		}
	}
}
