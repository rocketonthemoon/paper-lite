package fonts

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/andybalholm/brotli"
	"github.com/rocketonthemoon/weft/internal/model"
)

func strPtr(s string) *string { return &s }

func buildMinimalSFNT(family, sub string, weight uint16) []byte {
	encodeU16 := func(s string) []byte {
		u := utf16.Encode([]rune(s))
		b := make([]byte, len(u)*2)
		for i, v := range u {
			binary.BigEndian.PutUint16(b[i*2:i*2+2], v)
		}
		return b
	}
	famBytes := encodeU16(family)
	subBytes := encodeU16(sub)

	// name table: 2 records (id 1 family, id 2 sub)
	strStorage := append(append([]byte{}, famBytes...), subBytes...)
	nameTbl := make([]byte, 6+2*12+len(strStorage))
	binary.BigEndian.PutUint16(nameTbl[2:4], 2)
	binary.BigEndian.PutUint16(nameTbl[4:6], 6+2*12)
	// rec 0: platform 3, enc 1, lang 0x0409, id 1
	r0 := 6
	binary.BigEndian.PutUint16(nameTbl[r0:r0+2], 3)
	binary.BigEndian.PutUint16(nameTbl[r0+2:r0+4], 1)
	binary.BigEndian.PutUint16(nameTbl[r0+4:r0+6], 0x0409)
	binary.BigEndian.PutUint16(nameTbl[r0+6:r0+8], 1)
	binary.BigEndian.PutUint16(nameTbl[r0+8:r0+10], uint16(len(famBytes)))
	binary.BigEndian.PutUint16(nameTbl[r0+10:r0+12], 0)
	// rec 1: id 2
	r1 := 18
	binary.BigEndian.PutUint16(nameTbl[r1:r1+2], 3)
	binary.BigEndian.PutUint16(nameTbl[r1+2:r1+4], 1)
	binary.BigEndian.PutUint16(nameTbl[r1+4:r1+6], 0x0409)
	binary.BigEndian.PutUint16(nameTbl[r1+6:r1+8], 2)
	binary.BigEndian.PutUint16(nameTbl[r1+8:r1+10], uint16(len(subBytes)))
	binary.BigEndian.PutUint16(nameTbl[r1+10:r1+12], uint16(len(famBytes)))
	copy(nameTbl[6+2*12:], strStorage)

	os2Tbl := make([]byte, 64)
	binary.BigEndian.PutUint16(os2Tbl[4:6], weight)
	if strings.Contains(strings.ToLower(sub), "italic") {
		binary.BigEndian.PutUint16(os2Tbl[62:64], 0x0001)
	}

	// Build SFNT with OS/2 and name tables
	hdrLen := 12 + 2*16
	os2Off := hdrLen
	nameOff := os2Off + len(os2Tbl)
	out := make([]byte, nameOff+len(nameTbl))
	binary.BigEndian.PutUint32(out[0:4], 0x00010000)
	binary.BigEndian.PutUint16(out[4:6], 2)
	// dir 0: OS/2
	copy(out[12:16], "OS/2")
	binary.BigEndian.PutUint32(out[20:24], uint32(os2Off))
	binary.BigEndian.PutUint32(out[24:28], uint32(len(os2Tbl)))
	// dir 1: name
	copy(out[28:32], "name")
	binary.BigEndian.PutUint32(out[36:40], uint32(nameOff))
	binary.BigEndian.PutUint32(out[40:44], uint32(len(nameTbl)))
	copy(out[os2Off:], os2Tbl)
	copy(out[nameOff:], nameTbl)
	return out
}

func buildMinimalWOFF(sfnt []byte) []byte {
	// Parse tables back out of minimal sfnt (OS/2 + name) and compress with zlib
	tbls, _ := sfntTables(sfnt)
	compress := func(b []byte) []byte {
		var buf bytes.Buffer
		zw := zlib.NewWriter(&buf)
		_, _ = zw.Write(b)
		_ = zw.Close()
		if buf.Len() < len(b) {
			return buf.Bytes()
		}
		return b
	}
	os2, name := tbls["OS/2"], tbls["name"]
	os2C, nameC := compress(os2), compress(name)

	hdrLen := 44 + 2*20
	os2Off := hdrLen
	nameOff := os2Off + len(os2C)
	out := make([]byte, nameOff+len(nameC))
	copy(out[0:4], "wOFF")
	binary.BigEndian.PutUint16(out[12:14], 2)
	d0 := 44
	copy(out[d0:d0+4], "OS/2")
	binary.BigEndian.PutUint32(out[d0+4:d0+8], uint32(os2Off))
	binary.BigEndian.PutUint32(out[d0+8:d0+12], uint32(len(os2C)))
	binary.BigEndian.PutUint32(out[d0+12:d0+16], uint32(len(os2)))
	d1 := 64
	copy(out[d1:d1+4], "name")
	binary.BigEndian.PutUint32(out[d1+4:d1+8], uint32(nameOff))
	binary.BigEndian.PutUint32(out[d1+8:d1+12], uint32(len(nameC)))
	binary.BigEndian.PutUint32(out[d1+12:d1+16], uint32(len(name)))
	copy(out[os2Off:], os2C)
	copy(out[nameOff:], nameC)
	return out
}

func buildMinimalWOFF2(sfnt []byte) []byte {
	tbls, _ := sfntTables(sfnt)
	os2, name := tbls["OS/2"], tbls["name"]
	raw := append(append([]byte{}, os2...), name...)
	var compBuf bytes.Buffer
	bw := brotli.NewWriter(&compBuf)
	_, _ = bw.Write(raw)
	_ = bw.Close()
	comp := compBuf.Bytes()

	encodeBase128 := func(v int) []byte {
		if v == 0 {
			return []byte{0}
		}
		var tmp []byte
		for v > 0 {
			tmp = append(tmp, byte(v&0x7f))
			v >>= 7
		}
		slices.Reverse(tmp)
		for i := 0; i < len(tmp)-1; i++ {
			tmp[i] |= 0x80
		}
		return tmp
	}

	// name = idx 5, OS/2 = idx 6 (in WOFF2_TAGS, with version=0 non-transformed)
	var dir []byte
	dir = append(dir, 6) // OS/2 index 6, flags version 0 -> not transformed
	dir = append(dir, encodeBase128(len(os2))...)
	dir = append(dir, 5) // name index 5
	dir = append(dir, encodeBase128(len(name))...)

	hdr := make([]byte, 48)
	copy(hdr[0:4], "wOF2")
	binary.BigEndian.PutUint32(hdr[4:8], 0x00010000)
	binary.BigEndian.PutUint16(hdr[12:14], 2)
	binary.BigEndian.PutUint32(hdr[20:24], uint32(len(comp)))

	out := append(hdr, dir...)
	out = append(out, comp...)
	return out
}

func TestParseFontFileNameFamiliesInAndReadMeta(t *testing.T) {
	p1 := ParseFontFileName("Inter-SemiBoldItalic.woff2")
	if p1.Family != "Inter" || p1.Weight != 600 || p1.Style != "italic" {
		t.Fatalf("unexpected ParseFontFileName 1: %+v", p1)
	}
	p2 := ParseFontFileName("GeistMono_VariableFont[wght].ttf")
	if p2.Family != "Geist Mono" || p2.Weight != 400 || p2.Style != "normal" {
		t.Fatalf("unexpected ParseFontFileName 2: %+v", p2)
	}
	fams := FamiliesIn("'Geist', system-ui, sans-serif")
	if !slices.Equal(fams, []string{"Geist", "system-ui", "sans-serif"}) {
		t.Fatalf("unexpected FamiliesIn: %v", fams)
	}

	sfnt := buildMinimalSFNT("Brand Sans", "Bold Italic", 700)
	for _, tc := range []struct {
		format string
		data   []byte
	}{
		{"ttf", sfnt},
		{"woff", buildMinimalWOFF(sfnt)},
		{"woff2", buildMinimalWOFF2(sfnt)},
	} {
		meta := ReadFontMeta(tc.data, tc.format)
		if meta == nil || meta.Family != "Brand Sans" || meta.Weight == nil || *meta.Weight != 700 || meta.Style != "italic" {
			t.Fatalf("%s meta mismatch: %+v", tc.format, meta)
		}
	}
}

func TestFontLibraryGoogleUploadRaceAndRenameRetry(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	lib := NewLibrary(tmp)
	lib.SetHTTPDo(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: 200,
			Body:       io.NopCloser(strings.NewReader("@font-face {}")),
		}, nil
	})
	if err := lib.Load(); err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if !slices.Contains(lib.Families(), "Geist") || !slices.Contains(lib.Families(), "Geist Mono") {
		t.Fatalf("expected built-in Geist families, got %v", lib.Families())
	}

	if _, err := lib.Remove("builtin-geist"); err == nil || !strings.Contains(err.Error(), "Built-in fonts") {
		t.Fatalf("expected built-in remove error, got %v", err)
	}

	g, err := lib.AddGoogle(ctx, AddGoogleOptions{Family: "Space Grotesk", Axes: "wght@400;700"})
	if err != nil || g.Source != "google" || g.Warning != "" {
		t.Fatalf("AddGoogle Space Grotesk failed: %+v, err=%v", g, err)
	}
	if _, err := lib.AddGoogle(ctx, AddGoogleOptions{Family: "Space Grotesk"}); err == nil || !strings.Contains(err.Error(), "already in the library") {
		t.Fatalf("expected 409 duplicate error, got %v", err)
	}
	if _, err := lib.AddGoogle(ctx, AddGoogleOptions{Family: "Bad;Font"}); err == nil || !strings.Contains(err.Error(), "Invalid Google Fonts") {
		t.Fatalf("expected 400 invalid family error, got %v", err)
	}

	// Minimal valid WOFF2 header signature fallback to filename
	woff2 := append([]byte("wOF2"), make([]byte, 64)...)
	up, err := lib.AddUpload(AddUploadOptions{FileName: "CustomSans-Bold.woff2", Data: woff2})
	if err != nil {
		t.Fatalf("AddUpload failed: %v", err)
	}
	if up.Format != "woff2" || up.Weight == nil || *up.Weight != 700 || up.Family != "Custom Sans" || lib.FileFor(up.File) == nil {
		t.Fatalf("unexpected upload entry: %+v", up)
	}

	css := lib.CSS(CSSOptions{Families: []string{"Space Grotesk", "Custom Sans"}, BaseURL: "http://localhost:3000"})
	if !strings.Contains(css, "fonts.googleapis.com/css2?family=Space+Grotesk:wght@400;700") ||
		!strings.Contains(css, "@font-face") || !strings.Contains(css, "Custom Sans") {
		t.Fatalf("unexpected css:\n%s", css)
	}

	if _, err := lib.AddUpload(AddUploadOptions{FileName: "bad.woff2", Data: []byte("NOTAFONT")}); err == nil || !strings.Contains(err.Error(), "Not a font file") {
		t.Fatalf("expected invalid font error, got %v", err)
	}

	if _, err := lib.Remove(up.ID); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	if lib.FileFor(up.File) != nil {
		t.Fatalf("expected file ref removed")
	}

	// Google 400/404/offline/503 verification tests
	if _, err := lib.AddGoogle(ctx, AddGoogleOptions{
		Family: "Definitely Not A Font 123",
		HTTPDo: func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader("missing"))}, nil
		},
	}); model.AsHttpError(err).Status != 400 || !strings.Contains(err.Error(), "was not found") {
		t.Fatalf("expected 400 not found error, got %v", err)
	}

	offline, err := lib.AddGoogle(ctx, AddGoogleOptions{
		Family: "Offline Sans",
		HTTPDo: func(req *http.Request) (*http.Response, error) {
			return nil, errors.New("network down")
		},
	})
	if err != nil || !strings.Contains(offline.Warning, "Could not reach Google Fonts") {
		t.Fatalf("expected offline warning, got %+v, err=%v", offline, err)
	}

	flaky, err := lib.AddGoogle(ctx, AddGoogleOptions{
		Family: "Flaky Sans",
		HTTPDo: func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("unavailable"))}, nil
		},
	})
	if err != nil || !strings.Contains(flaky.Warning, "HTTP 503") {
		t.Fatalf("expected 503 warning, got %+v, err=%v", flaky, err)
	}

	// Concurrent addGoogle + remove stress test
	families := []string{"Inter", "Manrope", "Sora", "Outfit", "Lexend", "Urbanist", "Figtree", "Onest"}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var addedIDs []string
	for _, fam := range families {
		wg.Add(1)
		go func(f string) {
			defer wg.Done()
			res, err := lib.AddGoogle(ctx, AddGoogleOptions{Family: f})
			if err != nil {
				t.Errorf("concurrent add %s failed: %v", f, err)
				return
			}
			mu.Lock()
			addedIDs = append(addedIDs, res.ID)
			mu.Unlock()
		}(fam)
	}
	wg.Wait()
	if len(addedIDs) != len(families) {
		t.Fatalf("expected %d concurrent adds, got %d", len(families), len(addedIDs))
	}

	rawJSON, err := os.ReadFile(filepath.Join(tmp, "fonts.json"))
	if err != nil {
		t.Fatalf("read fonts.json failed: %v", err)
	}
	var diskFonts []map[string]any
	if err := json.Unmarshal(rawJSON, &diskFonts); err != nil {
		t.Fatalf("unmarshal fonts.json failed: %v", err)
	}
	for _, entry := range diskFonts {
		if _, hasWarn := entry["warning"]; hasWarn {
			t.Fatalf("warning should never persist to fonts.json: %+v", entry)
		}
	}

	// RenameWithRetry fast failure on missing file
	a := filepath.Join(tmp, "a.json")
	b := filepath.Join(tmp, "b.json")
	_ = os.WriteFile(a, []byte("{}"), 0o644)
	if err := RenameWithRetry(a, b, 8); err != nil {
		t.Fatalf("RenameWithRetry failed: %v", err)
	}
	t0 := time.Now()
	if err := RenameWithRetry(filepath.Join(tmp, "missing.json"), b, 8); err == nil {
		t.Fatalf("expected ENOENT failure")
	}
	if time.Since(t0) > 100*time.Millisecond {
		t.Fatalf("expected fast failure on missing file, took %v", time.Since(t0))
	}
}
