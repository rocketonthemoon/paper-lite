// Package types defines the shared JSON document, history, checkpoint, font,
// asset, and session structures used across the weft backend and matching
// server/types.ts.
package types

import "encoding/json"

// StyleMap holds camelCase CSS property names or attribute names mapped to string values.
type StyleMap map[string]string

// ComponentOverrides tracks which instance fields were edited away from the component
// so a component update preserves them.
type ComponentOverrides struct {
	Text    bool     `json:"text,omitempty"`
	Tag     bool     `json:"tag,omitempty"`
	Name    bool     `json:"name,omitempty"`
	Classes bool     `json:"classes,omitempty"`
	Styles  []string `json:"styles,omitempty"`
	Attrs   []string `json:"attrs,omitempty"`
}

// Layer represents a node in a project. Pages and artboards are layers too:
// a page has ParentID == nil.
type Layer struct {
	ID                 string              `json:"id"`
	Name               string              `json:"name"`
	Tag                string              `json:"tag"`
	ParentID           *string             `json:"parentId"`
	Children           []string            `json:"children"`
	Text               string              `json:"text"`
	Styles             StyleMap            `json:"styles"`
	Attrs              StyleMap            `json:"attrs"`
	Classes            []string            `json:"classes,omitempty"`
	Slot               string              `json:"slot,omitempty"`
	ComponentID        string              `json:"componentId,omitempty"`
	ComponentKey       string              `json:"componentKey,omitempty"`
	ComponentRootID    string              `json:"componentRootId,omitempty"`
	ComponentOverrides *ComponentOverrides `json:"componentOverrides,omitempty"`
	LinkedGroupID      string              `json:"linkedGroupId,omitempty"`
	PreviewWidths      []int               `json:"previewWidths,omitempty"`
}

// RootCssRule is one root CSS rule: a selector, optional @media query, and camelCase styles.
type RootCssRule struct {
	Selector string            `json:"selector"`
	Media    string            `json:"media,omitempty"`
	Styles   map[string]string `json:"styles"`
}

// RootCss is the project-wide stylesheet shared by all layers.
type RootCss struct {
	Vars  map[string]string `json:"vars"`
	Rules []RootCssRule     `json:"rules"`
}

// ComponentTree is a component's stored nested template tree (keyed instead of by ID).
type ComponentTree struct {
	Key      string          `json:"key"`
	Slot     string          `json:"slot,omitempty"`
	Tag      string          `json:"tag"`
	Name     string          `json:"name"`
	Text     string          `json:"text"`
	Styles   StyleMap        `json:"styles"`
	Attrs    StyleMap        `json:"attrs"`
	Classes  []string        `json:"classes,omitempty"`
	Children []ComponentTree `json:"children"`
}

// Component is a reusable named component definition.
type Component struct {
	ID   string        `json:"id"`
	Name string        `json:"name"`
	Tree ComponentTree `json:"tree"`
}

// IconNode is a sanitized SVG element inside an Icon.
type IconNode struct {
	Tag      string     `json:"tag"`
	Attrs    StyleMap   `json:"attrs,omitempty"`
	Styles   StyleMap   `json:"styles,omitempty"`
	Children []IconNode `json:"children"`
}

// Icon is a registered SVG icon in the project library.
type Icon struct {
	Name     string     `json:"name"`
	ViewBox  string     `json:"viewBox,omitempty"`
	Attrs    StyleMap   `json:"attrs"`
	Styles   StyleMap   `json:"styles,omitempty"`
	Children []IconNode `json:"children"`
}

// LinkedStep references a history step from a comment message.
type LinkedStep struct {
	HistoryID string   `json:"historyId"`
	Label     string   `json:"label"`
	NodeIDs   []string `json:"nodeIds"`
	Step      *int     `json:"step,omitempty"`
}

// CommentMessage is one reply inside a Comment thread.
type CommentMessage struct {
	ID         string      `json:"id"`
	Author     string      `json:"author"`
	Text       string      `json:"text"`
	At         string      `json:"at"`
	LinkedStep *LinkedStep `json:"linkedStep,omitempty"`
}

// Comment is a review thread attached to a layer.
type Comment struct {
	ID            string           `json:"id"`
	NodeID        string           `json:"nodeId"`
	PageID        string           `json:"pageId,omitempty"`
	LayerName     string           `json:"layerName,omitempty"`
	Status        string           `json:"status"`
	AgentsCanSee  bool             `json:"agentsCanSee"`
	Messages      []CommentMessage `json:"messages"`
	ReadAt        string           `json:"readAt,omitempty"`
	ResolvedAt    string           `json:"resolvedAt,omitempty"`
	CreatedAt     string           `json:"createdAt"`
	DeletedInStep *int             `json:"deletedInStep,omitempty"`
}

// LayerSpec describes a layer before it exists in a document (from write_html, a component, or an icon).
type LayerSpec struct {
	Tag       string         `json:"tag"`
	Name      string         `json:"name,omitempty"`
	Text      string         `json:"text,omitempty"`
	Styles    map[string]any `json:"styles,omitempty"`
	Attrs     map[string]any `json:"attrs,omitempty"`
	Classes   []string       `json:"classes,omitempty"`
	IconName  string         `json:"iconName,omitempty"`
	Component string         `json:"component,omitempty"`
	Slot      string         `json:"slot,omitempty"`
	Children  []LayerSpec    `json:"children,omitempty"`
}

// Doc is a complete project document.
type Doc struct {
	Version    int                  `json:"version"`
	ID         string               `json:"id"`
	Name       string               `json:"name"`
	Pages      []string             `json:"pages"`
	RootID     string               `json:"rootId"`
	Nodes      map[string]*Layer    `json:"nodes"`
	RootCss    RootCss              `json:"rootCss"`
	Icons      map[string]Icon      `json:"icons"`
	Components map[string]Component `json:"components"`
	Comments   []Comment            `json:"comments"`
}

// PatchMeta records document-level metadata on one side of a history patch.
type PatchMeta struct {
	Pages      []string             `json:"pages"`
	RootCss    *RootCss             `json:"rootCss,omitempty"`
	Icons      map[string]Icon      `json:"icons,omitempty"`
	Components map[string]Component `json:"components,omitempty"`
}

// PatchSide holds the layers and metadata touched by one side of a history step.
// A nil *Layer in Nodes represents a node that did not exist.
type PatchSide struct {
	Nodes map[string]*Layer `json:"nodes"`
	Meta  *PatchMeta        `json:"meta,omitempty"`
}

// Patch captures the before/after state of an undoable edit.
type Patch struct {
	Before PatchSide `json:"before"`
	After  PatchSide `json:"after"`
}

// ProjectMeta describes a project in the workspace index (data/workspace.json).
type ProjectMeta struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	AccentColor string `json:"accentColor,omitempty"`
	CreatedAt   string `json:"createdAt"`
	UpdatedAt   string `json:"updatedAt"`
	Placeholder bool   `json:"placeholder,omitempty"`
	Layers      *int   `json:"layers,omitempty"`
	Artboards   *int   `json:"artboards,omitempty"`
	Pages       *int   `json:"pages,omitempty"`
	BG          string `json:"bg,omitempty"`
}

// Workspace is the top-level project list stored in data/workspace.json.
type Workspace struct {
	ActiveProjectID    *string       `json:"activeProjectId"`
	Projects           []ProjectMeta `json:"projects"`
	PlaceholderChecked *bool         `json:"placeholderChecked,omitempty"`
}

// HistoryEntry is one undoable step in a project's history log.
type HistoryEntry struct {
	ID         string   `json:"id"`
	Patch      Patch    `json:"patch"`
	Source     string   `json:"source"`
	AgentID    *string  `json:"agentId,omitempty"`
	AgentName  string   `json:"agentName,omitempty"`
	Tool       string   `json:"tool"`
	Target     string   `json:"target"`
	Label      string   `json:"label"`
	NodeIDs    []string `json:"nodeIds"`
	LayerCount int      `json:"layerCount"`
	At         string   `json:"at"`
	Kind       string   `json:"kind,omitempty"`
	RevertOf   []string `json:"revertOf,omitempty"`
	RevertedBy string   `json:"revertedBy,omitempty"`
	RedoneBy   string   `json:"redoneBy,omitempty"`
}

// HistorySummary is a HistoryEntry without its Patch payload.
type HistorySummary struct {
	ID         string   `json:"id"`
	Source     string   `json:"source"`
	AgentID    *string  `json:"agentId,omitempty"`
	AgentName  string   `json:"agentName,omitempty"`
	Tool       string   `json:"tool"`
	Target     string   `json:"target"`
	Label      string   `json:"label"`
	NodeIDs    []string `json:"nodeIds"`
	LayerCount int      `json:"layerCount"`
	At         string   `json:"at"`
	Kind       string   `json:"kind,omitempty"`
	RevertOf   []string `json:"revertOf,omitempty"`
	RevertedBy string   `json:"revertedBy,omitempty"`
	RedoneBy   string   `json:"redoneBy,omitempty"`
}

// Checkpoint is a git-backed checkpoint commit on `main` with weft trailers.
type Checkpoint struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Auto       bool    `json:"auto"`
	Kind       string  `json:"kind"`
	At         string  `json:"at"`
	HistoryID  *string `json:"historyId"`
	LayerCount int     `json:"layerCount"`
	Commit     *string `json:"commit,omitempty"`
}

// RemoteStatus is a project's git remote status safe for browser consumption (no token).
type RemoteStatus struct {
	Connected  bool    `json:"connected"`
	URL        string  `json:"url,omitempty"`
	Username   string  `json:"username,omitempty"`
	HasToken   bool    `json:"hasToken,omitempty"`
	AutoPush   bool    `json:"autoPush,omitempty"`
	LastPushAt *string `json:"lastPushAt,omitempty"`
	LastPullAt *string `json:"lastPullAt,omitempty"`
	LastError  *string `json:"lastError,omitempty"`
}

// MarshalJSON matches the discriminated union shape of RemoteStatus in server/types.ts:
// when Connected is false, only {"connected": false} is emitted;
// when Connected is true, hasToken, autoPush, lastPushAt, lastPullAt, and lastError are always included.
func (r RemoteStatus) MarshalJSON() ([]byte, error) {
	if !r.Connected {
		return []byte(`{"connected":false}`), nil
	}
	type connectedStatus struct {
		Connected  bool    `json:"connected"`
		URL        string  `json:"url"`
		Username   string  `json:"username,omitempty"`
		HasToken   bool    `json:"hasToken"`
		AutoPush   bool    `json:"autoPush"`
		LastPushAt *string `json:"lastPushAt"`
		LastPullAt *string `json:"lastPullAt"`
		LastError  *string `json:"lastError"`
	}
	return json.Marshal(connectedStatus{
		Connected:  true,
		URL:        r.URL,
		Username:   r.Username,
		HasToken:   r.HasToken,
		AutoPush:   r.AutoPush,
		LastPushAt: r.LastPushAt,
		LastPullAt: r.LastPullAt,
		LastError:  r.LastError,
	})
}

// HistoryState is the payload sent by GET /api/history and the "history" SSE event.
type HistoryState struct {
	Entries     []HistorySummary `json:"entries"`
	Cursor      int              `json:"cursor"`
	Limit       int              `json:"limit"`
	Checkpoints []Checkpoint     `json:"checkpoints"`
	Remote      *RemoteStatus    `json:"remote,omitempty"`
}

// Font is a font in the library: a Google Fonts family or an uploaded font file.
type Font struct {
	ID           string `json:"id"`
	Family       string `json:"family"`
	Source       string `json:"source"`
	Axes         string `json:"axes,omitempty"`
	Builtin      bool   `json:"builtin,omitempty"`
	Weight       *int   `json:"weight,omitempty"`
	Style        string `json:"style,omitempty"`
	WeightRange  []int  `json:"weightRange,omitempty"`
	File         string `json:"file,omitempty"`
	Format       string `json:"format,omitempty"`
	OriginalName string `json:"originalName,omitempty"`
	Bytes        *int64 `json:"bytes,omitempty"`
}

// Asset is an uploaded file stored under DATA_DIR/assets/files/<id>.<ext>.
type Asset struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	File       string `json:"file"`
	Format     string `json:"format,omitempty"`
	Mime       string `json:"mime,omitempty"`
	Bytes      *int64 `json:"bytes,omitempty"`
	UploadedAt string `json:"uploadedAt,omitempty"`
	Kind       string `json:"kind,omitempty"`
}

// ActivitySession represents a run of edits by the user or one agent.
type ActivitySession struct {
	ID           string         `json:"id"`
	ProjectID    string         `json:"projectId"`
	ProjectName  string         `json:"projectName"`
	AccentColor  string         `json:"accentColor,omitempty"`
	Source       string         `json:"source"`
	AgentName    string         `json:"agentName,omitempty"`
	AgentID      string         `json:"agentId,omitempty"`
	Title        *string        `json:"title"`
	Artboard     string         `json:"artboard"`
	StartedAt    string         `json:"startedAt"`
	UpdatedAt    string         `json:"updatedAt"`
	EditCount    int            `json:"editCount"`
	ToolCounts   map[string]int `json:"toolCounts"`
	CheckpointID *string        `json:"checkpointId"`
	Live         bool           `json:"live"`
	Reverted     bool           `json:"reverted"`
}
