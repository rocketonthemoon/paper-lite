package assets

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/rocketonthemoon/weft/internal/model"
)

func boolPtr(b bool) *bool { return &b }

func TestIsPrivateIP(t *testing.T) {
	for _, priv := range []string{
		"127.0.0.1", "10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1",
		"169.254.169.254", "100.64.0.1", "0.0.0.0", "224.0.0.1",
		"::", "::1", "fc00::1", "fd12:3456::1", "fe80::1%eth0", "ff02::1",
		"::ffff:127.0.0.1", "::ffff:7f00:1", "::ffff:10.0.0.5",
		// IPv4 embedded in IPv6: NAT64, IPv4-compatible, 6to4, Teredo (client address inverted).
		"64:ff9b::a9fe:a9fe", "64:ff9b::127.0.0.1", "::169.254.169.254", "::a00:1", "2002:a9fe:a9fe::1", "2002:7f00:1::",
		"2001:0:4136:e378:8000:63bf:3fff:fdd2" /* client 192.0.2.45 */, "2001:0:a9fe:a9fe::1", "64:ff9b:1::1",
		// Reserved / documentation ranges.
		"192.0.0.1", "192.0.2.1", "198.51.100.7", "203.0.113.9", "198.18.0.1", "240.0.0.1", "255.255.255.255", "2001:db8::1",
	} {
		if !IsPrivateIP(priv) {
			t.Fatalf("expected %s to be private", priv)
		}
	}
	for _, pub := range []string{"8.8.8.8", "93.184.216.34", "172.32.0.1", "2606:4700:4700::1111",
		"64:ff9b::808:808", "2002:808:808::1", "2001:0:4136:e378:8000:63bf:f7f7:f7f7" /* client 8.8.8.8 */, "100.128.0.1", "198.20.0.1"} {
		if IsPrivateIP(pub) {
			t.Fatalf("expected %s to be public", pub)
		}
	}
}

func TestAddFromURLSSRFMimeSniffAndCap(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	lib := NewLibrary(tmp)
	if err := lib.Load(); err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	// 1. SSRF checks reject non-HTTP schemes, local hosts, and private IPs before network call
	for _, bad := range []string{
		"file:///etc/passwd",
		"ftp://93.184.216.34/a.png",
		"http://localhost:3000/a.png",
		"http://api.internal/secret.png",
		"http://127.0.0.1/a.png",
		"http://169.254.169.254/latest/meta-data",
		"http://[::1]/a.png",
		"http://10.0.0.5/a.png",
	} {
		_, err := lib.AddFromURL(ctx, bad, AddFromURLOptions{
			AllowPrivate: boolPtr(false),
			HTTPDo: func(req *http.Request) (*http.Response, error) {
				t.Fatalf("unexpected network call for %s", bad)
				return nil, nil
			},
		})
		if model.AsHttpError(err).Status != 400 {
			t.Fatalf("expected 400 HttpError for %s, got %v", bad, err)
		}
	}

	// 2. Public-to-private redirect refused on the redirect hop
	_, err := lib.AddFromURL(ctx, "https://93.184.216.34/start.png", AddFromURLOptions{
		AllowPrivate: boolPtr(false),
		HTTPDo: func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 302,
				Header:     http.Header{"Location": []string{"http://127.0.0.1/internal"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		},
	})
	if err == nil || !strings.Contains(err.Error(), "Refusing to fetch private or local asset URL host") {
		t.Fatalf("expected redirect SSRF rejection, got %v", err)
	}

	// 3. Extensionless URL infers extension from Content-Type
	jpegBytes := []byte{0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10}
	fromMime, err := lib.AddFromURL(ctx, "https://93.184.216.34/photo?w=1200", AddFromURLOptions{
		AllowPrivate: boolPtr(false),
		HTTPDo: func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"image/jpeg; charset=binary"}},
				Body:       io.NopCloser(bytes.NewReader(jpegBytes)),
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("fromMime failed: %v", err)
	}
	if fromMime.Format != "jpg" || fromMime.Name != "photo.jpg" || !strings.HasSuffix(fromMime.File, ".jpg") {
		t.Fatalf("unexpected fromMime: %+v", fromMime)
	}
	if disk, err := os.ReadFile(lib.PathFor(fromMime.File)); err != nil || !bytes.Equal(disk, jpegBytes) {
		t.Fatalf("disk bytes mismatch: %v", err)
	}

	// 4. Content-Disposition filename wins over URL path
	pngBytes := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00}
	fromDisp, err := lib.AddFromURL(ctx, "https://93.184.216.34/download?id=9", AddFromURLOptions{
		AllowPrivate: boolPtr(false),
		HTTPDo: func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Header: http.Header{
					"Content-Type":        []string{"application/octet-stream"},
					"Content-Disposition": []string{`attachment; filename="banner.png"`},
				},
				Body: io.NopCloser(bytes.NewReader(pngBytes)),
			}, nil
		},
	})
	if err != nil || fromDisp.Name != "banner.png" || fromDisp.Format != "png" {
		t.Fatalf("fromDisp unexpected: %+v, err=%v", fromDisp, err)
	}

	// 5. Generic octet-stream falls back to magic-byte sniffing (SVG)
	svgBytes := []byte(`<svg viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></svg>`)
	fromSniff, err := lib.AddFromURL(ctx, "https://93.184.216.34/raw", AddFromURLOptions{
		AllowPrivate: boolPtr(false),
		Kind:         "reference",
		HTTPDo: func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/octet-stream"}},
				Body:       io.NopCloser(bytes.NewReader(svgBytes)),
			}, nil
		},
	})
	if err != nil || fromSniff.Name != "raw.svg" || fromSniff.Format != "svg" || fromSniff.Kind != "reference" {
		t.Fatalf("fromSniff unexpected: %+v, err=%v", fromSniff, err)
	}

	// 6. Upstream HTTP 404 surfaces cleanly
	if _, err := lib.AddFromURL(ctx, "https://93.184.216.34/missing.png", AddFromURLOptions{
		AllowPrivate: boolPtr(false),
		HTTPDo: func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("Not Found"))}, nil
		},
	}); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("expected HTTP 404 error, got %v", err)
	}

	// 7. Oversized Content-Length -> 413
	if _, err := lib.AddFromURL(ctx, "https://93.184.216.34/huge.png", AddFromURLOptions{
		AllowPrivate: boolPtr(false),
		HTTPDo: func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Length": []string{fmt.Sprintf("%d", 26*1024*1024)}},
				Body:       io.NopCloser(bytes.NewReader(make([]byte, 16))),
			}, nil
		},
	}); model.AsHttpError(err).Status != 413 {
		t.Fatalf("expected 413 error, got %v", err)
	}
}

func TestParseMultipartAssetAndInferMeta(t *testing.T) {
	boundary := "----WeftBoundary123"
	bin := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0xff, 0x00, 0xfe}
	var body bytes.Buffer
	body.WriteString(fmt.Sprintf("--%s\r\nContent-Disposition: form-data; name=\"kind\"\r\n\r\nreference\r\n", boundary))
	body.WriteString(fmt.Sprintf("--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"robot.png\"\r\nContent-Type: image/png\r\n\r\n", boundary))
	body.Write(bin)
	body.WriteString(fmt.Sprintf("\r\n--%s--\r\n", boundary))

	parsed, err := ParseMultipartAsset(body.Bytes(), "multipart/form-data; boundary="+boundary)
	if err != nil {
		t.Fatalf("ParseMultipartAsset failed: %v", err)
	}
	if parsed.FileName != "robot.png" || parsed.Mime != "image/png" || parsed.Kind != "reference" || !bytes.Equal(parsed.Data, bin) {
		t.Fatalf("unexpected multipart result: %+v", parsed)
	}

	name, mimeType := InferUploadMeta(bin, "generated", "application/octet-stream")
	if name != "generated.png" || mimeType != "image/png" {
		t.Fatalf("unexpected InferUploadMeta: %q, %q", name, mimeType)
	}
}
