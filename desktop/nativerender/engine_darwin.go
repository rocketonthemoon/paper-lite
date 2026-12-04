//go:build darwin && cgo

package nativerender

// #cgo CFLAGS: -x objective-c -fobjc-arc
// #cgo LDFLAGS: -framework Cocoa -framework WebKit
import "C"

const (
	engine = "WebKit"
	// WKWebView snapshots only what is inside the view: Capture grows it to cover the clip first.
	captureNeedsViewport = true
)

// The engine ships with the OS (and with the Wails app that links it).
func engineInstalled() bool { return true }
