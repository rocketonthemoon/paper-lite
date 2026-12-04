package httpapi

import (
	"mime"
	"net/http"
	"strings"
)

// sandboxCSP is sent with every uploaded file. It has no effect when the file is used by <img>, <video>,
// @font-face or a download, but if someone opens the file URL directly (an SVG with <script>, say) the
// document gets a unique opaque origin with scripts disabled, so it can't reach the API on this origin.
const sandboxCSP = "sandbox; default-src 'none'; img-src 'self' data:; style-src 'unsafe-inline'; font-src 'self' data:; media-src 'self'"

// inlineTypes are inert media the canvas, previews and exports embed directly. Anything else an upload
// claims to be (text/html, application/xhtml+xml, text/javascript, …) is served as a download.
var inlineTypes = map[string]bool{
	"image/png":       true,
	"image/jpeg":      true,
	"image/gif":       true,
	"image/webp":      true,
	"image/avif":      true,
	"image/svg+xml":   true,
	"application/pdf": true,
	"video/mp4":       true,
	"video/webm":      true,
	"font/woff2":      true,
	"font/woff":       true,
	"font/ttf":        true,
	"font/otf":        true,
}

// setUntrustedFileHeaders sets Content-Type, nosniff, CSP and (for non-media types) Content-Disposition for a
// user-supplied file before http.ServeFile writes it.
func setUntrustedFileHeaders(w http.ResponseWriter, contentType, downloadName string) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	mt, _, err := mime.ParseMediaType(contentType)
	mt = strings.ToLower(mt)
	if err != nil || !inlineTypes[mt] {
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Security-Policy", sandboxCSP)
		disp := "attachment"
		if name := strings.TrimSpace(downloadName); name != "" {
			if v := mime.FormatMediaType("attachment", map[string]string{"filename": name}); v != "" {
				disp = v
			}
		}
		h.Set("Content-Disposition", disp)
		return
	}
	h.Set("Content-Type", mt)
	// Chrome's PDF viewer refuses to render inside a sandboxed document; PDFs run in the viewer's own sandbox.
	if mt != "application/pdf" {
		h.Set("Content-Security-Policy", sandboxCSP)
	}
}
