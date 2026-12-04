//go:build linux && cgo

package nativerender

const (
	engine = "WebKitGTK"
	// WebKitGTK snapshots the whole document, so a clip past the viewport needs no resize.
	captureNeedsViewport = false
)
