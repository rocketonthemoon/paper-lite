package renderer

import (
	"context"
	"encoding/json"
)

// Clip is a rectangle in CSS pixels, in document coordinates of the rendered page.
type Clip struct {
	X      float64
	Y      float64
	Width  float64
	Height float64
}

// Page is a browser page the renderer loads /render/<artboard> pages into. By default the renderer drives
// headless Chrome over CDP; Opts.NewPage plugs in another engine instead, such as the desktop app's built-in
// web view (WebKit on macOS and Linux, WebView2 on Windows). The renderer runs one job at a time, so a Page
// never sees concurrent calls.
type Page interface {
	// SetViewport sizes the layout viewport to width×height CSS pixels at device scale 1. When a page is
	// loaded, it returns once the page sees the new size.
	SetViewport(ctx context.Context, width, height int) error
	// Navigate loads url and returns after its load event (or after the engine gives up on it).
	Navigate(ctx context.Context, url string) error
	// Eval evaluates a JavaScript expression, awaits it if it is a promise, and returns its value as JSON
	// ("null" for undefined). A thrown exception is returned as an error with the exception's message.
	Eval(ctx context.Context, expression string) (json.RawMessage, error)
	// Capture returns a PNG of clip, scaled by scale (the PNG is round(clip.Width*scale) pixels wide).
	// The clip may extend past the viewport.
	Capture(ctx context.Context, clip Clip, scale float64) ([]byte, error)
	// Close releases the page. The renderer opens a new one for the next job.
	Close()
}
