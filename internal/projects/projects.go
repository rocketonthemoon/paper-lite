// Package projects manages weft's workspace index (workspace.json), project CRUD,
// preview snapshots, serialized disk write queue, and throttled file persistence.
package projects

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rocketonthemoon/weft/internal/checkpoint"
	"github.com/rocketonthemoon/weft/internal/fonts"
	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

// PreviewData holds the lightweight subtree snapshot used for project gallery thumbnails.
type PreviewData struct {
	BG      string                  `json:"bg"`
	RootIDs []string                `json:"rootIds"`
	Nodes   map[string]*types.Layer `json:"nodes"`
	RootCss types.RootCss           `json:"rootCss"`
}

// ProjectListItem extends ProjectMeta with runtime active and agentEditing flags.
type ProjectListItem struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	AccentColor  string `json:"accentColor,omitempty"`
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
	Placeholder  bool   `json:"placeholder,omitempty"`
	Layers       *int   `json:"layers,omitempty"`
	Artboards    *int   `json:"artboards,omitempty"`
	Pages        *int   `json:"pages,omitempty"`
	BG           string `json:"bg,omitempty"`
	Active       bool   `json:"active"`
	AgentEditing bool   `json:"agentEditing"`
}

// ProjectRef identifies a created/renamed/duplicated project.
type ProjectRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// CreateProjectOpts configures Store.CreateProject.
type CreateProjectOpts struct {
	Open        *bool // nil defaults to true
	Source      string
	Placeholder bool
}

// Deps injects runtime state and history/broadcast hooks into Store (no global state).
type Deps struct {
	DataDir               string
	PersistThrottleMs     int
	ProjectColors         []string
	GetState              func() *types.Doc
	GetStateSnapshot      func() *types.Doc // optional immutable snapshot for background timer flushes
	SetState              func(doc *types.Doc)
	GetProjectSessions    func() []types.ActivitySession
	GetPresenceSize       func() int
	StashHistoryOnClose   func(prevDoc *types.Doc)
	PrepareProjectHistory func(id string, doc *types.Doc) func()
	DropClosedHistory     func(id string)
	MakeCheckpointEntry   func(name string, auto bool, kind string, doc *types.Doc, historyID *string) types.Checkpoint
	CommitCheckpoint      func(projectID string, cp *types.Checkpoint, doc *types.Doc) <-chan string
	OnProjectOpened       func(ctx context.Context)
	Broadcast             func(source string)
	BroadcastPatch        func(source string, ids []string, baseVersion int)
	SendEvent             func(event string, data any)
	SendHistory           func()
	SendActivity          func(immediate bool)
}

type pendingWrite struct {
	file    string
	getText func() ([]byte, bool)
}

type cachedPreview struct {
	key  string
	data PreviewData
}

// Store owns workspace persistence, throttled writes, session caches, and per-project repos.
type Store struct {
	deps          Deps
	projectsDir   string
	workspaceFile string
	legacyFile    string

	mu                       sync.Mutex
	workspace                types.Workspace
	sessionsCache            map[string][]types.ActivitySession
	sortedSessionsCache      map[string][]types.ActivitySession
	sessionsGen              map[string]int
	repos                    map[string]*checkpoint.Repo
	readable                 func(types.Checkpoint, checkpoint.Snapshot) []checkpoint.File
	deleted                  map[string]bool // ids deleted this run: RepoOf refuses them
	pendingWrites            map[string]pendingWrite
	pendingLogLines          map[string][]string
	previewCache             map[string]cachedPreview
	previewOrder             []string
	dirtySummaryProjectID    string
	pendingProjectsBroadcast bool
	flushTimer               *time.Timer
	closed                   bool

	diskMu            sync.Mutex // serializes all disk writes & project directory removals
	lastWorkspaceJSON []byte     // what the last successful workspace.json write held; guarded by diskMu
	wg                sync.WaitGroup
}

// NewStore creates a project Store bound to deps (zero global singletons).
func NewStore(deps Deps) *Store {
	if len(deps.ProjectColors) == 0 {
		deps.ProjectColors = []string{"#9ad6a4", "#7aa7ff", "#f5b971", "#f4a7c3", "#c3b5f5"}
	}
	return &Store{
		deps:                deps,
		projectsDir:         filepath.Join(deps.DataDir, "projects"),
		workspaceFile:       filepath.Join(deps.DataDir, "workspace.json"),
		legacyFile:          filepath.Join(deps.DataDir, "canvas.json"),
		workspace:           types.Workspace{ActiveProjectID: nil, Projects: []types.ProjectMeta{}},
		sessionsCache:       map[string][]types.ActivitySession{},
		sortedSessionsCache: map[string][]types.ActivitySession{},
		sessionsGen:         map[string]int{},
		repos:               map[string]*checkpoint.Repo{},
		deleted:             map[string]bool{},
		pendingWrites:       map[string]pendingWrite{},
		pendingLogLines:     map[string][]string{},
		previewCache:        map[string]cachedPreview{},
	}
}

// Close flushes pending writes, stops timers, and waits for in-flight flush jobs.
func (s *Store) Close() error {
	err := s.FlushWrites()
	s.mu.Lock()
	s.closed = true
	s.stopFlushTimerLocked()
	s.mu.Unlock()
	s.wg.Wait()
	return err
}

func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func intPtr(v int) *int { return &v }

func cloneSessionSlice(in []types.ActivitySession) []types.ActivitySession {
	out := make([]types.ActivitySession, len(in))
	for i, sess := range in {
		cp := sess
		if sess.ToolCounts != nil {
			cp.ToolCounts = maps.Clone(sess.ToolCounts)
		}
		if sess.Title != nil {
			v := *sess.Title
			cp.Title = &v
		}
		if sess.CheckpointID != nil {
			v := *sess.CheckpointID
			cp.CheckpointID = &v
		}
		out[i] = cp
	}
	return out
}

func (s *Store) invalidateSortedSessionsLocked(id string) {
	delete(s.sortedSessionsCache, id)
	s.sessionsGen[id]++
}

// GetWorkspaceProjects returns a snapshot slice of workspace project metadata.
func (s *Store) GetWorkspaceProjects() []types.ProjectMeta {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.workspace.Projects)
}

// CacheSessions caches the session list for project id while another project is opened.
func (s *Store) CacheSessions(id string, list []types.ActivitySession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessionsCache[id] = cloneSessionSlice(list)
	s.invalidateSortedSessionsLocked(id)
}

// DeleteCachedSessions evicts cached sessions for project id.
func (s *Store) DeleteCachedSessions(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessionsCache, id)
	s.invalidateSortedSessionsLocked(id)
}

func validProjectID(id string) error {
	if !model.IDRe.MatchString(id) {
		return model.NewHttpError(400, "Invalid project id")
	}
	return nil
}

// ProjectFile returns the `<id>.json` path for a validated project ID.
func (s *Store) ProjectFile(id string) (string, error) {
	if err := validProjectID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.projectsDir, id+".json"), nil
}

// LegacyCheckpointFile returns the legacy `<id>.checkpoints.json` path.
func (s *Store) LegacyCheckpointFile(id string) (string, error) {
	if err := validProjectID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.projectsDir, id+".checkpoints.json"), nil
}

// RepoDir returns the bare git repo path `<id>.git`.
func (s *Store) RepoDir(id string) (string, error) {
	if err := validProjectID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.projectsDir, id+".git"), nil
}

// RemoteFile returns the private `<id>.remote.json` path.
func (s *Store) RemoteFile(id string) (string, error) {
	if err := validProjectID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.projectsDir, id+".remote.json"), nil
}

// SessionsFile returns the `<id>.sessions.json` path.
func (s *Store) SessionsFile(id string) (string, error) {
	if err := validProjectID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.projectsDir, id+".sessions.json"), nil
}

// HistoryLogFile returns the `<id>.history.jsonl` path.
func (s *Store) HistoryLogFile(id string) (string, error) {
	if err := validProjectID(id); err != nil {
		return "", err
	}
	return filepath.Join(s.projectsDir, id+".history.jsonl"), nil
}

// SetReadableFiles sets the readable files every project's checkpoint commits carry (see
// checkpoint.Repo.SetReadableFiles), for repos opened already and later.
func (s *Store) SetReadableFiles(fn func(types.Checkpoint, checkpoint.Snapshot) []checkpoint.File) {
	s.mu.Lock()
	s.readable = fn
	repos := make([]*checkpoint.Repo, 0, len(s.repos))
	for _, r := range s.repos {
		repos = append(repos, r)
	}
	s.mu.Unlock()
	for _, r := range repos {
		r.SetReadableFiles(fn)
	}
}

// RepoOf returns the shared CheckpointRepo instance for project id.
func (s *Store) RepoOf(id string) (*checkpoint.Repo, error) {
	repoDir, err := s.RepoDir(id)
	if err != nil {
		return nil, err
	}
	remoteFile, err := s.RemoteFile(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.repos[id]; r != nil {
		return r, nil
	}
	if s.deleted[id] {
		return nil, checkpoint.ErrClosed // a late checkpoint for a deleted project must not recreate its repo
	}
	r := checkpoint.NewRepo(repoDir, remoteFile)
	if s.readable != nil {
		r.SetReadableFiles(s.readable)
	}
	s.repos[id] = r
	return r, nil
}

// MetaOf looks up ProjectMeta for id or returns a 404 HttpError with "did you mean" hints.
func (s *Store) MetaOf(id string) (types.ProjectMeta, error) {
	s.mu.Lock()
	list := slices.Clone(s.workspace.Projects)
	s.mu.Unlock()

	for _, p := range list {
		if p.ID == id {
			return p, nil
		}
	}
	items := make([]model.NamedItem, len(list))
	for i, p := range list {
		items[i] = model.NamedItem{ID: p.ID, Name: p.Name}
	}
	return types.ProjectMeta{}, model.NewHttpError(404, fmt.Sprintf(`Project "%s" not found%s`, id, model.DidYouMean("project", id, items)))
}

// WriteAtomic writes data via a unique sibling temp file and renames with retry into place.
func WriteAtomic(file string, data []byte) error {
	return fonts.WriteFileAtomic(file, data, 0o644)
}

// QueueDisk serializes disk write/delete operations so files are never concurrently modified.
func (s *Store) QueueDisk(job func() error) error {
	s.diskMu.Lock()
	defer s.diskMu.Unlock()
	return job()
}

// LayerCountOf returns the number of non-page layers in doc.
func LayerCountOf(doc *types.Doc) int {
	if doc == nil {
		return 0
	}
	cnt := len(doc.Nodes) - len(doc.Pages)
	if cnt < 0 {
		return 0
	}
	return cnt
}

func projectSummary(doc *types.Doc) (pages, artboards, layers int, bg string) {
	bg = "#eef2f6"
	if doc == nil {
		return 0, 0, 0, bg
	}
	pages = len(doc.Pages)
	for _, pid := range doc.Pages {
		if p := doc.Nodes[pid]; p != nil {
			artboards += len(p.Children)
		}
	}
	layers = LayerCountOf(doc)
	if root := doc.Nodes[doc.RootID]; root != nil {
		if b := root.Styles["backgroundColor"]; b != "" {
			bg = b
		}
	}
	return pages, artboards, layers, bg
}

func applySummary(m *types.ProjectMeta, doc *types.Doc) {
	pages, artboards, layers, bg := projectSummary(doc)
	m.Pages = intPtr(pages)
	m.Artboards = intPtr(artboards)
	m.Layers = intPtr(layers)
	m.BG = bg
}

func (s *Store) stateForBg() *types.Doc {
	if s.deps.GetStateSnapshot != nil {
		return s.deps.GetStateSnapshot()
	}
	if s.deps.GetState != nil {
		return s.deps.GetState()
	}
	return nil
}

func (s *Store) refreshActiveProjectMeta() {
	state := s.stateForBg()
	s.mu.Lock()
	defer s.mu.Unlock()
	if state == nil || s.dirtySummaryProjectID != state.ID {
		s.dirtySummaryProjectID = ""
		return
	}
	for i := range s.workspace.Projects {
		if s.workspace.Projects[i].ID == state.ID {
			applySummary(&s.workspace.Projects[i], state)
			break
		}
	}
	s.dirtySummaryProjectID = ""
}

func (s *Store) emitProjects() {
	s.mu.Lock()
	s.pendingProjectsBroadcast = false
	s.mu.Unlock()
	if s.deps.SendEvent != nil {
		s.deps.SendEvent("projects", map[string]any{"projects": s.ProjectList()})
	}
}

func (s *Store) armFlushTimerLocked() {
	if s.closed || s.flushTimer != nil || s.deps.PersistThrottleMs <= 0 {
		return
	}
	// Count the flush when it is scheduled, not when it starts, so Close's wg.Wait can't miss one that is
	// about to run. stopFlushTimerLocked releases the count when it cancels a flush that never started.
	s.wg.Add(1)
	s.flushTimer = time.AfterFunc(time.Duration(s.deps.PersistThrottleMs)*time.Millisecond, func() {
		defer s.wg.Done()
		_ = s.FlushWrites()
	})
}

// stopFlushTimerLocked cancels the pending throttled flush, if any. Called with s.mu held.
func (s *Store) stopFlushTimerLocked() {
	if s.flushTimer == nil {
		return
	}
	if s.flushTimer.Stop() {
		s.wg.Done() // the callback will never run
	}
	s.flushTimer = nil
}

// ScheduleWrite coalesces rapid writes to key/file; returns immediately unless throttle <= 0.
func (s *Store) ScheduleWrite(key, file string, getText func() ([]byte, bool)) error {
	s.mu.Lock()
	s.pendingWrites[key] = pendingWrite{file: file, getText: getText}
	if s.deps.PersistThrottleMs <= 0 {
		s.mu.Unlock()
		return s.FlushWrites()
	}
	s.armFlushTimerLocked()
	s.mu.Unlock()
	return nil
}

// ScheduleLogAppend queues a JSONL edit-log entry for project id.
func (s *Store) ScheduleLogAppend(id string, entry map[string]any) error {
	b, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	line := string(b)
	s.mu.Lock()
	s.pendingLogLines[id] = append(s.pendingLogLines[id], line)
	if s.deps.PersistThrottleMs <= 0 {
		s.mu.Unlock()
		return s.FlushWrites()
	}
	s.armFlushTimerLocked()
	s.mu.Unlock()
	return nil
}

// FlushWrites writes all pending throttled logs and files sequentially to disk.
func (s *Store) FlushWrites() error {
	s.refreshActiveProjectMeta()

	// Hold the disk lock while taking the pending writes and writing them. A flush that has taken writes
	// therefore still holds the lock when another FlushWrites starts, and that one waits for it to finish.
	// OpenProject relies on this: its flush must not return (and switch the open project) while a timer
	// flush that already took the previous project's write is still waiting to run it, or that write's
	// getText would see the new project and the previous project's last edits would never reach disk.
	s.diskMu.Lock()
	s.mu.Lock()
	s.stopFlushTimerLocked()
	logs := s.pendingLogLines
	s.pendingLogLines = map[string][]string{}
	writes := make([]pendingWrite, 0, len(s.pendingWrites))
	for _, w := range s.pendingWrites {
		writes = append(writes, w)
	}
	s.pendingWrites = map[string]pendingWrite{}
	shouldEmitProjects := s.pendingProjectsBroadcast
	s.pendingProjectsBroadcast = false
	s.mu.Unlock()

	var firstErr error
	if len(logs) > 0 || len(writes) > 0 {
		err := func() error {
			var errOut error
			logIDs := make([]string, 0, len(logs))
			for id := range logs {
				logIDs = append(logIDs, id)
			}
			slices.Sort(logIDs)
			for _, id := range logIDs {
				lines := logs[id]
				if len(lines) == 0 {
					continue
				}
				logFile, err := s.HistoryLogFile(id)
				if err != nil {
					if errOut == nil {
						errOut = err
					}
					continue
				}
				if err := os.MkdirAll(filepath.Dir(logFile), 0o755); err != nil {
					if errOut == nil {
						errOut = err
					}
					continue
				}
				f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
				if err != nil {
					if errOut == nil {
						errOut = err
					}
					continue
				}
				_, werr := f.WriteString(strings.Join(lines, "\n") + "\n")
				cerr := f.Close()
				if errOut == nil {
					if werr != nil {
						errOut = werr
					} else if cerr != nil {
						errOut = cerr
					}
				}
			}
			for _, w := range writes {
				if w.getText == nil {
					continue
				}
				data, ok := w.getText()
				if !ok {
					continue
				}
				isWorkspace := w.file == s.workspaceFile
				if isWorkspace && s.lastWorkspaceJSON != nil && bytes.Equal(data, s.lastWorkspaceJSON) {
					continue // nothing in the index changed (e.g. an edit that doesn't touch updatedAt)
				}
				err := WriteAtomic(w.file, data)
				if isWorkspace {
					s.noteWorkspaceWrite(data, err)
				}
				if err != nil && errOut == nil {
					errOut = err
				}
			}
			return errOut
		}()
		if err != nil {
			firstErr = err
		}
	}
	s.diskMu.Unlock()

	if shouldEmitProjects {
		s.emitProjects()
	}
	return firstErr
}

// SaveWorkspace persists workspace.json immediately via the serialized disk queue.
func (s *Store) SaveWorkspace() error {
	s.mu.Lock()
	data, err := json.MarshalIndent(s.workspace, "", "  ")
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.QueueDisk(func() error {
		err := WriteAtomic(s.workspaceFile, data)
		s.noteWorkspaceWrite(data, err)
		return err
	})
}

// noteWorkspaceWrite records what workspace.json now holds, so the next identical write can be skipped.
// After a failed write the content on disk is unknown, so nothing is skipped. Callers hold diskMu.
func (s *Store) noteWorkspaceWrite(data []byte, err error) {
	if err != nil {
		s.lastWorkspaceJSON = nil
		return
	}
	s.lastWorkspaceJSON = data
}

// SaveSessions schedules persisting a project's activity sessions.
func (s *Store) SaveSessions(id string, list []types.ActivitySession) error {
	if id == "" {
		if st := s.deps.GetState(); st != nil {
			id = st.ID
		}
	}
	if list == nil && s.deps.GetProjectSessions != nil {
		list = s.deps.GetProjectSessions()
	}
	if list == nil {
		list = []types.ActivitySession{}
	}
	sfile, err := s.SessionsFile(id)
	if err != nil {
		return err
	}
	snapshot := cloneSessionSlice(list)
	s.mu.Lock()
	s.sessionsCache[id] = snapshot
	s.invalidateSortedSessionsLocked(id)
	s.mu.Unlock()

	return s.ScheduleWrite("sessions:"+id, sfile, func() ([]byte, bool) {
		b, err := json.Marshal(snapshot)
		if err != nil {
			return nil, false
		}
		return b, true
	})
}

// SessionsOf returns sessions for project id (live sessions if open, otherwise cached/on-disk).
func (s *Store) SessionsOf(id string) ([]types.ActivitySession, error) {
	if st := s.deps.GetState(); st != nil && st.ID == id && s.deps.GetProjectSessions != nil {
		return s.deps.GetProjectSessions(), nil
	}
	return s.StoredSessions(id)
}

// StoredSessions reads and caches sessions from `<id>.sessions.json`.
func (s *Store) StoredSessions(id string) ([]types.ActivitySession, error) {
	s.mu.Lock()
	if cached, ok := s.sessionsCache[id]; ok {
		out := cloneSessionSlice(cached)
		s.mu.Unlock()
		return out, nil
	}
	s.mu.Unlock()

	sfile, err := s.SessionsFile(id)
	if err != nil {
		return []types.ActivitySession{}, err
	}
	var cleaned []types.ActivitySession
	if raw, err := os.ReadFile(sfile); err == nil {
		var parsed []types.ActivitySession
		if err := json.Unmarshal(raw, &parsed); err == nil {
			for _, x := range parsed {
				if x.ID != "" {
					if x.ToolCounts == nil {
						x.ToolCounts = map[string]int{}
					}
					cleaned = append(cleaned, x)
				}
			}
		}
	}
	if cleaned == nil {
		cleaned = []types.ActivitySession{}
	}

	s.mu.Lock()
	s.sessionsCache[id] = cloneSessionSlice(cleaned)
	s.mu.Unlock()
	return cleaned, nil
}

// SortedSessionsOf returns the newest 50 sessions for project id, cached by generation.
func (s *Store) SortedSessionsOf(id string) ([]types.ActivitySession, error) {
	s.mu.Lock()
	if cached, ok := s.sortedSessionsCache[id]; ok {
		out := cloneSessionSlice(cached)
		s.mu.Unlock()
		return out, nil
	}
	gen := s.sessionsGen[id]
	s.mu.Unlock()

	raw, err := s.SessionsOf(id)
	if err != nil {
		return []types.ActivitySession{}, err
	}
	var sorted []types.ActivitySession
	for _, item := range raw {
		if item.ID != "" {
			sorted = append(sorted, item)
		}
	}
	slices.SortStableFunc(sorted, func(a, b types.ActivitySession) int {
		return strings.Compare(b.UpdatedAt, a.UpdatedAt)
	})
	if len(sorted) > 50 {
		sorted = sorted[:50]
	}
	if sorted == nil {
		sorted = []types.ActivitySession{}
	}

	s.mu.Lock()
	if s.sessionsGen[id] == gen {
		s.sortedSessionsCache[id] = cloneSessionSlice(sorted)
	}
	s.mu.Unlock()
	return sorted, nil
}

// BuildPreview extracts up to 6 artboards (<=600 layers) for the project gallery thumbnail.
func BuildPreview(doc *types.Doc) PreviewData {
	if doc == nil {
		return PreviewData{
			BG:      "#eef2f6",
			RootIDs: []string{},
			Nodes:   map[string]*types.Layer{},
			RootCss: model.EmptyRootCss(),
		}
	}
	page := doc.Nodes[doc.RootID]
	if page == nil && len(doc.Pages) > 0 {
		page = doc.Nodes[doc.Pages[0]]
	}
	bg := "#eef2f6"
	var children []string
	if page != nil {
		if page.Styles["backgroundColor"] != "" {
			bg = page.Styles["backgroundColor"]
		}
		children = slices.Clone(page.Children)
	}

	parseFloat := func(s string) float64 {
		s = strings.TrimSpace(strings.TrimSuffix(s, "px"))
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(v) {
			return 0
		}
		return v
	}
	slices.SortStableFunc(children, func(a, b string) int {
		var sa, sb types.StyleMap
		if na := doc.Nodes[a]; na != nil {
			sa = na.Styles
		}
		if nb := doc.Nodes[b]; nb != nil {
			sb = nb.Styles
		}
		ya := int(math.Round(parseFloat(sa["top"]) / 300.0))
		yb := int(math.Round(parseFloat(sb["top"]) / 300.0))
		if ya != yb {
			if ya < yb {
				return -1
			}
			return 1
		}
		la := parseFloat(sa["left"])
		lb := parseFloat(sb["left"])
		if la < lb {
			return -1
		}
		if la > lb {
			return 1
		}
		return 0
	})

	nodes := map[string]*types.Layer{}
	rootIDs := []string{}
	total := 0

	var countSub func(id string, seen map[string]bool) int
	countSub = func(id string, seen map[string]bool) int {
		if seen[id] {
			return 0
		}
		seen[id] = true
		n := doc.Nodes[id]
		if n == nil {
			return 1
		}
		cnt := 1
		for _, c := range n.Children {
			cnt += countSub(c, seen)
		}
		return cnt
	}
	var copySub func(id string)
	copySub = func(id string) {
		n := doc.Nodes[id]
		if n == nil || nodes[id] != nil {
			return
		}
		nodes[id] = history.CloneLayer(n)
		total++
		for _, c := range n.Children {
			copySub(c)
		}
	}

	for _, id := range children {
		if len(rootIDs) >= 6 {
			break
		}
		sz := countSub(id, map[string]bool{})
		if len(rootIDs) > 0 && total+sz > 600 {
			continue
		}
		copySub(id)
		rootIDs = append(rootIDs, id)
	}
	return PreviewData{
		BG:      bg,
		RootIDs: rootIDs,
		Nodes:   nodes,
		RootCss: history.CloneRootCss(doc.RootCss),
	}
}

// ProjectPreview returns the cached or freshly built PreviewData for project id.
func (s *Store) ProjectPreview(id string) (PreviewData, error) {
	meta, err := s.MetaOf(id)
	if err != nil {
		return PreviewData{}, err
	}
	key := meta.UpdatedAt + ":" + meta.BG

	s.mu.Lock()
	if hit, ok := s.previewCache[id]; ok && hit.key == key {
		data := hit.data
		s.mu.Unlock()
		return data, nil
	}
	s.mu.Unlock()

	state := s.stateForBg() // the immutable snapshot: callers needn't hold docMu
	var doc *types.Doc
	if state != nil && state.ID == id {
		doc = state
	} else {
		loaded, err := s.ReadProject(id)
		if err != nil {
			return PreviewData{}, err
		}
		doc = loaded
	}
	data := BuildPreview(doc)

	s.mu.Lock()
	if _, exists := s.previewCache[id]; !exists {
		s.previewOrder = append(s.previewOrder, id)
	}
	for len(s.previewOrder) > 40 {
		evict := s.previewOrder[0]
		s.previewOrder = s.previewOrder[1:]
		delete(s.previewCache, evict)
	}
	s.previewCache[id] = cachedPreview{key: key, data: data}
	s.mu.Unlock()
	return data, nil
}

// Persist marks the active project dirty and schedules throttled project & workspace writes.
func (s *Store) Persist(touchUpdatedAt bool) {
	state := s.deps.GetState()
	if state == nil {
		return
	}
	id := state.ID
	pfile, err := s.ProjectFile(id)
	if err != nil {
		return
	}

	s.mu.Lock()
	for i := range s.workspace.Projects {
		if s.workspace.Projects[i].ID == id {
			if touchUpdatedAt {
				s.workspace.Projects[i].UpdatedAt = nowISO()
				s.workspace.Projects[i].Placeholder = false
			}
			s.dirtySummaryProjectID = id
			break
		}
	}
	delete(s.previewCache, id)
	s.pendingProjectsBroadcast = true
	s.mu.Unlock()

	_ = s.ScheduleWrite("project:"+id, pfile, func() ([]byte, bool) {
		cur := s.stateForBg()
		if cur == nil || cur.ID != id {
			return nil, false
		}
		b, err := json.Marshal(cur)
		if err != nil {
			return nil, false
		}
		return b, true
	})
	_ = s.ScheduleWrite("workspace", s.workspaceFile, func() ([]byte, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		b, err := json.MarshalIndent(s.workspace, "", "  ")
		if err != nil {
			return nil, false
		}
		return b, true
	})
}

// ProjectList returns all workspace projects sorted newest-updated first with active/agentEditing flags.
func (s *Store) ProjectList() []ProjectListItem {
	s.refreshActiveProjectMeta()
	state := s.stateForBg()
	hasEditing := false
	if s.deps.GetPresenceSize != nil {
		hasEditing = s.deps.GetPresenceSize() > 0
	}

	s.mu.Lock()
	projs := slices.Clone(s.workspace.Projects)
	s.mu.Unlock()

	slices.SortStableFunc(projs, func(a, b types.ProjectMeta) int {
		return strings.Compare(b.UpdatedAt, a.UpdatedAt)
	})

	defaultColor := s.deps.ProjectColors[0]
	out := make([]ProjectListItem, len(projs))
	for i, p := range projs {
		color := p.AccentColor
		if color == "" {
			color = defaultColor
		}
		active := state != nil && p.ID == state.ID
		out[i] = ProjectListItem{
			ID:           p.ID,
			Name:         p.Name,
			AccentColor:  color,
			CreatedAt:    p.CreatedAt,
			UpdatedAt:    p.UpdatedAt,
			Placeholder:  p.Placeholder,
			Layers:       p.Layers,
			Artboards:    p.Artboards,
			Pages:        p.Pages,
			BG:           p.BG,
			Active:       active,
			AgentEditing: active && hasEditing,
		}
	}
	return out
}

// LoadWorkspace initializes data/projects, migrates legacy canvas.json, backfills summaries, and opens the active project.
func (s *Store) LoadWorkspace(ctx context.Context) error {
	if err := os.MkdirAll(s.projectsDir, 0o755); err != nil {
		return err
	}
	raw, err := os.ReadFile(s.workspaceFile)
	if err == nil {
		var ws types.Workspace
		if jerr := json.Unmarshal(raw, &ws); jerr == nil {
			s.workspace = ws
		} else {
			// Keep the unreadable file for inspection instead of overwriting it; the project list is
			// rebuilt below from the project files themselves.
			backup := fmt.Sprintf("%s.corrupt-%d", s.workspaceFile, time.Now().Unix())
			if rerr := os.Rename(s.workspaceFile, backup); rerr != nil {
				return fmt.Errorf("workspace.json is unreadable (%v) and could not be moved aside: %w", jerr, rerr)
			}
			log.Printf("[weft] workspace.json was unreadable (%v); moved it to %s and rebuilt the project list from %s", jerr, backup, s.projectsDir)
			s.workspace = types.Workspace{ActiveProjectID: nil, Projects: []types.ProjectMeta{}}
		}
	} else {
		s.workspace = types.Workspace{ActiveProjectID: nil, Projects: []types.ProjectMeta{}}
		if legRaw, lerr := os.ReadFile(s.legacyFile); lerr == nil {
			var legMap map[string]any
			if jerr := json.Unmarshal(legRaw, &legMap); jerr == nil {
				id := model.NewID()
				warnings := []string{}
				doc, nerr := model.NormalizeProject(legMap, model.NormalizeOptions{ID: id, Name: "My canvas", Warnings: &warnings, RawJSON: legRaw})
				if nerr == nil {
					pfile, _ := s.ProjectFile(id)
					data, _ := json.Marshal(doc)
					_ = WriteAtomic(pfile, data)
					now := nowISO()
					meta := types.ProjectMeta{
						ID:          id,
						Name:        doc.Name,
						AccentColor: s.deps.ProjectColors[0],
						CreatedAt:   now,
						UpdatedAt:   now,
					}
					applySummary(&meta, &doc)
					s.workspace.Projects = append(s.workspace.Projects, meta)
					s.workspace.ActiveProjectID = &id
					_ = os.Rename(s.legacyFile, s.legacyFile+".migrated")
				}
			}
		}
	}

	kept := make([]types.ProjectMeta, 0, len(s.workspace.Projects))
	for _, p := range s.workspace.Projects {
		pf, perr := s.ProjectFile(p.ID)
		if perr != nil {
			continue
		}
		if _, stErr := os.Stat(pf); stErr == nil {
			kept = append(kept, p)
		}
	}
	s.workspace.Projects = kept

	backfilled := false
	if adopted := s.adoptOrphanProjects(); adopted > 0 {
		log.Printf("[weft] added %d project file(s) missing from workspace.json", adopted)
		backfilled = true
	}
	for idx := range s.workspace.Projects {
		if s.workspace.Projects[idx].AccentColor == "" {
			s.workspace.Projects[idx].AccentColor = s.deps.ProjectColors[idx%len(s.deps.ProjectColors)]
			backfilled = true
		}
		p := &s.workspace.Projects[idx]
		if p.Artboards == nil || p.Pages == nil || p.Layers == nil {
			pf, _ := s.ProjectFile(p.ID)
			if rawP, rerr := os.ReadFile(pf); rerr == nil {
				var rawMap map[string]any
				if json.Unmarshal(rawP, &rawMap) == nil {
					warnings := []string{}
					if doc, nerr := model.NormalizeProject(rawMap, model.NormalizeOptions{ID: p.ID, Name: p.Name, Warnings: &warnings, RawJSON: rawP}); nerr == nil {
						applySummary(p, &doc)
						backfilled = true
					}
				}
			}
		}
	}

	var first *types.ProjectMeta
	for i := range s.workspace.Projects {
		if first == nil || s.workspace.Projects[i].CreatedAt < first.CreatedAt {
			first = &s.workspace.Projects[i]
		}
	}
	checked := s.workspace.PlaceholderChecked != nil && *s.workspace.PlaceholderChecked
	if first != nil && !first.Placeholder && !checked && first.Name == "Untitled" &&
		first.CreatedAt == first.UpdatedAt &&
		(first.Layers == nil || *first.Layers == 0) &&
		(first.Artboards == nil || *first.Artboards == 0) &&
		(first.Pages != nil && *first.Pages == 1) {
		first.Placeholder = true
	}
	if !checked {
		t := true
		s.workspace.PlaceholderChecked = &t
		backfilled = true
	}
	if backfilled {
		if err := s.SaveWorkspace(); err != nil {
			return err
		}
	}
	if len(s.workspace.Projects) == 0 {
		openFalse := false
		if _, err := s.CreateProject(ctx, "Untitled", CreateProjectOpts{Open: &openFalse, Placeholder: true}); err != nil {
			return err
		}
	}

	var candidates []string
	if s.workspace.ActiveProjectID != nil && *s.workspace.ActiveProjectID != "" {
		candidates = append(candidates, *s.workspace.ActiveProjectID)
	}
	for _, p := range s.workspace.Projects {
		if !slices.Contains(candidates, p.ID) {
			candidates = append(candidates, p.ID)
		}
	}
	for _, cid := range candidates {
		if _, err := s.OpenProject(ctx, cid, "init"); err == nil {
			return nil
		}
	}

	openTrue := true
	_, err = s.CreateProject(ctx, "Untitled", CreateProjectOpts{Open: &openTrue, Source: "init", Placeholder: true})
	return err
}

// adoptOrphanProjects adds every readable projects/<id>.json that the workspace doesn't list (after a corrupt
// or deleted workspace.json, say), so no project is left unreachable on disk. Returns how many it added.
func (s *Store) adoptOrphanProjects() int {
	entries, err := os.ReadDir(s.projectsDir)
	if err != nil {
		return 0
	}
	known := make(map[string]bool, len(s.workspace.Projects))
	for _, p := range s.workspace.Projects {
		known[p.ID] = true
	}
	added := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		// <id>.sessions.json, <id>.remote.json, … contain a dot, which project ids never do.
		if known[id] || validProjectID(id) != nil {
			continue
		}
		pf := filepath.Join(s.projectsDir, name)
		rawP, rerr := os.ReadFile(pf)
		if rerr != nil {
			continue
		}
		var rawMap map[string]any
		if json.Unmarshal(rawP, &rawMap) != nil {
			log.Printf("[weft] skipping unreadable project file %s", pf)
			continue
		}
		fallbackName, _ := rawMap["name"].(string)
		if strings.TrimSpace(fallbackName) == "" {
			fallbackName = "Recovered project"
		}
		warnings := []string{}
		doc, nerr := model.NormalizeProject(rawMap, model.NormalizeOptions{ID: id, Name: fallbackName, Warnings: &warnings, RawJSON: rawP})
		if nerr != nil {
			log.Printf("[weft] skipping project file %s: %v", pf, nerr)
			continue
		}
		stamp := nowISO()
		if info, ierr := e.Info(); ierr == nil {
			stamp = info.ModTime().UTC().Format("2006-01-02T15:04:05.000Z")
		}
		meta := types.ProjectMeta{
			ID:          id,
			Name:        doc.Name,
			AccentColor: s.deps.ProjectColors[len(s.workspace.Projects)%len(s.deps.ProjectColors)],
			CreatedAt:   stamp,
			UpdatedAt:   stamp,
		}
		applySummary(&meta, &doc)
		s.workspace.Projects = append(s.workspace.Projects, meta)
		known[id] = true
		added++
	}
	return added
}

// ReadProject reads and normalizes project id (or clones the open state if id matches).
func (s *Store) ReadProject(id string) (*types.Doc, error) {
	meta, err := s.MetaOf(id)
	if err != nil {
		return nil, err
	}
	// The published snapshot (not the live doc) so this is safe without docMu, e.g. from a ZIP export.
	if st := s.stateForBg(); st != nil && st.ID == id {
		doc := history.CloneSnapshot(st)
		out := &types.Doc{
			Version:    st.Version,
			ID:         doc.ID,
			Name:       doc.Name,
			Pages:      doc.Pages,
			RootID:     doc.RootID,
			Nodes:      doc.Nodes,
			RootCss:    doc.RootCss,
			Icons:      doc.Icons,
			Components: doc.Components,
			Comments:   slices.Clone(st.Comments),
		}
		if out.Comments == nil {
			out.Comments = []types.Comment{}
		}
		return out, nil
	}

	if err := s.FlushWrites(); err != nil {
		return nil, err
	}
	pf, err := s.ProjectFile(id)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(pf)
	if err != nil {
		reason := "file is corrupt"
		if os.IsNotExist(err) {
			reason = "file missing"
		}
		return nil, model.NewHttpError(422, fmt.Sprintf(`Project "%s" could not be read (%s)`, meta.Name, reason))
	}
	var rawMap map[string]any
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil, model.NewHttpError(422, fmt.Sprintf(`Project "%s" could not be read (file is corrupt)`, meta.Name))
	}
	warnings := []string{}
	doc, err := model.NormalizeProject(rawMap, model.NormalizeOptions{ID: id, Name: meta.Name, Warnings: &warnings, RawJSON: raw})
	if err != nil {
		return nil, err
	}
	return &doc, nil
}

// OpenProject switches the active project to id, stashing previous undo history and emitting SSE updates.
func (s *Store) OpenProject(ctx context.Context, id, source string) (*types.Doc, error) {
	if source == "" {
		source = "api"
	}
	if _, err := s.MetaOf(id); err != nil {
		return nil, err
	}
	if st := s.deps.GetState(); st != nil && st.ID == id {
		return st, nil
	}
	doc, err := s.ReadProject(id)
	if err != nil {
		return nil, err
	}
	if prev := s.deps.GetState(); prev != nil {
		_ = s.FlushWrites()
		if s.deps.StashHistoryOnClose != nil {
			s.deps.StashHistoryOnClose(prev)
		}
	}

	var loadExtras func()
	if s.deps.PrepareProjectHistory != nil {
		loadExtras = s.deps.PrepareProjectHistory(id, doc)
	}
	if s.deps.SetState != nil {
		s.deps.SetState(doc)
	}
	if loadExtras != nil {
		loadExtras()
	}
	if s.deps.OnProjectOpened != nil {
		s.deps.OnProjectOpened(ctx)
	}

	s.mu.Lock()
	pid := id
	s.workspace.ActiveProjectID = &pid
	s.mu.Unlock()
	if err := s.SaveWorkspace(); err != nil {
		return nil, err
	}

	if s.deps.Broadcast != nil {
		s.deps.Broadcast(source)
	}
	s.emitProjects()
	if s.deps.SendHistory != nil {
		s.deps.SendHistory()
	}
	if s.deps.SendActivity != nil {
		s.deps.SendActivity(true)
	}
	return doc, nil
}

// DropPlaceholders deletes empty placeholder projects except keepId once a real project exists.
func (s *Store) DropPlaceholders(ctx context.Context, keepID, source string) {
	s.mu.Lock()
	projs := slices.Clone(s.workspace.Projects)
	s.mu.Unlock()

	for _, p := range projs {
		s.mu.Lock()
		nProjs := len(s.workspace.Projects)
		s.mu.Unlock()
		if p.Placeholder && p.ID != keepID && nProjs > 1 {
			_, _ = s.DeleteProject(ctx, p.ID, source)
		}
	}
}

// CreateProject initializes a new project file, sessions file, initial git checkpoint, and optionally opens it.
func (s *Store) CreateProject(ctx context.Context, name string, opts CreateProjectOpts) (ProjectRef, error) {
	shouldOpen := true
	if opts.Open != nil {
		shouldOpen = *opts.Open
	}
	source := opts.Source
	if source == "" {
		source = "api"
	}

	id := model.NewID()
	doc := model.EmptyProject(id, model.CleanName(name, "Untitled"))
	now := nowISO()

	var initCp types.Checkpoint
	if s.deps.MakeCheckpointEntry != nil {
		initCp = s.deps.MakeCheckpointEntry("Project created", true, "init", &doc, nil)
	}

	pfile, _ := s.ProjectFile(id)
	sfile, _ := s.SessionsFile(id)
	docData, _ := json.Marshal(doc)
	if err := s.QueueDisk(func() error {
		if err := WriteAtomic(pfile, docData); err != nil {
			return err
		}
		return WriteAtomic(sfile, []byte("[]"))
	}); err != nil {
		return ProjectRef{}, err
	}

	if s.deps.CommitCheckpoint != nil {
		if ch := s.deps.CommitCheckpoint(id, &initCp, &doc); ch != nil {
			<-ch
		}
	}

	s.mu.Lock()
	s.sessionsCache[id] = []types.ActivitySession{}
	s.sortedSessionsCache[id] = []types.ActivitySession{}
	accentColor := s.deps.ProjectColors[len(s.workspace.Projects)%len(s.deps.ProjectColors)]
	meta := types.ProjectMeta{
		ID:          id,
		Name:        doc.Name,
		AccentColor: accentColor,
		CreatedAt:   now,
		UpdatedAt:   now,
		Placeholder: opts.Placeholder,
	}
	applySummary(&meta, &doc)
	s.workspace.Projects = append(s.workspace.Projects, meta)
	s.mu.Unlock()

	if err := s.SaveWorkspace(); err != nil {
		return ProjectRef{}, err
	}
	if shouldOpen {
		if _, err := s.OpenProject(ctx, id, source); err != nil {
			return ProjectRef{}, err
		}
	} else {
		s.emitProjects()
	}
	if !opts.Placeholder {
		s.DropPlaceholders(ctx, id, source)
	}
	return ProjectRef{ID: id, Name: doc.Name}, nil
}

// RenameProject updates project id's display name and persists workspace/doc.
func (s *Store) RenameProject(id, name, source string) (ProjectRef, error) {
	if source == "" {
		source = "api"
	}
	if _, err := s.MetaOf(id); err != nil {
		return ProjectRef{}, err
	}

	s.mu.Lock()
	var newName string
	for i := range s.workspace.Projects {
		if s.workspace.Projects[i].ID == id {
			newName = model.CleanName(name, s.workspace.Projects[i].Name)
			s.workspace.Projects[i].Name = newName
			s.workspace.Projects[i].Placeholder = false
			s.workspace.Projects[i].UpdatedAt = nowISO()
			break
		}
	}
	s.mu.Unlock()

	state := s.deps.GetState()
	if state != nil && state.ID == id {
		state.Name = newName
		// BroadcastPatch publishes the snapshot the scheduled write serialises, so it goes first.
		if s.deps.BroadcastPatch != nil {
			s.deps.BroadcastPatch(source, nil, state.Version)
		}
		s.Persist(true)
	} else {
		doc, err := s.ReadProject(id)
		if err != nil {
			return ProjectRef{}, err
		}
		doc.Name = newName
		pfile, _ := s.ProjectFile(id)
		data, _ := json.Marshal(doc)
		if err := s.QueueDisk(func() error { return WriteAtomic(pfile, data) }); err != nil {
			return ProjectRef{}, err
		}
		if err := s.SaveWorkspace(); err != nil {
			return ProjectRef{}, err
		}
	}

	s.emitProjects()
	if s.deps.SendActivity != nil {
		s.deps.SendActivity(true)
	}
	return ProjectRef{ID: id, Name: newName}, nil
}

func (s *Store) uniqueProjectName(base string) string {
	s.mu.Lock()
	taken := make(map[string]bool, len(s.workspace.Projects))
	for _, p := range s.workspace.Projects {
		taken[p.Name] = true
	}
	s.mu.Unlock()
	if !taken[base] {
		return base
	}
	i := 2
	for taken[fmt.Sprintf("%s %d", base, i)] {
		i++
	}
	return fmt.Sprintf("%s %d", base, i)
}

// DuplicateProject creates an independent copy of project id with a fresh git repo and init checkpoint.
func (s *Store) DuplicateProject(id, name string) (ProjectRef, error) {
	meta, err := s.MetaOf(id)
	if err != nil {
		return ProjectRef{}, err
	}
	doc, err := s.ReadProject(id)
	if err != nil {
		return ProjectRef{}, err
	}

	copyID := model.NewID()
	doc.ID = copyID
	doc.Name = model.CleanName(name, s.uniqueProjectName(meta.Name+" copy"))
	now := nowISO()

	var initCp types.Checkpoint
	if s.deps.MakeCheckpointEntry != nil {
		initCp = s.deps.MakeCheckpointEntry("Project created", true, "init", doc, nil)
	}

	pfile, _ := s.ProjectFile(copyID)
	sfile, _ := s.SessionsFile(copyID)
	docData, _ := json.Marshal(doc)
	if err := s.QueueDisk(func() error {
		if err := WriteAtomic(pfile, docData); err != nil {
			return err
		}
		return WriteAtomic(sfile, []byte("[]"))
	}); err != nil {
		return ProjectRef{}, err
	}

	if s.deps.CommitCheckpoint != nil {
		if ch := s.deps.CommitCheckpoint(copyID, &initCp, doc); ch != nil {
			<-ch
		}
	}

	s.mu.Lock()
	s.sessionsCache[copyID] = []types.ActivitySession{}
	s.sortedSessionsCache[copyID] = []types.ActivitySession{}
	accentColor := s.deps.ProjectColors[len(s.workspace.Projects)%len(s.deps.ProjectColors)]
	newMeta := types.ProjectMeta{
		ID:          copyID,
		Name:        doc.Name,
		AccentColor: accentColor,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	applySummary(&newMeta, doc)
	s.workspace.Projects = append(s.workspace.Projects, newMeta)
	s.mu.Unlock()

	if err := s.SaveWorkspace(); err != nil {
		return ProjectRef{}, err
	}
	s.emitProjects()
	return ProjectRef{ID: copyID, Name: doc.Name}, nil
}

// DeleteProject removes project id's files, git repo, and metadata; reseeds an Untitled placeholder if it was the last project.
func (s *Store) DeleteProject(ctx context.Context, id, source string) (string, error) {
	if source == "" {
		source = "api"
	}
	if _, err := s.MetaOf(id); err != nil {
		return "", err
	}

	s.mu.Lock()
	isLast := len(s.workspace.Projects) == 1 && s.workspace.Projects[0].ID == id
	s.mu.Unlock()

	if st := s.deps.GetState(); st != nil && st.ID == id {
		for _, p := range s.ProjectList() {
			if p.ID != id {
				if _, err := s.OpenProject(ctx, p.ID, source); err != nil {
					return "", err
				}
				break
			}
		}
	}

	s.mu.Lock()
	filtered := make([]types.ProjectMeta, 0, len(s.workspace.Projects))
	for _, p := range s.workspace.Projects {
		if p.ID != id {
			filtered = append(filtered, p)
		}
	}
	s.workspace.Projects = filtered
	delete(s.previewCache, id)
	s.previewOrder = slices.DeleteFunc(s.previewOrder, func(x string) bool { return x == id })
	delete(s.sessionsCache, id)
	s.invalidateSortedSessionsLocked(id)
	delete(s.sessionsGen, id)
	delete(s.pendingWrites, "project:"+id)
	delete(s.pendingWrites, "sessions:"+id)
	delete(s.pendingLogLines, id)
	repo := s.repos[id]
	delete(s.repos, id)
	s.deleted[id] = true
	s.mu.Unlock()

	if s.deps.DropClosedHistory != nil {
		s.deps.DropClosedHistory(id)
	}

	pfile, _ := s.ProjectFile(id)
	rdir, _ := s.RepoDir(id)
	lfile, _ := s.LegacyCheckpointFile(id)
	remfile, _ := s.RemoteFile(id)
	sfile, _ := s.SessionsFile(id)
	hfile, _ := s.HistoryLogFile(id)

	if err := s.QueueDisk(func() error {
		if repo != nil {
			repo.Close() // waits for an in-flight commit, then refuses later ones from holders of this *Repo
		}
		var errOut error
		for _, f := range []string{pfile, lfile, remfile, sfile, hfile} {
			if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) && errOut == nil {
				errOut = err
			}
		}
		if err := os.RemoveAll(rdir); err != nil && errOut == nil {
			errOut = err
		}
		return errOut
	}); err != nil {
		return "", err
	}

	if err := s.SaveWorkspace(); err != nil {
		return "", err
	}
	if isLast {
		s.mu.Lock()
		s.workspace.ActiveProjectID = nil
		s.mu.Unlock()
		openTrue := true
		if _, err := s.CreateProject(ctx, "Untitled", CreateProjectOpts{Open: &openTrue, Source: source, Placeholder: true}); err != nil {
			return "", err
		}
	} else {
		s.emitProjects()
	}
	if s.deps.SendActivity != nil {
		s.deps.SendActivity(true)
	}
	return id, nil
}
