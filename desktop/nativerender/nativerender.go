// Package nativerender renders weft pages in the desktop app's built-in web engine instead of headless Chrome:
// WebKit (WKWebView) on macOS, WebKitGTK on Linux and WebView2 on Windows. NewPage plugs into renderer.Opts.NewPage, so screenshots,
// audits and computed styles work with no Chrome installed, in the same engine that draws the user's canvas.
package nativerender

import "github.com/rocketonthemoon/weft/internal/renderer"

// Engine names the web engine NewPage renders with, or "" when this platform has none here.
func Engine() string { return engine }

// Available reports whether NewPage can work here: the platform has an engine and it is installed.
func Available() bool { return engine != "" && engineInstalled() }

var _ renderer.Page = (*page)(nil)

// beforeLoop, when set (by tests), runs in RunLoop after fn has started and before the UI loop does, so tests can
// make sure pages created before the loop runs still work. Unused where there is no UI loop.
var beforeLoop func()
