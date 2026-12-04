//go:build !windows && (!cgo || (!darwin && !linux))

package nativerender

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/rocketonthemoon/weft/internal/renderer"
)

const engine = ""

func engineInstalled() bool { return false }

var errUnsupported = errors.New("no built-in web engine renderer on this platform")

type page struct{}

// NewPage is unavailable on this platform.
func NewPage(context.Context) (renderer.Page, error) { return nil, errUnsupported }

func (*page) SetViewport(context.Context, int, int) error { return errUnsupported }
func (*page) Navigate(context.Context, string) error     { return errUnsupported }
func (*page) Eval(context.Context, string) (json.RawMessage, error) {
	return nil, errUnsupported
}
func (*page) Capture(context.Context, renderer.Clip, float64) ([]byte, error) {
	return nil, errUnsupported
}
func (*page) Close() {}

// RunLoop runs fn: there is no UI loop to run on this platform.
func RunLoop(fn func() int) int { return fn() }
