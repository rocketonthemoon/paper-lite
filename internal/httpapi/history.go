package httpapi

import (
	"fmt"
	"net/http"
	"strconv"

	"github.com/rocketonthemoon/weft/internal/app"
	"github.com/rocketonthemoon/weft/internal/checkpoint"
	"github.com/rocketonthemoon/weft/internal/comments"
	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

func registerHistoryRoutes(mux *http.ServeMux, a *app.App) {
	mux.HandleFunc("GET /api/history", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		return a.HistoryPayload(), nil
	}))

	mux.HandleFunc("GET /api/history/search", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		q := r.URL.Query()
		opts := history.SearchHistoryOpts{
			NodeID: q.Get("nodeId"),
			After:  q.Get("after"),
			Before: q.Get("before"),
			Source: q.Get("source"),
		}
		if rawLim := q.Get("limit"); rawLim != "" {
			if n, err := strconv.Atoi(rawLim); err == nil {
				opts.Limit = n
			}
		}
		return a.SearchHistory(opts)
	}))

	mux.HandleFunc("POST /api/history/jump", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Index *int   `json:"index"`
			ID    string `json:"id"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		idx := -1
		if body.Index != nil {
			idx = *body.Index
		} else if body.ID != "" {
			idx = a.FindHistoryIndex(body.ID)
			if idx == -1 {
				return nil, model.NewHttpError(http.StatusNotFound, fmt.Sprintf(`History entry %q not found`, body.ID))
			}
		}
		return a.JumpHistory(r.Context(), who(r), idx)
	}))

	mux.HandleFunc("POST /api/history/undo-agent-run", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return a.UndoLastAgentRun(r.Context(), who(r)), nil
	}))

	mux.HandleFunc("GET /api/checkpoints", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		list := a.PublicCheckpoints(history.CheckpointFilter{})
		if list == nil {
			list = []types.Checkpoint{}
		}
		return list, nil
	}))

	mux.HandleFunc("POST /api/checkpoints", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Name string `json:"name"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		name := body.Name
		if name == "" {
			name = "Checkpoint"
		}
		cp := a.SaveCheckpoint(name, false, "manual")
		return map[string]any{
			"id":         cp.ID,
			"name":       cp.Name,
			"auto":       cp.Auto,
			"kind":       cp.Kind,
			"at":         cp.At,
			"historyId":  cp.HistoryID,
			"layerCount": cp.LayerCount,
		}, nil
	}))

	mux.HandleFunc("POST /api/checkpoints/{id}/restore", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return a.RestoreCheckpoint(r.Context(), r.PathValue("id"), who(r))
	}))

	// Git remote for the open project's checkpoints (the token is write-only: never returned).
	mux.HandleFunc("GET /api/git", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		return a.GitStatus()
	}))

	mux.HandleFunc("PUT /api/git/remote", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body checkpoint.SetRemoteParams
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.GitConnect(body)
	}))

	mux.HandleFunc("DELETE /api/git/remote", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		return a.GitDisconnect()
	}))

	mux.HandleFunc("POST /api/git/push", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return a.GitPush(r.Context())
	}))

	mux.HandleFunc("POST /api/git/pull", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return a.GitPull(r.Context())
	}))

	mux.HandleFunc("GET /api/comments", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		q := r.URL.Query()
		var statuses []string
		if st := q.Get("status"); st != "" {
			statuses = []string{st}
		}
		list := a.ListComments(comments.ListOptions{
			Status: statuses,
			NodeID: q.Get("nodeId"),
		})
		if list == nil {
			list = []types.Comment{}
		}
		return list, nil
	}))

	mux.HandleFunc("POST /api/comments", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			NodeID       string `json:"nodeId"`
			Text         any    `json:"text"`
			AgentsCanSee *bool  `json:"agentsCanSee"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.AddComment(comments.AddCommentOptions{
			NodeID:       body.NodeID,
			Text:         anyToString(body.Text),
			AgentsCanSee: body.AgentsCanSee,
		})
	}))

	mux.HandleFunc("POST /api/comments/{id}/reply", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Text         string `json:"text"`
			AgentsCanSee *bool  `json:"agentsCanSee"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.ReplyComment(r.PathValue("id"), comments.ReplyOptions{
			Text:         body.Text,
			Author:       "you",
			AgentsCanSee: body.AgentsCanSee,
		})
	}))

	mux.HandleFunc("PATCH /api/comments/{id}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body comments.UpdateOptions
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.UpdateComment(r.PathValue("id"), body)
	}))

	mux.HandleFunc("DELETE /api/comments/{id}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		id := r.PathValue("id")
		if err := a.DeleteComment(id); err != nil {
			return nil, err
		}
		return map[string]string{"deleted": id}, nil
	}))

	mux.HandleFunc("GET /api/activity", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		sessions := a.AllActivitySessions()
		if sessions == nil {
			sessions = []types.ActivitySession{}
		}
		return map[string]any{"sessions": sessions}, nil
	}))

	mux.HandleFunc("POST /api/activity/{id}/revert", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Mode  string `json:"mode"`
			Force bool   `json:"force"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.RevertActivitySession(r.Context(), r.PathValue("id"), body.Mode, body.Force, who(r))
	}))
}
