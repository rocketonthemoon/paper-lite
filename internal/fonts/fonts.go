// Package fonts manages the shared font library (uploaded font files and Google Fonts families)
// and parses TTF/OTF/WOFF/WOFF2 metadata for the editor canvas, screenshot renderer, and exports.
package fonts

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/andybalholm/brotli"
	"github.com/rocketonthemoon/weft/internal/localpath"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

const (
	MaxBytes           = 8 * 1024 * 1024
	GoogleCheckTimeout = 5 * time.Second
	maxWoffTableBytes  = 16 * 1024 * 1024
	maxWoff2DataBytes  = 32 * 1024 * 1024
)

var (
	reFamily         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _-]{0,63}$`)
	reGoogleFamily   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ]{0,59}$`)
	reGoogleAxes     = regexp.MustCompile(`^(ital,)?wght@[\d.,;]+$`)
	reBracketPart    = regexp.MustCompile(`\[[^\]]*\]`)
	reExtSuffix      = regexp.MustCompile(`\.[^.]+$`)
	reSplitPart      = regexp.MustCompile(`[-_ ]+`)
	reItalicWord     = regexp.MustCompile(`(?i)(italic|oblique)`)
	reItalicLower    = regexp.MustCompile(`italic|oblique`)
	reThreeDigits    = regexp.MustCompile(`^\d{3}$`)
	reNonFamilyChars = regexp.MustCompile(`[^A-Za-z0-9 _-]`)
	reLeadNonAlnum   = regexp.MustCompile(`^[^A-Za-z0-9]+`)
	reMultiSpace     = regexp.MustCompile(`\s+`)
	reVarFontSuffix  = regexp.MustCompile(`(?i)^(variable(font)?|vf|wght|webfont)$`)
	reCamelSplit     = regexp.MustCompile(`([a-z])([A-Z])`)
	reMonoHint       = regexp.MustCompile(`(?i)mono|code`)
)

var formats = map[string]string{
	"woff2": "woff2",
	"woff":  "woff",
	"ttf":   "truetype",
	"otf":   "opentype",
}

// Builtin lists the pre-bundled Google Fonts included in every library.
var Builtin = []types.Font{
	{ID: "builtin-geist", Family: "Geist", Source: "google", Axes: "wght@300..800", Builtin: true},
	{ID: "builtin-geist-mono", Family: "Geist Mono", Source: "google", Axes: "wght@400..700", Builtin: true},
}

var weightWords = []struct {
	word   string
	weight int
}{
	{"extralight", 200}, {"ultralight", 200}, {"semibold", 600}, {"demibold", 600},
	{"extrabold", 800}, {"ultrabold", 800}, {"hairline", 100}, {"thin", 100},
	{"light", 300}, {"regular", 400}, {"normal", 400}, {"book", 400},
	{"medium", 500}, {"bold", 700}, {"heavy", 900}, {"black", 900},
}

var woff2Tags = []string{
	"cmap", "head", "hhea", "hmtx", "maxp", "name", "OS/2", "post", "cvt ", "fpgm", "glyf", "loca", "prep", "CFF ", "VORG",
	"EBDT", "EBLC", "gasp", "hdmx", "kern", "LTSH", "PCLT", "VDMX", "vhea", "vmtx", "BASE", "GDEF", "GPOS", "GSUB", "EBSC", "JSTF", "MATH",
	"CBDT", "CBLC", "COLR", "CPAL", "SVG ", "sbix", "acnt", "avar", "bdat", "bloc", "bsln", "cvar", "fdsc", "feat", "fmtx", "fvar", "gvar",
	"hsty", "just", "lcar", "mort", "morx", "opbd", "prop", "trak", "Zapf", "Silf", "Glat", "Gloc", "Feat", "Sill",
}

var wantedTables = map[string]bool{
	"name": true,
	"OS/2": true,
	"fvar": true,
}

// RenameWithRetry renames `from` to `to`, retrying briefly on transient Windows lock errors
// (EPERM, EBUSY, EACCES). Missing-file and persistent errors fail immediately/normally.
// WriteFileAtomic writes data to file via a uniquely named temp file in the same directory: the temp file
// is fsynced before it is renamed over file, and the directory after, so a crash or power loss leaves either
// the old contents or the new ones, never a truncated file.
func WriteFileAtomic(file string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	tmp := fmt.Sprintf("%s.%d.%s.tmp", file, os.Getpid(), hex.EncodeToString(b[:]))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := RenameWithRetry(tmp, file, 8); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	syncDir(dir)
	return nil
}

// syncDir fsyncs a directory so a rename into it is durable. Best effort: Windows can't open directories
// for syncing, and NTFS journals the rename itself.
func syncDir(dir string) {
	if runtime.GOOS == "windows" {
		return
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

func RenameWithRetry(from, to string, attempts int) error {
	if attempts <= 0 {
		attempts = 8
	}
	for i := 1; ; i++ {
		err := os.Rename(from, to)
		if err == nil {
			return nil
		}
		if i >= attempts || !isTransientLockErr(err) {
			return err
		}
		time.Sleep(time.Duration(15*i) * time.Millisecond)
	}
}

func isTransientLockErr(err error) bool {
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return false
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno == syscall.EPERM || errno == syscall.EBUSY || errno == syscall.EACCES
	}
	return false
}

func googleCSSURL(family, axes string) string {
	q := strings.ReplaceAll(url.QueryEscape(family), "%20", "+")
	if axes != "" {
		q += ":" + axes
	}
	return fmt.Sprintf("https://fonts.googleapis.com/css2?family=%s&display=swap", q)
}

// SniffFormat inspects the magic header of a font buffer and returns "woff2", "woff", "otf", "ttf", or "".
func SniffFormat(buf []byte) string {
	if len(buf) < 4 {
		return ""
	}
	sig := string(buf[:4])
	switch sig {
	case "wOF2":
		return "woff2"
	case "wOFF":
		return "woff"
	case "OTTO":
		return "otf"
	case "true":
		return "ttf"
	}
	if binary.BigEndian.Uint32(buf[:4]) == 0x00010000 {
		return "ttf"
	}
	return ""
}

func sfntTables(buf []byte) (map[string][]byte, error) {
	if len(buf) < 12 {
		return nil, errors.New("short sfnt header")
	}
	n := int(binary.BigEndian.Uint16(buf[4:6]))
	tables := map[string][]byte{}
	for i := 0; i < n; i++ {
		rec := 12 + i*16
		if rec+16 > len(buf) {
			return nil, errors.New("short sfnt table dir")
		}
		tag := string(buf[rec : rec+4])
		if wantedTables[tag] {
			off := int(binary.BigEndian.Uint32(buf[rec+8 : rec+12]))
			ln := int(binary.BigEndian.Uint32(buf[rec+12 : rec+16]))
			if off < 0 || ln < 0 || off+ln > len(buf) {
				return nil, errors.New("sfnt table out of bounds")
			}
			tables[tag] = buf[off : off+ln]
		}
	}
	return tables, nil
}

func woffTables(buf []byte) (map[string][]byte, error) {
	if len(buf) < 44 {
		return nil, errors.New("short woff header")
	}
	n := int(binary.BigEndian.Uint16(buf[12:14]))
	tables := map[string][]byte{}
	for i := 0; i < n; i++ {
		rec := 44 + i*20
		if rec+20 > len(buf) {
			return nil, errors.New("short woff table dir")
		}
		tag := string(buf[rec : rec+4])
		if !wantedTables[tag] {
			continue
		}
		off := int(binary.BigEndian.Uint32(buf[rec+4 : rec+8]))
		comp := int(binary.BigEndian.Uint32(buf[rec+8 : rec+12]))
		orig := int(binary.BigEndian.Uint32(buf[rec+12 : rec+16]))
		if off < 0 || comp < 0 || orig < 0 || off+comp > len(buf) || orig > maxWoffTableBytes {
			return nil, errors.New("woff table out of bounds")
		}
		data := buf[off : off+comp]
		if comp < orig {
			zr, err := zlib.NewReader(bytes.NewReader(data))
			if err != nil {
				return nil, err
			}
			out, err := io.ReadAll(io.LimitReader(zr, maxWoffTableBytes+1))
			_ = zr.Close()
			if err != nil || len(out) > maxWoffTableBytes {
				return nil, errors.New("woff inflate failed")
			}
			tables[tag] = out
		} else {
			tables[tag] = data
		}
	}
	return tables, nil
}

func woff2Tables(buf []byte) (map[string][]byte, error) {
	if len(buf) < 48 {
		return nil, errors.New("short woff2 header")
	}
	if binary.BigEndian.Uint32(buf[4:8]) == 0x74746366 {
		return nil, errors.New("WOFF2 collections are not supported")
	}
	n := int(binary.BigEndian.Uint16(buf[12:14]))
	compressed := int(binary.BigEndian.Uint32(buf[20:24]))
	p := 48
	base128 := func() (int, error) {
		v := 0
		for i := 0; i < 5; i++ {
			if p >= len(buf) {
				return 0, errors.New("EOF")
			}
			b := buf[p]
			p++
			v = v*128 + int(b&0x7f)
			if (b & 0x80) == 0 {
				return v, nil
			}
		}
		return 0, errors.New("bad UIntBase128")
	}
	type dirEntry struct {
		tag    string
		length int
	}
	dir := make([]dirEntry, 0, n)
	for i := 0; i < n; i++ {
		if p >= len(buf) {
			return nil, errors.New("EOF")
		}
		flags := buf[p]
		p++
		var tag string
		if (flags & 0x3f) == 0x3f {
			if p+4 > len(buf) {
				return nil, errors.New("EOF")
			}
			tag = string(buf[p : p+4])
			p += 4
		} else {
			idx := int(flags & 0x3f)
			if idx >= len(woff2Tags) {
				return nil, errors.New("bad tag index")
			}
			tag = woff2Tags[idx]
		}
		version := (flags >> 6) & 3
		orig, err := base128()
		if err != nil {
			return nil, err
		}
		transformed := version != 0
		if tag == "glyf" || tag == "loca" {
			transformed = version == 0
		}
		length := orig
		if transformed {
			length, err = base128()
			if err != nil {
				return nil, err
			}
		}
		dir = append(dir, dirEntry{tag: tag, length: length})
	}
	if compressed < 0 || p+compressed > len(buf) {
		return nil, errors.New("woff2 compressed stream out of bounds")
	}
	br := brotli.NewReader(bytes.NewReader(buf[p : p+compressed]))
	data, err := io.ReadAll(io.LimitReader(br, maxWoff2DataBytes+1))
	if err != nil || len(data) > maxWoff2DataBytes {
		return nil, errors.New("woff2 brotli decompress failed")
	}
	tables := map[string][]byte{}
	off := 0
	for _, t := range dir {
		if off < 0 || t.length < 0 || off+t.length > len(data) {
			return nil, errors.New("woff2 table out of bounds")
		}
		if wantedTables[t.tag] {
			tables[t.tag] = data[off : off+t.length]
		}
		off += t.length
	}
	return tables, nil
}

func decodeUTF16BE(raw []byte) string {
	n := len(raw) / 2
	u16 := make([]uint16, n)
	for i := 0; i < n; i++ {
		u16[i] = binary.BigEndian.Uint16(raw[i*2 : i*2+2])
	}
	return strings.TrimSpace(string(utf16.Decode(u16)))
}

func decodeLatin1(raw []byte) string {
	runes := make([]rune, len(raw))
	for i, b := range raw {
		runes[i] = rune(b)
	}
	return strings.TrimSpace(string(runes))
}

func nameString(name []byte, ids []int) string {
	if len(name) < 6 {
		return ""
	}
	count := int(binary.BigEndian.Uint16(name[2:4]))
	stringsOff := int(binary.BigEndian.Uint16(name[4:6]))
	for _, id := range ids {
		var winEn, winAny, macEn, macAny string
		for i := 0; i < count; i++ {
			r := 6 + i*12
			if r+12 > len(name) {
				break
			}
			if int(binary.BigEndian.Uint16(name[r+6:r+8])) != id {
				continue
			}
			platform := int(binary.BigEndian.Uint16(name[r : r+2]))
			lang := int(binary.BigEndian.Uint16(name[r+4 : r+6]))
			ln := int(binary.BigEndian.Uint16(name[r+8 : r+10]))
			off := stringsOff + int(binary.BigEndian.Uint16(name[r+10:r+12]))
			if off < 0 || ln < 0 || off+ln > len(name) {
				continue
			}
			raw := name[off : off+ln]
			if platform == 3 || platform == 0 {
				s := decodeUTF16BE(raw)
				if s == "" {
					continue
				}
				if platform == 3 && lang == 0x0409 {
					winEn = s
					break
				}
				if winAny == "" {
					winAny = s
				}
			} else if platform == 1 {
				s := decodeLatin1(raw)
				if s == "" {
					continue
				}
				if lang == 0 && macEn == "" {
					macEn = s
				} else if macAny == "" {
					macAny = s
				}
			}
		}
		for _, candidate := range []string{winEn, winAny, macEn, macAny} {
			if candidate != "" {
				return candidate
			}
		}
	}
	return ""
}

// FontMeta describes metadata extracted from a font binary's name, OS/2, and fvar tables.
type FontMeta struct {
	Family      string
	Weight      *int
	Style       string
	WeightRange []int
}

// ReadFontMeta parses family, weight, style, and variable weight range from TTF/OTF/WOFF/WOFF2 bytes.
// Returns nil when the font file cannot be parsed.
func ReadFontMeta(buf []byte, format string) *FontMeta {
	var (
		t   map[string][]byte
		err error
	)
	switch format {
	case "woff2":
		t, err = woff2Tables(buf)
	case "woff":
		t, err = woffTables(buf)
	default:
		t, err = sfntTables(buf)
	}
	if err != nil {
		return nil
	}
	nameTbl, ok := t["name"]
	if !ok || len(nameTbl) < 6 {
		return nil
	}
	family := nameString(nameTbl, []int{16, 1})
	sub := nameString(nameTbl, []int{17, 2})

	var weight *int
	os2 := t["OS/2"]
	if len(os2) >= 6 {
		w := int(binary.BigEndian.Uint16(os2[4:6]))
		if w >= 1 && w <= 1000 {
			weight = &w
		}
	}
	italic := (len(os2) >= 64 && (binary.BigEndian.Uint16(os2[62:64])&0x0201) != 0) || reItalicWord.MatchString(sub)

	var weightRange []int
	fvar := t["fvar"]
	if len(fvar) >= 16 {
		axesOff := int(binary.BigEndian.Uint16(fvar[4:6]))
		axes := int(binary.BigEndian.Uint16(fvar[8:10]))
		size := int(binary.BigEndian.Uint16(fvar[10:12]))
		for i := 0; i < axes && size >= 16; i++ {
			a := axesOff + i*size
			if a+16 > len(fvar) {
				break
			}
			if string(fvar[a:a+4]) == "wght" {
				minW := int(math.Round(float64(int32(binary.BigEndian.Uint32(fvar[a+4:a+8]))) / 65536.0))
				maxW := int(math.Round(float64(int32(binary.BigEndian.Uint32(fvar[a+12:a+16]))) / 65536.0))
				if minW > 0 && maxW >= minW {
					weightRange = []int{minW, maxW}
				}
			}
		}
	}

	cleanFam := ""
	if family != "" {
		cleanFam = reNonFamilyChars.ReplaceAllString(family, "")
		cleanFam = reMultiSpace.ReplaceAllString(cleanFam, " ")
		cleanFam = reLeadNonAlnum.ReplaceAllString(cleanFam, "")
		if len(cleanFam) > 64 {
			cleanFam = cleanFam[:64]
		}
		cleanFam = strings.TrimSpace(cleanFam)
	}
	if !reFamily.MatchString(cleanFam) {
		cleanFam = ""
	}
	style := "normal"
	if italic {
		style = "italic"
	}
	return &FontMeta{
		Family:      cleanFam,
		Weight:      weight,
		Style:       style,
		WeightRange: weightRange,
	}
}

// ParsedFontFileName holds the fallback metadata guessed from a font file name.
type ParsedFontFileName struct {
	Family string `json:"family"`
	Weight int    `json:"weight"`
	Style  string `json:"style"`
}

// ParseFontFileName extracts a guessed family, weight, and style from a filename like "Inter-SemiBoldItalic.woff2".
func ParseFontFileName(fileName string) ParsedFontFileName {
	if fileName == "" {
		fileName = "font"
	}
	base := filepath.Base(fileName)
	base = reExtSuffix.ReplaceAllString(base, "")
	base = reBracketPart.ReplaceAllString(base, "")
	rawParts := reSplitPart.Split(base, -1)
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		if p != "" {
			parts = append(parts, p)
		}
	}
	weight := 400
	style := "normal"
	var familyParts []string
	for _, part := range parts {
		p := strings.ToLower(part)
		matched := false
		if reItalicLower.MatchString(p) {
			style = "italic"
			p = reItalicLower.ReplaceAllString(p, "")
			matched = true
		}
		for _, ww := range weightWords {
			if p == ww.word {
				weight = ww.weight
				matched = true
				p = ""
				break
			}
		}
		if reThreeDigits.MatchString(p) {
			if n, err := strconv.Atoi(p); err == nil {
				weight = n
			}
			matched = true
			p = ""
		}
		if !matched || p != "" {
			cleaned := reItalicWord.ReplaceAllString(part, "")
			if cleaned != "" {
				familyParts = append(familyParts, cleaned)
			}
		}
	}
	var kept []string
	for _, fp := range familyParts {
		if !reVarFontSuffix.MatchString(fp) {
			kept = append(kept, fp)
		}
	}
	fam := reCamelSplit.ReplaceAllString(strings.Join(kept, " "), "$1 $2")
	fam = strings.TrimSpace(fam)
	if fam == "" {
		fam = "Custom Font"
	}
	return ParsedFontFileName{
		Family: fam,
		Weight: weight,
		Style:  style,
	}
}

// FontLibrary stores uploaded font files and Google Font entries under a directory.
// Safe for concurrent access.
type FontLibrary struct {
	mu        sync.Mutex
	dir       string
	filesDir  string
	indexFile string
	fonts     []types.Font
	httpDo    func(*http.Request) (*http.Response, error)
}

// NewLibrary creates a FontLibrary storing files under dir/files and index at dir/fonts.json.
func NewLibrary(dir string) *FontLibrary {
	client := &http.Client{Timeout: GoogleCheckTimeout}
	return &FontLibrary{
		dir:       dir,
		filesDir:  filepath.Join(dir, "files"),
		indexFile: filepath.Join(dir, "fonts.json"),
		fonts:     []types.Font{},
		httpDo:    client.Do,
	}
}

// SetHTTPDo overrides the HTTP transport function used by AddGoogle (primarily for tests).
func (l *FontLibrary) SetHTTPDo(fn func(*http.Request) (*http.Response, error)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if fn == nil {
		client := &http.Client{Timeout: GoogleCheckTimeout}
		l.httpDo = client.Do
		return
	}
	l.httpDo = fn
}

// Load ensures dir/files exists and loads persisted entries from fonts.json.
func (l *FontLibrary) Load() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(l.filesDir, 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(l.indexFile)
	if err != nil {
		l.fonts = []types.Font{}
		return nil
	}
	var loaded []types.Font
	if err := json.Unmarshal(data, &loaded); err != nil {
		l.fonts = []types.Font{}
		return nil
	}
	l.fonts = loaded
	return nil
}

func (l *FontLibrary) saveLocked() error {
	b, err := json.MarshalIndent(l.fonts, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", l.indexFile, os.Getpid())
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return RenameWithRetry(tmp, l.indexFile, 8)
}

// Save atomically persists fonts.json to disk.
func (l *FontLibrary) Save() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.saveLocked()
}

// List returns built-in fonts followed by user-added fonts.
func (l *FontLibrary) List() []types.Font {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.listLocked()
}

func (l *FontLibrary) listLocked() []types.Font {
	out := make([]types.Font, 0, len(Builtin)+len(l.fonts))
	out = append(out, Builtin...)
	out = append(out, l.fonts...)
	return out
}

// Families returns distinct font family names in the library.
func (l *FontLibrary) Families() []string {
	list := l.List()
	seen := make(map[string]struct{}, len(list))
	out := make([]string, 0, len(list))
	for _, f := range list {
		if _, ok := seen[f.Family]; !ok {
			seen[f.Family] = struct{}{}
			out = append(out, f.Family)
		}
	}
	return out
}

// Stack returns a CSS font-family value with an appropriate fallback stack for family.
func (l *FontLibrary) Stack(family string) string {
	fallback := "system-ui, sans-serif"
	if reMonoHint.MatchString(family) {
		fallback = "ui-monospace, monospace"
	}
	return fmt.Sprintf("'%s', %s", family, fallback)
}

// AddUploadOptions configures FontLibrary.AddUpload.
type AddUploadOptions struct {
	FileName   string
	Data       []byte
	DataBase64 string
	Family     string
	Weight     *int
	Style      string
}

// AddUpload registers an uploaded woff2/woff/ttf/otf font binary.
func (l *FontLibrary) AddUpload(opts AddUploadOptions) (types.Font, error) {
	buf := opts.Data
	if len(buf) == 0 && opts.DataBase64 != "" {
		dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(opts.DataBase64))
		if err != nil {
			dec, err = base64.RawStdEncoding.DecodeString(strings.TrimSpace(opts.DataBase64))
			if err != nil {
				return types.Font{}, model.NewHttpError(400, "Invalid base64 font data")
			}
		}
		buf = dec
	}
	if len(buf) == 0 {
		return types.Font{}, model.NewHttpError(400, "Font file is empty")
	}
	if len(buf) > MaxBytes {
		return types.Font{}, model.NewHttpError(413, "Font file is larger than 8 MB")
	}
	format := SniffFormat(buf)
	if format == "" {
		return types.Font{}, model.NewHttpError(400, "Not a font file (expected woff2, woff, ttf or otf)")
	}
	meta := ReadFontMeta(buf, format)
	guess := ParseFontFileName(opts.FileName)

	rawFam := opts.Family
	if rawFam == "" && meta != nil && meta.Family != "" {
		rawFam = meta.Family
	}
	if rawFam == "" {
		rawFam = guess.Family
	}
	fam := strings.TrimSpace(reMultiSpace.ReplaceAllString(rawFam, " "))
	if !reFamily.MatchString(fam) {
		return types.Font{}, model.NewHttpError(400, fmt.Sprintf(`Invalid family name "%s"`, fam))
	}

	w := 0
	if opts.Weight != nil && *opts.Weight != 0 {
		w = *opts.Weight
	} else if meta != nil && meta.Weight != nil && *meta.Weight != 0 {
		w = *meta.Weight
	} else {
		w = guess.Weight
	}
	if w < 1 || w > 1000 {
		return types.Font{}, model.NewHttpError(400, "Weight must be 1–1000")
	}

	rawStyle := opts.Style
	if rawStyle == "" && meta != nil && meta.Style != "" {
		rawStyle = meta.Style
	}
	if rawStyle == "" {
		rawStyle = guess.Style
	}
	st := "normal"
	if rawStyle == "italic" {
		st = "italic"
	}

	var weightRange []int
	if (opts.Weight == nil || *opts.Weight == 0) && meta != nil && len(meta.WeightRange) == 2 && meta.WeightRange[0] != meta.WeightRange[1] {
		weightRange = meta.WeightRange
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(l.filesDir, 0o755); err != nil {
		return types.Font{}, err
	}

	var existing *types.Font
	existingIdx := -1
	for i := range l.fonts {
		f := &l.fonts[i]
		ew := 0
		if f.Weight != nil {
			ew = *f.Weight
		}
		if f.Source == "upload" && strings.EqualFold(f.Family, fam) && ew == w && f.Style == st {
			existing = f
			existingIdx = i
			break
		}
	}
	id := model.NewID()
	if existing != nil && existing.ID != "" {
		id = existing.ID
	}
	file := fmt.Sprintf("%s.%s", id, format)
	if err := os.WriteFile(filepath.Join(l.filesDir, file), buf, 0o644); err != nil {
		return types.Font{}, err
	}
	if existing != nil && existing.File != "" && existing.File != file {
		_ = os.Remove(filepath.Join(l.filesDir, existing.File))
	}

	origName := file
	if opts.FileName != "" {
		origName = filepath.Base(opts.FileName)
	}
	bytesLen := int64(len(buf))
	wCopy := w
	entry := types.Font{
		ID:           id,
		Family:       fam,
		Weight:       &wCopy,
		Style:        st,
		WeightRange:  weightRange,
		Source:       "upload",
		File:         file,
		Format:       format,
		OriginalName: origName,
		Bytes:        &bytesLen,
	}
	if existingIdx >= 0 {
		l.fonts[existingIdx] = entry
	} else {
		l.fonts = append(l.fonts, entry)
	}
	if err := l.saveLocked(); err != nil {
		return types.Font{}, err
	}
	return entry, nil
}

// AddFromPath reads a local font file and adds it to the library.
func (l *FontLibrary) AddFromPath(filePath string, opts AddUploadOptions) (types.Font, error) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filePath), "."))
	if _, ok := formats[ext]; !ok {
		return types.Font{}, model.NewHttpError(400, "Path must point to a .woff2, .woff, .ttf or .otf file")
	}
	filePath, err := localpath.Check(filePath)
	if err != nil {
		return types.Font{}, err
	}
	info, err := os.Stat(filePath)
	if err != nil || !info.Mode().IsRegular() {
		return types.Font{}, model.NewHttpError(404, fmt.Sprintf("Font file not found: %s", filePath))
	}
	if info.Size() > MaxBytes {
		return types.Font{}, model.NewHttpError(413, "Font file is larger than 8 MB")
	}
	data, err := os.ReadFile(filePath)
	if err != nil {
		return types.Font{}, err
	}
	opts.FileName = filepath.Base(filePath)
	opts.Data = data
	return l.AddUpload(opts)
}

// AddGoogleOptions configures FontLibrary.AddGoogle.
type AddGoogleOptions struct {
	Family string
	Axes   string
	HTTPDo func(*http.Request) (*http.Response, error)
}

// AddGoogleResult holds the added Font plus any non-fatal offline/upstream verification warning.
type AddGoogleResult struct {
	types.Font
	Warning string `json:"warning,omitempty"`
}

// AddGoogle registers a Google Fonts family, verifying availability over HTTPS unless offline.
func (l *FontLibrary) AddGoogle(ctx context.Context, opts AddGoogleOptions) (AddGoogleResult, error) {
	fam := strings.TrimSpace(reMultiSpace.ReplaceAllString(opts.Family, " "))
	if !reGoogleFamily.MatchString(fam) {
		return AddGoogleResult{}, model.NewHttpError(400, fmt.Sprintf(`Invalid Google Fonts family "%s"`, fam))
	}
	ax := strings.TrimSpace(opts.Axes)
	if ax != "" && !reGoogleAxes.MatchString(ax) {
		return AddGoogleResult{}, model.NewHttpError(400, `axes must look like "wght@400;700" or "wght@100..900"`)
	}

	hasGoogle := func() bool {
		for _, f := range l.listLocked() {
			if f.Source == "google" && strings.EqualFold(f.Family, fam) {
				return true
			}
		}
		return false
	}

	l.mu.Lock()
	if hasGoogle() {
		l.mu.Unlock()
		return AddGoogleResult{}, model.NewHttpError(409, fmt.Sprintf("%s is already in the library", fam))
	}
	doFn := opts.HTTPDo
	if doFn == nil {
		doFn = l.httpDo
	}
	l.mu.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, GoogleCheckTimeout)
	defer cancel()

	var warning string
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, googleCSSURL(fam, ax), nil)
	if err != nil {
		warning = fmt.Sprintf(`Could not reach Google Fonts to verify "%s"; added anyway`, fam)
	} else {
		req.Header.Set("User-Agent", "weft-font-checker/1.0")
		resp, err := doFn(req)
		if err != nil {
			warning = fmt.Sprintf(`Could not reach Google Fonts to verify "%s"; added anyway`, fam)
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode == 400 || resp.StatusCode == 404 {
				if ax != "" {
					return AddGoogleResult{}, model.NewHttpError(400, fmt.Sprintf(`Google Fonts family "%s" (axes "%s") was not found`, fam, ax))
				}
				return AddGoogleResult{}, model.NewHttpError(400, fmt.Sprintf(`Google Fonts family "%s" was not found`, fam))
			}
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				warning = fmt.Sprintf(`Could not verify "%s" on Google Fonts (HTTP %d); added anyway`, fam, resp.StatusCode)
			}
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if err := os.MkdirAll(l.filesDir, 0o755); err != nil {
		return AddGoogleResult{}, err
	}
	if hasGoogle() {
		return AddGoogleResult{}, model.NewHttpError(409, fmt.Sprintf("%s is already in the library", fam))
	}
	entry := types.Font{
		ID:     model.NewID(),
		Family: fam,
		Source: "google",
		Axes:   ax,
	}
	l.fonts = append(l.fonts, entry)
	if err := l.saveLocked(); err != nil {
		return AddGoogleResult{}, err
	}
	return AddGoogleResult{Font: entry, Warning: warning}, nil
}

// Remove deletes a font by ID (built-in fonts cannot be removed).
func (l *FontLibrary) Remove(id string) (types.Font, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	idx := -1
	for i := range l.fonts {
		if l.fonts[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		for _, b := range Builtin {
			if b.ID == id {
				return types.Font{}, model.NewHttpError(400, "Built-in fonts cannot be removed")
			}
		}
		return types.Font{}, model.NewHttpError(404, "Font not found")
	}
	f := l.fonts[idx]
	l.fonts = append(l.fonts[:idx], l.fonts[idx+1:]...)
	if f.File != "" {
		_ = os.Remove(filepath.Join(l.filesDir, f.File))
	}
	if err := l.saveLocked(); err != nil {
		return types.Font{}, err
	}
	return f, nil
}

// FontFileRef describes a stored uploaded font file.
type FontFileRef struct {
	File   string
	Path   string
	Format string
}

// FileFor looks up a stored uploaded font by its filename (<id>.<ext>).
func (l *FontLibrary) FileFor(name string) *FontFileRef {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, f := range l.fonts {
		if f.File == name && f.File != "" {
			return &FontFileRef{
				File:   f.File,
				Path:   filepath.Join(l.filesDir, f.File),
				Format: f.Format,
			}
		}
	}
	return nil
}

// UploadedFor returns file references for uploaded fonts matching families (all uploaded fonts if families == nil).
func (l *FontLibrary) UploadedFor(families []string) []FontFileRef {
	l.mu.Lock()
	defer l.mu.Unlock()
	var want map[string]struct{}
	if families != nil {
		want = make(map[string]struct{}, len(families))
		for _, f := range families {
			want[strings.ToLower(f)] = struct{}{}
		}
	}
	var out []FontFileRef
	for _, f := range l.fonts {
		if f.Source == "upload" && f.File != "" {
			if want != nil {
				if _, ok := want[strings.ToLower(f.Family)]; !ok {
					continue
				}
			}
			out = append(out, FontFileRef{
				File: f.File,
				Path: filepath.Join(l.filesDir, f.File),
			})
		}
	}
	return out
}

// CSSOptions configures FontLibrary.CSS.
type CSSOptions struct {
	Families  []string // nil includes all library fonts; non-nil filters by family name
	BaseURL   string
	FilesBase *string // optional override for font file URL directory (defaults to BaseURL + "/fonts/files")
}

// CSS builds the `@import` and `@font-face` stylesheet for the selected fonts.
func (l *FontLibrary) CSS(opts CSSOptions) string {
	var want map[string]struct{}
	if opts.Families != nil {
		want = make(map[string]struct{}, len(opts.Families))
		for _, f := range opts.Families {
			want[strings.ToLower(f)] = struct{}{}
		}
	}
	all := l.List()
	var fontsList []types.Font
	for _, f := range all {
		if want != nil {
			if _, ok := want[strings.ToLower(f.Family)]; !ok {
				continue
			}
		}
		fontsList = append(fontsList, f)
	}
	filesDir := opts.BaseURL + "/fonts/files"
	if opts.FilesBase != nil {
		filesDir = *opts.FilesBase
	}
	var parts []string
	for _, f := range fontsList {
		if f.Source == "google" {
			parts = append(parts, fmt.Sprintf(`@import url("%s");`, googleCSSURL(f.Family, f.Axes)))
		}
	}
	for _, f := range fontsList {
		if f.Source == "upload" {
			fmtName := formats[f.Format]
			if fmtName == "" {
				fmtName = f.Format
			}
			weightStr := "400"
			if len(f.WeightRange) == 2 {
				weightStr = fmt.Sprintf("%d %d", f.WeightRange[0], f.WeightRange[1])
			} else if f.Weight != nil {
				weightStr = strconv.Itoa(*f.Weight)
			}
			styleStr := f.Style
			if styleStr == "" {
				styleStr = "normal"
			}
			parts = append(parts, fmt.Sprintf(
				"@font-face {\n  font-family: '%s';\n  src: url(\"%s/%s\") format(\"%s\");\n  font-weight: %s;\n  font-style: %s;\n  font-display: swap;\n}",
				f.Family, filesDir, f.File, fmtName, weightStr, styleStr,
			))
		}
	}
	return strings.Join(parts, "\n")
}

// FamiliesIn extracts family names from a CSS font-family value (e.g. "'Inter', system-ui" -> ["Inter", "system-ui"]).
func FamiliesIn(fontFamily string) []string {
	if fontFamily == "" {
		return []string{}
	}
	raw := strings.Split(fontFamily, ",")
	out := make([]string, 0, len(raw))
	for _, part := range raw {
		s := strings.TrimSpace(part)
		if len(s) >= 2 && ((s[0] == '\'' && s[len(s)-1] == '\'') || (s[0] == '"' && s[len(s)-1] == '"')) {
			s = s[1 : len(s)-1]
		} else {
			s = strings.Trim(s, `"'`)
		}
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Revision returns a deterministic hash/counter integer is not needed here; RevisionHash helps callers detect changes if needed.
func RevisionHash(list []types.Font) string {
	b, _ := json.Marshal(list)
	sum := sha1.Sum(b)
	return fmt.Sprintf("%x", sum[:8])
}
