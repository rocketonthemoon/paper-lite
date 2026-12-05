// Package presence tracks active MCP agent identities, layer presence outlines,
// live cursors, pre-layer agent activity, and the editor user's selection.
package presence

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

const (
	CursorTTL      = 45 * time.Second
	ActivityTTL    = 45 * time.Second
	PresenceTTL    = 90 * time.Second
	AgentActiveTTL = 30 * time.Minute
	// PendingTTL is how long the placeholder for an agent's announced next section stays up if it never writes it.
	PendingTTL = 2 * time.Minute

	maxAgentSessions = 500
	maxUACache       = 100
)

// AgentColors lists distinct highlight colors assigned round-robin / LRU across concurrent agents.
var AgentColors = []string{"#2563eb", "#0f766e", "#2c7a3f", "#9a5b12", "#7c3aed", "#c2417e"}

var (
	reGenericUA   = regexp.MustCompile(`(?i)^(node|undici|node-fetch|axios|curl|wget|python|go-http-client|okhttp|mozilla)`)
	reClaudeName  = regexp.MustCompile(`(?i)^claude([_-]?code|[_-]?desktop)?$`)
	reTrailingNum = regexp.MustCompile(` \d+$`)
	reVSCode      = regexp.MustCompile(`(?i)vscode|visual\s*studio\s*code`)
	reAntigravity = regexp.MustCompile(`(?i)antigravity`)
	reClaude      = regexp.MustCompile(`(?i)claude`)
	reCursor      = regexp.MustCompile(`(?i)cursor`)
	reWindsurf    = regexp.MustCompile(`(?i)windsurf`)
	reCodex       = regexp.MustCompile(`(?i)codex`)
	reGemini      = regexp.MustCompile(`(?i)gemini`)
)

// AgentMode identifies an agent's current activity category for UI indicators.
type AgentMode string

const (
	ModePlan  AgentMode = "plan"
	ModeBuild AgentMode = "build"
	ModeEdit  AgentMode = "edit"
	ModeLook  AgentMode = "look"
)

// AgentSession identifies a persistent MCP client session across tool calls.
type AgentSession struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Color  string `json:"color"`
	SeenAt int64  `json:"seenAt,omitempty"`
}

// Outline marks a canvas node currently being edited by an agent.
type Outline struct {
	Label   string  `json:"label"`
	AgentID *string `json:"agentId"`
	Color   string  `json:"color"`
	At      int64   `json:"at"`
}

// PublicOutline is the SSE / API representation of an active node outline.
type PublicOutline struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Color string `json:"color"`
}

// Cursor tracks an agent's live viewport/layer cursor on the canvas.
type Cursor struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Color   string   `json:"color"`
	NodeIDs []string `json:"nodeIds"`
	Tool    string   `json:"tool"`
	Detail  string   `json:"detail"`
	Mode    string   `json:"mode"`
	At      int64    `json:"at"`
}

// AgentActivity reports what an agent is currently doing (even before creating layers).
type AgentActivity struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Color  string    `json:"color"`
	Tool   string    `json:"tool"`
	Detail string    `json:"detail"`
	Phase  string    `json:"phase"`
	Mode   AgentMode `json:"mode"`
	At     int64     `json:"at"`
}

// UISelection stores the layers currently selected by the user in the editor UI.
type UISelection struct {
	IDs []string `json:"ids"`
	At  int64    `json:"at"`
}

// PendingSection is the placeholder an agent puts on the canvas for the section it is about to write
// (start_section): where it will land and roughly how tall, until its next write_html replaces it.
type PendingSection struct {
	ID       string  `json:"id"` // agent id: one pending section per agent
	Agent    string  `json:"agent"`
	Color    string  `json:"color"`
	ParentID string  `json:"parentId"`
	Index    *int    `json:"index,omitempty"`
	Label    string  `json:"label"`
	Height   float64 `json:"height"`
	At       int64   `json:"at"`
}

// Payload is the combined presence snapshot broadcast via SSE and GET /api/presence.
type Payload struct {
	Nodes   []PublicOutline  `json:"nodes"`
	Agents  []Cursor         `json:"agents"`
	Active  []AgentActivity  `json:"active"`
	Pending []PendingSection `json:"pending"`
}

// Deps injects runtime state, session hooks, and SSE emitters into Manager.
type Deps struct {
	GetState             func() *types.Doc
	IsPage               func(id string) bool
	GetMCPStore          func(ctx context.Context) *history.MCPStore
	ProjectList          func() any
	ClearLiveMCPSessions func()
	SendEvent            func(event string, data any)
}

// Manager owns all presence, agent session, cursor, and UI selection state (zero globals).
type Manager struct {
	deps Deps

	mu             sync.Mutex
	presence       map[string]Outline
	agentSessions  map[string]*AgentSession
	sessionOrder   []string
	agentCursors   map[string]Cursor
	activeAgents   map[string]AgentActivity
	pending        map[string]PendingSection
	lastClientByUA map[string]string
	uaOrder        []string
	uiSelection    UISelection

	stopOnce sync.Once
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

// New constructs a presence Manager (call Start to run the TTL expiry loop and Close to stop it).
func New(deps Deps) *Manager {
	return &Manager{
		deps:           deps,
		presence:       map[string]Outline{},
		agentSessions:  map[string]*AgentSession{},
		agentCursors:   map[string]Cursor{},
		activeAgents:   map[string]AgentActivity{},
		pending:        map[string]PendingSection{},
		lastClientByUA: map[string]string{},
		uiSelection:    UISelection{IDs: []string{}},
		stopCh:         make(chan struct{}),
	}
}

// Start begins the background 1-second TTL sweep loop (matches server/presence.ts setupPresence).
func (m *Manager) Start() {
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-m.stopCh:
				return
			case <-ticker.C:
				m.sweepExpired()
			}
		}
	}()
}

// Close stops the background TTL sweep goroutine and waits for it to exit.
func (m *Manager) Close() {
	m.stopOnce.Do(func() {
		close(m.stopCh)
	})
	m.wg.Wait()
}

func (m *Manager) sweepExpired() {
	m.mu.Lock()
	pBefore := len(m.presence)
	cBefore := len(m.agentCursors)
	aBefore := len(m.activeAgents)
	sBefore := len(m.pending)
	pList := m.presenceListLocked()
	cList := m.agentCursorListLocked()
	aList := m.activeAgentListLocked()
	sList := m.pendingListLocked()
	pAfter := len(pList)
	cAfter := len(cList)
	aAfter := len(aList)
	changed := pAfter != pBefore || cAfter != cBefore || aAfter != aBefore || len(sList) != sBefore
	becameEmpty := pBefore > 0 && pAfter == 0
	m.mu.Unlock()

	if changed {
		m.EmitPresence(becameEmpty)
	}
}

func (m *Manager) layerExists(id string) bool {
	if m.deps.GetState == nil {
		return false
	}
	doc := m.deps.GetState()
	return doc != nil && doc.Nodes[id] != nil
}

func (m *Manager) isPage(id string) bool {
	if m.deps.IsPage != nil {
		return m.deps.IsPage(id)
	}
	if m.deps.GetState != nil {
		if doc := m.deps.GetState(); doc != nil {
			return slices.Contains(doc.Pages, id)
		}
	}
	return false
}

// GetUISelection returns a copy of the editor UI selection.
func (m *Manager) GetUISelection() UISelection {
	m.mu.Lock()
	defer m.mu.Unlock()
	return UISelection{
		IDs: slices.Clone(m.uiSelection.IDs),
		At:  m.uiSelection.At,
	}
}

// SetUISelection updates the editor UI selection.
func (m *Manager) SetUISelection(ids []string) UISelection {
	cloned := slices.Clone(ids)
	if cloned == nil {
		cloned = []string{}
	}
	sel := UISelection{
		IDs: cloned,
		At:  time.Now().UnixMilli(),
	}
	m.mu.Lock()
	m.uiSelection = sel
	m.mu.Unlock()
	return sel
}

// ClearOnProjectSwitch clears outlines, cursors, selection, and optionally active agents when switching projects.
func (m *Manager) ClearOnProjectSwitch(hasMCPContext bool) {
	m.mu.Lock()
	clear(m.presence)
	clear(m.agentCursors)
	clear(m.pending)
	if !hasMCPContext {
		clear(m.activeAgents)
	}
	m.uiSelection = UISelection{IDs: []string{}, At: 0}
	m.mu.Unlock()
}

// PresenceCount returns the current number of outlined nodes (without forcing expiry).
func (m *Manager) PresenceCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.presence)
}

// DeleteAgentCursor removes agentID's cursor if present, returning true if deleted.
func (m *Manager) DeleteAgentCursor(agentID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.agentCursors[agentID]; !ok {
		return false
	}
	delete(m.agentCursors, agentID)
	return true
}

// ClearAgentActivity clears active agent status for agentID, or all agents if empty.
func (m *Manager) ClearAgentActivity(agentID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if agentID != "" {
		delete(m.activeAgents, agentID)
	} else {
		clear(m.activeAgents)
	}
}

func inferAgentNameFromUA(ua string) string {
	s := strings.TrimSpace(ua)
	if s == "" {
		return ""
	}
	switch {
	case reAntigravity.MatchString(s):
		return "Antigravity"
	case reClaude.MatchString(s):
		return "Claude"
	case reCursor.MatchString(s):
		return "Cursor"
	case reWindsurf.MatchString(s):
		return "Windsurf"
	case reCodex.MatchString(s):
		return "Codex"
	case reGemini.MatchString(s):
		return "Gemini"
	case reVSCode.MatchString(s):
		return "VS Code"
	default:
		return ""
	}
}

func friendlyAgentName(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "Agent"
	}
	if reClaudeName.MatchString(s) {
		return "Claude"
	}
	if reAntigravity.MatchString(s) {
		return "Antigravity"
	}
	if len(s) > 32 {
		return s[:32]
	}
	return s
}

func (m *Manager) freeAgentColorLocked(nowMs int64) string {
	activeCutoff := nowMs - AgentActiveTTL.Milliseconds()
	busy := map[string]bool{}
	lastSeen := make(map[string]int64, len(AgentColors))
	for _, c := range AgentColors {
		lastSeen[c] = 0
	}
	for _, s := range m.agentSessions {
		if s.SeenAt >= activeCutoff {
			busy[s.Color] = true
		}
		if s.SeenAt > lastSeen[s.Color] {
			lastSeen[s.Color] = s.SeenAt
		}
	}
	for _, c := range AgentColors {
		if !busy[c] {
			return c
		}
	}
	best := AgentColors[0]
	bestAt := lastSeen[best]
	for _, c := range AgentColors[1:] {
		if lastSeen[c] < bestAt {
			best = c
			bestAt = lastSeen[c]
		}
	}
	return best
}

func (m *Manager) distinctAgentNameLocked(base string, nowMs int64) string {
	activeCutoff := nowMs - AgentActiveTTL.Milliseconds()
	taken := map[string]bool{}
	for _, s := range m.agentSessions {
		if s.SeenAt >= activeCutoff {
			taken[s.Name] = true
		}
	}
	if !taken[base] {
		return base
	}
	for i := 2; ; i++ {
		cand := base + " " + itoa(i)
		if !taken[cand] {
			return cand
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// RequestHeaders carries the HTTP headers used by AgentFromHeaders.
type RequestHeaders struct {
	UserAgent      string
	WeftClient     string
	WeftClientName string
	MCPSessionID   string
}

// AgentFromHeaders resolves or registers a persistent AgentSession for an MCP request.
func (m *Manager) AgentFromHeaders(h RequestHeaders, initClientName, issuedKey string) AgentSession {
	nowMs := time.Now().UnixMilli()
	ua := h.UserAgent
	explicitName := initClientName
	if explicitName == "" {
		explicitName = h.WeftClientName
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if initClientName != "" && ua != "" && !reGenericUA.MatchString(ua) {
		if _, exists := m.lastClientByUA[ua]; !exists {
			m.uaOrder = append(m.uaOrder, ua)
		}
		m.lastClientByUA[ua] = initClientName
		for len(m.lastClientByUA) > maxUACache && len(m.uaOrder) > 0 {
			oldest := m.uaOrder[0]
			m.uaOrder = m.uaOrder[1:]
			delete(m.lastClientByUA, oldest)
		}
	}

	resolvedName := explicitName
	if resolvedName == "" {
		resolvedName = inferAgentNameFromUA(ua)
	}
	if resolvedName == "" && ua != "" && !reGenericUA.MatchString(ua) {
		resolvedName = m.lastClientByUA[ua]
	}

	key := h.WeftClient
	if key == "" {
		key = issuedKey
	}
	if key == "" {
		key = h.MCPSessionID
	}
	if key == "" {
		key = ua
	}
	if key == "" {
		key = "mcp-default"
	}

	sess, exists := m.agentSessions[key]
	if !exists {
		sess = &AgentSession{
			ID:     model.NewID(),
			Name:   m.distinctAgentNameLocked(friendlyAgentName(resolvedName), nowMs),
			Color:  m.freeAgentColorLocked(nowMs),
			SeenAt: nowMs,
		}
		m.agentSessions[key] = sess
		m.sessionOrder = append(m.sessionOrder, key)
		for len(m.agentSessions) > maxAgentSessions && len(m.sessionOrder) > 0 {
			oldest := m.sessionOrder[0]
			m.sessionOrder = m.sessionOrder[1:]
			delete(m.agentSessions, oldest)
		}
	} else {
		// Move key to end (MRU).
		m.sessionOrder = slices.DeleteFunc(m.sessionOrder, func(k string) bool { return k == key })
		m.sessionOrder = append(m.sessionOrder, key)
		sess.SeenAt = nowMs
		if explicitName != "" {
			baseCurrent := reTrailingNum.ReplaceAllString(sess.Name, "")
			if friendlyAgentName(explicitName) != baseCurrent {
				sess.Name = m.distinctAgentNameLocked(friendlyAgentName(explicitName), nowMs)
			}
		}
	}
	return *sess
}

// GetSession returns the cached AgentSession by session key if present.
func (m *Manager) GetSession(key string) (AgentSession, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.agentSessions[key]
	if !ok {
		return AgentSession{}, false
	}
	return *s, true
}

// DeleteSession deletes an issued session by key, clears its cursor and active indicator,
// and emits an updated presence event if removed.
func (m *Manager) DeleteSession(key string) bool {
	m.mu.Lock()
	s, ok := m.agentSessions[key]
	if !ok {
		m.mu.Unlock()
		return false
	}
	delete(m.agentSessions, key)
	m.sessionOrder = slices.DeleteFunc(m.sessionOrder, func(k string) bool { return k == key })
	delete(m.agentCursors, s.ID)
	delete(m.activeAgents, s.ID)
	delete(m.pending, s.ID)
	m.mu.Unlock()
	m.EmitPresence(false)
	return true
}

func (m *Manager) presenceListLocked() []PublicOutline {
	nowMs := time.Now().UnixMilli()
	ttlMs := PresenceTTL.Milliseconds()
	out := make([]PublicOutline, 0, len(m.presence))
	for id, p := range m.presence {
		if nowMs-p.At > ttlMs || !m.layerExists(id) {
			delete(m.presence, id)
			continue
		}
		out = append(out, PublicOutline{
			ID:    id,
			Label: p.Label,
			Color: p.Color,
		})
	}
	return out
}

func (m *Manager) agentCursorListLocked() []Cursor {
	nowMs := time.Now().UnixMilli()
	ttlMs := CursorTTL.Milliseconds()
	out := make([]Cursor, 0, len(m.agentCursors))
	for id, c := range m.agentCursors {
		if nowMs-c.At > ttlMs {
			delete(m.agentCursors, id)
			continue
		}
		var validIDs []string
		for _, nid := range c.NodeIDs {
			if m.layerExists(nid) {
				validIDs = append(validIDs, nid)
			}
		}
		if len(validIDs) == 0 {
			delete(m.agentCursors, id)
			continue
		}
		mode := c.Mode
		if mode == "" {
			mode = "edit"
		}
		out = append(out, Cursor{
			ID:      c.ID,
			Name:    c.Name,
			Color:   c.Color,
			NodeIDs: validIDs,
			Tool:    c.Tool,
			Detail:  c.Detail,
			Mode:    mode,
			At:      c.At,
		})
	}
	return out
}

func (m *Manager) activeAgentListLocked() []AgentActivity {
	nowMs := time.Now().UnixMilli()
	ttlMs := ActivityTTL.Milliseconds()
	out := make([]AgentActivity, 0, len(m.activeAgents))
	for id, a := range m.activeAgents {
		if nowMs-a.At > ttlMs {
			delete(m.activeAgents, id)
			continue
		}
		out = append(out, a)
	}
	return out
}

// PresenceList returns active outlined nodes after pruning expired/deleted entries.
func (m *Manager) PresenceList() []PublicOutline {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.presenceListLocked()
}

// Payload returns the full presence snapshot ({nodes, agents, active}).
func (m *Manager) Payload() Payload {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Payload{
		Nodes:   m.presenceListLocked(),
		Agents:  m.agentCursorListLocked(),
		Active:  m.activeAgentListLocked(),
		Pending: m.pendingListLocked(),
	}
}

func (m *Manager) pendingListLocked() []PendingSection {
	nowMs := time.Now().UnixMilli()
	ttlMs := PendingTTL.Milliseconds()
	out := make([]PendingSection, 0, len(m.pending))
	for id, p := range m.pending {
		if nowMs-p.At > ttlMs || !m.layerExists(p.ParentID) {
			delete(m.pending, id)
			continue
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b PendingSection) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// StartSection puts a placeholder on the canvas for the section the calling agent is about to write: under
// parentID (at index, or the end), labelled and about height px tall. It replaces the agent's previous
// placeholder; its next write_html, finish_working_on_nodes or PendingTTL clears it.
func (m *Manager) StartSection(ctx context.Context, parentID string, index *int, label string, height float64) {
	aid, aname, acolor, _, _ := m.agentFromCtx(ctx)
	m.mu.Lock()
	m.pending[aid] = PendingSection{ID: aid, Agent: aname, Color: acolor, ParentID: parentID, Index: index, Label: label, Height: height, At: time.Now().UnixMilli()}
	m.setAgentCursorLocked(ctx, []string{parentID}, "start_section", label, "edit")
	m.recordActiveAgentLocked(ctx, "start_section", label, "")
	m.mu.Unlock()
	m.EmitPresence(false)
}

// ClearPending removes the calling agent's placeholder, if it has one (its section has been written).
func (m *Manager) ClearPending(ctx context.Context) {
	aid, _, _, _, _ := m.agentFromCtx(ctx)
	m.mu.Lock()
	_, had := m.pending[aid]
	delete(m.pending, aid)
	m.mu.Unlock()
	if had {
		m.EmitPresence(false)
	}
}

// EmitPresence emits a "presence" SSE event and optionally a "projects" event.
func (m *Manager) EmitPresence(projectsMaybeChanged bool) {
	if m.deps.SendEvent == nil {
		return
	}
	m.deps.SendEvent("presence", m.Payload())
	if projectsMaybeChanged && m.deps.ProjectList != nil {
		m.deps.SendEvent("projects", map[string]any{"projects": m.deps.ProjectList()})
	}
}

func classifyTool(tool, detail string) (AgentMode, string) {
	d := strings.TrimSpace(detail)
	switch tool {
	case "get_guide":
		return ModePlan, "Reading guide"
	case "get_basic_info", "list_projects":
		return ModePlan, "Reading project"
	case "get_root_css":
		return ModePlan, "Inspecting styles"
	case "create_project", "open_project", "create_page", "switch_page":
		return ModePlan, "Setting up canvas"
	case "update_root_css", "import_root_css", "import_design_tokens", "add_font", "register_icons":
		return ModePlan, "Setting tokens"
	case "create_artboard":
		if d != "" {
			return ModeBuild, "Scaffolding " + d
		}
		return ModeBuild, "Scaffolding screen"
	case "start_section":
		if d != "" {
			return ModeBuild, "Starting " + d
		}
		return ModeBuild, "Starting a section"
	case "write_html", "create_node", "instantiate_component":
		if d != "" {
			return ModeBuild, "Building " + d
		}
		return ModeBuild, "Writing layout"
	case "update_styles", "update_node", "update_nodes_matching", "set_text_content",
		"move_nodes", "duplicate_nodes", "rename_nodes", "update_component", "create_component":
		return ModeEdit, "Refining design"
	case "get_screenshot", "audit_artboard", "get_computed_styles", "get_node_info",
		"get_tree_summary", "get_selection", "get_comments", "get_jsx", "find_nodes", "get_children":
		if tool == "get_screenshot" || tool == "audit_artboard" {
			return ModeLook, "Reviewing render"
		}
		return ModeLook, "Inspecting"
	default:
		if tool != "" {
			return ModePlan, tool
		}
		return ModePlan, "Working"
	}
}

func (m *Manager) agentFromCtx(ctx context.Context) (id, name, color, storeTool, storeDetail string) {
	id = "default"
	name = "Agent"
	color = AgentColors[0]
	var store *history.MCPStore
	if m.deps.GetMCPStore != nil {
		store = m.deps.GetMCPStore(ctx)
	} else {
		store = history.MCPFromContext(ctx)
	}
	if store != nil {
		storeTool = store.Tool
		storeDetail = store.Detail
		if store.Agent != nil {
			if store.Agent.ID != "" {
				id = store.Agent.ID
			}
			if store.Agent.Name != "" {
				name = store.Agent.Name
			}
			if store.Agent.Color != "" {
				color = store.Agent.Color
			}
		}
	}
	return
}

func (m *Manager) recordActiveAgentLocked(ctx context.Context, tool, detail string, modeOverride AgentMode) {
	aid, aname, acolor, stTool, stDetail := m.agentFromCtx(ctx)
	if tool == "" {
		tool = stTool
	}
	if detail == "" {
		detail = stDetail
	}
	mode, phase := classifyTool(tool, detail)
	if modeOverride != "" {
		mode = modeOverride
	}
	m.activeAgents[aid] = AgentActivity{
		ID:     aid,
		Name:   aname,
		Color:  acolor,
		Tool:   tool,
		Detail: detail,
		Phase:  phase,
		Mode:   mode,
		At:     time.Now().UnixMilli(),
	}
}

// NoteMCPActivity records pre-layer MCP tool activity and broadcasts presence.
func (m *Manager) NoteMCPActivity(ctx context.Context, tool, detail string) {
	if tool == "" || tool == "finish_working_on_nodes" || tool == "set_selection" {
		return
	}
	m.mu.Lock()
	m.recordActiveAgentLocked(ctx, tool, detail, "")
	m.mu.Unlock()
	m.EmitPresence(false)
}

func (m *Manager) setAgentCursorLocked(ctx context.Context, nodeIDs []string, tool, detail, mode string) {
	aid, aname, acolor, stTool, stDetail := m.agentFromCtx(ctx)
	var validIDs []string
	for _, id := range nodeIDs {
		if m.layerExists(id) && !m.isPage(id) {
			validIDs = append(validIDs, id)
		}
	}
	if len(validIDs) == 0 {
		return
	}
	if tool == "" {
		tool = stTool
	}
	if tool == "" {
		tool = "edit"
	}
	if detail == "" {
		detail = stDetail
	}
	if mode == "" {
		mode = "edit"
	}
	m.agentCursors[aid] = Cursor{
		ID:      aid,
		Name:    aname,
		Color:   acolor,
		NodeIDs: validIDs,
		Tool:    tool,
		Detail:  detail,
		Mode:    mode,
		At:      time.Now().UnixMilli(),
	}
}

// Touch marks nodeIDs with presence outlines for the calling agent and moves its edit cursor there.
func (m *Manager) Touch(ctx context.Context, nodeIDs []string, toolName, detail string) {
	_, aname, acolor, stTool, stDetail := m.agentFromCtx(ctx)
	aid := ""
	var store *history.MCPStore
	if m.deps.GetMCPStore != nil {
		store = m.deps.GetMCPStore(ctx)
	} else {
		store = history.MCPFromContext(ctx)
	}
	if store != nil && store.Agent != nil {
		aid = store.Agent.ID
	}
	if toolName == "" {
		toolName = stTool
	}
	if detail == "" {
		detail = stDetail
	}

	m.mu.Lock()
	wasEmpty := len(m.presenceListLocked()) == 0
	nowMs := time.Now().UnixMilli()
	var aidPtr *string
	if aid != "" {
		v := aid
		aidPtr = &v
	}
	for _, id := range nodeIDs {
		if m.layerExists(id) && !m.isPage(id) {
			m.presence[id] = Outline{
				Label:   aname,
				AgentID: aidPtr,
				Color:   acolor,
				At:      nowMs,
			}
		}
	}
	m.setAgentCursorLocked(ctx, nodeIDs, toolName, detail, "edit")
	m.recordActiveAgentLocked(ctx, toolName, detail, "")
	nowNonEmpty := len(m.presenceListLocked()) > 0
	m.mu.Unlock()

	m.EmitPresence(wasEmpty != nowNonEmpty)
}

// Look moves the calling agent's cursor to nodeIDs in "look" mode without outlining them.
func (m *Manager) Look(ctx context.Context, nodeIDs []string, toolName, detail string) {
	_, _, _, stTool, stDetail := m.agentFromCtx(ctx)
	if toolName == "" {
		toolName = stTool
	}
	if detail == "" {
		detail = stDetail
	}
	m.mu.Lock()
	m.setAgentCursorLocked(ctx, nodeIDs, toolName, detail, "look")
	m.recordActiveAgentLocked(ctx, toolName, detail, ModeLook)
	m.mu.Unlock()
	m.EmitPresence(false)
}

// FinishWorking clears this agent's outlines/cursors (for nodeIDs, or all if empty).
func (m *Manager) FinishWorking(ctx context.Context, nodeIDs []string) {
	var agentID string
	var store *history.MCPStore
	if m.deps.GetMCPStore != nil {
		store = m.deps.GetMCPStore(ctx)
	} else {
		store = history.MCPFromContext(ctx)
	}
	if store != nil && store.Agent != nil {
		agentID = store.Agent.ID
	}

	m.mu.Lock()
	wasNonEmpty := len(m.presenceListLocked()) > 0
	if agentID != "" {
		delete(m.pending, agentID)
	} else {
		clear(m.pending)
	}
	mine := func(p Outline) bool {
		return agentID == "" || (p.AgentID != nil && *p.AgentID == agentID)
	}
	if len(nodeIDs) == 0 {
		for id, p := range m.presence {
			if mine(p) {
				delete(m.presence, id)
			}
		}
		if agentID != "" {
			delete(m.agentCursors, agentID)
			delete(m.activeAgents, agentID)
		} else {
			clear(m.agentCursors)
			clear(m.activeAgents)
		}
	} else {
		for _, id := range nodeIDs {
			if p, ok := m.presence[id]; ok && mine(p) {
				delete(m.presence, id)
			}
		}
		if agentID != "" {
			delete(m.agentCursors, agentID)
			stillHas := false
			for _, p := range m.presence {
				if p.AgentID != nil && *p.AgentID == agentID {
					stillHas = true
					break
				}
			}
			if !stillHas {
				delete(m.activeAgents, agentID)
			}
		}
	}
	nowEmpty := len(m.presenceListLocked()) == 0
	m.mu.Unlock()

	if nowEmpty && m.deps.ClearLiveMCPSessions != nil {
		m.deps.ClearLiveMCPSessions()
	}
	m.EmitPresence(wasNonEmpty && nowEmpty)
}

// SnapshotSessions returns a shallow map copy of active session keys for inspection/testing.
func (m *Manager) SnapshotSessions() map[string]AgentSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]AgentSession, len(m.agentSessions))
	for k, v := range m.agentSessions {
		out[k] = *v
	}
	return out
}
