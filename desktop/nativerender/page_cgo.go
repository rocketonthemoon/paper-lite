//go:build (darwin || linux) && cgo

package nativerender

/*
#include <stdlib.h>
#include "weft_native.h"
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"
	"unsafe"

	"github.com/rocketonthemoon/weft/internal/renderer"
)

const (
	newPageTimeout  = 15 * time.Second
	navigateTimeout = 10 * time.Second // the same as headless Chrome's page load timeout: carry on after it
	resizeTimeout   = 2 * time.Second
)

type result struct {
	data []byte
	err  error
	page unsafe.Pointer
}

var (
	callsMu sync.Mutex
	nextID  uintptr
	calls   = map[uintptr]chan result{}
)

func newCall() (uintptr, chan result) {
	callsMu.Lock()
	defer callsMu.Unlock()
	nextID++
	ch := make(chan result, 1)
	calls[nextID] = ch
	return nextID, ch
}

//export weftNativeDone
func weftNativeDone(id C.uintptr_t, data unsafe.Pointer, n C.int, errMsg *C.char, page unsafe.Pointer) {
	callsMu.Lock()
	ch := calls[uintptr(id)]
	delete(calls, uintptr(id))
	callsMu.Unlock()
	if ch == nil {
		return
	}
	var r result
	if data != nil && n > 0 {
		r.data = C.GoBytes(data, n)
	}
	if errMsg != nil {
		msg := C.GoString(errMsg)
		if msg == C.WEFT_ERR_CRASHED {
			r.err = &renderer.ConnectionLostError{Msg: "the web view's content process ended"}
		} else {
			r.err = errors.New(msg)
		}
	}
	r.page = page
	ch <- r
}

func wait(ctx context.Context, ch chan result, timeout time.Duration, what string) (result, error) {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r := <-ch:
		return r, r.err
	case <-ctx.Done():
		return result{}, ctx.Err()
	case <-t.C:
		return result{}, &renderer.ConnectionLostError{Msg: what + " timed out"}
	}
}

type page struct {
	p      unsafe.Pointer
	w, h   int
	loaded bool
}

// NewPage opens a hidden web view on the app's UI thread. It needs that thread's event loop running: the
// Wails app's, or RunLoop's.
func NewPage(ctx context.Context) (renderer.Page, error) {
	id, ch := newCall()
	C.weft_page_new(C.uintptr_t(id), 800, 600)
	r, err := wait(ctx, ch, newPageTimeout, "opening the web view")
	if err != nil {
		return nil, err
	}
	return &page{p: r.page, w: 800, h: 600}, nil
}

func (pg *page) resize(ctx context.Context, w, h int) error {
	id, ch := newCall()
	C.weft_page_set_size(pg.p, C.uintptr_t(id), C.int(w), C.int(h))
	if _, err := wait(ctx, ch, resizeTimeout, "resizing the web view"); err != nil {
		return err
	}
	pg.w, pg.h = w, h
	return nil
}

func (pg *page) SetViewport(ctx context.Context, width, height int) error {
	if err := pg.resize(ctx, width, height); err != nil {
		return err
	}
	if !pg.loaded {
		return nil
	}
	// The web content learns the new size asynchronously; wait until the page lays out at it.
	expr := fmt.Sprintf(`new Promise((r) => { const t0 = performance.now(); const f = () => (innerWidth === %d && innerHeight === %d) || performance.now() - t0 > 1500 ? requestAnimationFrame(() => r(true)) : requestAnimationFrame(f); f(); })`, width, height)
	_, err := pg.Eval(ctx, expr)
	return err
}

func (pg *page) Navigate(ctx context.Context, url string) error {
	cURL := C.CString(url)
	defer C.free(unsafe.Pointer(cURL))
	id, ch := newCall()
	C.weft_page_navigate(pg.p, C.uintptr_t(id), cURL)
	_, err := wait(ctx, ch, navigateTimeout, "loading the page")
	var lost *renderer.ConnectionLostError
	if errors.As(err, &lost) && lost.Msg == "loading the page timed out" {
		err = nil // like headless Chrome: render what has loaded so far
	}
	if err == nil {
		pg.loaded = true
	}
	return err
}

func (pg *page) Eval(ctx context.Context, expression string) (json.RawMessage, error) {
	// Run as the body of an async function, so a returned promise is awaited; the value comes back as JSON.
	body := C.CString("return JSON.stringify(await (\n" + expression + "\n)) ?? \"null\";")
	defer C.free(unsafe.Pointer(body))
	id, ch := newCall()
	C.weft_page_eval(pg.p, C.uintptr_t(id), body)
	r, err := wait(ctx, ch, 60*time.Second, "evaluating script")
	if err != nil {
		return nil, err
	}
	if !json.Valid(r.data) {
		return nil, fmt.Errorf("evaluate returned invalid JSON: %.80q", r.data)
	}
	return json.RawMessage(r.data), nil
}

func (pg *page) Capture(ctx context.Context, clip renderer.Clip, scale float64) ([]byte, error) {
	if scale <= 0 {
		scale = 1
	}
	// Some engines only snapshot what is inside the view: grow it to cover the clip for the capture.
	needW := int(math.Ceil(clip.X + clip.Width))
	needH := int(math.Ceil(clip.Y + clip.Height))
	if captureNeedsViewport && (needW > pg.w || needH > pg.h) {
		w0, h0 := pg.w, pg.h
		if err := pg.SetViewport(ctx, max(w0, needW), max(h0, needH)); err != nil {
			return nil, err
		}
		defer func() { _ = pg.SetViewport(context.WithoutCancel(ctx), w0, h0) }()
	}
	id, ch := newCall()
	C.weft_page_capture(pg.p, C.uintptr_t(id), C.double(clip.X), C.double(clip.Y), C.double(clip.Width), C.double(clip.Height), C.double(scale))
	r, err := wait(ctx, ch, 30*time.Second, "capturing the page")
	if err != nil {
		return nil, err
	}
	return r.data, nil
}

func (pg *page) Close() {
	if pg.p != nil {
		C.weft_page_close(pg.p)
		pg.p = nil
	}
}

// RunLoop runs the UI event loop on the calling goroutine, which must be the main one locked to the main
// thread (runtime.LockOSThread in an init function), while fn runs on another goroutine. It returns fn's
// result once fn returns. For programs with no UI loop of their own, such as tests; the desktop app has
// Wails's.
func RunLoop(fn func() int) int {
	if C.weft_loop_init() == 0 {
		return fn()
	}
	code := make(chan int, 1)
	go func() {
		code <- fn()
		C.weft_loop_quit()
	}()
	if beforeLoop != nil {
		beforeLoop()
	}
	C.weft_loop_run()
	return <-code
}
