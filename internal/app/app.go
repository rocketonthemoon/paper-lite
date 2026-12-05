package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rocketonthemoon/weft/internal/assets"
	"github.com/rocketonthemoon/weft/internal/audit"
	"github.com/rocketonthemoon/weft/internal/cache"
	"github.com/rocketonthemoon/weft/internal/checkpoint"
	"github.com/rocketonthemoon/weft/internal/comments"
	"github.com/rocketonthemoon/weft/internal/components"
	"github.com/rocketonthemoon/weft/internal/designsystem"
	"github.com/rocketonthemoon/weft/internal/designtokens"
	"github.com/rocketonthemoon/weft/internal/export"
	"github.com/rocketonthemoon/weft/internal/fonts"
	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/linked"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/presence"
	"github.com/rocketonthemoon/weft/internal/preview"
	"github.com/rocketonthemoon/weft/internal/projects"
	"github.com/rocketonthemoon/weft/internal/renderer"
	"github.com/rocketonthemoon/weft/internal/types"
	"github.com/rocketonthemoon/weft/internal/wslock"
)

// DefaultProjectColors matches PROJECT_COLORS in server/index.ts.
var DefaultProjectColors = []string{"#9ad6a4", "#7aa7ff", "#f5b971", "#f4a7c3", "#c3b5f5"}

// Config configures a standalone weft App instance (no global state).
type Config struct {
	DataDir           string
	PublicURL         string
	Host              string
	Port              int
	Version           string
	AllowedHosts      []string
	PersistThrottleMs int // 0 defaults to 300; <0 disables coalescing (immediate disk writes)
	TabMeasureMs      int // 0 defaults to 500; <0 disables editor-tab CSS measurement
	ChromePath        string
	ChromeFlags       []string
	RenderIdle        time.Duration
	// NewRenderPage, when set, renders screenshots, audits and computed styles in this page instead of
	// headless Chrome (the desktop app's built-in web engine). See renderer.Opts.NewPage.
	NewRenderPage func(context.Context) (renderer.Page, error)
	StaticFS          fs.FS
	OnEvent           func(event string, data any)
	// VerifySnapshots compares every incrementally published snapshot with a full deep clone and panics on
	// a difference. Tests and the undo fuzzer turn it on; it costs a full clone per edit.
	VerifySnapshots bool
}

type tabMeasureWaiter struct {
	ch      chan map[string]any
	waiting int
	timer   *time.Timer
	done    bool
}

// App owns the active project document, persistence, history, presence, design system,
// components, comments, export/preview pipelines, headless renderer, and SSE hub.
type App struct {
	cfg          Config
	wsLock       *wslock.Lock // held from Start to Shutdown: one process per workspace folder
	allowedHosts map[string]struct{}

	SSE           *SSEHub
	Fonts         *fonts.FontLibrary
	Assets        *assets.AssetLibrary
	Projects      *projects.Store
	History       *history.Manager
	Presence      *presence.Manager
	Comments      *comments.Service
	DesignSystem  *designsystem.Service
	Components    *components.Engine
	Export        *export.Service
	Preview       *preview.Service
	Renderer      *renderer.Renderer
	Linked        *linked.Index
	ContentHasher *cache.ArtboardContentHasher
	AuditCache    *cache.LRUCache[map[string]any]

	docMu                 sync.Mutex
	state                 *types.Doc
	publishedState        atomic.Pointer[types.Doc]
	deferredLinkedParents map[string]struct{}

	fontsRev  atomic.Int64
	assetsRev atomic.Int64

	tabMu       sync.Mutex
	tabMeasures map[string]*tabMeasureWaiter
	tabSeq      atomic.Int64
}

// New constructs and wires an isolated App instance from cfg without touching package globals.
func New(cfg Config) (*App, error) {
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	if cfg.Port == 0 {
		cfg.Port = 3000
	}
	if cfg.PublicURL == "" {
		cfg.PublicURL = fmt.Sprintf("http://localhost:%d", cfg.Port)
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	if cfg.Version == "" {
		cfg.Version = "0.3.0"
	}
	persistMs := cfg.PersistThrottleMs
	if persistMs == 0 {
		persistMs = 300
	} else if persistMs < 0 {
		persistMs = 0
	}
	tabMeasureMs := cfg.TabMeasureMs
	if tabMeasureMs == 0 {
		tabMeasureMs = 500
	} else if tabMeasureMs < 0 {
		tabMeasureMs = 0
	}
	cfg.PersistThrottleMs = persistMs
	cfg.TabMeasureMs = tabMeasureMs

	allowed := map[string]struct{}{
		"localhost": {},
		"127.0.0.1": {},
		"[::1]":     {},
	}
	for _, h := range cfg.AllowedHosts {
		clean := strings.TrimSpace(strings.ToLower(h))
		if clean != "" {
			allowed[clean] = struct{}{}
		}
	}

	a := &App{
		cfg:           cfg,
		allowedHosts:  allowed,
		SSE:           NewSSEHub(cfg.OnEvent),
		Fonts:         fonts.NewLibrary(filepath.Join(cfg.DataDir, "fonts")),
		Assets:        assets.NewLibrary(filepath.Join(cfg.DataDir, "assets")),
		Linked:        linked.NewIndex(),
		ContentHasher: cache.NewArtboardContentHasher(),
		AuditCache:    cache.NewAuditCache[map[string]any](32, nil),
		tabMeasures:   map[string]*tabMeasureWaiter{},
	}

	// Helpers capturing `a`: note that doc-state callbacks are called while docMu is held,
	// whereas background timer callbacks read `a.PublishedState()`.
	getState := func() *types.Doc { return a.state }
	setState := func(doc *types.Doc) {
		a.state = doc
		a.publishSnapshotLocked()
	}
	isPage := func(id string) bool {
		return a.state != nil && slices.Contains(a.state.Pages, id)
	}
	safePageOf := func(id string) string {
		if a.state == nil {
			return ""
		}
		nodes := a.History.PeekNodes()
		if nodes == nil {
			nodes = a.state.Nodes
		}
		n := nodes[id]
		for n != nil && n.ParentID != nil && nodes[*n.ParentID] != nil {
			n = nodes[*n.ParentID]
		}
		if n != nil && isPage(n.ID) {
			return n.ID
		}
		return ""
	}
	persistFn := func(touchUpdatedAt bool) {
		a.publishSnapshotLocked()
		a.Projects.Persist(touchUpdatedAt)
	}

	a.Projects = projects.NewStore(projects.Deps{
		DataDir:           cfg.DataDir,
		PersistThrottleMs: persistMs,
		ProjectColors:     DefaultProjectColors,
		GetState:          getState,
		GetStateSnapshot:  a.PublishedState,
		SetState:          setState,
		GetProjectSessions: func() []types.ActivitySession {
			return a.History.GetProjectSessions()
		},
		GetPresenceSize: func() int {
			return a.Presence.PresenceCount()
		},
		StashHistoryOnClose: func(prevDoc *types.Doc) {
			a.History.StashHistoryOnClose(prevDoc)
		},
		PrepareProjectHistory: func(id string, doc *types.Doc) func() {
			return a.History.PrepareProjectHistory(id, doc)
		},
		DropClosedHistory: func(id string) {
			a.History.DropClosedHistory(id)
		},
		MakeCheckpointEntry: func(name string, auto bool, kind string, doc *types.Doc, historyID *string) types.Checkpoint {
			return a.History.MakeCheckpointEntry(name, auto, kind, doc, historyID)
		},
		CommitCheckpoint: func(projectID string, cp *types.Checkpoint, doc *types.Doc) <-chan string {
			return a.History.CommitCheckpoint(projectID, cp, doc)
		},
		OnProjectOpened: func(ctx context.Context) {
			a.Linked.Invalidate()
			a.Presence.ClearOnProjectSwitch(history.MCPFromContext(ctx) != nil)
		},
		Broadcast: func(source string) {
			a.publishSnapshotLocked()
			a.SSE.BroadcastState(source, a.state)
		},
		BroadcastPatch: func(source string, ids []string, baseVersion int) {
			a.publishSnapshotLocked()
			a.SSE.BroadcastPatch(source, a.state, ids, baseVersion)
		},
		SendEvent: a.SSE.SendEvent,
		SendHistory: func() {
			a.History.SendHistory()
		},
		SendActivity: func(immediate bool) {
			a.History.SendActivity(immediate)
		},
	})

	a.History = history.NewManager(history.Deps{
		GetState:             getState,
		GetStateSnapshot:     a.PublishedState,
		GetWorkspaceProjects: a.Projects.GetWorkspaceProjects,
		ProjectColors:        DefaultProjectColors,
		IsPage:               isPage,
		SafePageOf:           safePageOf,
		GetMCPStore:          history.MCPFromContext,
		GetPresenceSize: func() int {
			return a.Presence.PresenceCount()
		},
		DeleteAgentCursor: func(agentID string) bool {
			return a.Presence.DeleteAgentCursor(agentID)
		},
		EmitPresence: func(includeNodes bool) {
			a.Presence.EmitPresence(includeNodes)
		},
		TouchPresenceCtx: func(ctx context.Context, ids []string, verb, label string) {
			a.Presence.Touch(ctx, ids, verb, label)
		},
		RepoOf: func(id string) *checkpoint.Repo {
			repo, _ := a.Projects.RepoOf(id)
			return repo
		},
		HistoryLogFile: func(id string) string {
			p, _ := a.Projects.HistoryLogFile(id)
			return p
		},
		LegacyCheckpointFile: func(id string) string {
			p, _ := a.Projects.LegacyCheckpointFile(id)
			return p
		},
		PersistThrottleMs: persistMs,
		SessionsOf:        a.Projects.SessionsOf,
		SortedSessionsOf:  a.Projects.SortedSessionsOf,
		StoredSessions:    a.Projects.StoredSessions,
		CacheSessions:     a.Projects.CacheSessions,
		DeleteCachedSessions: func(id string) {
			a.Projects.DeleteCachedSessions(id)
		},
		SaveSessions: func(id string, list []types.ActivitySession) {
			_ = a.Projects.SaveSessions(id, list)
		},
		ScheduleLogAppend: func(id string, entry map[string]any) {
			_ = a.Projects.ScheduleLogAppend(id, entry)
		},
		QueueDisk:    a.Projects.QueueDisk,
		WriteAtomic:  projects.WriteAtomic,
		FlushWrites:  a.Projects.FlushWrites,
		LayerCountOf: projects.LayerCountOf,
		// History publishes the snapshot itself (Publish, before Persist), so these two don't re-clone it.
		Persist: func(touchUpdatedAt bool) { a.Projects.Persist(touchUpdatedAt) },
		Publish: a.publishPatchLocked,
		BroadcastPatch: func(source string, ids []string, baseVersion int) {
			a.SSE.BroadcastPatch(source, a.state, ids, baseVersion)
		},
		BroadcastPatchChanges: func(source string, ids []string, baseVersion int, rootCssChanged, componentsChanged bool) {
			a.SSE.BroadcastPatchChanges(source, a.state, ids, baseVersion, rootCssChanged, componentsChanged)
		},
		SendEvent: a.SSE.SendEvent,
		OpenProject: func(ctx context.Context, id, source string) (*types.Doc, error) {
			return a.Projects.OpenProject(ctx, id, source)
		},
	})

	a.Presence = presence.New(presence.Deps{
		GetState: a.PublishedState,
		IsPage: func(id string) bool {
			doc := a.PublishedState()
			return doc != nil && slices.Contains(doc.Pages, id)
		},
		GetMCPStore:          history.MCPFromContext,
		ProjectList:          func() any { return a.Projects.ProjectList() },
		ClearLiveMCPSessions: a.History.ClearLiveMCPSessions,
		SendEvent:            a.SSE.SendEvent,
	})

	a.DesignSystem = designsystem.New(designsystem.Deps{
		GetState:        getState,
		TouchNode:       a.History.TouchNode,
		TouchIcons:      a.History.TouchIcons,
		TouchComponents: a.History.TouchComponents,
		Mutate: func(ctx context.Context, source string, fn func(s *types.Doc) (any, error), meta map[string]any) (any, error) {
			var out any
			err := a.History.Mutate(ctx, source, func(s *types.Doc) error {
				res, err := fn(s)
				out = res
				return err
			}, editMetaFromMap(meta))
			return out, err
		},
		FlushWrites: func(context.Context) error {
			return a.Projects.FlushWrites()
		},
		ReadProject: func(_ context.Context, id string) (*types.Doc, error) {
			return a.Projects.ReadProject(id)
		},
	})

	a.Components = components.New(components.Deps{
		GetState:             getState,
		PeekNodes:            a.History.PeekNodes,
		TouchNode:            a.History.TouchNode,
		GetNode:              a.getNodeLocked,
		IsPage:               isPage,
		SafePageOf:           safePageOf,
		NestError:            a.nestErrorLocked,
		InsertChild:          a.insertChildLocked,
		NextArtboardPosition: a.nextArtboardPositionTupleLocked,
		DefinedClasses:       a.DesignSystem.DefinedClasses,
		Mutate: func(ctx context.Context, source string, fn func(s *types.Doc) (any, error), meta map[string]any) (any, error) {
			var out any
			err := a.History.Mutate(ctx, source, func(s *types.Doc) error {
				res, err := fn(s)
				out = res
				return err
			}, editMetaFromMap(meta))
			return out, err
		},
		SpecTag: specTag,
	})

	a.Comments = comments.New(comments.Deps{
		GetState: getState,
		GetHistory: func() ([]comments.TimelineSummary, int) {
			hs := a.History.GetHistoryState()
			out := make([]comments.TimelineSummary, len(hs.Timeline))
			for i, e := range hs.Timeline {
				out[i] = comments.TimelineSummary{
					ID:      e.ID,
					Source:  e.Source,
					Label:   e.Label,
					NodeIDs: e.NodeIDs,
				}
			}
			return out, hs.Cursor
		},
		GetNode:   a.getNodeLocked,
		IsPage:    isPage,
		PageOf:    a.safeOrErrPageOfLocked,
		Persist:   persistFn,
		SendEvent: a.SSE.SendEvent,
	})

	a.Export = export.New(export.Deps{
		GetState:    getState,
		GetSnapshot: a.PublishedState,
		GetFonts:    func() *fonts.FontLibrary { return a.Fonts },
		GetFontsRev: func() int { return int(a.fontsRev.Load()) },
		PublicURL:   cfg.PublicURL,
		ReadProject: func(_ context.Context, id string) (*types.Doc, error) {
			return a.Projects.ReadProject(id)
		},
		DataDir: cfg.DataDir,
	})
	a.Preview = preview.New(a.Export)
	// Checkpoint commits carry readable HTML screens, CSS and a README next to the design data, so a project
	// pushed to GitHub reads like a project. If the export fails, the commit just has the design data.
	a.Projects.SetReadableFiles(func(cp types.Checkpoint, snap checkpoint.Snapshot) []checkpoint.File {
		doc := &types.Doc{
			ID: snap.ID, Name: snap.Name, Pages: snap.Pages, RootID: snap.RootID, Nodes: snap.Nodes,
			RootCss: snap.RootCss, Icons: snap.Icons, Components: snap.Components,
		}
		entries, err := a.Export.RepoFiles(doc, cp.Name, cp.At)
		if err != nil {
			return nil
		}
		files := make([]checkpoint.File, 0, len(entries))
		for _, e := range entries {
			data := e.Data
			if e.IsText {
				data = []byte(e.Text)
			}
			files = append(files, checkpoint.File{Path: e.Name, Data: data})
		}
		return files
	})

	renderBase := "http://" + net.JoinHostPort(RenderHost(cfg.Host), strconv.Itoa(cfg.Port))
	a.Renderer = renderer.New(renderBase, renderer.Opts{
		ChromePath:   cfg.ChromePath,
		ChromeFlags:  cfg.ChromeFlags,
		IdleDuration: cfg.RenderIdle,
		NewPage:      cfg.NewRenderPage,
		ContentKey: func(ab string) (string, bool) {
			doc := a.PublishedState()
			if doc == nil {
				return "", false
			}
			return a.ContentHasher.KeyFor(doc, ab, int(a.fontsRev.Load()), int(a.assetsRev.Load())), true
		},
	})

	return a, nil
}

// RenderHost is the address headless Chrome uses to load /render pages from this server, given the host the
// server listens on. Wildcard and localhost listeners are reached over IPv4 loopback; a server bound to one
// specific address (::1, a LAN IP) is only reachable there, so Chrome must use that address too.
func RenderHost(listenHost string) string {
	h := strings.Trim(strings.TrimSpace(listenHost), "[]")
	switch strings.ToLower(h) {
	case "", "0.0.0.0", "::", "localhost":
		return "127.0.0.1"
	}
	return h
}

// Config returns the resolved App configuration.
func (a *App) Config() Config { return a.cfg }

// StaticFS returns the configured UI fs.FS, if any.
func (a *App) StaticFS() fs.FS { return a.cfg.StaticFS }

// FontsRev returns the current font library revision counter.
func (a *App) FontsRev() int { return int(a.fontsRev.Load()) }

// AssetsRev returns the current asset library revision counter.
func (a *App) AssetsRev() int { return int(a.assetsRev.Load()) }

// HostAllowed reports whether the HTTP Host header matches AllowedHosts.
func (a *App) HostAllowed(host string) bool {
	h := strings.TrimSpace(strings.ToLower(host))
	if h == "" {
		return false
	}
	if strings.HasPrefix(h, "[") {
		if idx := strings.LastIndex(h, "]"); idx != -1 {
			h = h[:idx+1]
		}
	} else if idx := strings.LastIndex(h, ":"); idx != -1 {
		h = h[:idx]
	}
	_, ok := a.allowedHosts[h]
	return ok
}

// OriginAllowed validates an Origin header against AllowedHosts.
func (a *App) OriginAllowed(origin string) (allowed bool, badOrigin bool) {
	if origin == "" || origin == "null" {
		return true, false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false, true
	}
	return a.HostAllowed(u.Host), false
}

// Start loads fonts, assets, and workspace from DataDir and starts the presence expiry loop.
func (a *App) Start(ctx context.Context) (err error) {
	if a.cfg.DataDir != "" {
		if err := os.MkdirAll(a.cfg.DataDir, 0o755); err != nil {
			return err
		}
		lock, err := wslock.Acquire(a.cfg.DataDir)
		if err != nil {
			return err
		}
		a.wsLock = lock
		defer func() {
			if err != nil {
				a.wsLock.Release()
				a.wsLock = nil
			}
		}()
	}
	if err := a.Fonts.Load(); err != nil {
		return err
	}
	if err := a.Assets.Load(); err != nil {
		return err
	}
	a.docMu.Lock()
	err = a.Projects.LoadWorkspace(ctx)
	if err == nil {
		var firstReal string
		for _, p := range a.Projects.GetWorkspaceProjects() {
			if !p.Placeholder {
				firstReal = p.ID
				break
			}
		}
		if firstReal != "" {
			a.Projects.DropPlaceholders(ctx, firstReal, "init")
		}
		a.publishSnapshotLocked()
	}
	a.docMu.Unlock()
	if err != nil {
		return err
	}
	a.Presence.Start()
	return nil
}

// Shutdown stops background timers/renderer and SSE streams first, then flushes pending git commits and writes.
func (a *App) Shutdown(context.Context) error {
	a.Renderer.Stop()
	a.SSE.CloseAll()
	a.Presence.Close()
	a.History.WaitForPendingCommits()
	errFlush := a.Projects.FlushWrites()
	a.History.Close()
	errProj := a.Projects.Close()
	a.wsLock.Release() // after the last write
	a.wsLock = nil
	if errFlush != nil {
		return errFlush
	}
	return errProj
}

// PublishedState returns an immutable deep snapshot of the active document safe for concurrent reads.
func (a *App) PublishedState() *types.Doc {
	return a.publishedState.Load()
}

// StateSnapshot returns an independent deep clone of the current document under docMu.
func (a *App) StateSnapshot() *types.Doc {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return cloneDoc(a.state)
}

// WithDoc executes fn while holding the exclusive document lock.
func (a *App) WithDoc(ctx context.Context, fn func(doc *types.Doc) error) error {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return fn(a.state)
}

func (a *App) publishSnapshotLocked() {
	if a.state == nil {
		a.publishedState.Store(nil)
		return
	}
	a.publishedState.Store(cloneDoc(a.state))
}

func cloneDoc(doc *types.Doc) *types.Doc {
	if doc == nil {
		return nil
	}
	snap := history.CloneSnapshot(doc)
	return &types.Doc{
		ID:         snap.ID,
		Name:       snap.Name,
		Version:    doc.Version,
		Pages:      snap.Pages,
		RootID:     snap.RootID,
		Nodes:      snap.Nodes,
		RootCss:    snap.RootCss,
		Icons:      snap.Icons,
		Components: snap.Components,
		Comments:   cloneComments(doc.Comments),
	}
}

// cloneComments deep-copies comment threads (typed; this used to be a JSON round trip on every publish).
func cloneComments(in []types.Comment) []types.Comment {
	if in == nil {
		return nil
	}
	out := make([]types.Comment, len(in))
	for i, c := range in {
		if c.DeletedInStep != nil {
			v := *c.DeletedInStep
			c.DeletedInStep = &v
		}
		c.PinTrail = slices.Clone(c.PinTrail)
		if c.Messages != nil {
			msgs := make([]types.CommentMessage, len(c.Messages))
			for j, m := range c.Messages {
				if m.LinkedStep != nil {
					ls := *m.LinkedStep
					m.LinkedStep = &ls
				}
				msgs[j] = m
			}
			c.Messages = msgs
		}
		out[i] = c
	}
	return out
}

// publishPatchLocked publishes the document after a history step whose changes patch describes, without
// deep-cloning the whole document: published snapshots are immutable, so the new one shares every unchanged
// layer (and unchanged rootCss / icons / components) with the previous one and clones only what the step
// changed. A nil patch, or a previous snapshot of another project, falls back to a full clone.
func (a *App) publishPatchLocked(p *types.Patch) {
	prev := a.publishedState.Load()
	st := a.state
	if p == nil || prev == nil || st == nil || prev.ID != st.ID {
		a.publishSnapshotLocked()
		return
	}
	nodes := maps.Clone(prev.Nodes)
	for id := range p.After.Nodes {
		if cur := st.Nodes[id]; cur != nil {
			nodes[id] = history.CloneLayer(cur)
		} else {
			delete(nodes, id)
		}
	}
	for id := range p.Before.Nodes { // same keys as After today; kept so a one-sided patch can't go stale
		if _, done := p.After.Nodes[id]; !done {
			if cur := st.Nodes[id]; cur != nil {
				nodes[id] = history.CloneLayer(cur)
			} else {
				delete(nodes, id)
			}
		}
	}
	rootCss, icons, comps := prev.RootCss, prev.Icons, prev.Components
	if bm, am := p.Before.Meta, p.After.Meta; bm != nil || am != nil {
		if (bm != nil && bm.RootCss != nil) || (am != nil && am.RootCss != nil) {
			rootCss = history.CloneRootCss(st.RootCss)
		}
		if (bm != nil && bm.Icons != nil) || (am != nil && am.Icons != nil) {
			icons = history.CloneIcons(st.Icons)
		}
		if (bm != nil && bm.Components != nil) || (am != nil && am.Components != nil) {
			comps = history.CloneComponents(st.Components)
		}
	}
	pages := slices.Clone(st.Pages)
	if pages == nil {
		pages = []string{}
	}
	snap := &types.Doc{
		ID:         st.ID,
		Name:       st.Name,
		Version:    st.Version,
		Pages:      pages,
		RootID:     st.RootID,
		Nodes:      nodes,
		RootCss:    rootCss,
		Icons:      icons,
		Components: comps,
		Comments:   cloneComments(st.Comments),
	}
	if a.cfg.VerifySnapshots {
		verifySnapshot(snap, cloneDoc(st))
	}
	a.publishedState.Store(snap)
}

// verifySnapshot panics when an incrementally built snapshot differs from a full clone of the document.
func verifySnapshot(got, want *types.Doc) {
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) == string(wb) {
		return
	}
	var diff []string
	for id, n := range want.Nodes {
		g, _ := json.Marshal(got.Nodes[id])
		w, _ := json.Marshal(n)
		if string(g) != string(w) {
			diff = append(diff, id)
		}
	}
	for id := range got.Nodes {
		if want.Nodes[id] == nil {
			diff = append(diff, id+" (deleted)")
		}
	}
	panic(fmt.Sprintf("weft: incremental snapshot differs from the document (nodes %v); a change bypassed the history tracker", diff))
}

func editMetaFromMap(meta map[string]any) *history.EditMeta {
	if meta == nil {
		return nil
	}
	out := &history.EditMeta{}
	if v, ok := meta["tool"].(string); ok {
		out.Tool = v
	}
	if v, ok := meta["target"].(string); ok {
		out.Target = v
	}
	if v, ok := meta["label"].(string); ok {
		out.Label = v
	}
	if v, ok := meta["artboard"].(string); ok {
		out.Artboard = v
	}
	if v, ok := meta["kind"].(string); ok {
		out.Kind = v
	}
	if ids, ok := meta["nodeIds"].([]string); ok {
		out.NodeIDs = slices.Clone(ids)
	}
	return out
}

// ---------------------------------------------------------------------------
// Fonts & Assets orchestration
// ---------------------------------------------------------------------------

// AddFontInput configures App.AddFont (Google font, file path upload, or uploaded data).
type AddFontInput struct {
	Source     string `json:"source,omitempty"`
	Family     string `json:"family,omitempty"`
	Axes       string `json:"axes,omitempty"`
	FilePath   string `json:"filePath,omitempty"`
	FileName   string `json:"fileName,omitempty"`
	Weight     *int   `json:"weight,omitempty"`
	Style      string `json:"style,omitempty"`
	DataBase64 string `json:"data,omitempty"`
}

// FontWithStack extends types.Font with the computed CSS font-family stack.
type FontWithStack struct {
	types.Font
	CSSFamily string `json:"cssFamily"`
	Warning   string `json:"warning,omitempty"`
}

// ListFonts returns loaded fonts annotated with CSS font-family stacks.
func (a *App) ListFonts() []FontWithStack {
	list := a.Fonts.List()
	out := make([]FontWithStack, len(list))
	for i, f := range list {
		out[i] = FontWithStack{
			Font:      f,
			CSSFamily: a.Fonts.Stack(f.Family),
		}
	}
	return out
}

// AddFont registers a Google font, copies a local font file, or decodes an uploaded font,
// bumps FontsRev, and emits a "fonts" SSE event.
func (a *App) AddFont(ctx context.Context, input AddFontInput) (FontWithStack, error) {
	var (
		entry   types.Font
		warning string
	)
	switch {
	case input.Source == "google" || (input.Family != "" && input.DataBase64 == "" && input.FilePath == ""):
		res, err := a.Fonts.AddGoogle(ctx, fonts.AddGoogleOptions{
			Family: input.Family,
			Axes:   input.Axes,
		})
		if err != nil {
			return FontWithStack{}, err
		}
		entry = res.Font
		warning = res.Warning
	case input.FilePath != "":
		f, err := a.Fonts.AddFromPath(input.FilePath, fonts.AddUploadOptions{
			Family:   input.Family,
			FileName: input.FileName,
			Weight:   input.Weight,
			Style:    input.Style,
		})
		if err != nil {
			return FontWithStack{}, err
		}
		entry = f
	default:
		f, err := a.Fonts.AddUpload(fonts.AddUploadOptions{
			Family:     input.Family,
			FileName:   input.FileName,
			Weight:     input.Weight,
			Style:      input.Style,
			DataBase64: input.DataBase64,
		})
		if err != nil {
			return FontWithStack{}, err
		}
		entry = f
	}
	rev := int(a.fontsRev.Add(1))
	a.SSE.SendEvent("fonts", map[string]any{
		"fonts": a.Fonts.List(),
		"v":     time.Now().UnixMilli(),
		"rev":   rev,
	})
	return FontWithStack{
		Font:      entry,
		CSSFamily: a.Fonts.Stack(entry.Family),
		Warning:   warning,
	}, nil
}

// RemoveFont deletes a registered font, bumps FontsRev, and emits a "fonts" SSE event.
func (a *App) RemoveFont(id string) (string, error) {
	f, err := a.Fonts.Remove(id)
	if err != nil {
		return "", err
	}
	rev := int(a.fontsRev.Add(1))
	a.SSE.SendEvent("fonts", map[string]any{
		"fonts": a.Fonts.List(),
		"v":     time.Now().UnixMilli(),
		"rev":   rev,
	})
	return f.Family, nil
}

// AddAssetInput configures App.AddAsset (from local path, remote URL, or base64 upload).
type AddAssetInput struct {
	FileName   string `json:"fileName,omitempty"`
	FilePath   string `json:"filePath,omitempty"`
	URL        string `json:"url,omitempty"`
	DataBase64 string `json:"dataBase64,omitempty"`
	Mime       string `json:"mime,omitempty"`
	Kind       string `json:"kind,omitempty"`
}

// AddAsset imports an asset into AssetLibrary and bumps AssetsRev.
func (a *App) AddAsset(ctx context.Context, input AddAssetInput) (types.Asset, error) {
	var (
		entry types.Asset
		err   error
	)
	switch {
	case input.FilePath != "":
		entry, err = a.Assets.AddFromPath(input.FilePath, input.Kind)
	case input.URL != "":
		entry, err = a.Assets.AddFromURL(ctx, input.URL, assets.AddFromURLOptions{
			FileName: input.FileName,
			Mime:     input.Mime,
			Kind:     input.Kind,
		})
	case input.DataBase64 != "":
		name := input.FileName
		if name == "" {
			name = "asset"
		}
		entry, err = a.Assets.AddUpload(assets.AddUploadOptions{
			FileName:   name,
			DataBase64: input.DataBase64,
			Mime:       input.Mime,
			Kind:       input.Kind,
		})
	default:
		return types.Asset{}, model.NewHttpError(400, "Provide url (http/https), filePath (a local file under the working, home or temp folder, or WEFT_IMPORT_ROOT), or dataBase64 (base64 of the file bytes)")
	}
	if err != nil {
		return types.Asset{}, err
	}
	a.assetsRev.Add(1)
	return entry, nil
}

// RemoveAsset deletes an uploaded asset and bumps AssetsRev.
func (a *App) RemoveAsset(id string) (types.Asset, error) {
	res, err := a.Assets.Remove(id)
	if err != nil {
		return types.Asset{}, err
	}
	a.assetsRev.Add(1)
	return res, nil
}

// ---------------------------------------------------------------------------
// Editor tab CSS measurement coordinator
// ---------------------------------------------------------------------------

// MeasureInTab asks any connected editor tab SSE clients to return computed styles for artboardID/nodeIDs.
// Returns nil without error if disabled, no editor clients are connected, or the tab times out.
func (a *App) MeasureInTab(ctx context.Context, artboardID string, nodeIDs, properties []string) map[string]any {
	return a.askTab(ctx, "measure", artboardID, time.Duration(a.cfg.TabMeasureMs)*time.Millisecond, map[string]any{
		"nodeIds":    nodeIDs,
		"properties": properties,
	})
}

// tabAuditTimeout bounds an editor-tab audit; it checks every layer, glyph and color, so it takes longer than a measure.
const tabAuditTimeout = 5 * time.Second

// AuditInTab runs the DOM audit (audit.BuildDomAuditFunction) in a connected editor tab, which answers only when
// its canvas shows exactly the published document at the artboard's own width. Used when headless rendering is
// unavailable. Returns nil if disabled, no editor tab is connected, none can answer, or they time out.
func (a *App) AuditInTab(ctx context.Context, opts audit.DomAuditOptions) map[string]any {
	if a.cfg.TabMeasureMs <= 0 {
		return nil
	}
	opts.LayerAttr = "data-node-id"
	return a.askTab(ctx, "audit", opts.ArtboardID, tabAuditTimeout, map[string]any{
		"script": audit.BuildDomAuditFunction(opts),
	})
}

// askTab sends an SSE event to every editor tab and waits for the first usable answer (see AnswerTabMeasure).
func (a *App) askTab(ctx context.Context, event, artboardID string, timeout time.Duration, fields map[string]any) map[string]any {
	waiting := a.SSE.EditorCount()
	if timeout <= 0 || waiting == 0 {
		return nil
	}
	doc := a.PublishedState()
	if doc == nil {
		return nil
	}
	id := fmt.Sprintf("m%d", a.tabSeq.Add(1))
	req := map[string]any{
		"id":         id,
		"projectId":  doc.ID,
		"version":    doc.Version,
		"fontsRev":   int(a.fontsRev.Load()),
		"artboardId": artboardID,
	}
	for k, v := range fields {
		req[k] = v
	}

	w := &tabMeasureWaiter{
		ch:      make(chan map[string]any, 1),
		waiting: waiting,
	}
	a.tabMu.Lock()
	w.timer = time.AfterFunc(timeout, func() {
		a.resolveTabMeasure(id, nil)
	})
	a.tabMeasures[id] = w
	a.tabMu.Unlock()

	a.SSE.SendEditorEvent(event, req)

	select {
	case res := <-w.ch:
		return res
	case <-ctx.Done():
		a.resolveTabMeasure(id, nil)
		return nil
	}
}

func (a *App) resolveTabMeasure(id string, result map[string]any) {
	a.tabMu.Lock()
	w, ok := a.tabMeasures[id]
	if !ok || w.done {
		a.tabMu.Unlock()
		return
	}
	w.done = true
	if w.timer != nil {
		w.timer.Stop()
	}
	delete(a.tabMeasures, id)
	a.tabMu.Unlock()

	w.ch <- result
}

// AnswerTabMeasure delivers a measurement response from an editor tab.
// Returns false if the measurement request already timed out or finished.
func (a *App) AnswerTabMeasure(id string, version int, result map[string]any) bool {
	doc := a.PublishedState()
	currentVersion := 0
	if doc != nil {
		currentVersion = doc.Version
	}

	a.tabMu.Lock()
	w, ok := a.tabMeasures[id]
	if !ok || w.done {
		a.tabMu.Unlock()
		return false
	}
	if result != nil && version == currentVersion {
		w.done = true
		if w.timer != nil {
			w.timer.Stop()
		}
		delete(a.tabMeasures, id)
		a.tabMu.Unlock()
		w.ch <- result
		return true
	}
	w.waiting--
	exhausted := w.waiting <= 0
	if exhausted {
		w.done = true
		if w.timer != nil {
			w.timer.Stop()
		}
		delete(a.tabMeasures, id)
	}
	a.tabMu.Unlock()

	if exhausted {
		w.ch <- nil
	}
	return true
}

// ---------------------------------------------------------------------------
// Project / History / Presence / DesignSystem / Components / Comments safe wrappers
// ---------------------------------------------------------------------------

// OpenProject opens project id under the document lock.
func (a *App) OpenProject(ctx context.Context, id, source string) (*types.Doc, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Projects.OpenProject(ctx, id, source)
}

// CreateProject creates a new project under the document lock.
func (a *App) CreateProject(ctx context.Context, name string, opts projects.CreateProjectOpts) (projects.ProjectRef, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Projects.CreateProject(ctx, name, opts)
}

// RenameProject renames a project under the document lock.
func (a *App) RenameProject(ctx context.Context, id, name, source string) (projects.ProjectRef, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Projects.RenameProject(id, name, source)
}

// DuplicateProject duplicates a project under the document lock.
func (a *App) DuplicateProject(ctx context.Context, id, name string) (projects.ProjectRef, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Projects.DuplicateProject(id, name)
}

// DeleteProject deletes a project under the document lock.
func (a *App) DeleteProject(ctx context.Context, id, source string) (string, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Projects.DeleteProject(ctx, id, source)
}

// StepHistory steps undo/redo under the document lock.
func (a *App) StepHistory(ctx context.Context, source, direction string) bool {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.StepHistory(source, direction)
}

// AgentHistoryStep performs an MCP agent-scoped undo or redo under the document lock.
func (a *App) AgentHistoryStep(ctx context.Context, direction string, includeUserEdits, includeOtherAgentsEdits bool) (history.AgentStepResult, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.AgentHistoryStep(ctx, direction, includeUserEdits, includeOtherAgentsEdits)
}

// JumpHistory jumps to a timeline index under the document lock.
func (a *App) JumpHistory(ctx context.Context, source string, targetIndex int) (history.JumpResult, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.JumpHistory(source, targetIndex)
}

// UndoLastAgentRun reverts the last agent session run under the document lock.
func (a *App) UndoLastAgentRun(ctx context.Context, source string) history.UndoLastRunResult {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.UndoLastAgentRun(source)
}

// RestoreCheckpoint restores a checkpoint for UI/API under the document lock.
func (a *App) RestoreCheckpoint(ctx context.Context, id, source string) (history.CheckpointRef, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.RestoreCheckpointByID(ctx, id, source)
}

// RestoreCheckpointForMCP restores a checkpoint for MCP with conflict guard under the document lock.
func (a *App) RestoreCheckpointForMCP(ctx context.Context, id string, force bool) (history.CheckpointRef, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.RestoreCheckpointForMCP(ctx, id, force)
}

// RevertActivitySession reverts an activity session under the document lock.
func (a *App) RevertActivitySession(ctx context.Context, sid, mode string, force bool, source string) (history.SessionRevertResult, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.RevertActivitySession(ctx, sid, mode, force, source)
}

// UpdateRootCss updates Root CSS tokens and rules under the document lock.
func (a *App) UpdateRootCss(ctx context.Context, opts designsystem.UpdateRootCssOptions, source string) (map[string]any, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.DesignSystem.UpdateRootCss(ctx, opts, source)
}

// ImportRootCss imports Root CSS (and optional icons/components) from another project under the document lock.
func (a *App) ImportRootCss(ctx context.Context, opts designsystem.ImportRootCssOptions, source string) (map[string]any, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.DesignSystem.ImportRootCss(ctx, opts, source)
}

// ApplyDesignTokens imports W3C design tokens into Root CSS under the document lock.
func (a *App) ApplyDesignTokens(ctx context.Context, opts designsystem.ApplyDesignTokensOptions, source string) (map[string]any, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.DesignSystem.ApplyDesignTokens(ctx, opts, source)
}

// RegisterIcons adds or updates SVG icons under the document lock.
func (a *App) RegisterIcons(ctx context.Context, opts designsystem.RegisterIconsOptions, source string) (map[string]any, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.DesignSystem.RegisterIcons(ctx, opts, source)
}

// DeleteIcon removes an SVG icon under the document lock.
func (a *App) DeleteIcon(ctx context.Context, name, source string) (map[string]any, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.DesignSystem.DeleteIcon(ctx, name, source)
}

// CreateComponent creates or updates a reusable component under the document lock.
func (a *App) CreateComponent(ctx context.Context, opts components.CreateOptions, source string) (components.CreateResult, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Components.Create(ctx, opts, source)
}

// InstantiateComponent instantiates a component under the document lock.
func (a *App) InstantiateComponent(ctx context.Context, opts components.InstantiateOptions, source string) (components.InstantiateResult, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Components.Instantiate(ctx, opts, source)
}

// UpdateComponent updates a component template and propagates changes to instances under the document lock.
func (a *App) UpdateComponent(ctx context.Context, opts components.UpdateOptions, source string) (components.UpdateResult, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Components.Update(ctx, opts, source)
}

// RemoveComponent deletes a component definition under the document lock.
func (a *App) RemoveComponent(ctx context.Context, opts components.RemoveOptions, source string) (components.RemoveResult, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Components.Remove(ctx, opts, source)
}

// Selection returns the UI selection filtered to layers still present in the open project.
func (a *App) Selection() presence.UISelection {
	sel := a.Presence.GetUISelection()
	doc := a.PublishedState()
	if doc == nil {
		sel.IDs = []string{}
		return sel
	}
	filtered := make([]string, 0, len(sel.IDs))
	for _, id := range sel.IDs {
		if doc.Nodes[id] != nil {
			filtered = append(filtered, id)
		}
	}
	sel.IDs = filtered
	return sel
}

// FocusNodes focuses node IDs in the editor UI, switching pages if the first node is on another page.
func (a *App) FocusNodes(ctx context.Context, ids []string, zoom bool) error {
	if len(ids) == 0 {
		a.SSE.SendEvent("focus", map[string]any{"ids": []string{}, "zoom": false})
		return nil
	}
	a.docMu.Lock()
	if err := a.requireDocLocked(); err != nil {
		a.docMu.Unlock()
		return err
	}
	page, err := a.pageOfLocked(ids[0])
	if err != nil {
		a.docMu.Unlock()
		return err
	}
	if page != a.state.RootID {
		if _, err := a.switchPageLocked(page, "mcp"); err != nil {
			a.docMu.Unlock()
			return err
		}
	}
	a.docMu.Unlock()
	a.SSE.SendEvent("focus", map[string]any{"ids": ids, "zoom": zoom})
	return nil
}

// LastHistoryID returns the most recent timeline entry ID, or nil when empty.
func (a *App) LastHistoryID() *string {
	hs := a.History.GetHistoryState()
	if len(hs.Timeline) == 0 {
		return nil
	}
	id := hs.Timeline[len(hs.Timeline)-1].ID
	return &id
}

// ExportCode renders a node/page as standalone "jsx" or "html" under docMu.
func (a *App) ExportCode(format, nodeID string) (string, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Export.ExportCode(format, nodeID)
}

// OpenCommentCount returns the number of agent-visible unresolved comments.
func (a *App) OpenCommentCount() int {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Comments.OpenCommentCount()
}

// MCPGetComments lists reviewer comments for MCP under docMu.
func (a *App) MCPGetComments(opts comments.MCPGetCommentsOptions) []map[string]any {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Comments.MCPGetComments(opts)
}

// ReplyComment appends a reply to a comment thread under docMu.
func (a *App) ReplyComment(id string, opts comments.ReplyOptions) (comments.ReplyResult, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Comments.ReplyComment(id, opts)
}

// UpdateComment updates comment thread status/visibility under docMu.
func (a *App) UpdateComment(id string, opts comments.UpdateOptions) (types.Comment, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Comments.UpdateComment(id, opts)
}

// ListComments lists comments under docMu.
func (a *App) ListComments(opts comments.ListOptions) []types.Comment {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Comments.ListComments(opts)
}

// AddComment attaches a new comment thread under docMu.
func (a *App) AddComment(opts comments.AddCommentOptions) (types.Comment, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Comments.AddComment(opts)
}

// DeleteComment removes a comment thread under docMu.
func (a *App) DeleteComment(id string) error {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.Comments.DeleteComment(id)
}

// MCPReplyComment enforces agent visibility and replies to a comment thread under docMu.
func (a *App) MCPReplyComment(ctx context.Context, id, text string, linkStep, reopen bool) (comments.ReplyResult, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	if _, err := a.Comments.AgentVisibleComment(id); err != nil {
		return comments.ReplyResult{}, err
	}
	author, color := "Agent", ""
	if store := history.MCPFromContext(ctx); store != nil && store.Agent != nil {
		if store.Agent.Name != "" {
			author = store.Agent.Name
		}
		color = store.Agent.Color
	}
	return a.Comments.ReplyComment(id, comments.ReplyOptions{
		Text:     text,
		Author:   author,
		Color:    color,
		LinkStep: linkStep,
		Reopen:   reopen,
	})
}

// SaveCheckpoint creates and commits a named checkpoint under docMu.
func (a *App) SaveCheckpoint(name string, auto bool, kind string) types.Checkpoint {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.CreateCheckpoint(name, auto, kind)
}

// GitStatus returns remote sync status, branch, and checkpoint count.
func (a *App) GitStatus() (history.GitStatusResponse, error) {
	return a.History.GitStatus()
}

// GitPush pushes checkpoints to the active project's connected git remote.
func (a *App) GitPush(ctx context.Context) (checkpoint.PushResult, error) {
	return a.History.GitPush(ctx)
}

// GitPull pulls checkpoints from the active project's connected git remote.
func (a *App) GitPull(ctx context.Context) (history.GitPullResponse, error) {
	return a.History.GitPull(ctx)
}

// LinkedSiblings returns the IDs of all other linked artboards sharing artboardID's group.
func (a *App) LinkedSiblings(doc *types.Doc, artboardID string) []string {
	if doc == nil {
		return nil
	}
	ab := doc.Nodes[artboardID]
	if ab == nil || ab.LinkedGroupID == "" {
		return nil
	}
	var out []string
	for _, pid := range doc.Pages {
		page := doc.Nodes[pid]
		if page == nil {
			continue
		}
		for _, cid := range page.Children {
			if cid != artboardID {
				if sib := doc.Nodes[cid]; sib != nil && sib.LinkedGroupID == ab.LinkedGroupID {
					out = append(out, cid)
				}
			}
		}
	}
	return out
}

// ProjectPreview returns the cached card thumbnail preview data for project id.
func (a *App) ProjectPreview(id string) (projects.PreviewData, error) {
	// No docMu: the store reads the open project from the published snapshot, other projects from disk.
	return a.Projects.ProjectPreview(id)
}

// ReplaceState validates raw project JSON via NormalizeProject and replaces pages/rootId/nodes atomically.
func (a *App) ReplaceState(ctx context.Context, raw map[string]any, source string, rawJSON ...[]byte) (*types.Doc, error) {
	if source == "" {
		source = "api"
	}
	a.docMu.Lock()
	defer a.docMu.Unlock()

	stateName := ""
	stateID := ""
	if a.state != nil {
		stateID = a.state.ID
		stateName = a.state.Name
	}
	var rj []byte
	if len(rawJSON) > 0 {
		rj = rawJSON[0]
	}
	warnings := []string{}
	next, err := model.NormalizeProject(raw, model.NormalizeOptions{
		ID:       stateID,
		Name:     stateName,
		Warnings: &warnings,
		RawJSON:  rj,
	})
	if err != nil {
		return nil, err
	}
	err = a.History.Mutate(ctx, source, func(s *types.Doc) error {
		prevNodes := s.Nodes
		s.Pages = slices.Clone(next.Pages)
		s.RootID = next.RootID
		s.Nodes = next.Nodes
		a.History.MarkNodesReplaced(prevNodes)
		a.Linked.Invalidate()
		return nil
	}, &history.EditMeta{Tool: "Replace state", Target: stateName})
	if err != nil {
		return nil, err
	}
	return a.PublishedState(), nil
}

// PreviewFrameHTML builds /preview/:id/frame HTML under docMu.
func (a *App) PreviewFrameHTML(id string, fill bool) (string, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	ab, err := a.artboardOfLocked(id)
	if err != nil {
		return "", err
	}
	node := a.state.Nodes[ab]
	if node == nil {
		return "", model.NewHttpError(404, fmt.Sprintf(`Artboard %q not found`, id))
	}
	return a.Preview.PreviewFrameHTML(ab, node.Name, a.state.Name, fill)
}

// PreviewShellHTML builds /preview/:id shell HTML under docMu.
func (a *App) PreviewShellHTML(id string) (string, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	ab, err := a.artboardOfLocked(id)
	if err != nil {
		return "", err
	}
	node := a.state.Nodes[ab]
	if node == nil {
		return "", model.NewHttpError(404, fmt.Sprintf(`Artboard %q not found`, id))
	}
	w, _ := a.artboardSizeLocked(ab)
	pageID, _ := a.pageOfLocked(ab)
	pageBG := "#eef2f6"
	if p := a.state.Nodes[pageID]; p != nil {
		if bg := strings.TrimSpace(p.Styles["backgroundColor"]); bg != "" {
			pageBG = bg
		}
	}
	return a.Preview.PreviewShellHTML(ab, node.Name, a.state.Name, int(w), pageBG), nil
}

// RenderPageHTML builds /render/:id HTML for headless Chromium capture under docMu.
func (a *App) RenderPageHTML(id string, width *int) (string, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	ab, err := a.artboardOfLocked(id)
	if err != nil {
		return "", err
	}
	return a.Preview.RenderPageHTML(ab, width)
}

// ExportProjectZIP builds the project ZIP archive from the published snapshot (or, for another project,
// from disk) without holding docMu: an export of a large project with many assets no longer stalls every
// edit and MCP call while it zips.
func (a *App) ExportProjectZIP(ctx context.Context, projectID, format string) (export.ZipResult, error) {
	if projectID == "" {
		if doc := a.PublishedState(); doc != nil {
			projectID = doc.ID
		}
	}
	return a.Export.ExportProjectZIP(ctx, projectID, format)
}

// AddAssetUpload stores a decoded binary asset upload and bumps AssetsRev.
func (a *App) AddAssetUpload(opts assets.AddUploadOptions) (types.Asset, error) {
	entry, err := a.Assets.AddUpload(opts)
	if err != nil {
		return types.Asset{}, err
	}
	a.assetsRev.Add(1)
	return entry, nil
}

// HistoryPayload returns the GET /api/history payload safely under docMu.
func (a *App) HistoryPayload() types.HistoryState {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.HistoryPayload()
}

// FindHistoryIndex locates an entry index by ID under docMu.
func (a *App) FindHistoryIndex(id string) int {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.FindHistoryIndex(id)
}

// SearchHistory queries persistent history entries under docMu.
func (a *App) SearchHistory(opts history.SearchHistoryOpts) (history.SearchHistoryResult, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.SearchHistory(opts)
}

// PublicCheckpoints returns the public checkpoint list under docMu.
func (a *App) PublicCheckpoints(f history.CheckpointFilter) []types.Checkpoint {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.PublicCheckpoints(f)
}

// AllActivitySessions returns workspace-wide recent sessions under docMu.
func (a *App) AllActivitySessions() []types.ActivitySession {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.AllActivitySessions()
}

// GitConnect updates the active project's remote config under docMu.
func (a *App) GitConnect(p checkpoint.SetRemoteParams) (types.RemoteStatus, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.GitConnect(p)
}

// GitDisconnect removes the active project's remote config under docMu.
func (a *App) GitDisconnect() (types.RemoteStatus, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.History.GitDisconnect()
}

// SetUISelectionFiltered filters ids to existing nodes (max 200) and updates Presence UI selection.
func (a *App) SetUISelectionFiltered(ids []string) presence.UISelection {
	doc := a.PublishedState()
	filtered := make([]string, 0, min(len(ids), 200))
	if doc != nil {
		for _, id := range ids {
			if id != "" && doc.Nodes[id] != nil {
				filtered = append(filtered, id)
				if len(filtered) >= 200 {
					break
				}
			}
		}
	}
	return a.Presence.SetUISelection(filtered)
}

// GetRootCss returns the active project's root CSS payload under docMu.
func (a *App) GetRootCss(opts designsystem.GetRootCssOptions) (map[string]any, error) {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.DesignSystem.GetRootCss(opts, a.state)
}

// ListIcons returns the active project's registered icons under docMu.
func (a *App) ListIcons() []designsystem.IconSummary {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return a.DesignSystem.ListIcons(a.state)
}

// ExportDesignTokens exports W3C design tokens for the active project under docMu.
func (a *App) ExportDesignTokens() map[string]any {
	a.docMu.Lock()
	defer a.docMu.Unlock()
	return designtokens.ExportDesignTokens(a.state)
}
