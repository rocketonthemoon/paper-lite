package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/rocketonthemoon/weft/internal/app"
	"github.com/rocketonthemoon/weft/internal/assets"
	"github.com/rocketonthemoon/weft/internal/fonts"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/projects"
	"github.com/rocketonthemoon/weft/internal/types"
)

type assetResponse struct {
	types.Asset
	URL string `json:"url"`
}

func registerProjectRoutes(mux *http.ServeMux, a *app.App) {
	publicURL := strings.TrimRight(a.Config().PublicURL, "/")

	mux.HandleFunc("GET /api/state", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		return a.PublishedState(), nil
	}))

	mux.HandleFunc("POST /api/state", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		raw, rawBytes, err := decodeOptionalJSONMapWithRaw(r)
		if err != nil {
			return nil, err
		}
		return a.ReplaceState(r.Context(), raw, who(r), rawBytes)
	}))

	mux.HandleFunc("POST /api/pages", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Name any `json:"name"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.CreatePage(r.Context(), anyToString(body.Name), who(r))
	}))

	mux.HandleFunc("POST /api/pages/{id}/open", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return a.SwitchPage(r.Context(), r.PathValue("id"), who(r))
	}))

	mux.HandleFunc("PATCH /api/pages/{id}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Name  *any `json:"name"`
			Index *int `json:"index"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		var namePtr *string
		if body.Name != nil {
			s := anyToString(*body.Name)
			namePtr = &s
		}
		return a.UpdatePage(r.Context(), r.PathValue("id"), namePtr, body.Index, who(r))
	}))

	mux.HandleFunc("DELETE /api/pages/{id}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		deleted, err := a.DeletePage(r.Context(), r.PathValue("id"), who(r))
		if err != nil {
			return nil, err
		}
		return map[string]string{"deleted": deleted}, nil
	}))

	mux.HandleFunc("GET /api/projects", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		list := a.Projects.ProjectList()
		if list == nil {
			list = []projects.ProjectListItem{}
		}
		return list, nil
	}))

	mux.HandleFunc("GET /api/projects/{id}/preview", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		return a.ProjectPreview(r.PathValue("id"))
	}))

	mux.HandleFunc("POST /api/projects", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Name any `json:"name"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.CreateProject(r.Context(), anyToString(body.Name), projects.CreateProjectOpts{
			Source: who(r),
		})
	}))

	mux.HandleFunc("POST /api/projects/{id}/open", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		doc, err := a.OpenProject(r.Context(), r.PathValue("id"), who(r))
		if err != nil {
			return nil, err
		}
		return map[string]string{"id": doc.ID}, nil
	}))

	mux.HandleFunc("PATCH /api/projects/{id}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Name any `json:"name"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.RenameProject(r.Context(), r.PathValue("id"), anyToString(body.Name), who(r))
	}))

	mux.HandleFunc("POST /api/projects/{id}/duplicate", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Name any `json:"name"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.DuplicateProject(r.Context(), r.PathValue("id"), anyToString(body.Name))
	}))

	mux.HandleFunc("DELETE /api/projects/{id}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		deleted, err := a.DeleteProject(r.Context(), r.PathValue("id"), who(r))
		if err != nil {
			return nil, err
		}
		return map[string]string{"deleted": deleted}, nil
	}))

	mux.HandleFunc("GET /api/fonts", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		list := a.Fonts.List()
		if list == nil {
			list = []types.Font{}
		}
		return list, nil
	}))

	mux.HandleFunc("POST /api/fonts", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var input app.AddFontInput
		if err := decodeOptionalJSON(r, &input); err != nil {
			return nil, err
		}
		input.Source = "upload"
		input.FilePath = ""
		return a.AddFont(r.Context(), input)
	}))

	mux.HandleFunc("POST /api/fonts/google", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		var body struct {
			Family string `json:"family"`
			Axes   string `json:"axes"`
		}
		if err := decodeOptionalJSON(r, &body); err != nil {
			return nil, err
		}
		return a.AddFont(r.Context(), app.AddFontInput{
			Source: "google",
			Family: body.Family,
			Axes:   body.Axes,
		})
	}))

	mux.HandleFunc("DELETE /api/fonts/{id}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		removed, err := a.RemoveFont(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		return map[string]string{"removed": removed}, nil
	}))

	mux.HandleFunc("GET /fonts.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(a.Fonts.CSS(fonts.CSSOptions{})))
	})

	mux.HandleFunc("GET /fonts/files/{file}", func(w http.ResponseWriter, r *http.Request) {
		f := a.Fonts.FileFor(r.PathValue("file"))
		if f == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mime := "font/" + f.Format
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", mime)
		http.ServeFile(w, r, f.Path)
	})

	mux.HandleFunc("GET /api/assets", wrapJSON(func(_ http.ResponseWriter, _ *http.Request) (any, error) {
		list := a.Assets.List("")
		out := make([]assetResponse, len(list))
		for i, item := range list {
			out[i] = assetResponse{
				Asset: item,
				URL:   publicURL + "/api/assets/" + item.File,
			}
		}
		return out, nil
	}))

	mux.HandleFunc("POST /api/assets", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		ct := r.Header.Get("Content-Type")
		ctLower := strings.ToLower(ct)
		if strings.HasPrefix(strings.TrimSpace(ctLower), "application/json") {
			raw, err := readLimitedBody(r, maxJSONBodyBytes, "Request entity too large")
			if err != nil {
				return nil, err
			}
			var in app.AddAssetInput
			if len(strings.TrimSpace(string(raw))) > 0 {
				if err := json.Unmarshal(raw, &in); err != nil {
					return nil, model.NewHttpError(http.StatusBadRequest, "Invalid JSON body")
				}
			}
			entry, err := a.AddAsset(r.Context(), in)
			if err != nil {
				return nil, err
			}
			return assetResponse{
				Asset: entry,
				URL:   publicURL + "/api/assets/" + entry.File,
			}, nil
		}

		raw, err := readLimitedBody(r, assets.MaxAssetBytes, "Asset file is larger than 25 MB")
		if err != nil {
			return nil, err
		}
		if len(raw) == 0 {
			return nil, model.NewHttpError(http.StatusBadRequest, "Asset file is empty")
		}

		q := r.URL.Query()
		qFileName := firstNonEmpty(q.Get("fileName"), q.Get("filename"))
		qKindRaw := firstNonEmpty(q.Get("kind"), r.Header.Get("X-Asset-Kind"))
		var qKind string
		if qKindRaw == "reference" || qKindRaw == "asset" {
			qKind = qKindRaw
		}

		if strings.HasPrefix(strings.TrimSpace(ctLower), "multipart/form-data") {
			part, err := assets.ParseMultipartAsset(raw, ct)
			if err != nil {
				return nil, err
			}
			finalName, resolvedMime := assets.InferUploadMeta(part.Data, firstNonEmpty(qFileName, part.FileName), part.Mime)
			entry, err := a.AddAssetUpload(assets.AddUploadOptions{
				FileName: finalName,
				Data:     part.Data,
				Mime:     resolvedMime,
				Kind:     firstNonEmpty(part.Kind, qKind),
			})
			if err != nil {
				return nil, err
			}
			return assetResponse{
				Asset: entry,
				URL:   publicURL + "/api/assets/" + entry.File,
			}, nil
		}

		headerName := firstNonEmpty(r.Header.Get("X-File-Name"), r.Header.Get("X-Filename"))
		finalName, resolvedMime := assets.InferUploadMeta(raw, firstNonEmpty(qFileName, headerName), ct)
		entry, err := a.AddAssetUpload(assets.AddUploadOptions{
			FileName: finalName,
			Data:     raw,
			Mime:     resolvedMime,
			Kind:     qKind,
		})
		if err != nil {
			return nil, err
		}
		return assetResponse{
			Asset: entry,
			URL:   publicURL + "/api/assets/" + entry.File,
		}, nil
	}))

	mux.HandleFunc("DELETE /api/assets/{id}", wrapJSON(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		removed, err := a.RemoveAsset(r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		return map[string]string{"deleted": removed.ID}, nil
	}))

	mux.HandleFunc("GET /api/assets/{file}", func(w http.ResponseWriter, r *http.Request) {
		f := a.Assets.Find(r.PathValue("file"))
		if f == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", assets.AssetMime(*f))
		http.ServeFile(w, r, a.Assets.PathFor(f.File))
	})
}
