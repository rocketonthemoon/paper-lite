// Package comments manages review comment threads pinned to canvas layers,
// including agent visibility filtering, resolution, and step linking.
package comments

import (
	"fmt"
	"strings"
	"time"

	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

// TimelineSummary represents the minimal history fields needed for linkStep replies.
type TimelineSummary struct {
	ID      string
	Source  string
	Label   string
	NodeIDs []string
}

// Deps injects state, lookup, persistence, and event emission into Service (no globals).
type Deps struct {
	GetState   func() *types.Doc
	GetHistory func() (timeline []TimelineSummary, cursor int)
	GetNode    func(id string) (*types.Layer, error)
	IsPage     func(id string) bool
	PageOf     func(id string) string
	Persist    func(touchUpdatedAt bool)
	SendEvent  func(event string, data any)
}

// Service manages layer comments for a single App instance.
type Service struct {
	deps Deps
}

// New constructs a comments Service bound to deps.
func New(deps Deps) *Service {
	return &Service{deps: deps}
}

func (sv *Service) doc() *types.Doc {
	return sv.deps.GetState()
}

func (sv *Service) threads() []types.Comment {
	if sv.doc().Comments == nil {
		return []types.Comment{}
	}
	return sv.doc().Comments
}

func (sv *Service) saved() {
	if sv.deps.Persist != nil {
		sv.deps.Persist(false)
	}
	if sv.deps.SendEvent != nil {
		sv.deps.SendEvent("comments", map[string]any{"comments": sv.doc().Comments})
	}
}

func (sv *Service) latestMcpStep() *types.LinkedStep {
	if sv.deps.GetHistory == nil {
		return nil
	}
	timeline, cursor := sv.deps.GetHistory()
	if cursor >= len(timeline) {
		cursor = len(timeline) - 1
	}
	for i := cursor; i >= 0; i-- {
		e := timeline[i]
		if e.Source == "mcp" {
			step := i + 1
			nodeIDs := e.NodeIDs
			if nodeIDs == nil {
				nodeIDs = []string{}
			}
			return &types.LinkedStep{
				HistoryID: e.ID,
				Label:     e.Label,
				NodeIDs:   nodeIDs,
				Step:      &step,
			}
		}
	}
	return nil
}

// ListOptions filters comments returned by ListComments.
type ListOptions struct {
	Status    []string
	NodeID    string
	AgentView bool
}

// ListComments lists comment threads matching opts.
func (sv *Service) ListComments(opts ListOptions) []types.Comment {
	var statusSet map[string]bool
	if len(opts.Status) > 0 {
		statusSet = make(map[string]bool, len(opts.Status))
		for _, st := range opts.Status {
			statusSet[st] = true
		}
	}
	var out []types.Comment
	for _, c := range sv.threads() {
		if opts.AgentView && !c.AgentsCanSee {
			continue
		}
		if opts.NodeID != "" && c.NodeID != opts.NodeID {
			continue
		}
		if statusSet != nil && !statusSet[c.Status] {
			continue
		}
		out = append(out, c)
	}
	if out == nil {
		return []types.Comment{}
	}
	return out
}

// AddCommentOptions configures Service.AddComment.
type AddCommentOptions struct {
	NodeID       string
	Text         string
	AgentsCanSee *bool
}

// AddComment attaches a new comment thread to a layer or artboard (never a page).
func (sv *Service) AddComment(opts AddCommentOptions) (types.Comment, error) {
	node, err := sv.deps.GetNode(opts.NodeID)
	if err != nil {
		return types.Comment{}, err
	}
	if sv.deps.IsPage != nil && sv.deps.IsPage(opts.NodeID) {
		return types.Comment{}, model.NewHttpError(400, "Comments must attach to a layer or artboard")
	}
	cleanText := strings.TrimSpace(opts.Text)
	if len(cleanText) > 4000 {
		cleanText = cleanText[:4000]
	}
	if cleanText == "" {
		return types.Comment{}, model.NewHttpError(400, "Comment text cannot be empty")
	}
	canSee := true
	if opts.AgentsCanSee != nil {
		canSee = *opts.AgentsCanSee
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pageID := ""
	if sv.deps.PageOf != nil {
		pageID = sv.deps.PageOf(opts.NodeID)
	}
	thread := types.Comment{
		ID:           model.NewID(),
		NodeID:       opts.NodeID,
		PageID:       pageID,
		LayerName:    node.Name,
		Status:       "open",
		AgentsCanSee: canSee,
		Messages: []types.CommentMessage{
			{ID: model.NewID(), Author: "you", Text: cleanText, At: now},
		},
		CreatedAt: now,
	}
	s := sv.doc()
	s.Comments = append(s.Comments, thread)
	sv.saved()
	return thread, nil
}

// ReplyOptions configures Service.ReplyComment.
type ReplyOptions struct {
	Text         string
	Author       string
	Color        string // the agent author's highlight colour
	LinkStep     bool
	AgentsCanSee *bool
	Reopen       bool
}

// ReplyResult returns the updated Comment plus optional truncation/resolution notes.
type ReplyResult struct {
	types.Comment
	Truncated string `json:"truncated,omitempty"`
	Note      string `json:"note,omitempty"`
}

// ReplyComment appends a reply to an existing comment thread.
func (sv *Service) ReplyComment(id string, opts ReplyOptions) (ReplyResult, error) {
	s := sv.doc()
	idx := -1
	for i := range s.Comments {
		if s.Comments[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return ReplyResult{}, model.NewHttpError(404, fmt.Sprintf(`Comment "%s" not found`, id))
	}
	thread := &s.Comments[idx]

	fullText := strings.TrimSpace(opts.Text)
	cleanText := fullText
	if len(cleanText) > 4000 {
		cleanText = cleanText[:4000]
	}
	if cleanText == "" {
		return ReplyResult{}, model.NewHttpError(400, "Reply text cannot be empty")
	}
	author := opts.Author
	if author == "" {
		author = "you"
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	isAgent := author != "you"
	var linkedStep *types.LinkedStep
	if isAgent && opts.LinkStep {
		linkedStep = sv.latestMcpStep()
	}
	cleanAuthor := model.CleanName(author, "you")
	thread.Messages = append(thread.Messages, types.CommentMessage{
		ID:         model.NewID(),
		Author:     cleanAuthor,
		Color:      authorColor(isAgent, opts.Color),
		Text:       cleanText,
		At:         now,
		LinkedStep: linkedStep,
	})
	if opts.AgentsCanSee != nil && !isAgent {
		thread.AgentsCanSee = *opts.AgentsCanSee
	}
	keptResolved := isAgent && thread.Status == "resolved" && !opts.Reopen
	if !keptResolved {
		if isAgent {
			thread.Status = "replied"
		} else {
			thread.Status = "open"
		}
	}
	if sv.deps.Persist != nil {
		sv.deps.Persist(false)
	}
	if sv.deps.SendEvent != nil {
		payload := map[string]any{"comments": s.Comments}
		if isAgent {
			payload["replyNotification"] = map[string]any{
				"commentId": thread.ID,
				"nodeId":    thread.NodeID,
				"author":    model.CleanName(author, "Agent"),
				"text":      cleanText,
			}
		}
		sv.deps.SendEvent("comments", payload)
	}

	res := ReplyResult{Comment: *thread}
	if len(fullText) > len(cleanText) {
		res.Truncated = fmt.Sprintf("Reply cut to %d of %d characters", len(cleanText), len(fullText))
	}
	if keptResolved {
		res.Note = "The thread was resolved and stays resolved; pass reopen: true to reopen it"
	}
	return res, nil
}

// authorColor keeps an agent's colour when it is a plain #rrggbb value; the browser puts it in a style attribute.
func authorColor(isAgent bool, c string) string {
	if !isAgent || len(c) != 7 || c[0] != '#' {
		return ""
	}
	for _, r := range c[1:] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return ""
		}
	}
	return c
}

// UpdateOptions configures Service.UpdateComment.
type UpdateOptions struct {
	Status       *string
	AgentsCanSee *bool
}

// UpdateComment updates comment status ("open", "read", "replied", "resolved") and/or agent visibility.
func (sv *Service) UpdateComment(id string, opts UpdateOptions) (types.Comment, error) {
	s := sv.doc()
	idx := -1
	for i := range s.Comments {
		if s.Comments[i].ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		return types.Comment{}, model.NewHttpError(404, fmt.Sprintf(`Comment "%s" not found`, id))
	}
	thread := &s.Comments[idx]
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if opts.Status != nil {
		st := *opts.Status
		if _, ok := model.CommentStatuses[st]; !ok {
			return types.Comment{}, model.NewHttpError(400, "Invalid comment status")
		}
		thread.Status = st
		if st == "read" {
			thread.ReadAt = now
		}
		if st == "resolved" {
			thread.ResolvedAt = now
		}
	}
	if opts.AgentsCanSee != nil {
		thread.AgentsCanSee = *opts.AgentsCanSee
	}
	sv.saved()
	return *thread, nil
}

// DeleteComment deletes a comment thread by ID.
func (sv *Service) DeleteComment(id string) error {
	s := sv.doc()
	before := len(s.Comments)
	kept := make([]types.Comment, 0, len(s.Comments))
	for _, c := range s.Comments {
		if c.ID != id {
			kept = append(kept, c)
		}
	}
	if len(kept) == before {
		return model.NewHttpError(404, fmt.Sprintf(`Comment "%s" not found`, id))
	}
	s.Comments = kept
	sv.saved()
	return nil
}

// MCPGetCommentsOptions configures Service.MCPGetComments.
type MCPGetCommentsOptions struct {
	Status      []string
	NodeID      string
	SummaryOnly bool
	MarkRead    bool
}

// MCPGetComments returns agent-visible comments (full or compact summary), optionally marking them read.
func (sv *Service) MCPGetComments(opts MCPGetCommentsOptions) []map[string]any {
	s := sv.doc()
	var statusSet map[string]bool
	if len(opts.Status) > 0 {
		statusSet = make(map[string]bool, len(opts.Status))
		for _, st := range opts.Status {
			statusSet[st] = true
		}
	}
	matches := func(c *types.Comment) bool {
		if !c.AgentsCanSee {
			return false
		}
		if opts.NodeID != "" && c.NodeID != opts.NodeID {
			return false
		}
		if statusSet != nil && !statusSet[c.Status] {
			return false
		}
		return true
	}

	if opts.MarkRead {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		changed := false
		for i := range s.Comments {
			c := &s.Comments[i]
			if !matches(c) {
				continue
			}
			if c.Status == "open" {
				c.Status = "read"
				c.ReadAt = now
				changed = true
			} else if c.ReadAt == "" && c.Status != "resolved" {
				c.ReadAt = now
				changed = true
			}
		}
		if changed {
			sv.saved()
		}
	}

	list := sv.ListComments(ListOptions{
		Status:    opts.Status,
		NodeID:    opts.NodeID,
		AgentView: true,
	})
	out := make([]map[string]any, 0, len(list))
	for _, c := range list {
		n := s.Nodes[c.NodeID]
		var layerName any
		if n != nil && n.Name != "" {
			layerName = n.Name
		}
		layerDeleted := n == nil
		if opts.SummaryOnly {
			lastAt := c.CreatedAt
			if len(c.Messages) > 0 {
				lastAt = c.Messages[len(c.Messages)-1].At
			}
			unread := c.Status == "open" || (c.ReadAt == "" && c.Status != "resolved")
			item := map[string]any{
				"id":            c.ID,
				"nodeId":        c.NodeID,
				"pageId":        c.PageID,
				"layerName":     layerName,
				"layerDeleted":  layerDeleted,
				"status":        c.Status,
				"lastMessageAt": lastAt,
				"messageCount":  len(c.Messages),
				"unread":        unread,
				"createdAt":     c.CreatedAt,
			}
			if c.ResolvedAt != "" {
				item["resolvedAt"] = c.ResolvedAt
			}
			out = append(out, item)
			continue
		}
		item := map[string]any{
			"id":           c.ID,
			"nodeId":       c.NodeID,
			"pageId":       c.PageID,
			"layerName":    layerName,
			"layerDeleted": layerDeleted,
			"status":       c.Status,
			"agentsCanSee": c.AgentsCanSee,
			"messages":     c.Messages,
			"createdAt":    c.CreatedAt,
		}
		if c.ReadAt != "" {
			item["readAt"] = c.ReadAt
		}
		if c.ResolvedAt != "" {
			item["resolvedAt"] = c.ResolvedAt
		}
		out = append(out, item)
	}
	return out
}

// AgentVisibleComment returns the comment thread if visible to agents, else 404.
func (sv *Service) AgentVisibleComment(id string) (types.Comment, error) {
	for _, c := range sv.threads() {
		if c.ID == id && c.AgentsCanSee {
			return c, nil
		}
	}
	return types.Comment{}, model.NewHttpError(404, fmt.Sprintf(`Comment "%s" not found`, id))
}

// OpenCommentCount returns the count of unresolved comments visible to agents.
func (sv *Service) OpenCommentCount() int {
	n := 0
	for _, c := range sv.threads() {
		if c.AgentsCanSee && c.Status != "resolved" {
			n++
		}
	}
	return n
}
