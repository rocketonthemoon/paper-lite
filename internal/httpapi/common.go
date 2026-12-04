// Package httpapi implements weft's HTTP, SSE, and Streamable HTTP MCP routes
// using only net/http and *app.App (zero global mutable state, Wails-ready).
package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/rootcss"
)

const maxJSONBodyBytes = 25 << 20 // 25 MB, matching express.json({ limit: "25mb" })

func who(r *http.Request) string {
	if cid := strings.TrimSpace(r.Header.Get("X-Client-Id")); cid != "" {
		return cid
	}
	return "api"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		log.Printf("[weft] json marshal error: %v", err)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"Internal server error"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func writeError(w http.ResponseWriter, err error) {
	if err == nil {
		return
	}
	var he *model.HttpError
	if errors.As(err, &he) {
		status := he.Status
		if status == 0 {
			status = http.StatusInternalServerError
			log.Printf("[weft] %v", err)
		}
		payload := map[string]any{"error": he.Message}
		for k, v := range he.Details {
			payload[k] = v
		}
		writeJSON(w, status, payload)
		return
	}
	var ve *rootcss.ValidationError
	if errors.As(err, &ve) {
		status := ve.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]any{"error": ve.Message})
		return
	}
	type statusError interface {
		error
		HTTPStatus() int
	}
	var se statusError
	if errors.As(err, &se) {
		status := se.HTTPStatus()
		if status == 0 {
			status = http.StatusInternalServerError
			log.Printf("[weft] %v", err)
		}
		writeJSON(w, status, map[string]any{"error": se.Error()})
		return
	}
	log.Printf("[weft] %v", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
}

func wrapJSON(fn func(w http.ResponseWriter, r *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, err := fn(w, r)
		if err != nil {
			writeError(w, err)
			return
		}
		if out != nil {
			writeJSON(w, http.StatusOK, out)
		}
	}
}

func readLimitedBody(r *http.Request, limit int64, tooLargeMsg string) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	if r.ContentLength > limit {
		return nil, model.NewHttpError(http.StatusRequestEntityTooLarge, tooLargeMsg)
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, model.NewHttpError(http.StatusBadRequest, err.Error())
	}
	if int64(len(raw)) > limit {
		return nil, model.NewHttpError(http.StatusRequestEntityTooLarge, tooLargeMsg)
	}
	return raw, nil
}

func decodeOptionalJSONWithRaw(r *http.Request, dst any) ([]byte, error) {
	raw, err := readLimitedBody(r, maxJSONBodyBytes, "Request entity too large")
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return nil, model.NewHttpError(http.StatusBadRequest, fmt.Sprintf("Invalid JSON: %v", err))
	}
	return trimmed, nil
}

func decodeOptionalJSON(r *http.Request, dst any) error {
	_, err := decodeOptionalJSONWithRaw(r, dst)
	return err
}

func decodeOptionalJSONMap(r *http.Request) (map[string]any, error) {
	m := map[string]any{}
	if err := decodeOptionalJSON(r, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func decodeOptionalJSONMapWithRaw(r *http.Request) (map[string]any, []byte, error) {
	m := map[string]any{}
	raw, err := decodeOptionalJSONWithRaw(r, &m)
	if err != nil {
		return nil, nil, err
	}
	return m, raw, nil
}

func anyToString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64, bool, int, int64:
		return fmt.Sprintf("%v", x)
	default:
		return ""
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
