package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rocketonthemoon/weft/internal/checkpoint"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

const (
	HistoryLimit       = 60
	HistoryLogLimit    = 5000
	ClosedHistoryLimit = 8
	SessionGap         = 120 * time.Second
)

// AgentSession identifies the MCP agent session making an edit.
type AgentSession struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

// MCPStore holds per-request MCP context (replacing Node's AsyncLocalStorage).
type MCPStore struct {
	Agent  *AgentSession
	Tool   string
	Detail string
	Target string
}

type mcpCtxKey struct{}

// ContextWithMCP attaches store to ctx so history/checkpoints attribute edits to that agent/tool.
func ContextWithMCP(ctx context.Context, store *MCPStore) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, mcpCtxKey{}, store)
}

// MCPFromContext returns any MCPStore stored on ctx, or nil.
func MCPFromContext(ctx context.Context) *MCPStore {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(mcpCtxKey{}).(*MCPStore)
	return s
}

// EditMeta describes an undo step recorded by Mutate or Batch.
type EditMeta struct {
	Tool     string
	Target   string
	Label    string
	NodeIDs  []string
	Artboard string
	Kind     string
	RevertOf []string
	TouchAll bool // optional safety for tests modifying doc.Nodes without explicit Touch calls
	MCP      *MCPStore
}

// CheckpointFilter configures PublicCheckpoints filtering and sorting.
type CheckpointFilter struct {
	Limit int
	Since string
	Kind  string
}

// SearchHistoryOpts configures SearchHistory queries over the persistent edit log.
type SearchHistoryOpts struct {
	NodeID string
	After  string
	Before string
	Source string
	Limit  int
}

// SearchHistoryEntry is one item returned by SearchHistory.
type SearchHistoryEntry struct {
	ID            string   `json:"id"`
	At            string   `json:"at"`
	Source        string   `json:"source"`
	AgentID       string   `json:"agentId,omitempty"`
	AgentName     string   `json:"agentName,omitempty"`
	Tool          string   `json:"tool"`
	Target        string   `json:"target"`
	Label         string   `json:"label"`
	NodeIDs       []string `json:"nodeIds"`
	InUndoHistory bool     `json:"inUndoHistory"`
}

// SearchHistoryResult is the payload returned by SearchHistory.
type SearchHistoryResult struct {
	Entries []SearchHistoryEntry `json:"entries"`
	Count   int                  `json:"count"`
	Limit   int                  `json:"limit"`
}

// JumpResult describes the outcome of JumpHistory.
type JumpResult struct {
	Cursor int `json:"cursor"`
	Moved  int `json:"moved"`
}

// UndoLastRunResult describes the outcome of UndoLastAgentRun.
type UndoLastRunResult struct {
	OK     bool `json:"ok"`
	Undone int  `json:"undone"`
	Cursor int  `json:"cursor"`
}

// StepInfo identifies the history step acted on by undo/redo.
type StepInfo struct {
	Label string `json:"label"`
	By    string `json:"by,omitempty"`
	Agent string `json:"agent,omitempty"`
	At    string `json:"at,omitempty"`
}

// KeptItem reports an edit preserved during selective revert/session revert.
type KeptItem struct {
	Layer    string   `json:"layer"`
	ID       string   `json:"id"`
	Fields   []string `json:"fields"`
	EditedBy []string `json:"editedBy,omitempty"`
}

// AgentStepResult is returned by AgentHistoryStep.
type AgentStepResult struct {
	Undone     *bool      `json:"undone,omitempty"`
	Redone     *bool      `json:"redone,omitempty"`
	Mode       string     `json:"mode,omitempty"`
	Reason     string     `json:"reason,omitempty"`
	Step       *StepInfo  `json:"step,omitempty"`
	Changed    int        `json:"changed,omitempty"`
	Kept       []KeptItem `json:"kept,omitempty"`
	KeptShared []string   `json:"keptShared,omitempty"`
	Note       string     `json:"note,omitempty"`
}

// CheckpointRef identifies a checkpoint created or restored.
type CheckpointRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// SessionRevertResult is returned by RevertActivitySession.
type SessionRevertResult struct {
	OK                    bool           `json:"ok"`
	Mode                  string         `json:"mode"`
	Changed               int            `json:"changed,omitempty"`
	Kept                  []KeptItem     `json:"kept,omitempty"`
	KeptShared            []string       `json:"keptShared,omitempty"`
	Note                  string         `json:"note,omitempty"`
	OlderStepsNotReverted bool           `json:"olderStepsNotReverted,omitempty"`
	Restored              *CheckpointRef `json:"restored,omitempty"`
}

// GitStatusResponse combines RemoteStatus with branch and checkpoint count.
type GitStatusResponse struct {
	Remote      types.RemoteStatus
	Branch      string
	Checkpoints int
}

// MarshalJSON flattens Remote fields alongside branch and checkpoints to match TS shape.
func (g GitStatusResponse) MarshalJSON() ([]byte, error) {
	raw, err := json.Marshal(g.Remote)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	m["branch"] = g.Branch
	m["checkpoints"] = g.Checkpoints
	return json.Marshal(m)
}

// GitPullAddedItem summarizes a newly fetched checkpoint from git pull.
type GitPullAddedItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	At   string `json:"at"`
}

// GitPullResponse is returned by GitPull.
type GitPullResponse struct {
	Pulled bool               `json:"pulled"`
	Mode   string             `json:"mode"`
	Commit *string            `json:"commit,omitempty"`
	Added  []GitPullAddedItem `json:"added"`
}

// HistorySummaryView is the timeline cursor snapshot returned by GetHistoryState.
type HistorySummaryView struct {
	Timeline []types.HistoryEntry
	Cursor   int
}

// Deps injects state, projects persistence, and broadcast hooks into Manager.
type Deps struct {
	GetState             func() *types.Doc
	GetStateSnapshot     func() *types.Doc
	GetWorkspaceProjects func() []types.ProjectMeta
	ProjectColors        []string
	IsPage               func(id string) bool
	SafePageOf           func(id string) string
	GetMCPStore          func(ctx context.Context) *MCPStore
	GetPresenceSize      func() int
	DeleteAgentCursor    func(agentID string) bool
	EmitPresence         func(includeNodes bool)
	TouchPresence        func(ids []string, verb, label string)
	TouchPresenceCtx     func(ctx context.Context, ids []string, verb, label string)
	RepoOf               func(id string) *checkpoint.Repo
	HistoryLogFile       func(id string) string
	LegacyCheckpointFile func(id string) string
	PersistThrottleMs    int
	SessionsOf           func(id string) ([]types.ActivitySession, error)
	SortedSessionsOf     func(id string) ([]types.ActivitySession, error)
	StoredSessions       func(id string) ([]types.ActivitySession, error)
	CacheSessions        func(id string, list []types.ActivitySession)
	DeleteCachedSessions func(id string)
	SaveSessions         func(id string, list []types.ActivitySession)
	ScheduleLogAppend    func(id string, entry map[string]any)
	QueueDisk            func(job func() error) error
	WriteAtomic          func(file string, data []byte) error
	FlushWrites          func() error
	LayerCountOf         func(doc *types.Doc) int
	Persist              func(touchUpdatedAt bool)
	BroadcastPatch       func(source string, ids []string, baseVersion int)
	// Publish, when set, publishes the read-only snapshot after a step: with the step's patch (only the
	// layers it names changed) or nil after undo/redo/jump (publish everything).
	Publish func(patch *types.Patch)
	// BroadcastPatchChanges, when set, replaces BroadcastPatch after a commit: the step already says whether
	// rootCss / components changed, so the hub needn't re-encode them to find out.
	BroadcastPatchChanges func(source string, ids []string, baseVersion int, rootCssChanged, componentsChanged bool)
	SendEvent             func(event string, data any)
	OpenProject           func(ctx context.Context, id, source string) (*types.Doc, error)
}

type closedHistory struct {
	timeline    []types.HistoryEntry
	cursor      int
	fingerprint string
}

type pendingCommit struct {
	done chan struct{}
	oid  string
	err  error
}

// Manager coordinates undo/redo, selective agent revert, checkpoints, git sync, and activity sessions.
type Manager struct {
	deps    Deps
	tracker *Tracker

	mu                       sync.Mutex
	historyTimeline          []types.HistoryEntry
	historyCursor            int
	closedHistories          map[string]closedHistory
	closedOrder              []string
	projectCheckpoints       []types.Checkpoint
	projectRemote            types.RemoteStatus
	projectSessions          []types.ActivitySession
	lastMcpWriteAt           map[string]time.Time
	lastCheckpointHistoryKey string
	pendingSessionTitles     map[string]string
	batchDepth               int

	pcMu           sync.Mutex
	pendingCommits map[string]*pendingCommit

	actMu       sync.Mutex
	actTimer    *time.Timer
	actInFlight bool
	actPending  bool
	closed      bool

	wg sync.WaitGroup
}

// NewManager constructs a history Manager bound to deps (zero global state).
func NewManager(deps Deps) *Manager {
	if deps.PersistThrottleMs == 0 {
		// Note: negative explicitly means 0ms (immediate), whereas unset zero defaults only if caller wants;
		// keep exact value here and treat <= 0 as immediate to match TS (`deps.persistThrottleMs ?? 300`).
	}
	m := &Manager{
		deps:                 deps,
		tracker:              NewTracker(deps.GetState),
		historyTimeline:      []types.HistoryEntry{},
		historyCursor:        -1,
		closedHistories:      map[string]closedHistory{},
		projectCheckpoints:   []types.Checkpoint{},
		projectRemote:        types.RemoteStatus{Connected: false},
		projectSessions:      []types.ActivitySession{},
		lastMcpWriteAt:       map[string]time.Time{},
		pendingSessionTitles: map[string]string{},
		pendingCommits:       map[string]*pendingCommit{},
	}
	return m
}

// Close stops background activity timers and waits for in-flight checkpoint commits / broadcasts.
func (m *Manager) Close() {
	m.actMu.Lock()
	m.closed = true
	if m.actTimer != nil {
		m.actTimer.Stop()
		m.actTimer = nil
	}
	m.actMu.Unlock()
	m.wg.Wait()
}

// Tracker returns the underlying copy-on-write node/metadata tracker.
func (m *Manager) Tracker() *Tracker { return m.tracker }

// TouchNode records node id in the active transaction before mutation.
func (m *Manager) TouchNode(id string) { m.tracker.Touch(id) }

// TouchRootCss snapshots doc.RootCss before in-place mutation.
func (m *Manager) TouchRootCss() { m.tracker.TouchRootCss() }

// TouchIcons snapshots doc.Icons before in-place mutation.
func (m *Manager) TouchIcons() { m.tracker.TouchIcons() }

// TouchComponents snapshots doc.Components before in-place mutation.
func (m *Manager) TouchComponents() { m.tracker.TouchComponents() }

// MarkNodesReplaced marks that state.Nodes map was replaced cleanly during tracking.
func (m *Manager) MarkNodesReplaced(prev map[string]*types.Layer) {
	m.tracker.MarkNodesReplaced(prev)
}

// PeekNode reads a layer without marking it touched.
func (m *Manager) PeekNode(id string) *types.Layer { return m.tracker.PeekNode(id) }

// PeekNodes returns the live nodes map without marking nodes touched.
func (m *Manager) PeekNodes() map[string]*types.Layer { return m.tracker.PeekNodes() }

func (m *Manager) getMCP(ctx context.Context, meta *EditMeta) *MCPStore {
	if meta != nil && meta.MCP != nil {
		return meta.MCP
	}
	if s := MCPFromContext(ctx); s != nil {
		return s
	}
	if m.deps.GetMCPStore != nil {
		return m.deps.GetMCPStore(ctx)
	}
	return nil
}

func mcpAgentKeyFromStore(s *MCPStore) string {
	if s != nil && s.Agent != nil && s.Agent.ID != "" {
		return s.Agent.ID
	}
	return "default"
}

// CloneSnapshot produces an independent snapshot of doc safe for background git commits.
func CloneSnapshot(doc *types.Doc) checkpoint.Snapshot {
	if doc == nil {
		return checkpoint.DocToSnapshot(nil)
	}
	nodes := make(map[string]*types.Layer, len(doc.Nodes))
	for k, v := range doc.Nodes {
		if v != nil {
			nodes[k] = CloneLayer(v)
		}
	}
	pages := slices.Clone(doc.Pages)
	if pages == nil {
		pages = []string{}
	}
	return checkpoint.Snapshot{
		ID:         doc.ID,
		Name:       doc.Name,
		Pages:      pages,
		RootID:     doc.RootID,
		Nodes:      nodes,
		RootCss:    CloneRootCss(doc.RootCss),
		Icons:      CloneIcons(doc.Icons),
		Components: CloneComponents(doc.Components),
	}
}

func historyFingerprint(doc *types.Doc) string {
	if doc == nil {
		return ""
	}
	snap := CloneSnapshot(doc)
	payload := struct {
		Pages      []string                   `json:"pages"`
		Nodes      map[string]*types.Layer    `json:"nodes"`
		RootCss    types.RootCss              `json:"rootCss"`
		Icons      map[string]types.Icon      `json:"icons"`
		Components map[string]types.Component `json:"components"`
	}{
		Pages:      snap.Pages,
		Nodes:      snap.Nodes,
		RootCss:    snap.RootCss,
		Icons:      snap.Icons,
		Components: snap.Components,
	}
	b, _ := json.Marshal(payload)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func nowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

// GetHistoryState returns a copy of the in-memory timeline and cursor.
func (m *Manager) GetHistoryState() HistorySummaryView {
	m.mu.Lock()
	defer m.mu.Unlock()
	return HistorySummaryView{
		Timeline: slices.Clone(m.historyTimeline),
		Cursor:   m.historyCursor,
	}
}

// GetProjectCheckpoints returns a copy of the loaded checkpoints.
func (m *Manager) GetProjectCheckpoints() []types.Checkpoint {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.projectCheckpoints)
}

// GetProjectSessions returns a copy of the open project's activity sessions.
func (m *Manager) GetProjectSessions() []types.ActivitySession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneSessions(m.projectSessions)
}

func (m *Manager) stateSnapshot() *types.Doc {
	if m.deps.GetStateSnapshot != nil {
		return m.deps.GetStateSnapshot()
	}
	if m.deps.GetState != nil {
		return m.deps.GetState()
	}
	return nil
}

// ClearLiveMCPSessions marks all live MCP activity sessions as ended, persists them, and broadcasts activity.
func (m *Manager) ClearLiveMCPSessions() {
	m.mu.Lock()
	updated := false
	for i := range m.projectSessions {
		if m.projectSessions[i].Source == "mcp" && m.projectSessions[i].Live {
			m.projectSessions[i].Live = false
			updated = true
		}
	}
	if !updated {
		m.mu.Unlock()
		return
	}
	var pid string
	if doc := m.stateSnapshot(); doc != nil {
		pid = doc.ID
	}
	sessionsCopy := cloneSessions(m.projectSessions)
	m.mu.Unlock()

	if m.deps.SaveSessions != nil && pid != "" {
		m.deps.SaveSessions(pid, sessionsCopy)
	}
	m.SendActivity(true)
}

func cloneSessions(in []types.ActivitySession) []types.ActivitySession {
	out := make([]types.ActivitySession, len(in))
	for i, s := range in {
		cp := s
		if s.ToolCounts != nil {
			cp.ToolCounts = maps.Clone(s.ToolCounts)
		}
		if s.Title != nil {
			v := *s.Title
			cp.Title = &v
		}
		if s.CheckpointID != nil {
			v := *s.CheckpointID
			cp.CheckpointID = &v
		}
		out[i] = cp
	}
	return out
}

// DropClosedHistory forgets any stashed undo timeline for project id.
func (m *Manager) DropClosedHistory(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.closedHistories, id)
	m.closedOrder = slices.DeleteFunc(m.closedOrder, func(s string) bool { return s == id })
}

// WaitForPendingCommits blocks until all background checkpoint git commits have completed.
func (m *Manager) WaitForPendingCommits() {
	m.pcMu.Lock()
	pcs := make([]*pendingCommit, 0, len(m.pendingCommits))
	for _, pc := range m.pendingCommits {
		pcs = append(pcs, pc)
	}
	m.pcMu.Unlock()
	for _, pc := range pcs {
		<-pc.done
	}
}

// FindHistoryIndex finds an entry in the in-memory timeline by ID, or returns -1.
func (m *Manager) FindHistoryIndex(id string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, e := range m.historyTimeline {
		if e.ID == id {
			return i
		}
	}
	return -1
}

// PublicCheckpoints filters, sorts newest-first, and caps checkpoint entries.
func (m *Manager) PublicCheckpoints(f CheckpointFilter) []types.Checkpoint {
	m.mu.Lock()
	list := slices.Clone(m.projectCheckpoints)
	m.mu.Unlock()
	return FilterPublicCheckpoints(f, list)
}

// FilterPublicCheckpoints filters and sorts a slice of checkpoints newest-first.
func FilterPublicCheckpoints(f CheckpointFilter, list []types.Checkpoint) []types.Checkpoint {
	var sinceTime time.Time
	sinceOK := false
	if f.Since != "" {
		if t, err := time.Parse(time.RFC3339Nano, f.Since); err == nil {
			sinceTime = t
			sinceOK = true
		}
	}
	var filtered []types.Checkpoint
	for _, cp := range list {
		if sinceOK {
			atTime, err := time.Parse(time.RFC3339Nano, cp.At)
			if err != nil || atTime.Before(sinceTime) {
				continue
			}
		}
		if f.Kind != "" && cp.Kind != f.Kind {
			continue
		}
		filtered = append(filtered, cp)
	}
	slices.SortStableFunc(filtered, func(a, b types.Checkpoint) int {
		return strings.Compare(b.At, a.At)
	})
	capN := 10
	if f.Limit > 0 {
		capN = f.Limit
	}
	if len(filtered) > capN {
		filtered = filtered[:capN]
	}
	if filtered == nil {
		filtered = []types.Checkpoint{}
	}
	return filtered
}

// HistoryPayload returns the serialized GET /api/history and SSE "history" event payload.
func (m *Manager) HistoryPayload() types.HistoryState {
	m.mu.Lock()
	entries := make([]types.HistorySummary, len(m.historyTimeline))
	for i, e := range m.historyTimeline {
		entries[i] = types.HistorySummary{
			ID:         e.ID,
			Source:     e.Source,
			AgentID:    e.AgentID,
			AgentName:  e.AgentName,
			AgentColor: e.AgentColor,
			Tool:       e.Tool,
			Target:     e.Target,
			Label:      e.Label,
			NodeIDs:    slices.Clone(e.NodeIDs),
			LayerCount: e.LayerCount,
			At:         e.At,
			Kind:       e.Kind,
			RevertOf:   slices.Clone(e.RevertOf),
			RevertedBy: e.RevertedBy,
			RedoneBy:   e.RedoneBy,
		}
		if entries[i].NodeIDs == nil {
			entries[i].NodeIDs = []string{}
		}
	}
	cursor := m.historyCursor
	cps := FilterPublicCheckpoints(CheckpointFilter{}, m.projectCheckpoints)
	rem := m.projectRemote
	m.mu.Unlock()

	return types.HistoryState{
		Entries:     entries,
		Cursor:      cursor,
		Limit:       HistoryLimit,
		Checkpoints: cps,
		Remote:      &rem,
	}
}

// SendHistory emits the current HistoryPayload over SSE.
func (m *Manager) SendHistory() {
	if m.deps.SendEvent != nil {
		m.deps.SendEvent("history", m.HistoryPayload())
	}
}

type legacyCheckpoint struct {
	types.Checkpoint
	Snapshot json.RawMessage `json:"snapshot"`
}

func (m *Manager) migrateLegacyCheckpoints(id string) error {
	if m.deps.LegacyCheckpointFile == nil || m.deps.RepoOf == nil {
		return nil
	}
	file := m.deps.LegacyCheckpointFile(id)
	raw, err := os.ReadFile(file)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var legacy []legacyCheckpoint
	_ = json.Unmarshal(raw, &legacy)

	repo := m.deps.RepoOf(id)
	existing, err := repo.List()
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, c := range existing {
		have[c.ID] = true
	}

	for _, item := range legacy {
		if item.ID == "" || len(item.Snapshot) == 0 || have[item.ID] {
			continue
		}
		var snapMap map[string]any
		if err := json.Unmarshal(item.Snapshot, &snapMap); err != nil {
			continue
		}
		warnings := []string{}
		doc, err := model.NormalizeProject(snapMap, model.NormalizeOptions{
			ID:       id,
			Warnings: &warnings,
			RawJSON:  item.Snapshot,
		})
		if err != nil {
			continue
		}
		cp := item.Checkpoint
		cp.Name = model.CleanName(cp.Name, "Checkpoint")
		if cp.Kind == "" {
			if cp.Auto {
				cp.Kind = "auto"
			} else {
				cp.Kind = "manual"
			}
		}
		if _, err := repo.Commit(cp, CloneSnapshot(&doc)); err != nil {
			return err
		}
	}
	return os.Rename(file, file+".migrated")
}

func (m *Manager) trimHistoryLog(id string) {
	if m.deps.QueueDisk == nil || m.deps.HistoryLogFile == nil || m.deps.WriteAtomic == nil {
		return
	}
	_ = m.deps.QueueDisk(func() error {
		file := m.deps.HistoryLogFile(id)
		raw, err := os.ReadFile(file)
		if err != nil {
			return nil
		}
		var lines []string
		for _, line := range strings.Split(string(raw), "\n") {
			if line != "" {
				lines = append(lines, line)
			}
		}
		if len(lines) > HistoryLogLimit {
			trimmed := strings.Join(lines[len(lines)-HistoryLogLimit:], "\n") + "\n"
			return m.deps.WriteAtomic(file, []byte(trimmed))
		}
		return nil
	})
}

// SearchHistory searches the persistent edit log (flushing pending writes first), newest first.
func (m *Manager) SearchHistory(opts SearchHistoryOpts) (SearchHistoryResult, error) {
	if m.deps.FlushWrites != nil {
		if err := m.deps.FlushWrites(); err != nil {
			return SearchHistoryResult{}, err
		}
	}
	var afterTime, beforeTime time.Time
	hasAfter, hasBefore := false, false
	if opts.After != "" {
		t, err := time.Parse(time.RFC3339Nano, opts.After)
		if err != nil {
			return SearchHistoryResult{}, model.NewHttpError(400, "after / before must be ISO dates")
		}
		afterTime = t
		hasAfter = true
	}
	if opts.Before != "" {
		t, err := time.Parse(time.RFC3339Nano, opts.Before)
		if err != nil {
			return SearchHistoryResult{}, model.NewHttpError(400, "after / before must be ISO dates")
		}
		beforeTime = t
		hasBefore = true
	}
	if opts.Source != "" && opts.Source != "mcp" && opts.Source != "you" {
		return SearchHistoryResult{}, model.NewHttpError(400, `source must be "mcp" or "you"`)
	}
	maxN := opts.Limit
	if maxN <= 0 {
		maxN = 100
	}
	if maxN > 1000 {
		maxN = 1000
	}

	state := m.deps.GetState()
	var raw []byte
	if state != nil && m.deps.HistoryLogFile != nil {
		raw, _ = os.ReadFile(m.deps.HistoryLogFile(state.ID))
	}

	m.mu.Lock()
	live := make(map[string]bool, len(m.historyTimeline))
	for _, e := range m.historyTimeline {
		live[e.ID] = true
	}
	m.mu.Unlock()

	lines := strings.Split(string(raw), "\n")
	out := []SearchHistoryEntry{}
	for i := len(lines) - 1; i >= 0 && len(out) < maxN; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var e SearchHistoryEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, e.At)
		if err != nil {
			continue
		}
		if hasAfter && t.Before(afterTime) {
			continue
		}
		if hasBefore && t.After(beforeTime) {
			continue
		}
		if opts.Source != "" && e.Source != opts.Source {
			continue
		}
		if opts.NodeID != "" && !slices.Contains(e.NodeIDs, opts.NodeID) {
			continue
		}
		if e.NodeIDs == nil {
			e.NodeIDs = []string{}
		}
		e.InUndoHistory = live[e.ID]
		out = append(out, e)
	}
	return SearchHistoryResult{Entries: out, Count: len(out), Limit: maxN}, nil
}

func (m *Manager) loadProjectExtras(id string) {
	m.trimHistoryLog(id)

	var cps []types.Checkpoint
	if err := m.migrateLegacyCheckpoints(id); err != nil {
		cps = []types.Checkpoint{}
	} else if m.deps.RepoOf != nil {
		list, err := m.deps.RepoOf(id).List()
		if err != nil {
			cps = []types.Checkpoint{}
		} else {
			cps = list
		}
	}

	remote := types.RemoteStatus{Connected: false}
	if m.deps.RepoOf != nil {
		if rem, err := m.deps.RepoOf(id).PublicRemote(); err == nil {
			remote = rem
		}
	}

	var sessions []types.ActivitySession
	if m.deps.StoredSessions != nil {
		if s, err := m.deps.StoredSessions(id); err == nil {
			sessions = s
		}
	}
	if sessions == nil {
		sessions = []types.ActivitySession{}
	}
	if m.deps.DeleteCachedSessions != nil {
		m.deps.DeleteCachedSessions(id)
	}

	m.mu.Lock()
	m.projectCheckpoints = cps
	m.projectRemote = remote
	m.projectSessions = sessions
	m.mu.Unlock()
}

// StashHistoryOnClose caches sessions and preserves the undo timeline for prevDoc while switching projects.
func (m *Manager) StashHistoryOnClose(prevDoc *types.Doc) {
	if prevDoc == nil {
		return
	}
	m.mu.Lock()
	sessions := cloneSessions(m.projectSessions)
	timeline := slices.Clone(m.historyTimeline)
	cursor := m.historyCursor
	m.mu.Unlock()

	if m.deps.CacheSessions != nil {
		m.deps.CacheSessions(prevDoc.ID, sessions)
	}
	if len(timeline) > 0 {
		fp := historyFingerprint(prevDoc)
		m.mu.Lock()
		delete(m.closedHistories, prevDoc.ID)
		m.closedOrder = slices.DeleteFunc(m.closedOrder, func(s string) bool { return s == prevDoc.ID })
		m.closedHistories[prevDoc.ID] = closedHistory{
			timeline:    timeline,
			cursor:      cursor,
			fingerprint: fp,
		}
		m.closedOrder = append(m.closedOrder, prevDoc.ID)
		for len(m.closedOrder) > ClosedHistoryLimit {
			oldest := m.closedOrder[0]
			m.closedOrder = m.closedOrder[1:]
			delete(m.closedHistories, oldest)
		}
		m.mu.Unlock()
	}
}

// PrepareProjectHistory resets/restores in-memory history for id and returns a loader closure to populate checkpoints/sessions.
func (m *Manager) PrepareProjectHistory(id string, doc *types.Doc) func() {
	fp := historyFingerprint(doc)

	m.mu.Lock()
	kept, hasKept := m.closedHistories[id]
	delete(m.closedHistories, id)
	m.closedOrder = slices.DeleteFunc(m.closedOrder, func(s string) bool { return s == id })
	m.projectSessions = []types.ActivitySession{}
	if hasKept && kept.fingerprint == fp {
		m.historyTimeline = kept.timeline
		m.historyCursor = kept.cursor
	} else {
		m.historyTimeline = []types.HistoryEntry{}
		m.historyCursor = -1
	}
	m.lastMcpWriteAt = map[string]time.Time{}
	m.lastCheckpointHistoryKey = ""
	m.pendingSessionTitles = map[string]string{}
	m.mu.Unlock()

	return func() {
		m.loadProjectExtras(id)
	}
}

// MakeCheckpointEntry constructs a new Checkpoint metadata struct for doc.
func (m *Manager) MakeCheckpointEntry(name string, auto bool, kind string, doc *types.Doc, historyID *string) types.Checkpoint {
	if doc == nil {
		doc = m.deps.GetState()
	}
	if kind == "" {
		if auto {
			kind = "auto"
		} else {
			kind = "manual"
		}
	}
	layers := 0
	if m.deps.LayerCountOf != nil {
		layers = m.deps.LayerCountOf(doc)
	}
	var hID *string
	if historyID != nil {
		v := *historyID
		hID = &v
	}
	return types.Checkpoint{
		ID:         model.NewID(),
		Name:       model.CleanName(name, "Checkpoint"),
		Auto:       auto,
		Kind:       kind,
		At:         nowISO(),
		HistoryID:  hID,
		LayerCount: layers,
		Commit:     nil,
	}
}

// CommitCheckpoint commits doc's snapshot to projectID's git repo asynchronously, updating cp.Commit and auto-pushing if configured.
func (m *Manager) CommitCheckpoint(projectID string, cp *types.Checkpoint, doc *types.Doc) <-chan string {
	ch := make(chan string, 1)
	if cp == nil || m.deps.RepoOf == nil {
		close(ch)
		return ch
	}
	cpVal := *cp
	snap := CloneSnapshot(doc)
	repo := m.deps.RepoOf(projectID)

	pc := &pendingCommit{done: make(chan struct{})}
	m.pcMu.Lock()
	m.pendingCommits[cpVal.ID] = pc
	m.pcMu.Unlock()

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		defer func() {
			close(pc.done)
			m.pcMu.Lock()
			delete(m.pendingCommits, cpVal.ID)
			m.pcMu.Unlock()
			close(ch)
		}()

		oid, err := repo.Commit(cpVal, snap)
		pc.oid = oid
		pc.err = err
		if err != nil {
			return
		}
		m.mu.Lock()
		cp.Commit = &oid
		for i := range m.projectCheckpoints {
			if m.projectCheckpoints[i].ID == cpVal.ID {
				o := oid
				m.projectCheckpoints[i].Commit = &o
			}
		}
		m.mu.Unlock()

		ch <- oid
		m.SendHistory()
		m.autoPush(projectID)
	}()

	return ch
}

func (m *Manager) currentHistoryIDLocked() *string {
	if m.historyCursor >= 0 && m.historyCursor < len(m.historyTimeline) {
		id := m.historyTimeline[m.historyCursor].ID
		return &id
	}
	return nil
}

func (m *Manager) currentStateKeyLocked() string {
	hid := "init"
	if cur := m.currentHistoryIDLocked(); cur != nil {
		hid = *cur
	}
	ver := 0
	if s := m.deps.GetState(); s != nil {
		ver = s.Version
	}
	return fmt.Sprintf("%d:%s:%d", m.historyCursor, hid, ver)
}

// CreateCheckpoint appends a checkpoint to the active project and commits it in the background.
func (m *Manager) CreateCheckpoint(name string, auto bool, kind string) types.Checkpoint {
	state := m.deps.GetState()
	m.mu.Lock()
	hid := m.currentHistoryIDLocked()
	cp := m.MakeCheckpointEntry(name, auto, kind, state, hid)
	m.projectCheckpoints = append(m.projectCheckpoints, cp)
	m.lastCheckpointHistoryKey = m.currentStateKeyLocked()
	cpPtr := &m.projectCheckpoints[len(m.projectCheckpoints)-1]
	m.mu.Unlock()

	m.CommitCheckpoint(state.ID, cpPtr, state)
	m.SendHistory()
	return cp
}

func (m *Manager) ensureAgentStartCheckpoint(ctx context.Context, meta *EditMeta, beforeState *types.Doc) *string {
	store := m.getMCP(ctx, meta)
	agentKey := mcpAgentKeyFromStore(store)
	now := time.Now()

	m.mu.Lock()
	last, ok := m.lastMcpWriteAt[agentKey]
	isNewRun := !ok || now.Sub(last) >= SessionGap
	if !isNewRun {
		m.mu.Unlock()
		return nil
	}
	curKey := m.currentStateKeyLocked()
	if m.lastCheckpointHistoryKey == curKey && len(m.projectCheckpoints) > 0 {
		id := m.projectCheckpoints[len(m.projectCheckpoints)-1].ID
		m.mu.Unlock()
		return &id
	}
	layerCount := 0
	if m.deps.LayerCountOf != nil {
		layerCount = m.deps.LayerCountOf(beforeState)
	}
	if len(m.historyTimeline) == 0 &&
		len(m.projectCheckpoints) == 1 &&
		m.projectCheckpoints[0].Kind == "init" &&
		m.projectCheckpoints[0].LayerCount == layerCount {
		m.lastCheckpointHistoryKey = curKey
		id := m.projectCheckpoints[0].ID
		m.mu.Unlock()
		return &id
	}

	hid := m.currentHistoryIDLocked()
	cp := m.MakeCheckpointEntry("Before agent run", true, "agent-start", beforeState, hid)
	m.projectCheckpoints = append(m.projectCheckpoints, cp)
	m.lastCheckpointHistoryKey = curKey
	cpPtr := &m.projectCheckpoints[len(m.projectCheckpoints)-1]
	m.mu.Unlock()

	m.CommitCheckpoint(beforeState.ID, cpPtr, beforeState)
	id := cp.ID
	return &id
}

type nodeSnapshotView struct {
	pages   []string
	rootID  string
	nodes   map[string]*types.Layer
	overlay map[string]*types.Layer
}

func (v nodeSnapshotView) node(id string) *types.Layer {
	if v.overlay != nil {
		if n, exists := v.overlay[id]; exists {
			return n
		}
	}
	if v.nodes != nil {
		return v.nodes[id]
	}
	return nil
}

func beforeView(state *types.Doc, patch types.Patch) nodeSnapshotView {
	pages := state.Pages
	if patch.Before.Meta != nil && patch.Before.Meta.Pages != nil {
		pages = patch.Before.Meta.Pages
	}
	return nodeSnapshotView{
		pages:   pages,
		rootID:  state.RootID,
		nodes:   state.Nodes,
		overlay: patch.Before.Nodes,
	}
}

func afterView(state *types.Doc) nodeSnapshotView {
	return nodeSnapshotView{
		pages:  state.Pages,
		rootID: state.RootID,
		nodes:  state.Nodes,
	}
}

func artboardNameForNodes(nodeIDs []string, doc nodeSnapshotView, prev *nodeSnapshotView) string {
	for _, id := range nodeIDs {
		var src *nodeSnapshotView
		if doc.node(id) != nil {
			src = &doc
		} else if prev != nil && prev.node(id) != nil {
			src = prev
		}
		if src == nil {
			continue
		}
		cur := src.node(id)
		if cur == nil || slices.Contains(src.pages, cur.ID) {
			continue
		}
		seen := map[string]bool{}
		for cur != nil && cur.ParentID != nil && !slices.Contains(src.pages, *cur.ParentID) {
			if seen[cur.ID] {
				break
			}
			seen[cur.ID] = true
			cur = src.node(*cur.ParentID)
		}
		if cur != nil && cur.ParentID != nil && slices.Contains(src.pages, *cur.ParentID) {
			return cur.Name
		}
	}
	activePage := doc.node(doc.rootID)
	if activePage != nil && len(activePage.Children) > 0 {
		if fb := doc.node(activePage.Children[0]); fb != nil {
			return fb.Name
		}
	}
	if activePage != nil && activePage.Name != "" {
		return activePage.Name
	}
	return "Page 1"
}

func targetSummary(nodeIDs []string, before, after nodeSnapshotView, meta *EditMeta, store *MCPStore) string {
	if meta != nil && meta.Target != "" {
		return meta.Target
	}
	if store != nil && store.Target != "" {
		return store.Target
	}
	var nonPages []string
	for _, id := range nodeIDs {
		if !slices.Contains(after.pages, id) && !slices.Contains(before.pages, id) {
			nonPages = append(nonPages, id)
		}
	}
	idsToUse := nonPages
	if len(idsToUse) == 0 {
		idsToUse = nodeIDs
	}
	idSet := make(map[string]bool, len(idsToUse))
	for _, id := range idsToUse {
		idSet[id] = true
	}
	var topRoots []string
	for _, id := range idsToUse {
		n := after.node(id)
		if n == nil {
			n = before.node(id)
		}
		if n != nil {
			pid := ""
			if n.ParentID != nil {
				pid = *n.ParentID
			}
			if !idSet[pid] {
				topRoots = append(topRoots, id)
			}
		}
	}
	roots := topRoots
	if len(roots) == 0 {
		roots = idsToUse
	}
	if len(roots) == 1 {
		n := after.node(roots[0])
		if n == nil {
			n = before.node(roots[0])
		}
		name := ""
		if n != nil {
			name = n.Name
		}
		clean := model.CleanName(name, "Layer")
		if len(clean) > 36 {
			clean = clean[:36]
		}
		return clean
	}
	if len(roots) > 1 {
		return fmt.Sprintf("%d layers", len(roots))
	}
	page := after.node(after.rootID)
	if page == nil {
		page = before.node(before.rootID)
	}
	name := ""
	if page != nil {
		name = page.Name
	}
	clean := model.CleanName(name, "Canvas")
	if len(clean) > 36 {
		clean = clean[:36]
	}
	return clean
}

func (m *Manager) recordSessionActivity(ctx context.Context, meta *EditMeta, histSource, tool, artboard string, cpID *string, at string) {
	state := m.deps.GetState()
	store := m.getMCP(ctx, meta)
	agentName := "You"
	agentID := ""
	if histSource == "mcp" {
		agentName = "Agent"
		if store != nil && store.Agent != nil {
			if store.Agent.Name != "" {
				agentName = store.Agent.Name
			}
			agentID = store.Agent.ID
		}
	}
	atTime, _ := time.Parse(time.RFC3339Nano, at)

	m.mu.Lock()
	lastIdx := -1
	for i := len(m.projectSessions) - 1; i >= 0; i-- {
		s := &m.projectSessions[i]
		if s.Source == histSource && s.AgentID == agentID {
			lastIdx = i
			break
		}
	}
	canAppend := false
	if lastIdx >= 0 {
		s := &m.projectSessions[lastIdx]
		if !s.Reverted && s.ProjectID == state.ID {
			if upTime, err := time.Parse(time.RFC3339Nano, s.UpdatedAt); err == nil {
				if atTime.Sub(upTime) < SessionGap {
					canAppend = true
				}
			}
		}
	}

	pendingTitle := m.pendingSessionTitles[agentID]
	if canAppend {
		s := &m.projectSessions[lastIdx]
		s.UpdatedAt = at
		s.EditCount++
		if s.ToolCounts == nil {
			s.ToolCounts = map[string]int{}
		}
		s.ToolCounts[tool]++
		if artboard != "" {
			s.Artboard = artboard
		}
		if histSource == "mcp" {
			s.Live = true
			s.AgentName = agentName
			if pendingTitle != "" && s.Title == nil {
				t := pendingTitle
				s.Title = &t
				delete(m.pendingSessionTitles, agentID)
			}
		}
	} else {
		var titlePtr *string
		if histSource == "mcp" && pendingTitle != "" {
			t := pendingTitle
			titlePtr = &t
		}
		ab := artboard
		if ab == "" {
			ab = "Page 1"
		}
		var cpPtr *string
		if cpID != nil {
			v := *cpID
			cpPtr = &v
		}
		sess := types.ActivitySession{
			ID:           model.NewID(),
			ProjectID:    state.ID,
			ProjectName:  state.Name,
			Source:       histSource,
			AgentName:    agentName,
			AgentID:      agentID,
			Title:        titlePtr,
			Artboard:     ab,
			StartedAt:    at,
			UpdatedAt:    at,
			EditCount:    1,
			ToolCounts:   map[string]int{tool: 1},
			CheckpointID: cpPtr,
			Live:         histSource == "mcp",
			Reverted:     false,
		}
		if histSource != "mcp" {
			sess.AgentName = "You"
			sess.AgentID = ""
		}
		m.projectSessions = append(m.projectSessions, sess)
		if histSource == "mcp" {
			delete(m.pendingSessionTitles, agentID)
		}
		if len(m.projectSessions) > 60 {
			m.projectSessions = slices.Clone(m.projectSessions[len(m.projectSessions)-60:])
		}
	}
	sessionsCopy := cloneSessions(m.projectSessions)
	projectID := state.ID
	m.mu.Unlock()

	if m.deps.SaveSessions != nil {
		m.deps.SaveSessions(projectID, sessionsCopy)
	}
	m.SendActivity(false)
}

// AllActivitySessions returns the merged recent sessions across all workspace projects (max 50, newest first).
func (m *Manager) AllActivitySessions() []types.ActivitySession {
	var projects []types.ProjectMeta
	if m.deps.GetWorkspaceProjects != nil {
		projects = m.deps.GetWorkspaceProjects()
	}
	state := m.deps.GetState()
	defaultColor := "#9ad6a4"
	if len(m.deps.ProjectColors) > 0 {
		defaultColor = m.deps.ProjectColors[0]
	}
	nameByID := make(map[string]string, len(projects))
	colorByID := make(map[string]string, len(projects))
	for _, p := range projects {
		nameByID[p.ID] = p.Name
		if p.AccentColor != "" {
			colorByID[p.ID] = p.AccentColor
		} else {
			colorByID[p.ID] = defaultColor
		}
	}

	fetch := m.deps.SortedSessionsOf
	if fetch == nil {
		fetch = m.deps.SessionsOf
	}
	var combined []types.ActivitySession
	if fetch != nil {
		for _, p := range projects {
			list, err := fetch(p.ID)
			if err != nil {
				continue
			}
			for _, s := range list {
				if s.ID != "" {
					combined = append(combined, s)
				}
			}
		}
	}
	if len(projects) > 1 || m.deps.SortedSessionsOf == nil {
		slices.SortStableFunc(combined, func(a, b types.ActivitySession) int {
			return strings.Compare(b.UpdatedAt, a.UpdatedAt)
		})
	}
	if len(combined) > 50 {
		combined = combined[:50]
	}

	now := time.Now()
	presSize := 0
	if m.deps.GetPresenceSize != nil {
		presSize = m.deps.GetPresenceSize()
	}
	out := make([]types.ActivitySession, len(combined))
	for i, s := range combined {
		cp := s
		if n := nameByID[s.ProjectID]; n != "" {
			cp.ProjectName = n
		} else if cp.ProjectName == "" {
			cp.ProjectName = "Project"
		}
		if c := colorByID[s.ProjectID]; c != "" {
			cp.AccentColor = c
		} else {
			cp.AccentColor = defaultColor
		}
		recent := false
		if up, err := time.Parse(time.RFC3339Nano, s.UpdatedAt); err == nil {
			recent = now.Sub(up) < SessionGap
		}
		cp.Live = s.Source == "mcp" && s.Live && !s.Reverted && state != nil && s.ProjectID == state.ID && (presSize > 0 || recent)
		out[i] = cp
	}
	return out
}

func (m *Manager) flushActivity() {
	m.actMu.Lock()
	if m.closed {
		m.actMu.Unlock()
		return
	}
	if m.actTimer != nil {
		m.actTimer.Stop()
		m.actTimer = nil
	}
	if m.actInFlight {
		m.actPending = true
		m.actMu.Unlock()
		return
	}
	m.actInFlight = true
	m.actMu.Unlock()

	sessions := m.AllActivitySessions()
	if m.deps.SendEvent != nil {
		m.deps.SendEvent("activity", map[string]any{"sessions": sessions})
	}

	m.actMu.Lock()
	m.actInFlight = false
	rerun := m.actPending && !m.closed
	m.actPending = false
	m.actMu.Unlock()

	if rerun {
		m.flushActivity()
	}
}

// SendActivity emits the merged activity session feed over SSE (throttled unless immediate is true).
func (m *Manager) SendActivity(immediate bool) {
	throttleMs := m.deps.PersistThrottleMs
	if immediate || throttleMs <= 0 {
		m.flushActivity()
		return
	}
	m.actMu.Lock()
	defer m.actMu.Unlock()
	if m.closed || m.actTimer != nil {
		return
	}
	m.actTimer = time.AfterFunc(time.Duration(throttleMs)*time.Millisecond, func() {
		m.flushActivity()
	})
}

// Mutate applies fn inside a tracked history transaction and commits an undoable step.
// Inside an active Batch, fn executes immediately and merges into the batch's single step.
func (m *Manager) Mutate(ctx context.Context, source string, fn func(*types.Doc) error, meta *EditMeta) error {
	state := m.deps.GetState()
	m.mu.Lock()
	inBatch := m.batchDepth > 0
	m.mu.Unlock()
	if inBatch {
		if meta != nil && meta.TouchAll && state != nil {
			for id := range state.Nodes {
				m.tracker.Touch(id)
			}
			m.tracker.TouchRootCss()
			m.tracker.TouchIcons()
			m.tracker.TouchComponents()
		}
		err := fn(state)
		if meta != nil && meta.TouchAll && state != nil {
			m.tracker.TouchAddedNodes()
		}
		return err
	}

	histSource := "you"
	if source == "mcp" {
		histSource = "mcp"
	}
	var startCpID *string
	if histSource == "mcp" {
		startCpID = m.ensureAgentStartCheckpoint(ctx, meta, state)
	}
	tr := m.tracker.BeginTracking()
	if meta != nil && meta.TouchAll && state != nil {
		m.tracker.MarkNodesReplaced(state.Nodes)
		m.tracker.TouchRootCss()
		m.tracker.TouchIcons()
		m.tracker.TouchComponents()
	}
	if err := fn(state); err != nil {
		m.tracker.RollbackTracking(tr)
		return err
	}
	patch := m.tracker.EndTracking(tr)
	m.commit(ctx, source, patch, meta, startCpID)
	return nil
}

// Batch groups multiple edits executed inside fn into a single undo/redo step (all-or-nothing on error).
func (m *Manager) Batch(ctx context.Context, source string, fn func() error, meta *EditMeta) error {
	m.mu.Lock()
	alreadyInBatch := m.batchDepth > 0
	if !alreadyInBatch {
		m.batchDepth = 1
	} else {
		m.batchDepth++
	}
	m.mu.Unlock()

	if alreadyInBatch {
		defer func() {
			m.mu.Lock()
			m.batchDepth--
			m.mu.Unlock()
		}()
		return fn()
	}

	state := m.deps.GetState()
	histSource := "you"
	if source == "mcp" {
		histSource = "mcp"
	}
	var startCpID *string
	if histSource == "mcp" {
		startCpID = m.ensureAgentStartCheckpoint(ctx, meta, state)
	}
	tr := m.tracker.BeginTracking()

	err := fn()

	m.mu.Lock()
	m.batchDepth = 0
	m.mu.Unlock()

	if err != nil {
		m.tracker.RollbackTracking(tr)
		return err
	}
	patch := m.tracker.EndTracking(tr)
	m.commit(ctx, source, patch, meta, startCpID)
	return nil
}

// syncCommentsWithState updates threads after the layers changed. newStep is true for a new edit (not undo or
// redo): that edit drops the redo history, so a thread's pin trail is cut back to the layer it is on now.
func (m *Manager) syncCommentsWithState(stepNum int, newStep bool) bool {
	state := m.deps.GetState()
	if state == nil || len(state.Comments) == 0 {
		return false
	}
	changed := false
	for i := range state.Comments {
		c := &state.Comments[i]
		if newStep {
			if k := slices.Index(c.PinTrail, c.NodeID); k >= 0 && k < len(c.PinTrail)-1 {
				c.PinTrail = c.PinTrail[:k+1]
				changed = true
			}
			if len(c.PinTrail) == 1 {
				c.PinTrail = nil
				changed = true
			}
		}
		// A thread an agent moved off a rebuilt or deleted layer follows undo and redo: it sits on the oldest
		// layer of its trail that exists (the user's original layer once undo brings it back).
		for _, id := range c.PinTrail {
			if state.Nodes[id] != nil {
				if c.NodeID != id {
					c.NodeID = id
					changed = true
				}
				break
			}
		}
		if n := state.Nodes[c.NodeID]; n != nil {
			if c.LayerName != n.Name {
				c.LayerName = n.Name
				changed = true
			}
			if m.deps.SafePageOf != nil {
				if pid := m.deps.SafePageOf(c.NodeID); pid != "" && c.PageID != pid {
					c.PageID = pid
					changed = true
				}
			}
			if c.DeletedInStep != nil {
				c.DeletedInStep = nil
				changed = true
			}
		} else if c.DeletedInStep == nil {
			v := stepNum
			if v < 1 {
				v = 1
			}
			c.DeletedInStep = &v
			changed = true
		}
	}
	return changed
}

func (m *Manager) commit(ctx context.Context, source string, patch types.Patch, meta *EditMeta, startCpID *string) {
	state := m.deps.GetState()
	histSource := "you"
	if source == "mcp" {
		histSource = "mcp"
	}
	store := m.getMCP(ctx, meta)
	tool := ""
	if meta != nil {
		tool = meta.Tool
	}
	if tool == "" && store != nil {
		tool = store.Tool
	}
	if tool == "" {
		if histSource == "mcp" {
			tool = "mcp_edit"
		} else {
			tool = "Edit"
		}
	}

	bView := beforeView(state, patch)
	aView := afterView(state)

	var nodeIDs []string
	if meta != nil && len(meta.NodeIDs) > 0 {
		nodeIDs = slices.Clone(meta.NodeIDs)
	} else {
		beforeKeys := make([]string, 0, len(patch.Before.Nodes))
		for id := range patch.Before.Nodes {
			beforeKeys = append(beforeKeys, id)
		}
		slices.Sort(beforeKeys)
		for _, id := range beforeKeys {
			if !slices.Contains(state.Pages, id) && !slices.Contains(bView.pages, id) {
				nodeIDs = append(nodeIDs, id)
				if len(nodeIDs) >= 60 {
					break
				}
			}
		}
	}
	if nodeIDs == nil {
		nodeIDs = []string{}
	}

	target := targetSummary(nodeIDs, bView, aView, meta, store)
	label := ""
	if meta != nil {
		label = meta.Label
	}
	if label == "" {
		label = tool + " · " + target
	}
	at := nowISO()

	layerCount := 0
	if m.deps.LayerCountOf != nil {
		layerCount = m.deps.LayerCountOf(state)
	}

	var agentID *string
	agentName, agentColor := "", ""
	if histSource == "mcp" {
		agentName = "Agent"
		if store != nil && store.Agent != nil {
			if store.Agent.ID != "" {
				id := store.Agent.ID
				agentID = &id
			}
			if store.Agent.Name != "" {
				agentName = store.Agent.Name
			}
			agentColor = store.Agent.Color
		}
	}

	entry := types.HistoryEntry{
		ID:         model.NewID(),
		Patch:      patch,
		Source:     histSource,
		AgentID:    agentID,
		AgentName:  agentName,
		AgentColor: agentColor,
		Tool:       tool,
		Target:     target,
		Label:      label,
		NodeIDs:    nodeIDs,
		LayerCount: layerCount,
		At:         at,
	}
	if meta != nil {
		entry.Kind = meta.Kind
		if len(meta.RevertOf) > 0 {
			entry.RevertOf = slices.Clone(meta.RevertOf)
		}
	}

	m.mu.Lock()
	if m.historyCursor < len(m.historyTimeline)-1 {
		m.historyTimeline = slices.Clone(m.historyTimeline[:m.historyCursor+1])
	}
	state.Version++
	m.historyTimeline = append(m.historyTimeline, entry)
	if len(m.historyTimeline) > HistoryLimit {
		m.historyTimeline = slices.Clone(m.historyTimeline[1:])
	}
	m.historyCursor = len(m.historyTimeline) - 1
	cursorStep := m.historyCursor + 1
	if histSource == "mcp" {
		m.lastMcpWriteAt[mcpAgentKeyFromStore(store)] = time.Now()
	}
	m.mu.Unlock()

	if m.deps.ScheduleLogAppend != nil {
		logRec := map[string]any{
			"id":      entry.ID,
			"at":      at,
			"source":  histSource,
			"tool":    tool,
			"target":  target,
			"label":   label,
			"nodeIds": nodeIDs,
		}
		if histSource == "mcp" && store != nil && store.Agent != nil && store.Agent.ID != "" {
			logRec["agentId"] = store.Agent.ID
		}
		m.deps.ScheduleLogAppend(state.ID, logRec)
	}

	commentsChanged := m.syncCommentsWithState(cursorStep, true)

	artboard := ""
	if meta != nil {
		artboard = meta.Artboard
	}
	if artboard == "" {
		artboard = artboardNameForNodes(nodeIDs, aView, &bView)
	}
	m.recordSessionActivity(ctx, meta, histSource, tool, artboard, startCpID, at)

	// Publish before Persist: an unthrottled write serialises the published snapshot right away.
	if m.deps.Publish != nil {
		m.deps.Publish(&patch)
	}
	if m.deps.Persist != nil {
		m.deps.Persist(true)
	}
	afterIDs := make([]string, 0, len(patch.After.Nodes))
	for id := range patch.After.Nodes {
		afterIDs = append(afterIDs, id)
	}
	if m.deps.BroadcastPatchChanges != nil {
		cssChanged := (patch.Before.Meta != nil && patch.Before.Meta.RootCss != nil) || (patch.After.Meta != nil && patch.After.Meta.RootCss != nil)
		compsChanged := (patch.Before.Meta != nil && patch.Before.Meta.Components != nil) || (patch.After.Meta != nil && patch.After.Meta.Components != nil)
		m.deps.BroadcastPatchChanges(source, afterIDs, state.Version-1, cssChanged, compsChanged)
	} else if m.deps.BroadcastPatch != nil {
		m.deps.BroadcastPatch(source, afterIDs, state.Version-1)
	}
	m.SendHistory()
	if commentsChanged && m.deps.SendEvent != nil {
		m.deps.SendEvent("comments", map[string]any{"comments": state.Comments})
	}
}

func (m *Manager) moveHistoryCursor(target int) []string {
	state := m.deps.GetState()
	touched := map[string]bool{}
	var order []string
	addTouched := func(side types.PatchSide) {
		for id := range side.Nodes {
			if !touched[id] {
				touched[id] = true
				order = append(order, id)
			}
		}
		m.tracker.ApplyPatchSide(side)
	}

	m.mu.Lock()
	for m.historyCursor > target {
		side := m.historyTimeline[m.historyCursor].Patch.Before
		addTouched(side)
		m.historyCursor--
	}
	for m.historyCursor < target {
		m.historyCursor++
		side := m.historyTimeline[m.historyCursor].Patch.After
		addTouched(side)
	}
	state.Version++
	m.mu.Unlock()
	return order
}

func (m *Manager) afterHistoryMove(source string, touched []string) {
	state := m.deps.GetState()
	m.mu.Lock()
	step := m.historyCursor + 1
	m.mu.Unlock()
	if step < 1 {
		step = 1
	}
	commentsChanged := m.syncCommentsWithState(step, false)
	if m.deps.Publish != nil {
		m.deps.Publish(nil) // undo/redo/jump can span many steps: publish a full snapshot
	}
	if m.deps.Persist != nil {
		m.deps.Persist(true)
	}
	if m.deps.BroadcastPatch != nil {
		m.deps.BroadcastPatch(source, touched, state.Version-1)
	}
	m.SendHistory()
	if commentsChanged && m.deps.SendEvent != nil {
		m.deps.SendEvent("comments", map[string]any{"comments": state.Comments})
	}
}

// StepHistory steps backward ("undo") or forward ("redo") one entry in the timeline.
func (m *Manager) StepHistory(source, direction string) bool {
	m.mu.Lock()
	cur := m.historyCursor
	tlLen := len(m.historyTimeline)
	m.mu.Unlock()

	if direction == "undo" {
		if cur < 0 {
			return false
		}
		m.afterHistoryMove(source, m.moveHistoryCursor(cur-1))
		return true
	}
	if cur >= tlLen-1 {
		return false
	}
	m.afterHistoryMove(source, m.moveHistoryCursor(cur+1))
	return true
}

func isMineFn(me string) func(types.HistoryEntry) bool {
	return func(e types.HistoryEntry) bool {
		if e.Source != "mcp" {
			return false
		}
		return e.AgentID == nil || *e.AgentID == "" || me == "" || *e.AgentID == me
	}
}

func buildStepInfo(e types.HistoryEntry, mine func(types.HistoryEntry) bool) *StepInfo {
	by := "user"
	agent := ""
	if e.Source == "mcp" {
		if mine(e) {
			by = "agent"
		} else {
			by = "another agent"
			agent = e.AgentName
		}
	}
	return &StepInfo{
		Label: e.Label,
		By:    by,
		Agent: agent,
		At:    e.At,
	}
}

func (m *Manager) pointCursorAt(ctx context.Context, meta *EditMeta, res AgentStepResult, direction string) {
	ok := false
	if direction == "undo" && res.Undone != nil {
		ok = *res.Undone
	} else if direction == "redo" && res.Redone != nil {
		ok = *res.Redone
	}
	if !ok {
		return
	}
	state := m.deps.GetState()
	var ids []string
	var entryTarget string
	m.mu.Lock()
	for _, e := range m.historyTimeline {
		if res.Step != nil && e.Label == res.Step.Label && e.At == res.Step.At {
			entryTarget = e.Target
			for _, id := range e.NodeIDs {
				if state.Nodes[id] != nil && (m.deps.IsPage == nil || !m.deps.IsPage(id)) {
					ids = append(ids, id)
				}
			}
			break
		}
	}
	m.mu.Unlock()

	if len(ids) > 0 {
		if m.deps.TouchPresenceCtx != nil {
			m.deps.TouchPresenceCtx(ctx, ids, direction, entryTarget)
		} else if m.deps.TouchPresence != nil {
			m.deps.TouchPresence(ids, direction, entryTarget)
		}
		return
	}
	store := m.getMCP(ctx, meta)
	if store != nil && store.Agent != nil && store.Agent.ID != "" && m.deps.DeleteAgentCursor != nil {
		if m.deps.DeleteAgentCursor(store.Agent.ID) && m.deps.EmitPresence != nil {
			m.deps.EmitPresence(false)
		}
	}
}

func (m *Manager) annotateSkippedLocked(skipped []SkippedItem, entries []types.HistoryEntry, mine func(types.HistoryEntry) bool) []KeptItem {
	from := len(m.historyTimeline)
	entryIDs := make(map[string]bool, len(entries))
	for _, e := range entries {
		entryIDs[e.ID] = true
		for idx, tl := range m.historyTimeline {
			if tl.ID == e.ID && idx < from {
				from = idx
			}
		}
	}
	if from == len(m.historyTimeline) {
		from = -1
	}

	out := make([]KeptItem, len(skipped))
	for i, sk := range skipped {
		bySet := map[string]bool{}
		var byList []string
		for idx := from + 1; idx <= m.historyCursor && idx < len(m.historyTimeline); idx++ {
			e := m.historyTimeline[idx]
			if entryIDs[e.ID] || mine(e) {
				continue
			}
			if _, ok := e.Patch.After.Nodes[sk.ID]; ok {
				who := "you"
				if e.Source == "mcp" {
					if e.AgentName != "" {
						who = e.AgentName
					} else {
						who = "another agent"
					}
				}
				if !bySet[who] {
					bySet[who] = true
					byList = append(byList, who)
				}
			}
		}
		out[i] = KeptItem{
			Layer:    sk.Name,
			ID:       sk.ID,
			Fields:   sk.Fields,
			EditedBy: byList,
		}
	}
	return out
}

func describeKept(ann []KeptItem) string {
	if len(ann) == 0 {
		return ""
	}
	limit := len(ann)
	if limit > 3 {
		limit = 3
	}
	parts := make([]string, limit)
	for i := 0; i < limit; i++ {
		k := ann[i]
		if len(k.EditedBy) > 0 {
			parts[i] = fmt.Sprintf("%s by %s", k.Layer, strings.Join(k.EditedBy, ", "))
		} else {
			parts[i] = k.Layer
		}
	}
	return " (" + strings.Join(parts, "; ") + ")"
}

func (m *Manager) selectiveRevert(ctx context.Context, entries []types.HistoryEntry, source, tool, target, kind string, mine func(types.HistoryEntry) bool) (string, int, []KeptItem, []string, string, error) {
	label := tool + " · " + target
	patches := make([]types.Patch, len(entries))
	revertOf := make([]string, len(entries))
	for i, e := range entries {
		patches[i] = e.Patch
		revertOf[i] = e.ID
	}

	var revRes RevertResult
	var kept []KeptItem

	err := m.Mutate(ctx, source, func(s *types.Doc) error {
		revRes = RevertPatches(s, patches)
		m.mu.Lock()
		kept = m.annotateSkippedLocked(revRes.Skipped, entries, mine)
		m.mu.Unlock()
		if len(revRes.Reverted) == 0 {
			what := "those steps"
			if len(entries) == 1 {
				what = fmt.Sprintf(`"%s"`, entries[0].Label)
			}
			he := model.NewHttpError(409, fmt.Sprintf("Nothing was changed: everything %s did has been edited since by someone else%s", what, describeKept(kept)))
			he.Details = map[string]any{"skipped": kept}
			return he
		}
		return nil
	}, &EditMeta{
		Tool:     tool,
		Target:   target,
		Label:    label,
		Kind:     kind,
		RevertOf: revertOf,
		TouchAll: true,
	})
	if err != nil {
		return "", 0, nil, nil, "", err
	}

	m.mu.Lock()
	entryID := m.historyTimeline[m.historyCursor].ID
	m.mu.Unlock()

	note := ""
	if len(revRes.Skipped) > 0 || len(revRes.MetaSkipped) > 0 {
		note = "Some changes were kept because someone else edited them afterwards; see kept"
	}
	var keptOut []KeptItem
	if len(revRes.Skipped) > 0 {
		keptOut = kept
	}
	var keptShared []string
	if len(revRes.MetaSkipped) > 0 {
		keptShared = revRes.MetaSkipped
	}
	return entryID, len(revRes.Reverted), keptOut, keptShared, note, nil
}

// AgentHistoryStep performs an agent-scoped undo or redo, using selective field revert when others edited later.
func (m *Manager) AgentHistoryStep(ctx context.Context, direction string, includeUserEdits, includeOtherAgentsEdits bool) (AgentStepResult, error) {
	store := m.getMCP(ctx, nil)
	me := ""
	if store != nil && store.Agent != nil {
		me = store.Agent.ID
	}
	mine := isMineFn(me)

	m.mu.Lock()
	var top *types.HistoryEntry
	if direction == "undo" {
		if m.historyCursor >= 0 && m.historyCursor < len(m.historyTimeline) {
			cp := m.historyTimeline[m.historyCursor]
			top = &cp
		}
	} else {
		if m.historyCursor+1 >= 0 && m.historyCursor+1 < len(m.historyTimeline) {
			cp := m.historyTimeline[m.historyCursor+1]
			top = &cp
		}
	}
	m.mu.Unlock()

	if top != nil && !mine(*top) && ((top.Source != "mcp" && includeUserEdits) || (top.Source == "mcp" && includeOtherAgentsEdits)) {
		m.StepHistory("mcp", direction)
		t := true
		res := AgentStepResult{Mode: "history", Step: buildStepInfo(*top, mine)}
		if direction == "undo" {
			res.Undone = &t
		} else {
			res.Redone = &t
		}
		return res, nil
	}

	var res AgentStepResult
	var err error
	if direction == "undo" {
		res, err = m.agentUndo(ctx, mine)
	} else {
		res, err = m.agentRedo(ctx, mine)
	}
	if err != nil {
		return AgentStepResult{}, err
	}
	m.pointCursorAt(ctx, nil, res, direction)
	return res, nil
}

func (m *Manager) agentUndo(ctx context.Context, mine func(types.HistoryEntry) bool) (AgentStepResult, error) {
	m.mu.Lock()
	idx := -1
	for i := m.historyCursor; i >= 0; i-- {
		e := m.historyTimeline[i]
		if mine(e) && e.RevertedBy == "" && e.Kind != "agent-undo" {
			idx = i
			break
		}
	}
	if idx == -1 {
		m.mu.Unlock()
		f := false
		return AgentStepResult{Undone: &f, Reason: "Nothing of yours to undo in the recent history"}, nil
	}
	e := m.historyTimeline[idx]
	isTop := idx == m.historyCursor
	m.mu.Unlock()

	t := true
	if isTop {
		m.StepHistory("mcp", "undo")
		return AgentStepResult{Undone: &t, Mode: "history", Step: buildStepInfo(e, mine)}, nil
	}

	entryID, changed, kept, keptShared, note, err := m.selectiveRevert(ctx, []types.HistoryEntry{e}, "mcp", "undo", e.Label, "agent-undo", mine)
	if err != nil {
		return AgentStepResult{}, err
	}
	m.mu.Lock()
	for i := range m.historyTimeline {
		if m.historyTimeline[i].ID == e.ID {
			m.historyTimeline[i].RevertedBy = entryID
			break
		}
	}
	m.mu.Unlock()

	return AgentStepResult{
		Undone:     &t,
		Mode:       "selective",
		Step:       buildStepInfo(e, mine),
		Changed:    changed,
		Kept:       kept,
		KeptShared: keptShared,
		Note:       note,
	}, nil
}

func (m *Manager) agentRedo(ctx context.Context, mine func(types.HistoryEntry) bool) (AgentStepResult, error) {
	t := true
	f := false

	m.mu.Lock()
	if m.historyCursor+1 < len(m.historyTimeline) {
		next := m.historyTimeline[m.historyCursor+1]
		if mine(next) {
			m.mu.Unlock()
			m.StepHistory("mcp", "redo")
			return AgentStepResult{Redone: &t, Mode: "history", Step: buildStepInfo(next, mine)}, nil
		}
	}
	var undoEntry *types.HistoryEntry
	for i := m.historyCursor; i >= 0; i-- {
		e := m.historyTimeline[i]
		if !mine(e) {
			continue
		}
		if e.Kind == "agent-undo" {
			if e.RedoneBy == "" {
				cp := e
				undoEntry = &cp
				break
			}
			continue
		}
		if e.Kind == "agent-redo" {
			continue
		}
		break
	}
	if undoEntry == nil {
		m.mu.Unlock()
		return AgentStepResult{Redone: &f, Reason: "Nothing of yours to redo"}, nil
	}
	var targetEntry *types.HistoryEntry
	if len(undoEntry.RevertOf) > 0 {
		for i := range m.historyTimeline {
			if m.historyTimeline[i].ID == undoEntry.RevertOf[0] {
				cp := m.historyTimeline[i]
				targetEntry = &cp
				break
			}
		}
	}
	m.mu.Unlock()

	targetLabel := undoEntry.Target
	if targetEntry != nil && targetEntry.Label != "" {
		targetLabel = targetEntry.Label
	}
	entryID, changed, kept, keptShared, note, err := m.selectiveRevert(ctx, []types.HistoryEntry{*undoEntry}, "mcp", "redo", targetLabel, "agent-redo", mine)
	if err != nil {
		return AgentStepResult{}, err
	}
	m.mu.Lock()
	for i := range m.historyTimeline {
		if m.historyTimeline[i].ID == undoEntry.ID {
			m.historyTimeline[i].RedoneBy = entryID
			break
		}
	}
	m.mu.Unlock()

	step := &StepInfo{Label: undoEntry.Label}
	if targetEntry != nil {
		step = buildStepInfo(*targetEntry, mine)
	}
	return AgentStepResult{
		Redone:     &t,
		Mode:       "selective",
		Step:       step,
		Changed:    changed,
		Kept:       kept,
		KeptShared: keptShared,
		Note:       note,
	}, nil
}

// JumpHistory jumps directly to history targetIndex (-1..len(timeline)-1).
func (m *Manager) JumpHistory(source string, targetIndex int) (JumpResult, error) {
	m.mu.Lock()
	tlLen := len(m.historyTimeline)
	cur := m.historyCursor
	m.mu.Unlock()

	if targetIndex < -1 || targetIndex >= tlLen {
		return JumpResult{}, model.NewHttpError(400, "Invalid history index")
	}
	if targetIndex == cur {
		return JumpResult{Cursor: cur, Moved: 0}, nil
	}
	moved := cur - targetIndex
	if moved < 0 {
		moved = -moved
	}
	m.afterHistoryMove(source, m.moveHistoryCursor(targetIndex))
	return JumpResult{Cursor: targetIndex, Moved: moved}, nil
}

// UndoLastAgentRun jumps back before the contiguous latest MCP agent run.
func (m *Manager) UndoLastAgentRun(source string) UndoLastRunResult {
	m.mu.Lock()
	lastMcp := -1
	for i := m.historyCursor; i >= 0; i-- {
		if m.historyTimeline[i].Source == "mcp" {
			lastMcp = i
			break
		}
	}
	if lastMcp == -1 {
		cur := m.historyCursor
		m.mu.Unlock()
		return UndoLastRunResult{OK: false, Undone: 0, Cursor: cur}
	}
	runAgent := ""
	if m.historyTimeline[lastMcp].AgentID != nil {
		runAgent = *m.historyTimeline[lastMcp].AgentID
	}
	firstMcp := lastMcp
	for firstMcp > 0 && m.historyTimeline[firstMcp-1].Source == "mcp" {
		prevAgent := ""
		if m.historyTimeline[firstMcp-1].AgentID != nil {
			prevAgent = *m.historyTimeline[firstMcp-1].AgentID
		}
		if prevAgent != runAgent {
			break
		}
		firstMcp--
	}
	m.mu.Unlock()

	res, _ := m.JumpHistory(source, firstMcp-1)
	return UndoLastRunResult{OK: true, Undone: res.Moved, Cursor: res.Cursor}
}

// RestoreCheckpointByID restores checkpoint id as a single undoable Mutate step.
func (m *Manager) RestoreCheckpointByID(ctx context.Context, id, source string) (CheckpointRef, error) {
	if source == "" {
		source = "api"
	}
	m.mu.Lock()
	var cp *types.Checkpoint
	for i := range m.projectCheckpoints {
		if m.projectCheckpoints[i].ID == id {
			c := m.projectCheckpoints[i]
			cp = &c
			break
		}
	}
	allCPs := slices.Clone(m.projectCheckpoints)
	m.mu.Unlock()

	if cp == nil {
		items := make([]model.NamedItem, len(allCPs))
		for i, c := range allCPs {
			items[i] = model.NamedItem{ID: c.ID, Name: c.Name}
		}
		return CheckpointRef{}, model.NewHttpError(404, fmt.Sprintf(`Checkpoint "%s" not found%s`, id, model.DidYouMean("checkpoint", id, items)))
	}

	state := m.deps.GetState()
	projectID := state.ID
	oid := ""
	if cp.Commit != nil {
		oid = *cp.Commit
	}
	if oid == "" {
		m.pcMu.Lock()
		pc := m.pendingCommits[cp.ID]
		m.pcMu.Unlock()
		if pc != nil {
			<-pc.done
			if pc.err == nil {
				oid = pc.oid
			}
		}
	}
	if oid == "" {
		return CheckpointRef{}, model.NewHttpError(409, fmt.Sprintf(`Checkpoint "%s" was not saved and can't be restored`, cp.Name))
	}

	snap, err := m.deps.RepoOf(projectID).Read(oid)
	if err != nil {
		return CheckpointRef{}, err
	}
	if m.deps.GetState().ID != projectID {
		return CheckpointRef{}, model.NewHttpError(409, "The open project changed while restoring; try again")
	}

	err = m.Mutate(ctx, source, func(s *types.Doc) error {
		m.tracker.TouchRootCss()
		m.tracker.TouchIcons()
		m.tracker.TouchComponents()
		prevNodes := s.Nodes
		s.Pages = slices.Clone(snap.Pages)
		if !slices.Contains(snap.Pages, s.RootID) && snap.RootID != "" {
			s.RootID = snap.RootID
		}
		newNodes := make(map[string]*types.Layer, len(snap.Nodes))
		for nid, n := range snap.Nodes {
			if n != nil {
				newNodes[nid] = CloneLayer(n)
			}
		}
		s.Nodes = newNodes
		m.tracker.MarkNodesReplaced(prevNodes)
		s.RootCss = CloneRootCss(snap.RootCss)
		s.Icons = CloneIcons(snap.Icons)
		s.Components = CloneComponents(snap.Components)
		return nil
	}, &EditMeta{
		Tool:   "Restore checkpoint",
		Target: cp.Name,
		Label:  "Restore checkpoint · " + cp.Name,
	})
	if err != nil {
		return CheckpointRef{}, err
	}
	return CheckpointRef{ID: cp.ID, Name: cp.Name}, nil
}

// RestoreCheckpointForMCP restores checkpoint id for an MCP agent, blocking on later edits by others unless force=true.
func (m *Manager) RestoreCheckpointForMCP(ctx context.Context, id string, force bool) (CheckpointRef, error) {
	m.mu.Lock()
	var cp *types.Checkpoint
	for i := range m.projectCheckpoints {
		if m.projectCheckpoints[i].ID == id {
			c := m.projectCheckpoints[i]
			cp = &c
			break
		}
	}
	m.mu.Unlock()

	if cp != nil && !force {
		store := m.getMCP(ctx, nil)
		agentID := ""
		if store != nil && store.Agent != nil {
			agentID = store.Agent.ID
		}
		count, who := m.editsByOthersSince(cp.At, "mcp", agentID)
		if count > 0 {
			plural := "s"
			if count == 1 {
				plural = ""
			}
			return CheckpointRef{}, model.NewHttpError(409, fmt.Sprintf(`Restoring "%s" would also discard %d later edit%s by %s, so nothing was done. To take back only your own changes use undo; pass force: true only if the user asked to restore the whole project`, cp.Name, count, plural, strings.Join(who, ", ")))
		}
	}
	return m.RestoreCheckpointByID(ctx, id, "mcp")
}

// ---------------------------------------------------------------------------
// Git remote API
// ---------------------------------------------------------------------------

func (m *Manager) refreshRemote(projectID string) {
	state := m.stateSnapshot()
	if state == nil || state.ID != projectID || m.deps.RepoOf == nil {
		return
	}
	repo := m.deps.RepoOf(projectID)
	if repo == nil {
		return
	}
	rem, err := repo.PublicRemote()
	if err != nil {
		return
	}
	m.mu.Lock()
	m.projectRemote = rem
	m.mu.Unlock()
	m.SendHistory()
}

// activeRepo returns the open project's id and checkpoint repo, or a 409 when no project is open.
func (m *Manager) activeRepo() (string, *checkpoint.Repo, error) {
	state := m.stateSnapshot()
	if state == nil || state.ID == "" {
		return "", nil, model.NewHttpError(409, "No project is open")
	}
	if m.deps.RepoOf == nil {
		return "", nil, model.NewHttpError(500, "Checkpoints are not available")
	}
	repo := m.deps.RepoOf(state.ID)
	if repo == nil {
		return "", nil, model.NewHttpError(500, fmt.Sprintf("No checkpoint repository for project %q", state.ID))
	}
	return state.ID, repo, nil
}

// GitStatus returns the remote status, branch, and checkpoint count for the active project.
func (m *Manager) GitStatus() (GitStatusResponse, error) {
	_, repo, err := m.activeRepo()
	if err != nil {
		return GitStatusResponse{}, err
	}
	rem, err := repo.PublicRemote()
	if err != nil {
		return GitStatusResponse{}, err
	}
	m.mu.Lock()
	cpCount := len(m.projectCheckpoints)
	m.mu.Unlock()
	return GitStatusResponse{
		Remote:      rem,
		Branch:      "main",
		Checkpoints: cpCount,
	}, nil
}

// GitConnect saves the git remote configuration for the active project.
func (m *Manager) GitConnect(p checkpoint.SetRemoteParams) (types.RemoteStatus, error) {
	id, repo, err := m.activeRepo()
	if err != nil {
		return types.RemoteStatus{}, err
	}
	out, err := repo.SetRemote(p)
	if err != nil {
		return types.RemoteStatus{}, err
	}
	m.refreshRemote(id)
	return out, nil
}

// GitDisconnect removes the git remote configuration for the active project.
func (m *Manager) GitDisconnect() (types.RemoteStatus, error) {
	id, repo, err := m.activeRepo()
	if err != nil {
		return types.RemoteStatus{}, err
	}
	out, err := repo.ClearRemote()
	if err != nil {
		return types.RemoteStatus{}, err
	}
	m.refreshRemote(id)
	return out, nil
}

// GitPush pushes checkpoints from the active project's repo to its remote.
func (m *Manager) GitPush(ctx context.Context) (checkpoint.PushResult, error) {
	id, repo, err := m.activeRepo()
	if err != nil {
		return checkpoint.PushResult{}, err
	}
	defer m.refreshRemote(id)
	return repo.Push(ctx)
}

// GitPull fetches and integrates remote checkpoints without altering the open document.
func (m *Manager) GitPull(ctx context.Context) (GitPullResponse, error) {
	id, repo, err := m.activeRepo()
	if err != nil {
		return GitPullResponse{}, err
	}
	defer m.refreshRemote(id)

	res, err := repo.Pull(ctx)
	if err != nil {
		return GitPullResponse{}, err
	}

	m.mu.Lock()
	before := make(map[string]bool, len(m.projectCheckpoints))
	for _, c := range m.projectCheckpoints {
		before[c.ID] = true
	}
	m.mu.Unlock()

	list, err := repo.List()
	if err != nil {
		return GitPullResponse{}, err
	}
	m.mu.Lock()
	if cur := m.stateSnapshot(); cur != nil && cur.ID == id {
		m.projectCheckpoints = list
	}
	m.mu.Unlock()

	added := []GitPullAddedItem{}
	for _, c := range list {
		if !before[c.ID] {
			added = append(added, GitPullAddedItem{ID: c.ID, Name: c.Name, At: c.At})
		}
	}
	return GitPullResponse{
		Pulled: res.Pulled,
		Mode:   res.Mode,
		Commit: res.Commit,
		Added:  added,
	}, nil
}

func (m *Manager) autoPush(projectID string) {
	if m.deps.RepoOf == nil {
		return
	}
	repo := m.deps.RepoOf(projectID)
	if repo == nil {
		return
	}
	cfg, err := repo.ReadRemote()
	if err != nil || cfg == nil || !cfg.AutoPush || cfg.Token == "" {
		return
	}
	// Push bounds its own network time, so a hanging remote can't hold the repo lock (and with it every
	// later checkpoint commit) indefinitely.
	_, _ = repo.Push(context.Background())
	m.refreshRemote(projectID)
}

// ---------------------------------------------------------------------------
// Activity sessions
// ---------------------------------------------------------------------------

// SetSessionTitleResult is returned by SetSessionTitle.
type SetSessionTitleResult struct {
	Title     string `json:"title"`
	SessionID string `json:"sessionId,omitempty"`
	Pending   bool   `json:"pending,omitempty"`
}

// SetSessionTitle names the calling MCP agent's current (or next) activity session.
func (m *Manager) SetSessionTitle(ctx context.Context, rawText string) (SetSessionTitleResult, error) {
	title := model.CleanName(rawText, "")
	if title == "" {
		return SetSessionTitleResult{}, model.NewHttpError(400, "Session title cannot be empty")
	}
	store := m.getMCP(ctx, nil)
	agentID := ""
	if store != nil && store.Agent != nil {
		agentID = store.Agent.ID
	}

	now := time.Now()
	m.mu.Lock()
	foundIdx := -1
	for i := len(m.projectSessions) - 1; i >= 0; i-- {
		s := &m.projectSessions[i]
		if s.Source == "mcp" && s.AgentID == agentID {
			foundIdx = i
			break
		}
	}
	if foundIdx >= 0 {
		s := &m.projectSessions[foundIdx]
		recent := false
		if up, err := time.Parse(time.RFC3339Nano, s.UpdatedAt); err == nil {
			recent = now.Sub(up) < SessionGap*2
		}
		if !s.Reverted && (s.Live || recent) {
			t := title
			s.Title = &t
			sid := s.ID
			pid := m.stateSnapshot().ID
			sessionsCopy := cloneSessions(m.projectSessions)
			m.mu.Unlock()

			if m.deps.SaveSessions != nil {
				m.deps.SaveSessions(pid, sessionsCopy)
			}
			m.SendActivity(true)
			return SetSessionTitleResult{Title: title, SessionID: sid}, nil
		}
	}
	m.pendingSessionTitles[agentID] = title
	m.mu.Unlock()
	return SetSessionTitleResult{Title: title, Pending: true}, nil
}

func sessionAuthorFn(source, agentID string) func(types.HistoryEntry) bool {
	return func(e types.HistoryEntry) bool {
		if e.Source != source {
			return false
		}
		if source != "mcp" || agentID == "" {
			return true
		}
		return e.AgentID != nil && *e.AgentID == agentID
	}
}

func (m *Manager) sessionStepsLocked(sess types.ActivitySession) []types.HistoryEntry {
	start, err1 := time.Parse(time.RFC3339Nano, sess.StartedAt)
	end, err2 := time.Parse(time.RFC3339Nano, sess.UpdatedAt)
	if err1 != nil || err2 != nil {
		return nil
	}
	end = end.Add(time.Second)
	author := sessionAuthorFn(sess.Source, sess.AgentID)

	byID := make(map[string]types.HistoryEntry, len(m.historyTimeline))
	for _, e := range m.historyTimeline {
		byID[e.ID] = e
	}
	limit := m.historyCursor + 1
	if limit > len(m.historyTimeline) {
		limit = len(m.historyTimeline)
	}
	var out []types.HistoryEntry
	for i := 0; i < limit; i++ {
		e := m.historyTimeline[i]
		at, err := time.Parse(time.RFC3339Nano, e.At)
		if err != nil || !author(e) || at.Before(start) || at.After(end) || e.Kind != "" {
			continue
		}
		if e.RevertedBy != "" {
			r, ok := byID[e.RevertedBy]
			if !ok || r.RedoneBy == "" {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

func (m *Manager) editsByOthersSince(startedAt, source, agentID string) (int, []string) {
	start, err := time.Parse(time.RFC3339Nano, startedAt)
	if err != nil {
		return 0, nil
	}
	sameAuthor := sessionAuthorFn(source, agentID)

	m.mu.Lock()
	defer m.mu.Unlock()
	limit := m.historyCursor + 1
	if limit > len(m.historyTimeline) {
		limit = len(m.historyTimeline)
	}
	count := 0
	whoSet := map[string]bool{}
	var who []string
	for i := 0; i < limit; i++ {
		e := m.historyTimeline[i]
		at, err := time.Parse(time.RFC3339Nano, e.At)
		if err != nil || at.Before(start) || sameAuthor(e) {
			continue
		}
		count++
		label := "you"
		if e.Source == "mcp" {
			if e.AgentName != "" {
				label = e.AgentName
			} else {
				label = "another agent"
			}
		}
		if !whoSet[label] {
			whoSet[label] = true
			who = append(who, label)
		}
	}
	return count, who
}

// RevertActivitySession reverts an activity session either selectively ("own" default) or via checkpoint ("restore").
func (m *Manager) RevertActivitySession(ctx context.Context, sid, mode string, force bool, source string) (SessionRevertResult, error) {
	var projects []types.ProjectMeta
	if m.deps.GetWorkspaceProjects != nil {
		projects = m.deps.GetWorkspaceProjects()
	}
	var targetProject string
	var targetSession *types.ActivitySession
	if m.deps.SessionsOf != nil {
		for _, p := range projects {
			list, err := m.deps.SessionsOf(p.ID)
			if err != nil {
				continue
			}
			for _, s := range list {
				if s.ID == sid {
					targetProject = p.ID
					cp := s
					targetSession = &cp
					break
				}
			}
			if targetSession != nil {
				break
			}
		}
	}
	if targetSession == nil || targetProject == "" {
		return SessionRevertResult{}, model.NewHttpError(404, fmt.Sprintf(`Session "%s" not found`, sid))
	}
	if m.deps.GetState().ID != targetProject && m.deps.OpenProject != nil {
		if _, err := m.deps.OpenProject(ctx, targetProject, source); err != nil {
			return SessionRevertResult{}, err
		}
	}

	markReverted := func() {
		m.mu.Lock()
		changed := false
		for i := range m.projectSessions {
			if m.projectSessions[i].ID == sid {
				m.projectSessions[i].Reverted = true
				m.projectSessions[i].Live = false
				changed = true
				break
			}
		}
		sessionsCopy := cloneSessions(m.projectSessions)
		pid := m.deps.GetState().ID
		m.mu.Unlock()
		if changed {
			if m.deps.SaveSessions != nil {
				m.deps.SaveSessions(pid, sessionsCopy)
			}
			m.SendActivity(true)
		}
	}

	if mode != "restore" {
		m.mu.Lock()
		steps := m.sessionStepsLocked(*targetSession)
		m.mu.Unlock()
		if len(steps) > 0 {
			targetName := ""
			if targetSession.Title != nil && *targetSession.Title != "" {
				targetName = *targetSession.Title
			} else if targetSession.AgentName != "" {
				targetName = targetSession.AgentName + "'s session"
			} else {
				targetName = "agent's session"
			}
			author := sessionAuthorFn(targetSession.Source, targetSession.AgentID)
			entryID, changed, kept, keptShared, note, err := m.selectiveRevert(ctx, steps, source, "Revert session", targetName, "session-revert", author)
			if err != nil {
				return SessionRevertResult{}, err
			}
			stepIDs := make(map[string]bool, len(steps))
			for _, st := range steps {
				stepIDs[st.ID] = true
			}
			m.mu.Lock()
			for i := range m.historyTimeline {
				if stepIDs[m.historyTimeline[i].ID] {
					m.historyTimeline[i].RevertedBy = entryID
				}
			}
			older := false
			if len(m.historyTimeline) > 0 {
				if firstAt, err := time.Parse(time.RFC3339Nano, m.historyTimeline[0].At); err == nil {
					if sessStart, err2 := time.Parse(time.RFC3339Nano, targetSession.StartedAt); err2 == nil {
						older = firstAt.After(sessStart)
					}
				}
			}
			m.mu.Unlock()
			markReverted()
			return SessionRevertResult{
				OK:                    true,
				Mode:                  "own",
				Changed:               changed,
				Kept:                  kept,
				KeptShared:            keptShared,
				Note:                  note,
				OlderStepsNotReverted: older,
			}, nil
		}

		othersCount, othersWho := m.editsByOthersSince(targetSession.StartedAt, targetSession.Source, targetSession.AgentID)
		he := model.NewHttpError(409, "This session's steps are no longer in the undo history (the server restarted, or they are too old), so its own changes can't be picked out. Restore the project to how it was before the session instead?")
		he.Details = map[string]any{
			"needsRestore": true,
			"othersEdits":  othersCount,
			"othersWho":    othersWho,
		}
		return SessionRevertResult{}, he
	}

	if targetSession.CheckpointID == nil || *targetSession.CheckpointID == "" {
		return SessionRevertResult{}, model.NewHttpError(400, "No checkpoint recorded for this session")
	}
	if !force {
		othersCount, othersWho := m.editsByOthersSince(targetSession.StartedAt, targetSession.Source, targetSession.AgentID)
		if othersCount > 0 {
			plural := "s"
			if othersCount == 1 {
				plural = ""
			}
			he := model.NewHttpError(409, fmt.Sprintf("Restoring to before this session also discards %d later edit%s by %s", othersCount, plural, strings.Join(othersWho, ", ")))
			he.Details = map[string]any{
				"othersEdits": othersCount,
				"othersWho":   othersWho,
			}
			return SessionRevertResult{}, he
		}
	}
	restored, err := m.RestoreCheckpointByID(ctx, *targetSession.CheckpointID, source)
	if err != nil {
		return SessionRevertResult{}, err
	}
	markReverted()
	return SessionRevertResult{
		OK:       true,
		Mode:     "restore",
		Restored: &restored,
	}, nil
}
