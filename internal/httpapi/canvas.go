package httpapi

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/rocketonthemoon/weft/internal/app"
	"github.com/rocketonthemoon/weft/internal/designsystem"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

func registerCanvasRoutes(mux *http.ServeMux, a *app.App) {
	mux.HandleFunc("POST /api/measure/{id}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Version int            `json:"version"`
			Result  map[string]any `json:"result"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		ok := a.AnswerTabMeasure(r.PathValue("id"), body.Version, body.Result)
		return map[string]bool{"ok": ok}, nil
	}))

	mux.HandleFunc("GET /api/root-css", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		return a.GetRootCss(designsystem.GetRootCssOptions{})
	}))

	mux.HandleFunc("PATCH /api/root-css", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Vars        map[string]any       `json:"vars"`
			Classes     map[string]any       `json:"classes"`
			CSS         *string              `json:"css"`
			Rules       []model.RawRuleInput `json:"rules"`
			Replace     bool                 `json:"replace"`
			PruneUnused bool                 `json:"pruneUnused"`
			Verbose     bool                 `json:"verbose"`
		}
		rawBytes, err := decodeOptionalJSONWithRaw(r, &body)
		if err != nil {
			return nil, err
		}
		if ruleOrders := types.ExtractArrayObjectKeys(rawBytes, "rules", "styles"); len(ruleOrders) > 0 {
			for i := range body.Rules {
				if i < len(ruleOrders) {
					body.Rules[i].StyleOrder = ruleOrders[i]
				}
			}
		}
		return a.UpdateRootCss(r.Context(), designsystem.UpdateRootCssOptions{
			Vars:        body.Vars,
			VarOrder:    types.ExtractNestedObjectKeys(rawBytes, "vars"),
			Classes:     body.Classes,
			ClassOrders: types.ExtractNestedObjectKeysMap(rawBytes, "classes"),
			CSS:         body.CSS,
			Rules:       body.Rules,
			Replace:     body.Replace,
			PruneUnused: body.PruneUnused,
			Verbose:     body.Verbose,
		}, who(r))
	}))

	mux.HandleFunc("POST /api/root-css/import", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			SourceProjectID string   `json:"sourceProjectId"`
			Mode            string   `json:"mode"`
			VarsOnly        bool     `json:"varsOnly"`
			Classes         []string `json:"classes"`
			Verbose         bool     `json:"verbose"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.ImportRootCss(r.Context(), designsystem.ImportRootCssOptions{
			SourceProjectID: body.SourceProjectID,
			Mode:            body.Mode,
			VarsOnly:        body.VarsOnly,
			Classes:         body.Classes,
			Verbose:         body.Verbose,
		}, who(r))
	}))

	mux.HandleFunc("GET /api/icons", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		list := a.ListIcons()
		if list == nil {
			list = []designsystem.IconSummary{}
		}
		return list, nil
	}))

	mux.HandleFunc("POST /api/icons", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Icons   []designsystem.IconInput `json:"icons"`
			Name    string                   `json:"name"`
			SVG     string                   `json:"svg"`
			Replace bool                     `json:"replace"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.RegisterIcons(r.Context(), designsystem.RegisterIconsOptions{
			Icons:   body.Icons,
			Name:    body.Name,
			SVG:     body.SVG,
			Replace: body.Replace,
		}, who(r))
	}))

	mux.HandleFunc("DELETE /api/icons/{name}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return a.DeleteIcon(r.Context(), r.PathValue("name"), who(r))
	}))

	mux.HandleFunc("GET /api/tokens", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		return a.ExportDesignTokens(), nil
	}))

	mux.HandleFunc("POST /api/tokens", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Tokens  any    `json:"tokens"`
			Mode    string `json:"mode"`
			Verbose bool   `json:"verbose"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.ApplyDesignTokens(r.Context(), designsystem.ApplyDesignTokensOptions{
			Tokens:  body.Tokens,
			Mode:    body.Mode,
			Verbose: body.Verbose,
		}, who(r))
	}))

	mux.HandleFunc("POST /api/nodes", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			ParentID string         `json:"parentId"`
			Tag      string         `json:"tag"`
			Name     any            `json:"name"`
			Text     *string        `json:"text"`
			Styles   map[string]any `json:"styles"`
			Attrs    map[string]any `json:"attrs"`
			Classes  *[]string      `json:"classes"`
			Index    *int           `json:"index"`
		}
		rawBytes, err := decodeOptionalJSONWithRaw(r, &body)
		if err != nil {
			return nil, err
		}
		in := app.CreateNodeInput{
			ParentID:   body.ParentID,
			Tag:        body.Tag,
			Name:       anyToString(body.Name),
			Styles:     body.Styles,
			StyleOrder: types.ExtractNestedObjectKeys(rawBytes, "styles"),
			Attrs:      body.Attrs,
			AttrOrder:  types.ExtractNestedObjectKeys(rawBytes, "attrs"),
			Index:      body.Index,
		}
		if body.Text != nil {
			in.HasText = true
			in.Text = *body.Text
		}
		if body.Classes != nil {
			in.HasClass = true
			in.Classes = *body.Classes
		}
		return a.CreateNode(r.Context(), in, who(r), nil)
	}))

	mux.HandleFunc("POST /api/nodes/batch", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Ops json.RawMessage `json:"ops"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		var ops []app.NodeBatchOp
		if len(body.Ops) > 0 {
			_ = json.Unmarshal(body.Ops, &ops)
			if opOrders := types.ExtractArrayObjectKeys(body.Ops, "", "patch", "styles"); len(opOrders) > 0 {
				for i := range ops {
					if i < len(opOrders) {
						ops[i].StyleOrder = opOrders[i]
					}
				}
			}
			if attrOrders := types.ExtractArrayObjectKeys(body.Ops, "", "patch", "attrs"); len(attrOrders) > 0 {
				for i := range ops {
					if i < len(attrOrders) {
						ops[i].AttrOrder = attrOrders[i]
					}
				}
			}
		}
		results, err := a.NodesBatch(r.Context(), ops, who(r))
		if err != nil {
			return nil, err
		}
		return map[string]any{"results": results}, nil
	}))

	mux.HandleFunc("PATCH /api/nodes/{id}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		patch, rawBytes, err := decodeOptionalJSONMapWithRaw(r)
		if err != nil {
			return nil, err
		}
		styleOrder := types.ExtractNestedObjectKeys(rawBytes, "styles")
		attrOrder := types.ExtractNestedObjectKeys(rawBytes, "attrs")
		var opts *app.UpdateNodeOpts
		if len(styleOrder) > 0 || len(attrOrder) > 0 {
			opts = &app.UpdateNodeOpts{StyleOrder: styleOrder, AttrOrder: attrOrder}
		}
		return a.UpdateNode(r.Context(), r.PathValue("id"), patch, who(r), opts)
	}))

	mux.HandleFunc("DELETE /api/nodes/{id}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		removed, err := a.DeleteNode(r.Context(), r.PathValue("id"), who(r))
		if err != nil {
			return nil, err
		}
		if removed == nil {
			removed = []string{}
		}
		return map[string]any{"deleted": removed}, nil
	}))

	mux.HandleFunc("POST /api/nodes/{id}/duplicate", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return a.DuplicateNode(r.Context(), r.PathValue("id"), who(r))
	}))

	mux.HandleFunc("POST /api/undo", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]bool{"ok": a.StepHistory(r.Context(), who(r), "undo")}, nil
	}))

	mux.HandleFunc("POST /api/redo", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]bool{"ok": a.StepHistory(r.Context(), who(r), "redo")}, nil
	}))

	mux.HandleFunc("POST /api/selection", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			IDs []any `json:"ids"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(body.IDs))
		for _, item := range body.IDs {
			if s, ok := item.(string); ok {
				ids = append(ids, s)
			}
		}
		a.SetUISelectionFiltered(ids)
		return map[string]bool{"ok": true}, nil
	}))

	mux.HandleFunc("GET /preview/{id}/frame", func(w http.ResponseWriter, r *http.Request) {
		fill := r.URL.Query().Get("fill") == "1"
		html, err := a.PreviewFrameHTML(r.PathValue("id"), fill)
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(html))
	})

	mux.HandleFunc("GET /preview/{id}", func(w http.ResponseWriter, r *http.Request) {
		html, err := a.PreviewShellHTML(r.PathValue("id"))
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(html))
	})

	mux.HandleFunc("GET /render/{id}", func(w http.ResponseWriter, r *http.Request) {
		var widthPtr *int
		if rawW := strings.TrimSpace(r.URL.Query().Get("width")); rawW != "" {
			if f, err := strconv.ParseFloat(rawW, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 {
				wi := int(f)
				widthPtr = &wi
			}
		}
		html, err := a.RenderPageHTML(r.PathValue("id"), widthPtr)
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(html))
	})

	mux.HandleFunc("GET /api/export", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		format := firstNonEmpty(q.Get("format"), "html")
		nodeID := q.Get("nodeId")
		code, err := a.ExportCode(format, nodeID)
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(code))
	})

	mux.HandleFunc("GET /api/export/zip", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		projectID := q.Get("projectId")
		format := firstNonEmpty(q.Get("format"), "html")
		zipRes, err := a.ExportProjectZIP(r.Context(), projectID, format)
		if err != nil {
			writeError(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="`+zipRes.FileName+`"`)
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(zipRes.Buffer)
	})
}
