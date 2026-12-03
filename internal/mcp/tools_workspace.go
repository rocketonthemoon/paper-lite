package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rocketonthemoon/weft/internal/app"
	"github.com/rocketonthemoon/weft/internal/assets"
	"github.com/rocketonthemoon/weft/internal/comments"
	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/projects"
)

func registerWorkspaceTools(srv *sdkmcp.Server, a *app.App) {
	// 39. finish_working_on_nodes
	registerTool(srv, "finish_working_on_nodes",
		"Tell the user you are done: clears your 'agent working' outlines and live cursor on the canvas (all, or just nodeIds). Call when you finish creating or editing.",
		objSchema(map[string]any{"nodeIds": arrProp(strProp(""), nil, nil, "")}),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				NodeIDs []string `json:"nodeIds"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"nodeIds"}, &in); err != nil {
				return errResult(err)
			}
			a.Presence.FinishWorking(ctx, in.NodeIDs)
			return writeNullHistory(map[string]any{"ok": true})
		},
	)

	// 40. set_selection
	registerTool(srv, "set_selection",
		"Select layers in the user's open weft UI and (by default) zoom to them, e.g. to show what you made.",
		objSchema(map[string]any{
			"nodeIds": arrProp(strProp(""), nil, nil, ""),
			"zoom":    boolProp(""),
		}, "nodeIds"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				NodeIDs []string `json:"nodeIds"`
				Zoom    *bool    `json:"zoom"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"nodeIds", "zoom"}, &in); err != nil {
				return errResult(err)
			}
			if !rawPresent(req.Params.Arguments, "nodeIds") || in.NodeIDs == nil {
				return errMsgResult("nodeIds is required")
			}
			for _, id := range in.NodeIDs {
				if _, err := a.GetNode(id); err != nil {
					return errResult(err)
				}
			}
			zoom := true
			if in.Zoom != nil {
				zoom = *in.Zoom
			}
			if err := a.FocusNodes(ctx, in.NodeIDs, zoom); err != nil {
				return errResult(err)
			}
			return writeNullHistory(map[string]any{"selected": in.NodeIDs})
		},
	)

	// 41. get_comments
	commentStatuses := []string{"open", "read", "replied", "resolved"}
	registerTool(srv, "get_comments",
		`Read reviewer comment threads pinned to layers (excludes private comments marked hidden from agents). Pass status as a string OR an array (e.g. ["open", "replied"]) to filter; summaryOnly: true returns per-thread metadata without message bodies (cheap); markRead: true (default false) bumps open threads' readAt — read-only agent loops usually want it off.`,
		objSchema(map[string]any{
			"status": map[string]any{
				"oneOf": []any{
					enumProp(commentStatuses, ""),
					arrProp(enumProp(commentStatuses, ""), intPtr(1), nil, ""),
				},
			},
			"nodeId":      strProp(""),
			"summaryOnly": boolProp("Return per-thread metadata only (no message bodies). Cheap when there are many threads."),
			"markRead":    boolProp("Mark open threads as read (default false). Pass true when the agent is genuinely reading them."),
		}),
		readAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Status      any    `json:"status"`
				NodeID      string `json:"nodeId"`
				SummaryOnly bool   `json:"summaryOnly"`
				MarkRead    bool   `json:"markRead"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"status", "nodeId", "summaryOnly", "markRead"}, &in); err != nil {
				return errResult(err)
			}
			var statuses []string
			if in.Status != nil {
				switch v := in.Status.(type) {
				case string:
					if err := checkEnum("status", v, commentStatuses...); err != nil {
						return errResult(err)
					}
					if v != "" {
						statuses = []string{v}
					}
				case []any:
					if len(v) == 0 {
						return errMsgResult("status array must have at least 1 item")
					}
					for _, item := range v {
						s, ok := item.(string)
						if !ok {
							return errMsgResult("status items must be strings")
						}
						if err := checkEnum("status", s, commentStatuses...); err != nil {
							return errResult(err)
						}
						statuses = append(statuses, s)
					}
				default:
					return errMsgResult("status must be a string or array of status strings")
				}
			}
			return textResult(a.MCPGetComments(comments.MCPGetCommentsOptions{
				Status:      statuses,
				NodeID:      in.NodeID,
				SummaryOnly: in.SummaryOnly,
				MarkRead:    in.MarkRead,
			}))
		},
	)

	// 42. reply_to_comment
	registerTool(srv, "reply_to_comment",
		"Reply to a comment thread (pass thread `id`, or `commentId` alias, and `text`). By default links your most recent canvas edit step so the reviewer can inspect or undo it directly. A thread the user resolved stays resolved unless you pass reopen: true.",
		objSchema(map[string]any{
			"id":        strProp("Comment thread id"),
			"commentId": strProp("Alias for id"),
			"text":      minStrProp(1, ""),
			"linkStep":  boolProp(""),
			"reopen":    boolProp("Reopen a resolved thread (default false)"),
		}, "text"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				ID        *string `json:"id"`
				CommentID *string `json:"commentId"`
				Text      *string `json:"text"`
				LinkStep  *bool   `json:"linkStep"`
				Reopen    bool    `json:"reopen"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"id", "commentId", "text", "linkStep", "reopen"}, &in); err != nil {
				return errResult(err)
			}
			if in.Text == nil || len(*in.Text) == 0 {
				return errMsgResult("text is required and cannot be empty")
			}
			if in.ID != nil && in.CommentID != nil && *in.ID != *in.CommentID {
				return errMsgResult("Pass either id or commentId, not different values")
			}
			targetID := ""
			if in.ID != nil {
				targetID = *in.ID
			} else if in.CommentID != nil {
				targetID = *in.CommentID
			}
			if targetID == "" {
				return errMsgResult("Provide id (comment thread id)")
			}
			linkStep := true
			if in.LinkStep != nil {
				linkStep = *in.LinkStep
			}
			res, err := a.MCPReplyComment(ctx, targetID, *in.Text, linkStep, in.Reopen)
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(res)
		},
	)

	// 43. resolve_comment
	registerTool(srv, "resolve_comment",
		"Mark a comment thread as resolved (pass thread `id` or `commentId` alias).",
		objSchema(map[string]any{
			"id":        strProp("Comment thread id"),
			"commentId": strProp("Alias for id"),
		}),
		writeAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				ID        *string `json:"id"`
				CommentID *string `json:"commentId"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"id", "commentId"}, &in); err != nil {
				return errResult(err)
			}
			if in.ID != nil && in.CommentID != nil && *in.ID != *in.CommentID {
				return errMsgResult("Pass either id or commentId, not different values")
			}
			targetID := ""
			if in.ID != nil {
				targetID = *in.ID
			} else if in.CommentID != nil {
				targetID = *in.CommentID
			}
			if targetID == "" {
				return errMsgResult("Provide id (comment thread id)")
			}
			res, err := a.MCPResolveComment(targetID)
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(res)
		},
	)

	// 44. set_session_title
	registerTool(srv, "set_session_title",
		`Set a short summary title for your current agent activity session on the dashboard (pass `+"`text`"+` or `+"`title`"+`, e.g. "Rebuilt pricing cards").`,
		objSchema(map[string]any{
			"text":  minStrProp(1, "Short summary title"),
			"title": minStrProp(1, "Alias for text"),
		}),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Text  *string `json:"text"`
				Title *string `json:"title"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"text", "title"}, &in); err != nil {
				return errResult(err)
			}
			if in.Text != nil && len(*in.Text) == 0 {
				return errMsgResult("text cannot be empty")
			}
			if in.Title != nil && len(*in.Title) == 0 {
				return errMsgResult("title cannot be empty")
			}
			if in.Text != nil && in.Title != nil && *in.Text != *in.Title {
				return errMsgResult("Pass either text or title, not different values")
			}
			next := ""
			if in.Text != nil {
				next = *in.Text
			} else if in.Title != nil {
				next = *in.Title
			}
			if next == "" {
				return errMsgResult("Provide text (or title) for the session title")
			}
			res, err := a.History.SetSessionTitle(ctx, next)
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(res)
		},
	)

	// 45. save_checkpoint
	registerTool(srv, "save_checkpoint",
		"Save a named restore point of the open project that persists across restarts.",
		objSchema(map[string]any{"name": minStrProp(1, "")}, "name"),
		writeAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Name *string `json:"name"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"name"}, &in); err != nil {
				return errResult(err)
			}
			if in.Name == nil || len(*in.Name) == 0 {
				return errMsgResult("name is required and cannot be empty")
			}
			cp := a.SaveCheckpoint(*in.Name, false, "manual")
			return writeNullHistory(map[string]any{
				"id":         cp.ID,
				"name":       cp.Name,
				"at":         cp.At,
				"layerCount": cp.LayerCount,
			})
		},
	)

	// 46. list_checkpoints
	checkpointKinds := []string{"auto", "manual"}
	registerTool(srv, "list_checkpoints",
		`List saved checkpoints (manual and auto) for the open project. limit (default 10) caps how many come back; since (ISO timestamp) keeps only checkpoints newer than the cutoff; kind: "auto" | "manual" filters out the agent-run noise.`,
		objSchema(map[string]any{
			"limit": intProp(intPtr(1), intPtr(200), "Max checkpoints to return (default 10)"),
			"since": strProp("ISO timestamp; only return checkpoints with `at` >= since"),
			"kind":  enumProp(checkpointKinds, "Filter by checkpoint kind"),
		}),
		readAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Limit *int   `json:"limit"`
				Since string `json:"since"`
				Kind  string `json:"kind"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"limit", "since", "kind"}, &in); err != nil {
				return errResult(err)
			}
			limit := 10
			if in.Limit != nil {
				if *in.Limit < 1 || *in.Limit > 200 {
					return errMsgResult("limit must be between 1 and 200")
				}
				limit = *in.Limit
			}
			if err := checkEnum("kind", in.Kind, checkpointKinds...); err != nil {
				return errResult(err)
			}
			return textResult(a.History.PublicCheckpoints(history.CheckpointFilter{
				Limit: limit,
				Since: in.Since,
				Kind:  in.Kind,
			}))
		},
	)

	// 47. restore_checkpoint
	registerTool(srv, "restore_checkpoint",
		"Restore the open project's pages, layers and root CSS to a saved checkpoint as one undoable step. This rolls back everyone's work since the checkpoint, so it is refused while the user or another agent has edited since, unless force is true. To take back only your own changes, use undo.",
		objSchema(map[string]any{
			"id":    strProp(""),
			"force": boolProp("Restore even though it discards the user's or other agents' later edits; only when the user asked for that"),
		}, "id"),
		destructiveAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				ID    *string `json:"id"`
				Force bool    `json:"force"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"id", "force"}, &in); err != nil {
				return errResult(err)
			}
			if in.ID == nil {
				return errMsgResult("id is required")
			}
			res, err := a.RestoreCheckpointForMCP(ctx, *in.ID, in.Force)
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, res)
		},
	)

	// 48. git_status
	registerTool(srv, "git_status",
		"Whether the open project's checkpoints are synced to a git remote (GitHub, GitLab, …): URL, auto-push, last push/pull, last error. The token is never shown.",
		emptySchema(),
		readAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			if err := decodeStrictArgs(req.Params.Arguments, nil, nil); err != nil {
				return errResult(err)
			}
			res, err := a.GitStatus()
			if err != nil {
				return errResult(err)
			}
			return textResult(res)
		},
	)

	// 49. git_push
	registerTool(srv, "git_push",
		"Push the open project's checkpoints to its connected git remote. Save a checkpoint first to include the current design. Fails if the remote has newer checkpoints: git_pull, then push again.",
		emptySchema(),
		openWorldWriteAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			if err := decodeStrictArgs(req.Params.Arguments, nil, nil); err != nil {
				return errResult(err)
			}
			res, err := a.GitPush(ctx)
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(res)
		},
	)

	// 50. git_pull
	registerTool(srv, "git_pull",
		"Fetch checkpoints from the open project's git remote into the checkpoint list. Does not change the design; use restore_checkpoint to apply one.",
		emptySchema(),
		openWorldWriteAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			if err := decodeStrictArgs(req.Params.Arguments, nil, nil); err != nil {
				return errResult(err)
			}
			res, err := a.GitPull(ctx)
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(res)
		},
	)

	// 51. list_projects
	registerTool(srv, "list_projects",
		"All projects (files) in the workspace, most recently edited first; the open one is marked active.",
		emptySchema(),
		readAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			if err := decodeStrictArgs(req.Params.Arguments, nil, nil); err != nil {
				return errResult(err)
			}
			return textResult(a.Projects.ProjectList())
		},
	)

	// 52. create_project
	registerTool(srv, "create_project",
		"Create a new empty project (one empty page). Opens it by default, which also switches the user's UI to it.",
		objSchema(map[string]any{
			"name": minStrProp(1, ""),
			"open": boolProp(""),
		}, "name"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Name *string `json:"name"`
				Open *bool   `json:"open"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"name", "open"}, &in); err != nil {
				return errResult(err)
			}
			if in.Name == nil || len(*in.Name) == 0 {
				return errMsgResult("name is required and cannot be empty")
			}
			res, err := a.CreateProject(ctx, *in.Name, projects.CreateProjectOpts{
				Open:   in.Open,
				Source: "mcp",
			})
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(res)
		},
	)

	// 53. open_project
	registerTool(srv, "open_project",
		"Open a project. The user's UI follows. Undo history is per open session.",
		objSchema(map[string]any{"projectId": strProp("")}, "projectId"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				ProjectID *string `json:"projectId"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"projectId"}, &in); err != nil {
				return errResult(err)
			}
			if in.ProjectID == nil {
				return errMsgResult("projectId is required")
			}
			doc, err := a.OpenProject(ctx, *in.ProjectID, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(map[string]any{
				"id":    doc.ID,
				"name":  doc.Name,
				"pages": len(doc.Pages),
			})
		},
	)

	// 54. rename_project
	registerTool(srv, "rename_project",
		"Rename a project.",
		objSchema(map[string]any{
			"projectId": strProp(""),
			"name":      minStrProp(1, ""),
		}, "projectId", "name"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				ProjectID *string `json:"projectId"`
				Name      *string `json:"name"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"projectId", "name"}, &in); err != nil {
				return errResult(err)
			}
			if in.ProjectID == nil {
				return errMsgResult("projectId is required")
			}
			if in.Name == nil || len(*in.Name) == 0 {
				return errMsgResult("name is required and cannot be empty")
			}
			res, err := a.RenameProject(ctx, *in.ProjectID, *in.Name, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(res)
		},
	)

	// 55. duplicate_project
	registerTool(srv, "duplicate_project",
		"Copy a project (all pages and layers) into a new project. Does not open it.",
		objSchema(map[string]any{
			"projectId": strProp(""),
			"name":      strProp(""),
		}, "projectId"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				ProjectID *string `json:"projectId"`
				Name      string  `json:"name"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"projectId", "name"}, &in); err != nil {
				return errResult(err)
			}
			if in.ProjectID == nil {
				return errMsgResult("projectId is required")
			}
			res, err := a.DuplicateProject(ctx, *in.ProjectID, in.Name)
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(res)
		},
	)

	// 56. delete_project
	registerTool(srv, "delete_project",
		"Permanently delete a project file (cannot be undone). If it is the only project, a fresh Untitled placeholder is created and opened so the editor stays usable.",
		objSchema(map[string]any{"projectId": strProp("")}, "projectId"),
		destructiveAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				ProjectID *string `json:"projectId"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"projectId"}, &in); err != nil {
				return errResult(err)
			}
			if in.ProjectID == nil {
				return errMsgResult("projectId is required")
			}
			deleted, err := a.DeleteProject(ctx, *in.ProjectID, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(map[string]any{"deleted": deleted})
		},
	)

	// 57. create_page
	registerTool(srv, "create_page",
		"Add a page to the open project and switch to it.",
		objSchema(map[string]any{"name": strProp("")}),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Name string `json:"name"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"name"}, &in); err != nil {
				return errResult(err)
			}
			p, err := a.CreatePage(ctx, in.Name, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, map[string]any{"id": p.ID, "name": p.Name})
		},
	)

	// 58. switch_page
	registerTool(srv, "switch_page",
		"Make a page current (the user's UI follows). New artboards and default reads use the current page.",
		objSchema(map[string]any{"pageId": strProp("")}, "pageId"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				PageID *string `json:"pageId"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"pageId"}, &in); err != nil {
				return errResult(err)
			}
			if in.PageID == nil {
				return errMsgResult("pageId is required")
			}
			p, err := a.SwitchPage(ctx, *in.PageID, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(map[string]any{"id": p.ID, "name": p.Name})
		},
	)

	// 59. update_page
	registerTool(srv, "update_page",
		"Rename a page and/or move it to a new position in the page list.",
		objSchema(map[string]any{
			"pageId": strProp(""),
			"name":   strProp(""),
			"index":  intProp(nil, nil, ""),
		}, "pageId"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				PageID *string `json:"pageId"`
				Name   *string `json:"name"`
				Index  *int    `json:"index"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"pageId", "name", "index"}, &in); err != nil {
				return errResult(err)
			}
			if in.PageID == nil {
				return errMsgResult("pageId is required")
			}
			p, err := a.UpdatePage(ctx, *in.PageID, in.Name, in.Index, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, map[string]any{"id": p.ID, "name": p.Name})
		},
	)

	// 60. delete_page
	registerTool(srv, "delete_page",
		"Delete a page and everything on it (undoable). A project keeps at least one page.",
		objSchema(map[string]any{"pageId": strProp("")}, "pageId"),
		destructiveAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				PageID *string `json:"pageId"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"pageId"}, &in); err != nil {
				return errResult(err)
			}
			if in.PageID == nil {
				return errMsgResult("pageId is required")
			}
			deleted, err := a.DeletePage(ctx, *in.PageID, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, map[string]any{"deleted": deleted})
		},
	)

	// 61. list_fonts
	registerTool(srv, "list_fonts",
		"Font library: built-in Geist / Geist Mono, uploaded font files and Google Fonts. Use cssFamily as the fontFamily style.",
		emptySchema(),
		readAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			if err := decodeStrictArgs(req.Params.Arguments, nil, nil); err != nil {
				return errResult(err)
			}
			return textResult(a.ListFonts())
		},
	)

	// 62. add_font
	fontStyles := []string{"normal", "italic"}
	registerTool(srv, "add_font",
		`Add a font to the library (shared by all projects). Either a Google Fonts family (family, optional axes like "wght@400;700" or "wght@100..900"), a local font file (filePath to .woff2/.woff/.ttf/.otf), or file contents (fileName + dataBase64). Family, weight (or variable weight range) and style are read from the font file itself (falling back to the file name) unless given.`,
		objSchema(map[string]any{
			"family":     strProp(""),
			"axes":       strProp(""),
			"filePath":   strProp(""),
			"fileName":   strProp(""),
			"dataBase64": strProp(""),
			"weight":     intProp(intPtr(1), intPtr(1000), ""),
			"style":      enumProp(fontStyles, ""),
		}),
		openWorldWriteAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Family     string `json:"family"`
				Axes       string `json:"axes"`
				FilePath   string `json:"filePath"`
				FileName   string `json:"fileName"`
				DataBase64 string `json:"dataBase64"`
				Weight     *int   `json:"weight"`
				Style      string `json:"style"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"family", "axes", "filePath", "fileName", "dataBase64", "weight", "style"}, &in); err != nil {
				return errResult(err)
			}
			if in.Weight != nil && (*in.Weight < 1 || *in.Weight > 1000) {
				return errMsgResult("weight must be between 1 and 1000")
			}
			if err := checkEnum("style", in.Style, fontStyles...); err != nil {
				return errResult(err)
			}
			var input app.AddFontInput
			switch {
			case in.FilePath != "":
				input = app.AddFontInput{
					FilePath: in.FilePath,
					Family:   in.Family,
					Weight:   in.Weight,
					Style:    in.Style,
				}
			case in.DataBase64 != "":
				fn := in.FileName
				if fn == "" {
					fn = "font"
				}
				input = app.AddFontInput{
					FileName:   fn,
					DataBase64: in.DataBase64,
					Family:     in.Family,
					Weight:     in.Weight,
					Style:      in.Style,
				}
			case in.Family != "":
				input = app.AddFontInput{
					Source: "google",
					Family: in.Family,
					Axes:   in.Axes,
				}
			default:
				return errMsgResult("Provide family (Google Fonts), filePath, or fileName + dataBase64")
			}
			res, err := a.AddFont(ctx, input)
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(res)
		},
	)

	// 63. remove_font
	registerTool(srv, "remove_font",
		"Remove a font from the library (layers using it fall back to their fallback fonts).",
		objSchema(map[string]any{"fontId": strProp("")}, "fontId"),
		destructiveAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				FontID *string `json:"fontId"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"fontId"}, &in); err != nil {
				return errResult(err)
			}
			if in.FontID == nil {
				return errMsgResult("fontId is required")
			}
			removedFamily, err := a.RemoveFont(*in.FontID)
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(map[string]any{"removed": removedFamily})
		},
	)

	// 64. list_assets
	assetKinds := []string{"asset", "reference"}
	registerTool(srv, "list_assets",
		`List uploaded assets (id, name, format, bytes, uploadedAt, kind, url). The url is what you put in <img src="…"> and href="…". Pass kind: "asset" for designed images (safe to <img> in the canvas) or "reference" for documentation the agent should treat as background.`,
		objSchema(map[string]any{
			"kind": enumProp(assetKinds, "Filter by kind (default: both)"),
		}),
		readAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Kind string `json:"kind"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"kind"}, &in); err != nil {
				return errResult(err)
			}
			if err := checkEnum("kind", in.Kind, assetKinds...); err != nil {
				return errResult(err)
			}
			list := a.Assets.List(in.Kind)
			out := make([]map[string]any, len(list))
			for i, ast := range list {
				out[i] = assetWithURL(a, ast)
			}
			return textResult(out)
		},
	)

	// 65. upload_asset
	registerTool(srv, "upload_asset",
		`Upload an image or other file to the project asset library. Pass url (an http:// or https:// URL fetched directly by the server) or filePath (a path the server can read, like add_font). IMPORTANT: Do NOT base64-encode generated or local images into dataBase64 (it wastes LLM tokens and payloads > 4 KB are rejected). If filePath cannot see host paths (e.g. server runs in Docker/Podman), upload directly over HTTP with zero tokens: curl -sS -F "file=@/path/to/image.jpg" "<canvas>/api/assets" (returns { id, name, file, format, url, kind } — put `+"`url`"+` in <img src="…"> or href="…">). Stored under DATA_DIR/assets/files/ and bundled into project .zip exports. Pass kind: "reference" for documentation uploads (PDFs, screenshots) so list_assets({ kind: "asset" }) can skip them.`,
		objSchema(map[string]any{
			"url":        strProp("Remote http:// or https:// URL to fetch directly into the project asset library"),
			"filePath":   strProp("Local path the server can read; gets uploaded to the project asset library"),
			"fileName":   strProp(`File name including extension, e.g. "hero.png"; required with dataBase64`),
			"dataBase64": strProp(`Tiny inline payloads only (<= 4 KB decoded). Larger base64 payloads are rejected to prevent wasting LLM tokens — use curl -F "file=@..." <canvas>/api/assets, url, or filePath instead.`),
			"mime":       strProp("MIME type override for non-image files"),
			"kind":       enumProp(assetKinds, `"asset" (default) = designed image safe to embed; "reference" = background docs`),
		}),
		openWorldWriteAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				URL        string `json:"url"`
				FilePath   string `json:"filePath"`
				FileName   string `json:"fileName"`
				DataBase64 string `json:"dataBase64"`
				Mime       string `json:"mime"`
				Kind       string `json:"kind"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"url", "filePath", "fileName", "dataBase64", "mime", "kind"}, &in); err != nil {
				return errResult(err)
			}
			if err := checkEnum("kind", in.Kind, assetKinds...); err != nil {
				return errResult(err)
			}
			if in.DataBase64 != "" {
				decodedBytes := measureBase64Bytes(in.DataBase64)
				if decodedBytes > assets.MaxMCPBase64Bytes {
					return errMsgResult(fmt.Sprintf(
						`Refusing dataBase64 (%d bytes > %d byte MCP cap) to prevent burning LLM tokens. Upload local or generated files directly over HTTP with zero tokens: curl -sS -F "file=@/path/to/file" "%s/api/assets" (or pass a public http/https url, or a server-readable filePath).`,
						decodedBytes, assets.MaxMCPBase64Bytes, a.Config().PublicURL,
					))
				}
			}
			ast, err := a.AddAsset(ctx, app.AddAssetInput{
				URL:        in.URL,
				FilePath:   in.FilePath,
				FileName:   in.FileName,
				DataBase64: in.DataBase64,
				Mime:       in.Mime,
				Kind:       in.Kind,
			})
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(assetWithURL(a, ast))
		},
	)

	// 66. remove_asset
	registerTool(srv, "remove_asset",
		"Remove an uploaded asset from the library (layers using it fall back to a broken image).",
		objSchema(map[string]any{"assetId": strProp("")}, "assetId"),
		destructiveAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				AssetID *string `json:"assetId"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"assetId"}, &in); err != nil {
				return errResult(err)
			}
			if in.AssetID == nil {
				return errMsgResult("assetId is required")
			}
			ast, err := a.RemoveAsset(*in.AssetID)
			if err != nil {
				return errResult(err)
			}
			return writeNullHistory(ast)
		},
	)

	// 67. undo & 68. redo
	includeUserDesc := "Also undo/redo a step the user made in the UI. Default false: such a step is refused, so the user's work is never discarded by accident"
	includeOtherDesc := "Also undo/redo a step another agent made. Default false: such a step is refused, so two agents working at once can't undo each other"
	historyStepSchema := objSchema(map[string]any{
		"includeUserEdits":        boolProp(includeUserDesc),
		"includeOtherAgentsEdits": boolProp(includeOtherDesc),
	})

	registerTool(srv, "undo",
		"Undo your own most recent edit (one tool call is one step), even when the user or another agent edited after it: only your step's changes are taken back, and anything someone else changed since is kept and listed under kept. Never touches anyone else's work unless includeUserEdits / includeOtherAgentsEdits is set and their step is the latest.",
		historyStepSchema,
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				IncludeUserEdits        bool `json:"includeUserEdits"`
				IncludeOtherAgentsEdits bool `json:"includeOtherAgentsEdits"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"includeUserEdits", "includeOtherAgentsEdits"}, &in); err != nil {
				return errResult(err)
			}
			res, err := a.AgentHistoryStep(ctx, "undo", in.IncludeUserEdits, in.IncludeOtherAgentsEdits)
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, res)
		},
	)

	registerTool(srv, "redo",
		"Redo your own most recently undone edit, keeping whatever others changed since (listed under kept).",
		historyStepSchema,
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				IncludeUserEdits        bool `json:"includeUserEdits"`
				IncludeOtherAgentsEdits bool `json:"includeOtherAgentsEdits"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"includeUserEdits", "includeOtherAgentsEdits"}, &in); err != nil {
				return errResult(err)
			}
			res, err := a.AgentHistoryStep(ctx, "redo", in.IncludeUserEdits, in.IncludeOtherAgentsEdits)
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, res)
		},
	)
}

func assetWithURL(a *app.App, ast any) map[string]any {
	out := map[string]any{}
	if b, err := json.Marshal(ast); err == nil {
		_ = json.Unmarshal(b, &out)
	}
	file, _ := out["file"].(string)
	out["url"] = fmt.Sprintf("%s/api/assets/%s", a.Config().PublicURL, file)
	return out
}

func measureBase64Bytes(raw string) int {
	compact := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' || r == '\r' || r == '\t' {
			return -1
		}
		return r
	}, raw)
	if idx := strings.Index(compact, "base64,"); idx != -1 && strings.HasPrefix(compact, "data:") {
		compact = compact[idx+7:]
	}
	approxMaxChars := (assets.MaxMCPBase64Bytes*4+2)/3 + 16
	if len(compact) > approxMaxChars {
		return (len(compact) * 3) / 4
	}
	if b, err := base64.StdEncoding.DecodeString(compact); err == nil {
		return len(b)
	}
	if b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(compact, "=")); err == nil {
		return len(b)
	}
	return (len(compact) * 3) / 4
}
