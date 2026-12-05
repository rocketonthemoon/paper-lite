// Package checkpoint stores project snapshots as commits in per-project bare git
// repositories (`data/projects/<id>.git`, branch `main`) with self-describing `Weft-*`
// commit trailers, a loose-object zlib fast path for blobs, and HTTPS remote sync.
//
// A commit's tree reads like an ordinary project on GitHub: a README and readable files (HTML screens,
// CSS; see Repo.SetReadableFiles) at the top, and the design data weft reads back in `.weft/`
// (`.weft/project.json` and one `.weft/layers/<id>.json` per layer). Commits made before format 2 hold
// that data as `weft.json` and `nodes/` at the top; Read accepts both.
package checkpoint

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/rocketonthemoon/weft/internal/fonts"
	"github.com/rocketonthemoon/weft/internal/types"
)

const (
	formatVersion = 2
	branchName    = "main"
	mainRefName   = plumbing.ReferenceName("refs/heads/" + branchName)
	authorName    = "weft"
	authorEmail   = "weft@localhost"
	blobCacheCap  = 50_000
	blobBatchSize = 128
	readBatchSize = 256
)

// zlibPool reuses compressors across blobs: a new zlib.Writer allocates its compression tables (about 1 MB),
// which dominated the first checkpoint of a large project, when every layer is a new blob.
var zlibPool = sync.Pool{New: func() any { return zlib.NewWriter(nil) }}

var trailerRe = regexp.MustCompile(`(?m)^Weft-([A-Za-z]+):\s?(.*)$`)

// RemoteConfig holds a project's private git remote settings and token (never sent to browsers/agents).
type RemoteConfig struct {
	URL        string  `json:"url"`
	Username   string  `json:"username,omitempty"`
	Token      string  `json:"token,omitempty"`
	AutoPush   bool    `json:"autoPush,omitempty"`
	LastPushAt *string `json:"lastPushAt,omitempty"`
	LastPullAt *string `json:"lastPullAt,omitempty"`
	LastError  *string `json:"lastError,omitempty"`
}

// SetRemoteParams updates a project's git remote configuration.
type SetRemoteParams struct {
	URL      *string `json:"url,omitempty"`
	Token    *string `json:"token,omitempty"`
	Username *string `json:"username,omitempty"`
	AutoPush *bool   `json:"autoPush,omitempty"`
}

// PushResult describes the outcome of pushing checkpoints to the remote.
type PushResult struct {
	Pushed bool   `json:"pushed"`
	Commit string `json:"commit,omitempty"`
	At     string `json:"at,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// PullResult describes the outcome of pulling checkpoints from the remote.
type PullResult struct {
	Pulled bool    `json:"pulled"`
	Mode   string  `json:"mode"`
	Commit *string `json:"commit,omitempty"`
	Added  int     `json:"added,omitempty"`
}

// GitError represents an HTTP-status-mapped git or validation failure.
type GitError struct {
	Status  int
	Message string
}

func (e *GitError) Error() string   { return e.Message }
func (e *GitError) HTTPStatus() int { return e.Status }

// NewGitError constructs a GitError with an HTTP status code and message.
func NewGitError(status int, message string) *GitError {
	return &GitError{Status: status, Message: message}
}

func writePrivate(file string, data []byte) error {
	return fonts.WriteFileAtomic(file, data, 0o600)
}

func marshalJSONPretty(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func commitMessage(cp types.Checkpoint) string {
	hist := "-"
	if cp.HistoryID != nil && *cp.HistoryID != "" {
		hist = *cp.HistoryID
	}
	auto := "no"
	if cp.Auto {
		auto = "yes"
	}
	return strings.Join([]string{
		cp.Name,
		"",
		"Weft-Checkpoint: " + cp.ID,
		"Weft-Kind: " + cp.Kind,
		"Weft-Auto: " + auto,
		"Weft-At: " + cp.At,
		"Weft-History: " + hist,
		fmt.Sprintf("Weft-Layers: %d", cp.LayerCount),
		"",
	}, "\n")
}

// ParseCommit extracts a Checkpoint from a git commit with Weft-* trailers, or returns nil for non-weft commits.
func ParseCommit(c *object.Commit) *types.Checkpoint {
	if c == nil {
		return nil
	}
	t := map[string]string{}
	for _, m := range trailerRe.FindAllStringSubmatch(c.Message, -1) {
		t[strings.ToLower(m[1])] = strings.TrimSpace(m[2])
	}
	cpID := t["checkpoint"]
	if cpID == "" {
		return nil
	}
	kind := t["kind"]
	if kind == "" {
		kind = "manual"
	}
	auto := kind != "manual"
	if v, ok := t["auto"]; ok && v != "" {
		auto = v == "yes"
	}
	firstLine := strings.TrimSpace(strings.SplitN(c.Message, "\n", 2)[0])
	if firstLine == "" {
		firstLine = "Checkpoint"
	}
	at := t["at"]
	if at == "" {
		at = c.Author.When.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	var historyID *string
	if h := t["history"]; h != "" && h != "-" {
		historyID = &h
	}
	layers := 0
	if lv := t["layers"]; lv != "" {
		if n, err := strconv.Atoi(lv); err == nil {
			layers = n
		}
	}
	commitHex := c.Hash.String()
	return &types.Checkpoint{
		ID:         cpID,
		Name:       firstLine,
		Auto:       auto,
		Kind:       kind,
		At:         at,
		HistoryID:  historyID,
		LayerCount: layers,
		Commit:     &commitHex,
	}
}

// DefaultUsername picks the standard HTTPS Basic Auth username for a git host when using a token.
func DefaultUsername(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "git"
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "github.com" || strings.HasSuffix(host, ".github.com"):
		return "x-access-token"
	case host == "gitlab.com" || strings.HasPrefix(host, "gitlab."):
		return "oauth2"
	case host == "bitbucket.org":
		return "x-token-auth"
	default:
		return "git"
	}
}

// ValidateRemoteURL verifies that raw is an HTTPS URL (or HTTP for localhost/127.0.0.1/::1) without embedded credentials.
func ValidateRemoteURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", NewGitError(400, "Enter the repository's HTTPS URL, e.g. https://github.com/you/design.git")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", NewGitError(400, "Enter the repository's HTTPS URL, e.g. https://github.com/you/design.git")
	}
	host := strings.ToLower(u.Hostname())
	local := host == "localhost" || host == "127.0.0.1" || host == "::1"
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && !(scheme == "http" && local) {
		return "", NewGitError(400, "Only https:// remotes are supported (http:// only for localhost)")
	}
	if u.User != nil && (u.User.Username() != "" || func() bool { _, has := u.User.Password(); return has }()) {
		return "", NewGitError(400, "Put the token in the token field, not in the URL")
	}
	if !local {
		if err := checkRemoteHost(host); err != nil {
			return "", err
		}
	}
	return u.String(), nil
}

// RemoteTimeout bounds one push or pull. Push and Pull hold the repo lock, which checkpoint commits also
// need, so a remote that stops answering must not hold it forever.
var RemoteTimeout = 60 * time.Second

// AllowPrivateRemotesEnv, set to 1, lets a remote resolve to a private-network address (a Gitea or
// GitLab on the LAN). Link-local addresses such as the cloud metadata service stay refused.
const AllowPrivateRemotesEnv = "WEFT_ALLOW_PRIVATE_GIT_REMOTES"

// lookupHost resolves a remote's host name; a variable so tests can stub DNS.
var lookupHost = func(host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// checkRemoteHost refuses remotes on link-local, multicast or unspecified addresses and, unless
// WEFT_ALLOW_PRIVATE_GIT_REMOTES=1, on private networks: the saved token is sent to that host, so a remote
// URL must not be a way to reach internal services. Loopback is handled by the caller (always allowed).
// A name that doesn't resolve is allowed here; the push or pull then fails with the git host's error.
func checkRemoteHost(host string) error {
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
		addrs = []netip.Addr{a}
	} else if resolved, lerr := lookupHost(host); lerr == nil {
		addrs = resolved
	}
	allowPrivate := os.Getenv(AllowPrivateRemotesEnv) == "1"
	for _, a := range addrs {
		a = a.Unmap()
		switch {
		case a.IsLoopback():
			continue
		case a.IsLinkLocalUnicast(), a.IsLinkLocalMulticast(), a.IsMulticast(), a.IsUnspecified(), a.IsInterfaceLocalMulticast():
			return NewGitError(400, fmt.Sprintf("Refusing a git remote on a link-local or reserved address (%s)", a))
		case isPrivateNet(a) && !allowPrivate:
			return NewGitError(400, fmt.Sprintf("Refusing a git remote on a private network address (%s). Set %s=1 to allow remotes on your LAN.", a, AllowPrivateRemotesEnv))
		}
	}
	return nil
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func isPrivateNet(a netip.Addr) bool {
	return a.IsPrivate() || cgnat.Contains(a)
}

func remoteError(err error, action string, hasToken bool) *GitError {
	var he *githttp.Err
	if errors.As(err, &he) {
		code := he.StatusCode()
		if code == 401 || code == 403 {
			if !hasToken {
				return NewGitError(401, "The git host asked for credentials; add a token.")
			}
			return NewGitError(401, fmt.Sprintf("The git host refused the token while trying to %s. Check the token and that it can read and write this repository.", action))
		}
		if code == 404 {
			return NewGitError(404, "Repository not found. Check the URL, and that the token can access it.")
		}
	}
	if errors.Is(err, transport.ErrAuthorizationFailed) || errors.Is(err, transport.ErrAuthenticationRequired) {
		if !hasToken {
			return NewGitError(401, "The git host asked for credentials; add a token.")
		}
		return NewGitError(401, fmt.Sprintf("The git host refused the token while trying to %s. Check the token and that it can read and write this repository.", action))
	}
	if errors.Is(err, transport.ErrRepositoryNotFound) {
		return NewGitError(404, "Repository not found. Check the URL, and that the token can access it.")
	}
	if errors.Is(err, git.ErrForceNeeded) || strings.Contains(strings.ToLower(err.Error()), "non-fast-forward") {
		return NewGitError(409, "The remote has checkpoints you don't have yet. Pull first, then push.")
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return NewGitError(502, fmt.Sprintf("Could not reach the git host (%s).", err.Error()))
	}
	msg := err.Error()
	low := strings.ToLower(msg)
	if strings.Contains(low, "401") || strings.Contains(low, "403") || strings.Contains(low, "authentication") {
		return NewGitError(401, fmt.Sprintf("The git host refused the token while trying to %s. Check the token and that it can read and write this repository.", action))
	}
	return NewGitError(502, fmt.Sprintf("Could not %s: %s", action, msg))
}

// Repo manages one project's bare git repository and private remote configuration.
// All git operations on a Repo are serialized through a per-Repo mutex.
type Repo struct {
	gitdir     string
	remoteFile string

	mu        sync.Mutex // serializes all git operations per repo (WaitIdle acquires and releases this)
	closed    bool       // set by Close (project deleted); guarded by mu
	cacheMu   sync.Mutex // protects blobCache
	blobCache map[string]string
	readable  func(types.Checkpoint, Snapshot) []File // guarded by mu
}

// File is one readable file Commit puts in a checkpoint next to the design data (slash-separated path).
type File struct {
	Path string
	Data []byte
}

// Paths of the design data inside a commit.
const (
	dataDir         = ".weft"
	dataDocFile     = "project.json"
	dataLayersDir   = "layers"
	legacyDocFile   = "weft.json"
	legacyLayersDir = "nodes"
)

// SetReadableFiles sets the function that gives Commit the readable files for a checkpoint (a README, HTML
// screens, stylesheets). Paths under `.weft/` are ignored. It runs on Commit's goroutine.
func (r *Repo) SetReadableFiles(fn func(types.Checkpoint, Snapshot) []File) {
	r.mu.Lock()
	r.readable = fn
	r.mu.Unlock()
}

// NewRepo constructs a Repo bound to gitdir and remoteFile.
func NewRepo(gitdir, remoteFile string) *Repo {
	return &Repo{
		gitdir:     gitdir,
		remoteFile: remoteFile,
		blobCache:  map[string]string{},
	}
}

// WaitIdle waits until any in-flight git operation on this Repo has completed.
func (r *Repo) WaitIdle() {
	r.mu.Lock() // taking the lock is the wait: an operation in flight holds it
	defer r.mu.Unlock()
}

// ErrClosed is returned by every operation on a Repo after Close.
var ErrClosed = NewGitError(410, "This project was deleted.")

// Close waits for any in-flight operation and then refuses all further ones, so a checkpoint queued while
// its project is being deleted can't recreate the repository (or its remote file) after it is removed.
func (r *Repo) Close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
}

func (r *Repo) openLocked() (*git.Repository, error) {
	if _, err := os.Stat(filepath.Join(r.gitdir, "HEAD")); os.IsNotExist(err) {
		if err := os.MkdirAll(r.gitdir, 0o755); err != nil {
			return nil, err
		}
		repo, err := git.PlainInit(r.gitdir, true)
		if err != nil {
			return nil, err
		}
		headRef := plumbing.NewSymbolicReference(plumbing.HEAD, mainRefName)
		if err := repo.Storer.SetReference(headRef); err != nil {
			return nil, err
		}
		return repo, nil
	}
	return git.PlainOpen(r.gitdir)
}

func (r *Repo) headLocked(repo *git.Repository) (plumbing.Hash, bool) {
	if repo == nil {
		return plumbing.ZeroHash, false
	}
	ref, err := repo.Reference(mainRefName, true)
	if err != nil || ref == nil {
		return plumbing.ZeroHash, false
	}
	return ref.Hash(), true
}

// Head returns the current `refs/heads/main` commit OID, or "" if no commits exist yet.
func (r *Repo) Head() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return "", ErrClosed
	}
	if _, err := os.Stat(filepath.Join(r.gitdir, "HEAD")); os.IsNotExist(err) {
		return "", nil
	}
	repo, err := git.PlainOpen(r.gitdir)
	if err != nil {
		return "", nil
	}
	h, ok := r.headLocked(repo)
	if !ok {
		return "", nil
	}
	return h.String(), nil
}

func (r *Repo) blobLocked(text string) (string, error) {
	oids, err := r.blobsLocked([]string{text})
	if err != nil {
		return "", err
	}
	return oids[0], nil
}

func (r *Repo) blobsLocked(texts []string) ([]string, error) {
	oids := make([]string, len(texts))
	var todo []int

	r.cacheMu.Lock()
	for i, text := range texts {
		if hit, ok := r.blobCache[text]; ok {
			oids[i] = hit
		} else {
			todo = append(todo, i)
		}
	}
	r.cacheMu.Unlock()

	if len(todo) == 0 {
		return oids, nil
	}

	var dirMu sync.Mutex
	madeDirs := map[string]bool{}
	ensureDir := func(dir string) error {
		dirMu.Lock()
		defer dirMu.Unlock()
		if madeDirs[dir] {
			return nil
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		madeDirs[dir] = true
		return nil
	}

	for start := 0; start < len(todo); start += blobBatchSize {
		end := start + blobBatchSize
		if end > len(todo) {
			end = len(todo)
		}
		batch := todo[start:end]
		errs := make([]error, len(batch))
		var wg sync.WaitGroup
		sem := make(chan struct{}, 16)

		for bi, idx := range batch {
			wg.Add(1)
			go func(bi, idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				body := []byte(texts[idx])
				header := fmt.Sprintf("blob %d\x00", len(body))
				h := sha1.New()
				_, _ = h.Write([]byte(header))
				_, _ = h.Write(body)
				oid := hex.EncodeToString(h.Sum(nil))

				dir := filepath.Join(r.gitdir, "objects", oid[:2])
				file := filepath.Join(dir, oid[2:])
				if _, err := os.Stat(file); os.IsNotExist(err) {
					if err := ensureDir(dir); err != nil {
						errs[bi] = err
						return
					}
					var comp bytes.Buffer
					zw := zlibPool.Get().(*zlib.Writer)
					zw.Reset(&comp)
					_, _ = zw.Write([]byte(header))
					_, _ = zw.Write(body)
					err := zw.Close()
					zlibPool.Put(zw)
					if err != nil {
						errs[bi] = err
						return
					}
					var rb [4]byte
					_, _ = rand.Read(rb[:])
					tmp := fmt.Sprintf("%s.%d.%s.tmp", file, os.Getpid(), hex.EncodeToString(rb[:]))
					if err := os.WriteFile(tmp, comp.Bytes(), 0o644); err != nil {
						errs[bi] = err
						return
					}
					if err := fonts.RenameWithRetry(tmp, file, 8); err != nil {
						_ = os.Remove(tmp)
						errs[bi] = err
						return
					}
				}

				oids[idx] = oid
				r.cacheMu.Lock()
				if len(r.blobCache) > blobCacheCap {
					r.blobCache = map[string]string{}
				}
				r.blobCache[texts[idx]] = oid
				r.cacheMu.Unlock()
			}(bi, idx)
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return nil, err
			}
		}
	}

	return oids, nil
}

func treeSortKey(e object.TreeEntry) string {
	if e.Mode == filemode.Dir {
		return e.Name + "/"
	}
	return e.Name
}

func writeTreeLocked(repo *git.Repository, entries []object.TreeEntry) (plumbing.Hash, error) {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b object.TreeEntry) int {
		return strings.Compare(treeSortKey(a), treeSortKey(b))
	})
	tree := &object.Tree{Entries: sorted}
	eo := repo.Storer.NewEncodedObject()
	if err := tree.Encode(eo); err != nil {
		return plumbing.ZeroHash, err
	}
	return repo.Storer.SetEncodedObject(eo)
}

// writeFilesTreeLocked writes the trees for files (slash-separated path → blob) and returns the root tree.
func writeFilesTreeLocked(repo *git.Repository, files map[string]plumbing.Hash) (plumbing.Hash, error) {
	var entries []object.TreeEntry
	sub := map[string]map[string]plumbing.Hash{}
	for p, h := range files {
		dir, rest, nested := strings.Cut(p, "/")
		if !nested {
			entries = append(entries, object.TreeEntry{Name: p, Mode: filemode.Regular, Hash: h})
			continue
		}
		if sub[dir] == nil {
			sub[dir] = map[string]plumbing.Hash{}
		}
		sub[dir][rest] = h
	}
	for dir, inner := range sub {
		h, err := writeFilesTreeLocked(repo, inner)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		entries = append(entries, object.TreeEntry{Name: dir, Mode: filemode.Dir, Hash: h})
	}
	return writeTreeLocked(repo, entries)
}

// cleanReadablePath returns p as a safe relative path for a readable file, refusing the design data's own
// folder, the old layout's names, and anything git would reject (empty parts, ".", "..", ".git").
func cleanReadablePath(p string) (string, bool) {
	p = strings.Trim(strings.ReplaceAll(p, "\\", "/"), "/")
	if p == "" || p == legacyDocFile || p == legacyLayersDir || strings.HasPrefix(p, legacyLayersDir+"/") {
		return "", false
	}
	parts := strings.Split(p, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") || strings.ContainsRune(part, 0) {
			return "", false
		}
	}
	if strings.EqualFold(parts[0], dataDir) {
		return "", false
	}
	return p, true
}

func writeCommitLocked(repo *git.Repository, treeHash plumbing.Hash, parents []plumbing.Hash, msg string, when time.Time) (plumbing.Hash, error) {
	sig := object.Signature{
		Name:  authorName,
		Email: authorEmail,
		When:  when.UTC(),
	}
	c := &object.Commit{
		Author:       sig,
		Committer:    sig,
		Message:      msg,
		TreeHash:     treeHash,
		ParentHashes: parents,
	}
	eo := repo.Storer.NewEncodedObject()
	if err := c.Encode(eo); err != nil {
		return plumbing.ZeroHash, err
	}
	return repo.Storer.SetEncodedObject(eo)
}

func parseTimeSecondsFallback(iso string) time.Time {
	if iso != "" {
		if t, err := time.Parse(time.RFC3339Nano, iso); err == nil {
			return t.Truncate(time.Second)
		}
		if t, err := time.Parse(time.RFC3339, iso); err == nil {
			return t.Truncate(time.Second)
		}
	}
	return time.Now().UTC().Truncate(time.Second)
}

// Snapshot is the persisted document shape stored inside a checkpoint commit (`weft.json` + `nodes/<id>.json`).
type Snapshot struct {
	ID         string                     `json:"id"`
	Name       string                     `json:"name"`
	Pages      []string                   `json:"pages"`
	RootID     string                     `json:"rootId"`
	Nodes      map[string]*types.Layer    `json:"nodes"`
	RootCss    types.RootCss              `json:"rootCss"`
	Icons      map[string]types.Icon      `json:"icons"`
	Components map[string]types.Component `json:"components"`
}

// DocToSnapshot copies the checkpoint-relevant fields of a Doc (omitting volatile version and comments).
func DocToSnapshot(doc *types.Doc) Snapshot {
	if doc == nil {
		return Snapshot{
			Pages:      []string{},
			Nodes:      map[string]*types.Layer{},
			RootCss:    types.RootCss{Vars: map[string]string{}, Rules: []types.RootCssRule{}},
			Icons:      map[string]types.Icon{},
			Components: map[string]types.Component{},
		}
	}
	rc := doc.RootCss
	if rc.Vars == nil {
		rc.Vars = map[string]string{}
	}
	if rc.Rules == nil {
		rc.Rules = []types.RootCssRule{}
	}
	icons := doc.Icons
	if icons == nil {
		icons = map[string]types.Icon{}
	}
	comps := doc.Components
	if comps == nil {
		comps = map[string]types.Component{}
	}
	pages := doc.Pages
	if pages == nil {
		pages = []string{}
	}
	nodes := doc.Nodes
	if nodes == nil {
		nodes = map[string]*types.Layer{}
	}
	return Snapshot{
		ID:         doc.ID,
		Name:       doc.Name,
		Pages:      pages,
		RootID:     doc.RootID,
		Nodes:      nodes,
		RootCss:    rc,
		Icons:      icons,
		Components: comps,
	}
}

type weftJSONDoc struct {
	Format     int                        `json:"format"`
	ID         string                     `json:"id"`
	Name       string                     `json:"name"`
	Pages      []string                   `json:"pages"`
	RootID     string                     `json:"rootId"`
	RootCss    types.RootCss              `json:"rootCss"`
	Icons      map[string]types.Icon      `json:"icons"`
	Components map[string]types.Component `json:"components"`
}

// Commit saves snap as checkpoint cp on `refs/heads/main` and returns the commit SHA-1 hex OID.
func (r *Repo) Commit(cp types.Checkpoint, snap Snapshot) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return "", ErrClosed
	}

	repo, err := r.openLocked()
	if err != nil {
		return "", err
	}

	nodeIDs := make([]string, 0, len(snap.Nodes))
	for id := range snap.Nodes {
		nodeIDs = append(nodeIDs, id)
	}
	slices.Sort(nodeIDs)

	nodeTexts := make([]string, len(nodeIDs))
	for i, id := range nodeIDs {
		b, err := marshalJSONPretty(snap.Nodes[id])
		if err != nil {
			return "", err
		}
		nodeTexts[i] = string(b)
	}

	nodeOIDs, err := r.blobsLocked(nodeTexts)
	if err != nil {
		return "", err
	}

	files := map[string]plumbing.Hash{}
	for i, id := range nodeIDs {
		files[dataDir+"/"+dataLayersDir+"/"+id+".json"] = plumbing.NewHash(nodeOIDs[i])
	}

	rc := snap.RootCss
	if rc.Vars == nil {
		rc.Vars = map[string]string{}
	}
	if rc.Rules == nil {
		rc.Rules = []types.RootCssRule{}
	}
	icons := snap.Icons
	if icons == nil {
		icons = map[string]types.Icon{}
	}
	comps := snap.Components
	if comps == nil {
		comps = map[string]types.Component{}
	}
	pages := snap.Pages
	if pages == nil {
		pages = []string{}
	}
	docBytes, err := marshalJSONPretty(weftJSONDoc{
		Format:     formatVersion,
		ID:         snap.ID,
		Name:       snap.Name,
		Pages:      pages,
		RootID:     snap.RootID,
		RootCss:    rc,
		Icons:      icons,
		Components: comps,
	})
	if err != nil {
		return "", err
	}
	docOID, err := r.blobLocked(string(docBytes))
	if err != nil {
		return "", err
	}
	files[dataDir+"/"+dataDocFile] = plumbing.NewHash(docOID)

	if r.readable != nil {
		var paths, texts []string
		for _, f := range r.readable(cp, snap) {
			p, ok := cleanReadablePath(f.Path)
			if !ok {
				continue
			}
			if _, dup := files[p]; dup || slices.Contains(paths, p) {
				continue
			}
			paths = append(paths, p)
			texts = append(texts, string(f.Data))
		}
		oids, err := r.blobsLocked(texts)
		if err != nil {
			return "", err
		}
		for i, p := range paths {
			files[p] = plumbing.NewHash(oids[i])
		}
	}

	rootTreeHash, err := writeFilesTreeLocked(repo, files)
	if err != nil {
		return "", err
	}

	var parents []plumbing.Hash
	if headHash, ok := r.headLocked(repo); ok {
		parents = []plumbing.Hash{headHash}
	}

	commitHash, err := writeCommitLocked(repo, rootTreeHash, parents, commitMessage(cp), parseTimeSecondsFallback(cp.At))
	if err != nil {
		return "", err
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(mainRefName, commitHash)); err != nil {
		return "", err
	}
	return commitHash.String(), nil
}

// List returns all checkpoints reachable from `main`, ordered oldest-first by `At`.
func (r *Repo) List() ([]types.Checkpoint, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, ErrClosed
	}

	if _, err := os.Stat(filepath.Join(r.gitdir, "HEAD")); os.IsNotExist(err) {
		return []types.Checkpoint{}, nil
	}
	repo, err := git.PlainOpen(r.gitdir)
	if err != nil {
		return nil, err
	}
	headHash, ok := r.headLocked(repo)
	if !ok {
		return []types.Checkpoint{}, nil
	}

	seen := map[plumbing.Hash]bool{}
	queue := []plumbing.Hash{headHash}
	var out []types.Checkpoint
	for len(queue) > 0 {
		h := queue[0]
		queue = queue[1:]
		if seen[h] {
			continue
		}
		seen[h] = true
		c, err := repo.CommitObject(h)
		if err != nil {
			continue
		}
		if cp := ParseCommit(c); cp != nil {
			out = append(out, *cp)
		}
		for _, p := range c.ParentHashes {
			if !seen[p] {
				queue = append(queue, p)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b types.Checkpoint) int {
		return strings.Compare(a.At, b.At)
	})
	if out == nil {
		out = []types.Checkpoint{}
	}
	return out, nil
}

func (r *Repo) readBlobTextLocked(repo *git.Repository, oid string) ([]byte, error) {
	if len(oid) == 40 {
		loosePath := filepath.Join(r.gitdir, "objects", oid[:2], oid[2:])
		raw, err := os.ReadFile(loosePath)
		if err == nil {
			zr, zerr := zlib.NewReader(bytes.NewReader(raw))
			if zerr == nil {
				inflated, ierr := io.ReadAll(zr)
				_ = zr.Close()
				if ierr == nil {
					if nul := bytes.IndexByte(inflated, 0); nul >= 0 {
						return inflated[nul+1:], nil
					}
				}
			}
		} else if !os.IsNotExist(err) {
			return nil, err
		}
	}
	blob, err := repo.BlobObject(plumbing.NewHash(oid))
	if err != nil {
		return nil, err
	}
	rc, err := blob.Reader()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// Read restores the document Snapshot stored in commitOID.
func (r *Repo) Read(commitOID string) (Snapshot, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return Snapshot{}, ErrClosed
	}

	repo, err := git.PlainOpen(r.gitdir)
	if err != nil {
		return Snapshot{}, err
	}
	c, err := repo.CommitObject(plumbing.NewHash(commitOID))
	if err != nil {
		return Snapshot{}, err
	}
	tree, err := c.Tree()
	if err != nil {
		return Snapshot{}, err
	}
	// Format 2 keeps the design data in .weft/; older commits have weft.json and nodes/ at the top.
	docEntry, err := tree.FindEntry(dataDir + "/" + dataDocFile)
	nodesEntry, err2 := tree.FindEntry(dataDir + "/" + dataLayersDir)
	if err != nil || err2 != nil || docEntry == nil || nodesEntry == nil {
		docEntry, err = tree.FindEntry(legacyDocFile)
		nodesEntry, err2 = tree.FindEntry(legacyLayersDir)
	}
	if err != nil || err2 != nil || docEntry == nil || nodesEntry == nil {
		return Snapshot{}, NewGitError(422, "This checkpoint commit is not a weft snapshot")
	}

	docBytes, err := r.readBlobTextLocked(repo, docEntry.Hash.String())
	if err != nil {
		return Snapshot{}, err
	}
	var wd weftJSONDoc
	if err := json.Unmarshal(docBytes, &wd); err != nil {
		return Snapshot{}, err
	}
	if wd.Pages == nil {
		wd.Pages = []string{}
	}
	if wd.RootCss.Vars == nil {
		wd.RootCss.Vars = map[string]string{}
	}
	if wd.RootCss.Rules == nil {
		wd.RootCss.Rules = []types.RootCssRule{}
	}
	if wd.Icons == nil {
		wd.Icons = map[string]types.Icon{}
	}
	if wd.Components == nil {
		wd.Components = map[string]types.Component{}
	}

	nodesTree, err := object.GetTree(repo.Storer, nodesEntry.Hash)
	if err != nil {
		return Snapshot{}, err
	}

	nodes := make(map[string]*types.Layer, len(nodesTree.Entries))
	var nodesMu sync.Mutex
	entries := nodesTree.Entries
	for start := 0; start < len(entries); start += readBatchSize {
		end := start + readBatchSize
		if end > len(entries) {
			end = len(entries)
		}
		chunk := entries[start:end]
		errs := make([]error, len(chunk))
		var wg sync.WaitGroup
		sem := make(chan struct{}, 16)
		for ci, e := range chunk {
			wg.Add(1)
			go func(ci int, e object.TreeEntry) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				raw, err := r.readBlobTextLocked(repo, e.Hash.String())
				if err != nil {
					errs[ci] = err
					return
				}
				var layer types.Layer
				if err := json.Unmarshal(raw, &layer); err != nil {
					errs[ci] = err
					return
				}
				if layer.Children == nil {
					layer.Children = []string{}
				}
				if layer.Styles == nil {
					layer.Styles = types.StyleMap{}
				}
				if layer.Attrs == nil {
					layer.Attrs = types.StyleMap{}
				}
				id := strings.TrimSuffix(e.Name, ".json")
				nodesMu.Lock()
				nodes[id] = &layer
				nodesMu.Unlock()
			}(ci, e)
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return Snapshot{}, err
			}
		}
	}

	return Snapshot{
		ID:         wd.ID,
		Name:       wd.Name,
		Pages:      wd.Pages,
		RootID:     wd.RootID,
		Nodes:      nodes,
		RootCss:    wd.RootCss,
		Icons:      wd.Icons,
		Components: wd.Components,
	}, nil
}

// ----------------------------------------------------------------------------- remote

// ReadRemote returns the stored RemoteConfig, or nil if none is configured.
func (r *Repo) ReadRemote() (*RemoteConfig, error) {
	raw, err := os.ReadFile(r.remoteFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var cfg RemoteConfig
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.URL == "" {
		return nil, nil
	}
	return &cfg, nil
}

// PublicRemote returns the browser-safe RemoteStatus (omitting any secret token).
func (r *Repo) PublicRemote() (types.RemoteStatus, error) {
	cfg, err := r.ReadRemote()
	if err != nil || cfg == nil {
		return types.RemoteStatus{Connected: false}, err
	}
	return types.RemoteStatus{
		Connected:  true,
		URL:        cfg.URL,
		Username:   cfg.Username,
		HasToken:   cfg.Token != "",
		AutoPush:   cfg.AutoPush,
		LastPushAt: cfg.LastPushAt,
		LastPullAt: cfg.LastPullAt,
		LastError:  cfg.LastError,
	}, nil
}

// SetRemote updates and persists `.remote.json` with mode 0600, keeping the previous token if omitted for the same URL.
func (r *Repo) SetRemote(p SetRemoteParams) (types.RemoteStatus, error) {
	// Under the repo lock so it can't interleave with Push/Pull's read-modify-write of the same file.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return types.RemoteStatus{}, ErrClosed
	}
	prev, err := r.ReadRemote()
	if err != nil {
		return types.RemoteStatus{}, err
	}
	var cleanURL string
	if p.URL == nil {
		if prev != nil {
			cleanURL = prev.URL
		}
	} else {
		cleanURL, err = ValidateRemoteURL(*p.URL)
		if err != nil {
			return types.RemoteStatus{}, err
		}
	}
	if cleanURL == "" {
		return types.RemoteStatus{}, NewGitError(400, "A repository URL is required")
	}
	sameURL := prev != nil && cleanURL == prev.URL

	username := ""
	if p.Username != nil {
		username = strings.TrimSpace(*p.Username)
	}
	if username == "" && sameURL && prev != nil {
		username = prev.Username
	}
	if username == "" {
		username = DefaultUsername(cleanURL)
	}

	token := ""
	if p.Token == nil {
		if sameURL && prev != nil {
			token = prev.Token
		}
	} else {
		token = strings.TrimSpace(*p.Token)
	}

	autoPush := false
	if p.AutoPush != nil {
		autoPush = *p.AutoPush
	} else if prev != nil {
		autoPush = prev.AutoPush
	}

	var lastPushAt, lastPullAt *string
	if sameURL && prev != nil {
		lastPushAt = prev.LastPushAt
		lastPullAt = prev.LastPullAt
	}

	cfg := RemoteConfig{
		URL:        cleanURL,
		Username:   username,
		Token:      token,
		AutoPush:   autoPush,
		LastPushAt: lastPushAt,
		LastPullAt: lastPullAt,
	}
	data, err := marshalJSONPretty(cfg)
	if err != nil {
		return types.RemoteStatus{}, err
	}
	if err := writePrivate(r.remoteFile, data); err != nil {
		return types.RemoteStatus{}, err
	}
	return r.PublicRemote()
}

// ClearRemote deletes `.remote.json` and returns a disconnected status.
func (r *Repo) ClearRemote() (types.RemoteStatus, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return types.RemoteStatus{}, ErrClosed
	}
	if err := os.Remove(r.remoteFile); err != nil && !os.IsNotExist(err) {
		return types.RemoteStatus{}, err
	}
	return types.RemoteStatus{Connected: false}, nil
}

func (r *Repo) noteRemote(patch func(*RemoteConfig)) {
	cfg, err := r.ReadRemote()
	if err != nil || cfg == nil {
		return
	}
	patch(cfg)
	data, err := marshalJSONPretty(cfg)
	if err != nil {
		return
	}
	_ = writePrivate(r.remoteFile, data)
}

func (r *Repo) remoteOptsLocked() (*git.Repository, *RemoteConfig, transport.AuthMethod, error) {
	cfg, err := r.ReadRemote()
	if err != nil {
		return nil, nil, nil, err
	}
	if cfg == nil {
		return nil, nil, nil, NewGitError(400, "No git remote is connected to this project")
	}
	repo, err := r.openLocked()
	if err != nil {
		return nil, nil, nil, err
	}
	_ = repo.DeleteRemote("origin")
	if _, err := repo.CreateRemote(&config.RemoteConfig{
		Name:  "origin",
		URLs:  []string{cfg.URL},
		Fetch: []config.RefSpec{"+refs/heads/*:refs/remotes/origin/*"},
	}); err != nil {
		return nil, nil, nil, err
	}

	var auth transport.AuthMethod
	if cfg.Token != "" {
		user := cfg.Username
		if user == "" {
			user = DefaultUsername(cfg.URL)
		}
		auth = &githttp.BasicAuth{Username: user, Password: cfg.Token}
	}
	return repo, cfg, auth, nil
}

// Push uploads local `main` commits to the configured origin remote.
func (r *Repo) Push(ctx context.Context) (PushResult, error) {
	ctx, cancel := context.WithTimeout(ctx, RemoteTimeout)
	defer cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return PushResult{}, ErrClosed
	}

	repo, cfg, auth, err := r.remoteOptsLocked()
	if err != nil {
		return PushResult{}, err
	}
	headHash, ok := r.headLocked(repo)
	if !ok {
		return PushResult{Pushed: false, Reason: "No checkpoints to push yet"}, nil
	}

	err = repo.PushContext(ctx, &git.PushOptions{
		RemoteName: "origin",
		Auth:       auth,
		RefSpecs:   []config.RefSpec{config.RefSpec(fmt.Sprintf("%s:%s", mainRefName, mainRefName))},
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		ge := remoteError(err, "push", cfg.Token != "")
		r.noteRemote(func(c *RemoteConfig) {
			msg := ge.Message
			c.LastError = &msg
		})
		return PushResult{}, ge
	}

	at := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	r.noteRemote(func(c *RemoteConfig) {
		c.LastPushAt = &at
		c.LastError = nil
	})
	return PushResult{Pushed: true, Commit: headHash.String(), At: at}, nil
}

// Pull fetches origin's `main` branch and fast-forwards or creates a merge commit preserving local content.
func (r *Repo) Pull(ctx context.Context) (PullResult, error) {
	ctx, cancel := context.WithTimeout(ctx, RemoteTimeout)
	defer cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return PullResult{}, ErrClosed
	}

	repo, cfg, auth, err := r.remoteOptsLocked()
	if err != nil {
		return PullResult{}, err
	}

	trackingRef := plumbing.ReferenceName("refs/remotes/origin/" + branchName)
	err = repo.FetchContext(ctx, &git.FetchOptions{
		RemoteName: "origin",
		Auth:       auth,
		RefSpecs:   []config.RefSpec{config.RefSpec(fmt.Sprintf("+%s:%s", mainRefName, trackingRef))},
		Tags:       git.NoTags,
		Force:      true,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		var noRef git.NoMatchingRefSpecError
		if errors.Is(err, transport.ErrEmptyRemoteRepository) || errors.As(err, &noRef) || strings.Contains(strings.ToLower(err.Error()), "couldn't find remote ref") {
			at := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
			r.noteRemote(func(c *RemoteConfig) {
				c.LastPullAt = &at
				c.LastError = nil
			})
			return PullResult{Pulled: false, Mode: "empty-remote", Added: 0}, nil
		}
		ge := remoteError(err, "pull", cfg.Token != "")
		r.noteRemote(func(c *RemoteConfig) {
			msg := ge.Message
			c.LastError = &msg
		})
		return PullResult{}, ge
	}

	remoteRef, err := repo.Reference(trackingRef, true)
	at := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	done := func(mode string) (PullResult, error) {
		r.noteRemote(func(c *RemoteConfig) {
			c.LastPullAt = &at
			c.LastError = nil
		})
		var headPtr *string
		if h, ok := r.headLocked(repo); ok {
			s := h.String()
			headPtr = &s
		}
		return PullResult{
			Pulled: mode != "up-to-date" && mode != "empty-remote",
			Mode:   mode,
			Commit: headPtr,
		}, nil
	}

	if err != nil || remoteRef == nil {
		return done("empty-remote")
	}
	remoteHash := remoteRef.Hash()

	localHash, hasLocal := r.headLocked(repo)
	if !hasLocal {
		if err := repo.Storer.SetReference(plumbing.NewHashReference(mainRefName, remoteHash)); err != nil {
			return PullResult{}, err
		}
		return done("fast-forward")
	}
	if remoteHash == localHash {
		return done("up-to-date")
	}

	localCommit, err := repo.CommitObject(localHash)
	if err != nil {
		return PullResult{}, err
	}
	remoteCommit, err := repo.CommitObject(remoteHash)
	if err != nil {
		return PullResult{}, err
	}

	if remoteAncOfLocal, err := remoteCommit.IsAncestor(localCommit); err == nil && remoteAncOfLocal {
		return done("up-to-date")
	}
	if localAncOfRemote, err := localCommit.IsAncestor(remoteCommit); err == nil && localAncOfRemote {
		if err := repo.Storer.SetReference(plumbing.NewHashReference(mainRefName, remoteHash)); err != nil {
			return PullResult{}, err
		}
		return done("fast-forward")
	}

	mergeHash, err := writeCommitLocked(
		repo,
		localCommit.TreeHash,
		[]plumbing.Hash{localHash, remoteHash},
		"Bring in checkpoints from the remote\n",
		time.Now().UTC().Truncate(time.Second),
	)
	if err != nil {
		return PullResult{}, err
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(mainRefName, mergeHash)); err != nil {
		return PullResult{}, err
	}
	return done("merged")
}
