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
	StyleOrder         []string            `json:"-"`
	Attrs              StyleMap            `json:"attrs"`
	AttrOrder          []string            `json:"-"`
	Classes            []string            `json:"classes,omitempty"`
	Slot               string              `json:"slot,omitempty"`
	ComponentID        string              `json:"componentId,omitempty"`
	ComponentKey       string              `json:"componentKey,omitempty"`
	ComponentRootID    string              `json:"componentRootId,omitempty"`
	ComponentOverrides *ComponentOverrides `json:"componentOverrides,omitempty"`
	LinkedGroupID      string              `json:"linkedGroupId,omitempty"`
	PreviewWidths      []int               `json:"previewWidths,omitempty"`
}

// MarshalJSON preserves StyleOrder and AttrOrder when serializing Styles and Attrs.
func (l Layer) MarshalJSON() ([]byte, error) {
	type layerAlias Layer
	type layerWire struct {
		layerAlias
		Styles OrderedStringMap `json:"styles"`
		Attrs  OrderedStringMap `json:"attrs"`
	}
	return json.Marshal(layerWire{
		layerAlias: layerAlias(l),
		Styles:     OrderedStringMap{Values: l.Styles, Order: l.StyleOrder},
		Attrs:      OrderedStringMap{Values: l.Attrs, Order: l.AttrOrder},
	})
}

// UnmarshalJSON captures Styles and Attrs key order into StyleOrder and AttrOrder.
func (l *Layer) UnmarshalJSON(data []byte) error {
	type layerAlias Layer
	var tmp layerAlias
	if err := json.Unmarshal(data, &tmp); err != nil {
		return err
	}
	*l = Layer(tmp)
	if len(l.Styles) > 0 {
		l.StyleOrder = ExtractNestedObjectKeys(data, "styles")
	}
	if len(l.Attrs) > 0 {
		l.AttrOrder = ExtractNestedObjectKeys(data, "attrs")
	}
	return nil
}

// RootCssRule is one root CSS rule: a selector, optional @media query, and camelCase styles.
type RootCssRule struct {
	Selector   string            `json:"selector"`
	Media      string            `json:"media,omitempty"`
	Styles     map[string]string `json:"styles"`
	StyleOrder []string          `json:"-"`
}

// MarshalJSON preserves StyleOrder when serializing Styles.
func (r RootCssRule) MarshalJSON() ([]byte, error) {
	type ruleAlias RootCssRule
	type ruleWire struct {
		ruleAlias
		Styles OrderedStringMap `json:"styles"`
	}
	return json.Marshal(ruleWire{
		ruleAlias: ruleAlias(r),
		Styles:    OrderedStringMap{Values: r.Styles, Order: r.StyleOrder},
	})
}

// UnmarshalJSON captures Styles key order into StyleOrder.
func (r *RootCssRule) UnmarshalJSON(data []byte) error {
	type ruleAlias RootCssRule
	var tmp ruleAlias
	if err := json.Unmarshal(data, &tmp); err != nil {
		return err
	}
	*r = RootCssRule(tmp)
	if len(r.Styles) > 0 {
		r.StyleOrder = ExtractNestedObjectKeys(data, "styles")
	}
	return nil
}

// RootCss is the project-wide stylesheet shared by all layers.
type RootCss struct {
	Vars     map[string]string `json:"vars"`
	VarOrder []string          `json:"-"`
	Rules    []RootCssRule     `json:"rules"`
}

// MarshalJSON preserves VarOrder when serializing Vars.
func (r RootCss) MarshalJSON() ([]byte, error) {
	type rootCssAlias RootCss
	type rootCssWire struct {
		rootCssAlias
		Vars OrderedStringMap `json:"vars"`
	}
	return json.Marshal(rootCssWire{
		rootCssAlias: rootCssAlias(r),
		Vars:         OrderedStringMap{Values: r.Vars, Order: r.VarOrder},
	})
}

// UnmarshalJSON captures Vars key order into VarOrder.
func (r *RootCss) UnmarshalJSON(data []byte) error {
	type rootCssAlias RootCss
	var tmp rootCssAlias
	if err := json.Unmarshal(data, &tmp); err != nil {
		return err
	}
	*r = RootCss(tmp)
	if len(r.Vars) > 0 {
		r.VarOrder = ExtractNestedObjectKeys(data, "vars")
	}
	return nil
}

// ComponentTree is a component's stored nested template tree (keyed instead of by ID).
type ComponentTree struct {
	Key        string          `json:"key"`
	Slot       string          `json:"slot,omitempty"`
	Tag        string          `json:"tag"`
	Name       string          `json:"name"`
	Text       string          `json:"text"`
	Styles     StyleMap        `json:"styles"`
	StyleOrder []string        `json:"-"`
	Attrs      StyleMap        `json:"attrs"`
	AttrOrder  []string        `json:"-"`
	Classes    []string        `json:"classes,omitempty"`
	Children   []ComponentTree `json:"children"`
}

// MarshalJSON preserves StyleOrder and AttrOrder when serializing Styles and Attrs.
func (c ComponentTree) MarshalJSON() ([]byte, error) {
	type ctAlias ComponentTree
	type ctWire struct {
		ctAlias
		Styles OrderedStringMap `json:"styles"`
		Attrs  OrderedStringMap `json:"attrs"`
	}
	return json.Marshal(ctWire{
		ctAlias: ctAlias(c),
		Styles:  OrderedStringMap{Values: c.Styles, Order: c.StyleOrder},
		Attrs:   OrderedStringMap{Values: c.Attrs, Order: c.AttrOrder},
	})
}

// UnmarshalJSON captures Styles and Attrs key order into StyleOrder and AttrOrder.
func (c *ComponentTree) UnmarshalJSON(data []byte) error {
	type ctAlias ComponentTree
	var tmp ctAlias
	if err := json.Unmarshal(data, &tmp); err != nil {
		return err
	}
	*c = ComponentTree(tmp)
	if len(c.Styles) > 0 {
		c.StyleOrder = ExtractNestedObjectKeys(data, "styles")
	}
	if len(c.Attrs) > 0 {
		c.AttrOrder = ExtractNestedObjectKeys(data, "attrs")
	}
	return nil
}

// Component is a reusable named component definition.
type Component struct {
	ID   string        `json:"id"`
	Name string        `json:"name"`
	Tree ComponentTree `json:"tree"`
}

// IconNode is a sanitized SVG element inside an Icon.
type IconNode struct {
	Tag        string     `json:"tag"`
	Attrs      StyleMap   `json:"attrs,omitempty"`
	AttrOrder  []string   `json:"-"`
	Styles     StyleMap   `json:"styles,omitempty"`
	StyleOrder []string   `json:"-"`
	Children   []IconNode `json:"children"`
}

// MarshalJSON preserves AttrOrder and StyleOrder when non-empty.
func (n IconNode) MarshalJSON() ([]byte, error) {
	type inAlias IconNode
	type inWire struct {
		inAlias
		Attrs  *OrderedStringMap `json:"attrs,omitempty"`
		Styles *OrderedStringMap `json:"styles,omitempty"`
	}
	var attrsPtr *OrderedStringMap
	if len(n.Attrs) > 0 {
		attrsPtr = &OrderedStringMap{Values: n.Attrs, Order: n.AttrOrder}
	}
	var stylesPtr *OrderedStringMap
	if len(n.Styles) > 0 {
		stylesPtr = &OrderedStringMap{Values: n.Styles, Order: n.StyleOrder}
	}
	return json.Marshal(inWire{
		inAlias: inAlias(n),
		Attrs:   attrsPtr,
		Styles:  stylesPtr,
	})
}

// UnmarshalJSON captures Attrs and Styles key order into AttrOrder and StyleOrder.
func (n *IconNode) UnmarshalJSON(data []byte) error {
	type inAlias IconNode
	var tmp inAlias
	if err := json.Unmarshal(data, &tmp); err != nil {
		return err
	}
	*n = IconNode(tmp)
	if len(n.Attrs) > 0 {
		n.AttrOrder = ExtractNestedObjectKeys(data, "attrs")
	}
	if len(n.Styles) > 0 {
		n.StyleOrder = ExtractNestedObjectKeys(data, "styles")
	}
	return nil
}

// Icon is a registered SVG icon in the project library.
type Icon struct {
	Name       string     `json:"name"`
	ViewBox    string     `json:"viewBox,omitempty"`
	Attrs      StyleMap   `json:"attrs"`
	AttrOrder  []string   `json:"-"`
	Styles     StyleMap   `json:"styles,omitempty"`
	StyleOrder []string   `json:"-"`
	Children   []IconNode `json:"children"`
}

// MarshalJSON preserves AttrOrder and StyleOrder.
func (i Icon) MarshalJSON() ([]byte, error) {
	type iconAlias Icon
	type iconWire struct {
		iconAlias
		Attrs  OrderedStringMap  `json:"attrs"`
		Styles *OrderedStringMap `json:"styles,omitempty"`
	}
	var stylesPtr *OrderedStringMap
	if len(i.Styles) > 0 {
		stylesPtr = &OrderedStringMap{Values: i.Styles, Order: i.StyleOrder}
	}
	return json.Marshal(iconWire{
		iconAlias: iconAlias(i),
		Attrs:     OrderedStringMap{Values: i.Attrs, Order: i.AttrOrder},
		Styles:    stylesPtr,
	})
}

// UnmarshalJSON captures Attrs and Styles key order into AttrOrder and StyleOrder.
func (i *Icon) UnmarshalJSON(data []byte) error {
	type iconAlias Icon
	var tmp iconAlias
	if err := json.Unmarshal(data, &tmp); err != nil {
		return err
	}
	*i = Icon(tmp)
	if len(i.Attrs) > 0 {
		i.AttrOrder = ExtractNestedObjectKeys(data, "attrs")
	}
	if len(i.Styles) > 0 {
		i.StyleOrder = ExtractNestedObjectKeys(data, "styles")
	}
	return nil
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
	Color      string      `json:"color,omitempty"` // an agent author's highlight colour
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
	// PinTrail lists, oldest first, the layers this thread has been pinned to when an agent rebuilt or deleted
	// its layer (see RepinComment). After undo or redo the thread sits on the oldest of them that exists.
	PinTrail []string `json:"pinTrail,omitempty"`
}

// maxPinTrail caps Comment.PinTrail.
const maxPinTrail = 16

// RepinComment moves c to layer id, remembering where it was so undo can move it back.
func RepinComment(c *Comment, id string) {
	if id == "" || id == c.NodeID {
		return
	}
	if len(c.PinTrail) == 0 {
		c.PinTrail = []string{c.NodeID}
	}
	c.PinTrail = append(c.PinTrail, id)
	if len(c.PinTrail) > maxPinTrail {
		c.PinTrail = c.PinTrail[len(c.PinTrail)-maxPinTrail:]
	}
	c.NodeID = id
}

// LayerSpec describes a layer before it exists in a document (from write_html, a component, or an icon).
type LayerSpec struct {
	Tag        string         `json:"tag"`
	Name       string         `json:"name,omitempty"`
	Text       string         `json:"text,omitempty"`
	Styles     map[string]any `json:"styles,omitempty"`
	StyleOrder []string       `json:"-"`
	Attrs      map[string]any `json:"attrs,omitempty"`
	AttrOrder  []string       `json:"-"`
	Classes    []string       `json:"classes,omitempty"`
	IconName   string         `json:"iconName,omitempty"`
	Component  string         `json:"component,omitempty"`
	Slot       string         `json:"slot,omitempty"`
	Children   []LayerSpec    `json:"children,omitempty"`
}

// MarshalJSON preserves StyleOrder and AttrOrder when Styles/Attrs are non-empty.
func (s LayerSpec) MarshalJSON() ([]byte, error) {
	type lsAlias LayerSpec
	type lsWire struct {
		lsAlias
		Styles *OrderedAnyMap `json:"styles,omitempty"`
		Attrs  *OrderedAnyMap `json:"attrs,omitempty"`
	}
	var stylesPtr *OrderedAnyMap
	if len(s.Styles) > 0 {
		stylesPtr = &OrderedAnyMap{Values: s.Styles, Order: s.StyleOrder}
	}
	var attrsPtr *OrderedAnyMap
	if len(s.Attrs) > 0 {
		attrsPtr = &OrderedAnyMap{Values: s.Attrs, Order: s.AttrOrder}
	}
	return json.Marshal(lsWire{
		lsAlias: lsAlias(s),
		Styles:  stylesPtr,
		Attrs:   attrsPtr,
	})
}

// UnmarshalJSON captures Styles and Attrs key order into StyleOrder and AttrOrder.
func (s *LayerSpec) UnmarshalJSON(data []byte) error {
	type lsAlias LayerSpec
	var tmp lsAlias
	if err := json.Unmarshal(data, &tmp); err != nil {
		return err
	}
	*s = LayerSpec(tmp)
	if len(s.Styles) > 0 {
		s.StyleOrder = ExtractNestedObjectKeys(data, "styles")
	}
	if len(s.Attrs) > 0 {
		s.AttrOrder = ExtractNestedObjectKeys(data, "attrs")
	}
	return nil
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
	AgentColor string   `json:"agentColor,omitempty"`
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
	AgentColor string   `json:"agentColor,omitempty"`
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
