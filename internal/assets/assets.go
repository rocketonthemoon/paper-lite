// Package assets manages the project's binary asset library (images, fonts, PDFs, video),
// multipart upload parsing, magic-byte sniffing, and SSRF-safe remote URL fetching.
package assets

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/rocketonthemoon/weft/internal/fonts"
	"github.com/rocketonthemoon/weft/internal/localpath"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

const (
	MaxAssetBytes     = 25 * 1024 * 1024
	MaxMCPBase64Bytes = 4096
	FetchTimeout      = 15 * time.Second
	MaxRedirects      = 5
)

var (
	imageExt = map[string]string{
		"png":  "image/png",
		"jpg":  "image/jpeg",
		"jpeg": "image/jpeg",
		"gif":  "image/gif",
		"webp": "image/webp",
		"svg":  "image/svg+xml",
	}
	mimeToExt = map[string]string{
		"image/png":       "png",
		"image/jpeg":      "jpg",
		"image/jpg":       "jpg",
		"image/gif":       "gif",
		"image/webp":      "webp",
		"image/svg+xml":   "svg",
		"image/avif":      "avif",
		"application/pdf": "pdf",
		"video/mp4":       "mp4",
		"video/webm":      "webm",
	}

	reSVGStart     = regexp.MustCompile(`(?i)^(?:<\?xml\b[^>]*\?>\s*|<!--[\s\S]*?-->\s*)*<svg[\s>]`)
	reSanitizeBase = regexp.MustCompile(`[^\w.\-]`)
	reBoundary     = regexp.MustCompile(`(?i)(?:^|;\s*)boundary=(?:"([^"]+)"|([^;\s]+))`)
	reStarFilename = regexp.MustCompile(`(?i)filename\*\s*=\s*(?:UTF-8''|utf-8'')?([^;\s]+)`)
	reQuotedFile   = regexp.MustCompile(`(?i)filename\s*=\s*"([^"]+)"`)
	reBareFile     = regexp.MustCompile(`(?i)filename\s*=\s*([^;\s]+)`)
)

// Address ranges a server-side fetch must never reach: loopback, private, shared (CGNAT), link-local (cloud
// metadata), documentation/benchmarking, multicast and reserved.
var (
	privateV4 = mustPrefixes(
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
	)
	privateV6 = mustPrefixes(
		"::/128", "::1/128", "64:ff9b:1::/48", "100::/64", "2001:db8::/32", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8",
	)
	nat64Prefix  = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour    = netip.MustParsePrefix("2002::/16")
	teredoPrefix = netip.MustParsePrefix("2001::/32")
	v4Compatible = netip.MustParsePrefix("::/96")
)

func mustPrefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(list))
	for i, p := range list {
		out[i] = netip.MustParsePrefix(p)
	}
	return out
}

func inAny(addr netip.Addr, list []netip.Prefix) bool {
	for _, p := range list {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func v4At(b [16]byte, off int, xor byte) netip.Addr {
	return netip.AddrFrom4([4]byte{b[off] ^ xor, b[off+1] ^ xor, b[off+2] ^ xor, b[off+3] ^ xor})
}

// IsPrivateIP reports whether rawIP is loopback, private, link-local, unique-local, multicast, documentation or
// reserved, including an IPv4 address of that kind embedded in an IPv6 one (mapped, IPv4-compatible, NAT64,
// 6to4 or Teredo), which a dual-stack host or a translator would route to the IPv4 address.
func IsPrivateIP(rawIP string) bool {
	ip := strings.TrimSpace(rawIP)
	ip = strings.TrimPrefix(ip, "[")
	ip = strings.TrimSuffix(ip, "]")
	if idx := strings.IndexByte(ip, '%'); idx >= 0 {
		ip = ip[:idx]
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return inAny(addr, privateV4)
	}
	if inAny(addr, privateV6) {
		return true
	}
	b := addr.As16()
	switch {
	case nat64Prefix.Contains(addr), v4Compatible.Contains(addr):
		return inAny(v4At(b, 12, 0), privateV4)
	case sixToFour.Contains(addr):
		return inAny(v4At(b, 2, 0), privateV4)
	case teredoPrefix.Contains(addr):
		// Teredo: the server's IPv4 address, then the client's, stored inverted.
		return inAny(v4At(b, 4, 0), privateV4) || inAny(v4At(b, 12, 0xff), privateV4)
	}
	return false
}

func assertSafeRemoteURL(ctx context.Context, rawURL string, allowPrivate bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, model.NewHttpError(400, "Invalid asset URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, model.NewHttpError(400, "Asset URL must use http:// or https://")
	}
	if allowPrivate {
		return u, nil
	}

	host := strings.ToLower(u.Hostname())
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return nil, model.NewHttpError(400, fmt.Sprintf(`Refusing to fetch private or local asset URL host "%s"`, host))
	}
	if _, err := netip.ParseAddr(host); err == nil {
		if IsPrivateIP(host) {
			return nil, model.NewHttpError(400, fmt.Sprintf(`Refusing to fetch private or local asset URL host "%s"`, host))
		}
		return u, nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err == nil {
		for _, a := range addrs {
			if IsPrivateIP(a.IP.String()) {
				return nil, model.NewHttpError(400, fmt.Sprintf(`Refusing to fetch asset URL whose host "%s" resolves to a private address`, host))
			}
		}
	}
	return u, nil
}

func newSSRFProtectedClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{
		Timeout:   FetchTimeout,
		KeepAlive: 30 * time.Second,
	}
	if !allowPrivate {
		dialer.Control = func(network, address string, c syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				host = address
			}
			if IsPrivateIP(host) {
				return model.NewHttpError(400, fmt.Sprintf(`Refusing to connect to private or local address "%s"`, host))
			}
			return nil
		}
	}
	tr := &http.Transport{
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: FetchTimeout,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   FetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// SniffFormat inspects leading magic bytes to detect image/pdf/mp4/svg asset types.
func SniffFormat(buf []byte) (ext, mimeType string, ok bool) {
	if len(buf) >= 8 && bytes.Equal(buf[:8], []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a}) {
		return "png", "image/png", true
	}
	if len(buf) >= 3 && buf[0] == 0xff && buf[1] == 0xd8 && buf[2] == 0xff {
		return "jpg", "image/jpeg", true
	}
	if len(buf) >= 6 && (string(buf[:6]) == "GIF87a" || string(buf[:6]) == "GIF89a") {
		return "gif", "image/gif", true
	}
	if len(buf) >= 12 && string(buf[:4]) == "RIFF" && string(buf[8:12]) == "WEBP" {
		return "webp", "image/webp", true
	}
	if len(buf) >= 5 && string(buf[:5]) == "%PDF-" {
		return "pdf", "application/pdf", true
	}
	if len(buf) >= 12 && string(buf[4:8]) == "ftyp" {
		brand := string(buf[8:12])
		if brand == "avif" || brand == "avis" {
			return "avif", "image/avif", true
		}
		if brand == "mp41" || brand == "mp42" || brand == "isom" || brand == "M4V " {
			return "mp4", "video/mp4", true
		}
	}
	n := 512
	if len(buf) < n {
		n = len(buf)
	}
	head := strings.TrimPrefix(string(buf[:n]), "\uFEFF")
	head = strings.TrimLeft(head, " \t\r\n")
	if reSVGStart.MatchString(head) {
		return "svg", "image/svg+xml", true
	}
	return "", "", false
}

// InferUploadMeta infers a clean filename (appending extension if missing) and MIME type.
func InferUploadMeta(buf []byte, fileName, contentType string) (finalName, resolvedMime string) {
	headerMime := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
	genericMime := headerMime == "" || headerMime == "application/octet-stream" || headerMime == "binary/octet-stream"
	sniffExt, sniffMime, sniffed := SniffFormat(buf)
	extFromMime := ""
	if !genericMime {
		extFromMime = mimeToExt[headerMime]
	}
	inferredExt := extFromMime
	if inferredExt == "" && sniffed {
		inferredExt = sniffExt
	}
	if !genericMime {
		resolvedMime = headerMime
	} else if sniffed {
		resolvedMime = sniffMime
	}

	raw := fileName
	if raw == "" {
		raw = "asset"
	}
	cleanBase := reSanitizeBase.ReplaceAllString(filepath.Base(raw), "_")
	if len(cleanBase) > 180 {
		cleanBase = cleanBase[:180]
	}
	if cleanBase == "" {
		cleanBase = "asset"
	}
	hasExt := filepath.Ext(cleanBase) != ""
	if hasExt || inferredExt == "" {
		return cleanBase, resolvedMime
	}
	return cleanBase + "." + inferredExt, resolvedMime
}

// ParsedMultipart holds the extracted file part and metadata fields from multipart/form-data.
type ParsedMultipart struct {
	FileName string
	Mime     string
	Kind     string
	Data     []byte
}

func filenameFromDisposition(header string) string {
	if header == "" {
		return ""
	}
	if m := reStarFilename.FindStringSubmatch(header); len(m) > 1 {
		trimmed := strings.Trim(m[1], `"'`)
		if unesc, err := url.PathUnescape(trimmed); err == nil {
			return unesc
		}
	}
	if m := reQuotedFile.FindStringSubmatch(header); len(m) > 1 {
		return m[1]
	}
	if m := reBareFile.FindStringSubmatch(header); len(m) > 1 {
		return strings.Trim(m[1], `"'`)
	}
	return ""
}

func filenameFromURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	seg := path.Base(u.Path)
	if seg == "" || seg == "/" || seg == "." {
		return ""
	}
	if dec, err := url.PathUnescape(seg); err == nil {
		return dec
	}
	return seg
}

// ParseMultipartAsset parses a buffered multipart/form-data request body for an asset upload.
func ParseMultipartAsset(body []byte, contentType string) (ParsedMultipart, error) {
	boundary := ""
	if _, params, err := mime.ParseMediaType(contentType); err == nil {
		boundary = params["boundary"]
	}
	if boundary == "" {
		if m := reBoundary.FindStringSubmatch(contentType); m != nil {
			if m[1] != "" {
				boundary = m[1]
			} else {
				boundary = m[2]
			}
		}
	}
	if boundary == "" {
		return ParsedMultipart{}, model.NewHttpError(400, "Missing multipart boundary in Content-Type")
	}
	if !bytes.Contains(body, []byte("--"+boundary)) {
		return ParsedMultipart{}, model.NewHttpError(400, "Malformed multipart body: boundary not found")
	}

	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	var (
		hasFilePart   bool
		fileData      []byte
		fileNamePart  string
		fileMimePart  string
		fieldFileName string
		fieldKind     string
	)
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if !hasFilePart {
				return ParsedMultipart{}, model.NewHttpError(400, "Malformed multipart body: "+err.Error())
			}
			break
		}
		partBytes, readErr := io.ReadAll(io.LimitReader(part, MaxAssetBytes+1))
		_ = part.Close()
		if readErr != nil {
			return ParsedMultipart{}, model.NewHttpError(400, "Failed reading multipart part")
		}
		if len(partBytes) > MaxAssetBytes {
			return ParsedMultipart{}, model.NewHttpError(413, fmt.Sprintf("Asset file is larger than %d MB", MaxAssetBytes/1024/1024))
		}

		disp := part.Header.Get("Content-Disposition")
		typeLine := part.Header.Get("Content-Type")
		fieldName := part.FormName()
		partFileName := part.FileName()
		if partFileName == "" {
			partFileName = filenameFromDisposition(disp)
		}

		if partFileName != "" || fieldName == "file" || typeLine != "" {
			if !hasFilePart || fieldName == "file" {
				hasFilePart = true
				fileData = partBytes
				fileNamePart = partFileName
				if typeLine != "" {
					fileMimePart = strings.ToLower(strings.TrimSpace(strings.SplitN(typeLine, ";", 2)[0]))
				}
			}
		} else if fieldName == "kind" {
			val := strings.TrimSpace(string(partBytes))
			if val == "reference" || val == "asset" {
				fieldKind = val
			}
		} else if fieldName == "fileName" || fieldName == "filename" {
			val := strings.TrimSpace(string(partBytes))
			if val != "" {
				fieldFileName = val
			}
		}
	}

	if !hasFilePart || len(fileData) == 0 {
		return ParsedMultipart{}, model.NewHttpError(400, `Missing non-empty file part in multipart/form-data (use field name "file", e.g. curl -F "file=@image.jpg")`)
	}
	finalName := fieldFileName
	if finalName == "" {
		finalName = fileNamePart
	}
	return ParsedMultipart{
		FileName: finalName,
		Mime:     fileMimePart,
		Kind:     fieldKind,
		Data:     fileData,
	}, nil
}

// AssetMime returns the HTTP Content-Type for a stored Asset.
func AssetMime(file types.Asset) string {
	ext := strings.ToLower(file.Format)
	if ext == "" {
		src := file.Name
		if src == "" {
			src = file.File
		}
		ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(src), "."))
	}
	if m, ok := imageExt[ext]; ok {
		return m
	}
	if file.Mime != "" {
		return file.Mime
	}
	return "application/octet-stream"
}

// AssetLibrary manages uploaded assets under dir/files and metadata at dir/assets.json.
type AssetLibrary struct {
	mu        sync.Mutex
	dir       string
	filesDir  string
	indexFile string
	assets    []types.Asset
	httpDo    func(*http.Request) (*http.Response, error)
}

// NewLibrary creates an AssetLibrary rooted at dir.
func NewLibrary(dir string) *AssetLibrary {
	return &AssetLibrary{
		dir:       dir,
		filesDir:  filepath.Join(dir, "files"),
		indexFile: filepath.Join(dir, "assets.json"),
		assets:    []types.Asset{},
	}
}

// Load ensures dir/files exists and reads assets.json.
func (l *AssetLibrary) Load() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(l.filesDir, 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(l.indexFile)
	if err != nil {
		l.assets = []types.Asset{}
		return nil
	}
	var loaded []types.Asset
	if err := json.Unmarshal(data, &loaded); err != nil {
		l.assets = []types.Asset{}
		return nil
	}
	l.assets = loaded
	return nil
}

func (l *AssetLibrary) saveLocked() error {
	b, err := json.MarshalIndent(l.assets, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", l.indexFile, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return fonts.RenameWithRetry(tmp, l.indexFile, 8)
}

// Save atomically persists assets.json.
func (l *AssetLibrary) Save() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.saveLocked()
}

// List returns stored assets, optionally filtered by kind ("asset" or "reference").
func (l *AssetLibrary) List(kind string) []types.Asset {
	l.mu.Lock()
	defer l.mu.Unlock()
	if kind == "" {
		out := make([]types.Asset, len(l.assets))
		copy(out, l.assets)
		return out
	}
	var out []types.Asset
	for _, a := range l.assets {
		k := a.Kind
		if k == "" {
			k = "asset"
		}
		if k == kind {
			out = append(out, a)
		}
	}
	if out == nil {
		return []types.Asset{}
	}
	return out
}

// Find looks up an asset by its stored file basename (<id>.<ext>).
func (l *AssetLibrary) Find(file string) *types.Asset {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range l.assets {
		if l.assets[i].File == file {
			cp := l.assets[i]
			return &cp
		}
	}
	return nil
}

// PathFor returns the on-disk file path for an asset's stored basename.
func (l *AssetLibrary) PathFor(file string) string {
	return filepath.Join(l.filesDir, file)
}

// FilesDir returns the directory containing raw asset files (<dir>/files).
func (l *AssetLibrary) FilesDir() string {
	return l.filesDir
}

// AddUploadOptions configures AssetLibrary.AddUpload.
type AddUploadOptions struct {
	FileName   string
	Data       []byte
	DataBase64 string
	Mime       string
	Kind       string
}

// AddUpload writes an asset buffer to disk and appends it to assets.json.
func (l *AssetLibrary) AddUpload(opts AddUploadOptions) (types.Asset, error) {
	buf := opts.Data
	if len(buf) == 0 && opts.DataBase64 != "" {
		dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(opts.DataBase64))
		if err != nil {
			dec, err = base64.RawStdEncoding.DecodeString(strings.TrimSpace(opts.DataBase64))
			if err != nil {
				return types.Asset{}, model.NewHttpError(400, "Invalid base64 asset data")
			}
		}
		buf = dec
	}
	if len(buf) == 0 {
		return types.Asset{}, model.NewHttpError(400, "Asset file is empty")
	}
	if len(buf) > MaxAssetBytes {
		return types.Asset{}, model.NewHttpError(413, fmt.Sprintf("Asset file is larger than %d MB", MaxAssetBytes/1024/1024))
	}
	rawName := opts.FileName
	if rawName == "" {
		rawName = "asset"
	}
	name := reSanitizeBase.ReplaceAllString(filepath.Base(rawName), "_")
	if len(name) > 200 {
		name = name[:200]
	}
	if name == "" {
		name = "asset"
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	format := ext
	cleanKind := "asset"
	if opts.Kind == "reference" {
		cleanKind = "reference"
	}
	id := model.NewID()
	storedExt := ext
	if storedExt == "" {
		storedExt = "bin"
	}
	file := fmt.Sprintf("%s.%s", id, storedExt)

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(l.filesDir, 0o755); err != nil {
		return types.Asset{}, err
	}
	if err := os.WriteFile(filepath.Join(l.filesDir, file), buf, 0o644); err != nil {
		return types.Asset{}, err
	}
	mimeOut := ""
	if opts.Mime != "" {
		if _, isImg := imageExt[ext]; !isImg {
			mimeOut = opts.Mime
		}
	}
	nBytes := int64(len(buf))
	asset := types.Asset{
		ID:         id,
		Name:       name,
		File:       file,
		Format:     format,
		Mime:       mimeOut,
		Bytes:      &nBytes,
		UploadedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Kind:       cleanKind,
	}
	l.assets = append(l.assets, asset)
	if err := l.saveLocked(); err != nil {
		return types.Asset{}, err
	}
	return asset, nil
}

// AddFromPath imports an asset from a local filesystem path.
func (l *AssetLibrary) AddFromPath(filePath string, kind string) (types.Asset, error) {
	filePath, err := localpath.Check(filePath)
	if err != nil {
		return types.Asset{}, err
	}
	info, err := os.Stat(filePath)
	if err != nil || !info.Mode().IsRegular() {
		return types.Asset{}, model.NewHttpError(404, fmt.Sprintf("Asset file not found: %s", filePath))
	}
	if info.Size() > MaxAssetBytes {
		return types.Asset{}, model.NewHttpError(413, fmt.Sprintf("Asset file is larger than %d MB", MaxAssetBytes/1024/1024))
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return types.Asset{}, err
	}
	return l.AddUpload(AddUploadOptions{
		FileName: filepath.Base(filePath),
		Data:     data,
		Kind:     kind,
	})
}

// AddFromURLOptions configures AssetLibrary.AddFromURL.
type AddFromURLOptions struct {
	FileName     string
	Mime         string
	Kind         string
	AllowPrivate *bool
	HTTPDo       func(*http.Request) (*http.Response, error)
}

func readResponseWithLimit(resp *http.Response, maxBytes int64) ([]byte, error) {
	if clStr := resp.Header.Get("Content-Length"); clStr != "" {
		if cl, err := strconv.ParseInt(strings.TrimSpace(clStr), 10, 64); err == nil && cl > maxBytes {
			return nil, model.NewHttpError(413, fmt.Sprintf("Asset file is larger than %d MB", maxBytes/1024/1024))
		}
	}
	if resp.Body == nil {
		return nil, nil
	}
	buf, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, model.NewHttpError(502, "Failed reading asset URL response: "+err.Error())
	}
	if int64(len(buf)) > maxBytes {
		return nil, model.NewHttpError(413, fmt.Sprintf("Asset file is larger than %d MB", maxBytes/1024/1024))
	}
	return buf, nil
}

// AddFromURL downloads a remote asset URL with SSRF protection on initial URL, DNS, redirects, and dial.
func (l *AssetLibrary) AddFromURL(ctx context.Context, rawURL string, opts AddFromURLOptions) (types.Asset, error) {
	allowPrivate := os.Getenv("WEFT_ALLOW_PRIVATE_ASSET_URLS") == "1"
	if opts.AllowPrivate != nil {
		allowPrivate = *opts.AllowPrivate
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()

	doFn := opts.HTTPDo
	if doFn == nil {
		doFn = l.httpDo
	}
	if doFn == nil {
		client := newSSRFProtectedClient(allowPrivate)
		doFn = client.Do
	}

	currentURL := rawURL
	var resp *http.Response
	for hop := 0; hop <= MaxRedirects; hop++ {
		parsedURL, err := assertSafeRemoteURL(reqCtx, currentURL, allowPrivate)
		if err != nil {
			return types.Asset{}, err
		}
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, parsedURL.String(), nil)
		if err != nil {
			return types.Asset{}, model.NewHttpError(400, "Invalid asset URL")
		}
		req.Header.Set("User-Agent", "weft-asset-fetcher/1.0")
		resp, err = doFn(req)
		if err != nil {
			var he *model.HttpError
			if errors.As(err, &he) {
				return types.Asset{}, he
			}
			return types.Asset{}, model.NewHttpError(502, "Failed to fetch asset URL: "+err.Error())
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			loc := resp.Header.Get("Location")
			if resp.Body != nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
			}
			if loc == "" {
				return types.Asset{}, model.NewHttpError(400, fmt.Sprintf("Asset URL returned redirect (%d) without Location header", resp.StatusCode))
			}
			if hop == MaxRedirects {
				return types.Asset{}, model.NewHttpError(400, fmt.Sprintf("Too many redirects while fetching asset URL (>%d)", MaxRedirects))
			}
			rel, err := url.Parse(loc)
			if err != nil {
				return types.Asset{}, model.NewHttpError(400, "Invalid redirect Location in asset URL response")
			}
			currentURL = parsedURL.ResolveReference(rel).String()
			resp = nil
			continue
		}
		break
	}
	if resp == nil {
		return types.Asset{}, model.NewHttpError(502, "Failed to fetch asset URL")
	}
	defer func() {
		if resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		status := 502
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			status = 400
		}
		return types.Asset{}, model.NewHttpError(status, fmt.Sprintf("Failed to fetch asset URL: HTTP %d", resp.StatusCode))
	}

	buf, err := readResponseWithLimit(resp, MaxAssetBytes)
	if err != nil {
		return types.Asset{}, err
	}
	if len(buf) == 0 {
		return types.Asset{}, model.NewHttpError(400, "Remote asset response body is empty")
	}

	rawHeaderMime := opts.Mime
	if rawHeaderMime == "" {
		rawHeaderMime = resp.Header.Get("Content-Type")
	}
	headerMime := strings.ToLower(strings.TrimSpace(strings.SplitN(rawHeaderMime, ";", 2)[0]))
	genericMime := headerMime == "" || headerMime == "application/octet-stream" || headerMime == "binary/octet-stream"
	sniffExt, sniffMime, sniffed := SniffFormat(buf)
	extFromMime := ""
	if !genericMime {
		extFromMime = mimeToExt[headerMime]
	}
	inferredExt := extFromMime
	if inferredExt == "" && sniffed {
		inferredExt = sniffExt
	}
	resolvedMime := opts.Mime
	if resolvedMime == "" && !genericMime {
		resolvedMime = headerMime
	}
	if resolvedMime == "" && sniffed {
		resolvedMime = sniffMime
	}

	rawBase := opts.FileName
	if rawBase == "" {
		rawBase = filenameFromDisposition(resp.Header.Get("Content-Disposition"))
	}
	if rawBase == "" {
		rawBase = filenameFromURL(currentURL)
	}
	if rawBase == "" {
		rawBase = "asset"
	}
	cleanBase := reSanitizeBase.ReplaceAllString(filepath.Base(rawBase), "_")
	if len(cleanBase) > 180 {
		cleanBase = cleanBase[:180]
	}
	if cleanBase == "" {
		cleanBase = "asset"
	}
	finalName := cleanBase
	if filepath.Ext(cleanBase) == "" && inferredExt != "" {
		finalName = cleanBase + "." + inferredExt
	}

	return l.AddUpload(AddUploadOptions{
		FileName: finalName,
		Data:     buf,
		Mime:     resolvedMime,
		Kind:     opts.Kind,
	})
}

// Remove deletes an asset by ID from both memory/assets.json and disk.
func (l *AssetLibrary) Remove(id string) (types.Asset, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	idx := -1
	for i := range l.assets {
		if l.assets[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return types.Asset{}, model.NewHttpError(404, fmt.Sprintf(`Asset "%s" not found`, id))
	}
	a := l.assets[idx]
	l.assets = append(l.assets[:idx], l.assets[idx+1:]...)
	_ = os.Remove(filepath.Join(l.filesDir, a.File))
	if err := l.saveLocked(); err != nil {
		return types.Asset{}, err
	}
	return a, nil
}
