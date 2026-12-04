//go:build linux && cgo

package nativerender

const (
	engine = "WebKitGTK"
	// WebKitGTK snapshots the whole document, so a clip past the viewport needs no resize.
	captureNeedsViewport = false
)

// The engine ships with the OS (and with the Wails app that links it).
func engineInstalled() bool { return true }
