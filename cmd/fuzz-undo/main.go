// Command fuzz-undo fuzzes agent undo, redo, selective revert, and session revert against
// interleaved edits by two MCP agents ("A", "B") and a browser "user", verifying document
// consistency invariants after every step.
//
//	go run ./cmd/fuzz-undo
//	SEEDS=1,2,3 N=500 go run ./cmd/fuzz-undo
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"
	"time"

	"github.com/rocketonthemoon/weft/internal/app"
	"github.com/rocketonthemoon/weft/internal/httpapi"
)

var expectedErrRe = regexp.MustCompile(`(?i)not found|can't|cannot|inside itself|Nothing|must be inside|isn't|not allowed`)

type layerView struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Tag             string   `json:"tag"`
	Text            string   `json:"text"`
	ParentID        *string  `json:"parentId"`
	Children        []string `json:"children"`
	ComponentID     string   `json:"componentId"`
	ComponentRootID string   `json:"componentRootId"`
}

type docView struct {
	Pages      []string               `json:"pages"`
	RootID     string                 `json:"rootId"`
	Nodes      map[string]layerView   `json:"nodes"`
	Components map[string]interface{} `json:"components"`
}

type rng struct {
	seed uint64
}

func (r *rng) next() float64 {
	r.seed = (r.seed*1103515245 + 12345) % 2147483648
	return float64(r.seed) / 2147483648.0
}

func (r *rng) intn(n int) int {
	return int(r.next() * float64(n))
}

func pick[T any](r *rng, items []T) T {
	return items[r.intn(len(items))]
}

func startTempServer() (string, func(), error) {
	dataDir, err := os.MkdirTemp("", "weft-fuzz-")
	if err != nil {
		return "", nil, err
	}
	a, err := app.New(app.Config{
		VerifySnapshots:   true,
		DataDir:           dataDir,
		PersistThrottleMs: -1,
		TabMeasureMs:      -1,
		PublicURL:         "http://127.0.0.1:0",
		StaticFS:          fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}},
	})
	if err != nil {
		_ = os.RemoveAll(dataDir)
		return "", nil, err
	}
	ctx := context.Background()
	if err := a.Start(ctx); err != nil {
		_ = os.RemoveAll(dataDir)
		return "", nil, err
	}
	srv := httptest.NewServer(httpapi.NewHandler(a))
	cleanup := func() {
		srv.Close()
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = a.Shutdown(shutCtx)
		_ = os.RemoveAll(dataDir)
	}
	return srv.URL, cleanup, nil
}

func checkInvariants(s docView, ctx string, log []string, verbose bool) bool {
	var errs []string
	pageSet := make(map[string]bool, len(s.Pages))
	for _, pid := range s.Pages {
		pageSet[pid] = true
		if _, ok := s.Nodes[pid]; !ok {
			errs = append(errs, fmt.Sprintf("page %s missing", pid))
		}
	}
	for id, n := range s.Nodes {
		if pageSet[id] {
			continue
		}
		if n.ParentID == nil {
			errs = append(errs, fmt.Sprintf("%s orphan (parent nil)", id))
			continue
		}
		p, ok := s.Nodes[*n.ParentID]
		if !ok {
			errs = append(errs, fmt.Sprintf("%s orphan (parent %s)", id, *n.ParentID))
		} else if !slices.Contains(p.Children, id) {
			errs = append(errs, fmt.Sprintf("%s not in parent %s.children", id, *n.ParentID))
		}
		seen := make(map[string]bool, len(n.Children))
		for _, c := range n.Children {
			if seen[c] {
				errs = append(errs, fmt.Sprintf("%s duplicate children", id))
			}
			seen[c] = true
			cn, cok := s.Nodes[c]
			if !cok {
				errs = append(errs, fmt.Sprintf("%s.children has missing %s", id, c))
			} else if cn.ParentID == nil || *cn.ParentID != id {
				pid := "<nil>"
				if cn.ParentID != nil {
					pid = *cn.ParentID
				}
				errs = append(errs, fmt.Sprintf("%s.children has %s whose parent is %s", id, c, pid))
			}
		}
		if n.ComponentID != "" {
			if _, ok := s.Components[n.ComponentID]; !ok {
				errs = append(errs, fmt.Sprintf("%s links to missing component %s", id, n.ComponentID))
			}
		}
		if n.ComponentRootID != "" {
			rn, rok := s.Nodes[n.ComponentRootID]
			if !rok || rn.ComponentID != n.ComponentID {
				errs = append(errs, fmt.Sprintf("%s links to missing instance root %s", id, n.ComponentRootID))
			}
		}
	}
	if !pageSet[s.RootID] {
		errs = append(errs, fmt.Sprintf("current page %s isn't a page", s.RootID))
	}
	if len(errs) > 0 {
		limit := min(len(errs), 5)
		fmt.Printf("  invariant broken after %s: %v\n", ctx, errs[:limit])
		if verbose && len(log) > 0 {
			start := max(0, len(log)-12)
			fmt.Println("  last calls:\n    " + strings.Join(log[start:], "\n    "))
		}
		return false
	}
	return true
}

func runSeed(baseURL string, seedIn uint64, ops int, verbose bool) (bool, error) {
	cli := &http.Client{Timeout: 15 * time.Second}
	r := &rng{seed: seedIn}
	var callLog []string

	callMCP := func(client, name string, args map[string]any) (map[string]any, string, error) {
		if args == nil {
			args = map[string]any{}
		}
		argJSON, _ := json.Marshal(args)
		callLog = append(callLog, fmt.Sprintf("%s %s %s", client, name, argJSON))
		payload, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": name, "arguments": args},
		})
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/mcp", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("x-weft-client", client)
		resp, err := cli.Do(req)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, "", err
		}
		if resp.StatusCode >= 500 {
			return nil, "", fmt.Errorf("server error %d on %s: %s", resp.StatusCode, name, string(raw))
		}
		jsonLine := string(raw)
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimRight(line, "\r")
			if strings.HasPrefix(line, "data: ") {
				jsonLine = line[6:]
				break
			}
		}
		var rpc struct {
			Result struct {
				IsError bool `json:"isError"`
				Content []struct {
					Text string `json:"text"`
				} `json:"content"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(jsonLine), &rpc); err != nil {
			return nil, "", fmt.Errorf("decode MCP %s response %q: %w", name, jsonLine, err)
		}
		txt := ""
		if len(rpc.Result.Content) > 0 {
			txt = rpc.Result.Content[0].Text
		}
		if rpc.Result.IsError {
			return map[string]any{"ERR": txt}, txt, nil
		}
		var out map[string]any
		if err := json.Unmarshal([]byte(txt), &out); err != nil {
			return map[string]any{"_text": txt}, "", nil
		}
		return out, "", nil
	}

	restCall := func(method, path string, body any) (int, any, error) {
		bodyJSON, _ := json.Marshal(body)
		callLog = append(callLog, fmt.Sprintf("user %s %s %s", method, path, bodyJSON))
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(bodyJSON)
		}
		req, _ := http.NewRequest(method, baseURL+path, rd)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := cli.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			return 0, nil, err
		}
		if resp.StatusCode >= 500 {
			return resp.StatusCode, nil, fmt.Errorf("server error %d on %s %s: %s", resp.StatusCode, method, path, string(raw))
		}
		var parsed any
		_ = json.Unmarshal(raw, &parsed)
		return resp.StatusCode, parsed, nil
	}

	fetchState := func() (docView, error) {
		resp, err := cli.Get(baseURL + "/api/state")
		if err != nil {
			return docView{}, err
		}
		defer resp.Body.Close()
		var s docView
		if err := json.NewDecoder(resp.Body).Decode(&s); err != nil {
			return docView{}, err
		}
		return s, nil
	}

	ab, errTxt, err := callMCP("A", "create_artboard", map[string]any{"name": "Fuzz", "width": 800, "height": 800})
	if err != nil || errTxt != "" {
		return false, fmt.Errorf("create initial artboard: err=%v msg=%s", err, errTxt)
	}
	abID, _ := ab["id"].(string)

	actors := []string{"A", "B", "user"}
	opChoices := []string{
		"create", "create", "style", "rename", "move", "delete", "dup", "undo", "undo", "redo", "text",
		"page", "page-delete", "page-switch", "css", "component", "instance", "comp-update", "replace",
	}

	ok := true
	for i := 0; i < ops && ok; i++ {
		s, err := fetchState()
		if err != nil {
			return false, err
		}
		pageSet := make(map[string]bool, len(s.Pages))
		for _, pid := range s.Pages {
			pageSet[pid] = true
		}
		var layers []layerView
		for id, n := range s.Nodes {
			if pageSet[id] || n.ParentID == nil || pageSet[*n.ParentID] {
				continue
			}
			if _, pok := s.Nodes[*n.ParentID]; pok {
				layers = append(layers, n)
			}
		}
		slices.SortFunc(layers, func(a, b layerView) int {
			return strings.Compare(a.Name+a.Tag+a.Text, b.Name+b.Tag+b.Text)
		})
		containers := []string{abID}
		for _, l := range layers {
			if l.Tag == "div" {
				containers = append(containers, l.ID)
			}
		}
		var validContainers []string
		for _, cid := range containers {
			if _, exists := s.Nodes[cid]; exists {
				validContainers = append(validContainers, cid)
			}
		}
		if len(validContainers) == 0 {
			nb, _, err := callMCP("A", "create_artboard", map[string]any{"name": "Fuzz again", "width": 400, "height": 400})
			if err != nil {
				return false, err
			}
			if nid, _ := nb["id"].(string); nid != "" {
				validContainers = append(validContainers, nid)
			}
		}

		who := pick(r, actors)
		op := pick(r, opChoices)
		target := ""
		if len(layers) > 0 {
			target = pick(r, layers).ID
		}

		var mcpErr string
		var summary string

		if who == "user" {
			var status int
			var body any
			ran := true
			switch op {
			case "create":
				status, body, err = restCall("POST", "/api/nodes", map[string]any{
					"parentId": pick(r, validContainers),
					"name":     fmt.Sprintf("u%d", i),
					"tag":      pick(r, []string{"div", "p"}),
				})
			case "style":
				if target == "" {
					ran = false
				} else {
					status, body, err = restCall("PATCH", "/api/nodes/"+target, map[string]any{
						"styles": map[string]any{
							"color":   pick(r, []string{"red", "blue", "green"}),
							"padding": pick(r, []string{"1px", "2px"}),
						},
					})
				}
			case "rename":
				if target == "" {
					ran = false
				} else {
					status, body, err = restCall("PATCH", "/api/nodes/"+target, map[string]any{"name": fmt.Sprintf("U%d", i)})
				}
			case "move":
				if target == "" {
					ran = false
				} else {
					status, body, err = restCall("PATCH", "/api/nodes/"+target, map[string]any{
						"parentId": pick(r, validContainers),
						"index":    r.intn(3),
					})
				}
			case "delete":
				if target == "" {
					ran = false
				} else {
					status, body, err = restCall("DELETE", "/api/nodes/"+target, nil)
				}
			case "undo":
				status, body, err = restCall("POST", "/api/undo", nil)
			case "redo":
				status, body, err = restCall("POST", "/api/redo", nil)
			case "text":
				var hBody any
				_, hBody, err = restCall("GET", "/api/history", nil)
				if err == nil {
					if hm, _ := hBody.(map[string]any); hm != nil {
						if entries, _ := hm["entries"].([]any); len(entries) > 0 {
							idx := r.intn(len(entries)+1) - 1
							status, body, err = restCall("POST", "/api/history/jump", map[string]any{"index": idx})
						} else {
							ran = false
						}
					} else {
						ran = false
					}
				}
			case "dup":
				status, body, err = restCall("POST", "/api/history/undo-agent-run", nil)
			case "css":
				status, body, err = restCall("POST", "/api/checkpoints", map[string]any{"name": fmt.Sprintf("cp%d", i)})
			case "page":
				var cBody any
				_, cBody, err = restCall("GET", "/api/checkpoints", nil)
				if err == nil {
					var ids []string
					switch v := cBody.(type) {
					case []any:
						for _, item := range v {
							if m, _ := item.(map[string]any); m != nil {
								if id, _ := m["id"].(string); id != "" {
									ids = append(ids, id)
								}
							}
						}
					case map[string]any:
						if list, _ := v["checkpoints"].([]any); list != nil {
							for _, item := range list {
								if m, _ := item.(map[string]any); m != nil {
									if id, _ := m["id"].(string); id != "" {
										ids = append(ids, id)
									}
								}
							}
						}
					}
					if len(ids) > 0 {
						status, body, err = restCall("POST", "/api/checkpoints/"+pick(r, ids)+"/restore", nil)
					} else {
						ran = false
					}
				}
			default:
				ran = false
			}
			if err != nil {
				return false, err
			}
			if !ran {
				continue
			}
			b, _ := json.Marshal(map[string]any{"status": status, "body": body})
			summary = string(b)
		} else {
			var res map[string]any
			ran := true
			switch op {
			case "create":
				res, mcpErr, err = callMCP(who, "write_html", map[string]any{
					"parentId": pick(r, validContainers),
					"html":     fmt.Sprintf(`<div data-name="%s%d"><p>t%d</p></div>`, who, i, i),
				})
			case "style":
				if target == "" {
					ran = false
				} else {
					res, mcpErr, err = callMCP(who, "update_styles", map[string]any{
						"updates": []map[string]any{{
							"nodeIds": []string{target},
							"styles": map[string]any{
								"color":  pick(r, []string{"red", "blue"}),
								"margin": pick(r, []string{"3px", "4px"}),
							},
						}},
					})
				}
			case "rename":
				if target == "" {
					ran = false
				} else {
					res, mcpErr, err = callMCP(who, "rename_nodes", map[string]any{
						"updates": []map[string]any{{"nodeId": target, "name": fmt.Sprintf("%sn%d", who, i)}},
					})
				}
			case "move":
				if target == "" {
					ran = false
				} else {
					res, mcpErr, err = callMCP(who, "move_nodes", map[string]any{
						"nodeIds":  []string{target},
						"parentId": pick(r, validContainers),
						"index":    r.intn(3),
					})
				}
			case "delete":
				if target == "" {
					ran = false
				} else {
					res, mcpErr, err = callMCP(who, "delete_nodes", map[string]any{"nodeIds": []string{target}})
				}
			case "dup":
				if target == "" {
					ran = false
				} else {
					res, mcpErr, err = callMCP(who, "duplicate_nodes", map[string]any{"nodeIds": []string{target}})
				}
			case "text":
				if target == "" {
					ran = false
				} else {
					res, mcpErr, err = callMCP(who, "set_text_content", map[string]any{
						"updates": []map[string]any{{"nodeId": target, "text": fmt.Sprintf("x%d", i)}},
					})
				}
			case "page":
				res, mcpErr, err = callMCP(who, "create_page", map[string]any{"name": fmt.Sprintf("%sp%d", who, i)})
			case "page-delete":
				if len(s.Pages) <= 1 {
					ran = false
				} else {
					var others []string
					for _, pid := range s.Pages {
						if pid != s.RootID {
							others = append(others, pid)
						}
					}
					slices.SortFunc(others, func(a, b string) int {
						return strings.Compare(s.Nodes[a].Name, s.Nodes[b].Name)
					})
					if len(others) == 0 {
						ran = false
					} else {
						res, mcpErr, err = callMCP(who, "delete_page", map[string]any{"pageId": pick(r, others)})
					}
				}
			case "page-switch":
				pages := slices.Clone(s.Pages)
				slices.SortFunc(pages, func(a, b string) int {
					return strings.Compare(s.Nodes[a].Name, s.Nodes[b].Name)
				})
				res, mcpErr, err = callMCP(who, "switch_page", map[string]any{"pageId": pick(r, pages)})
			case "css":
				res, mcpErr, err = callMCP(who, "update_root_css", map[string]any{
					"vars": map[string]any{
						pick(r, []string{"--a", "--b", "--c"}): pick(r, []string{"1px", "2px", "#fff"}),
					},
					"classes": map[string]any{
						pick(r, []string{"card", "tile"}): map[string]any{
							"padding": pick(r, []string{"4px", "8px"}),
						},
					},
				})
			case "component":
				if target == "" || s.Nodes[target].Tag != "div" {
					ran = false
				} else {
					res, mcpErr, err = callMCP(who, "create_component", map[string]any{
						"name":      pick(r, []string{"c1", "c2"}),
						"nodeId":    target,
						"overwrite": true,
					})
				}
			case "instance":
				if len(s.Components) == 0 {
					ran = false
				} else {
					keys := make([]string, 0, len(s.Components))
					for k := range s.Components {
						keys = append(keys, k)
					}
					slices.Sort(keys)
					res, mcpErr, err = callMCP(who, "instantiate_component", map[string]any{
						"component": pick(r, keys),
						"parentId":  pick(r, validContainers),
						"overrides": map[string]any{"root": map[string]any{"name": fmt.Sprintf("inst%d", i)}},
					})
				}
			case "comp-update":
				if len(s.Components) == 0 {
					ran = false
				} else {
					keys := make([]string, 0, len(s.Components))
					for k := range s.Components {
						keys = append(keys, k)
					}
					slices.Sort(keys)
					res, mcpErr, err = callMCP(who, "update_component", map[string]any{
						"component": pick(r, keys),
						"patch":     map[string]any{"styles": map[string]any{"color": pick(r, []string{"red", "blue"})}},
					})
				}
			case "replace":
				if target == "" || (s.Nodes[target].ParentID != nil && *s.Nodes[target].ParentID == s.RootID) {
					ran = false
				} else {
					res, mcpErr, err = callMCP(who, "write_html", map[string]any{
						"targetNodeId": target,
						"mode":         "replace",
						"html":         fmt.Sprintf(`<section data-name="r%d"><span>r</span></section>`, i),
					})
				}
			case "undo":
				res, mcpErr, err = callMCP(who, "undo", nil)
			case "redo":
				res, mcpErr, err = callMCP(who, "redo", nil)
			default:
				ran = false
			}
			if err != nil {
				return false, err
			}
			if !ran {
				continue
			}
			if mcpErr != "" && !expectedErrRe.MatchString(mcpErr) {
				msg := mcpErr
				if len(msg) > 160 {
					msg = msg[:160]
				}
				fmt.Printf("  unexpected error %s %s %s\n", who, op, msg)
				ok = false
			}
			b, _ := json.Marshal(res)
			summary = string(b)
		}

		maxLen := 200
		if verbose {
			maxLen = 2000
		}
		if len(summary) > maxLen {
			summary = summary[:maxLen]
		}
		afterState, err := fetchState()
		if err != nil {
			return false, err
		}
		if !checkInvariants(afterState, fmt.Sprintf("%d %s %s %s", i, who, op, summary), callLog, verbose) {
			if verbose {
				hr, _ := cli.Get(baseURL + "/api/history")
				hb, _ := io.ReadAll(hr.Body)
				hr.Body.Close()
				fmt.Printf("  HISTORY tail len=%d: %s\n", len(hb), string(hb[max(0, len(hb)-4000):]))
				sb, _ := json.Marshal(afterState.Nodes)
				fmt.Printf("  NODES len=%d\n", len(sb))
			}
			ok = false
		}
	}

	// Session reverts at the end.
	resp, err := cli.Get(baseURL + "/api/activity")
	if err != nil {
		return false, err
	}
	var act struct {
		Sessions []struct {
			ID        string `json:"id"`
			Source    string `json:"source"`
			AgentName string `json:"agentName"`
		} `json:"sessions"`
	}
	err = json.NewDecoder(resp.Body).Decode(&act)
	resp.Body.Close()
	if err != nil {
		return false, err
	}
	for _, sess := range act.Sessions {
		if sess.Source != "mcp" {
			continue
		}
		if _, _, err := restCall("POST", "/api/activity/"+sess.ID+"/revert", map[string]any{}); err != nil {
			return false, err
		}
		afterState, err := fetchState()
		if err != nil {
			return false, err
		}
		if !checkInvariants(afterState, "session revert "+sess.AgentName, callLog, verbose) {
			ok = false
		}
	}
	return ok, nil
}

func parseSeeds(raw string) ([]uint64, error) {
	if strings.TrimSpace(raw) == "" {
		raw = "1,2,3,4,5"
	}
	parts := strings.Split(raw, ",")
	out := make([]uint64, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		v, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid seed %q: %w", p, err)
		}
		out = append(out, v)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no valid seeds in %q", raw)
	}
	return out, nil
}

func main() {
	defaultSeeds := strings.TrimSpace(os.Getenv("SEEDS"))
	if defaultSeeds == "" {
		defaultSeeds = "1,2,3,4,5"
	}
	defaultN := 200
	if rawN := strings.TrimSpace(os.Getenv("N")); rawN != "" {
		if v, err := strconv.Atoi(rawN); err == nil && v > 0 {
			defaultN = v
		}
	}
	defaultVerbose := os.Getenv("VERBOSE") != ""

	seedsFlag := flag.String("seeds", defaultSeeds, "comma-separated PRNG seeds")
	nFlag := flag.Int("n", defaultN, "operations per seed")
	verboseFlag := flag.Bool("verbose", defaultVerbose, "print recent calls on failure")
	urlFlag := flag.String("url", "", "optional running server URL (starts an in-process server per seed if empty)")
	flag.Parse()

	seeds, err := parseSeeds(*seedsFlag)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	failed := false
	for _, seed := range seeds {
		baseURL := strings.TrimRight(*urlFlag, "/")
		var cleanup func()
		if baseURL == "" {
			var err error
			baseURL, cleanup, err = startTempServer()
			if err != nil {
				fmt.Fprintf(os.Stderr, "startTempServer: %v\n", err)
				os.Exit(1)
			}
		}
		ok, runErr := runSeed(baseURL, seed, *nFlag, *verboseFlag)
		if cleanup != nil {
			cleanup()
		}
		if runErr != nil {
			fmt.Printf("seed %d: ERROR (%v)\n", seed, runErr)
			failed = true
			break
		}
		status := "ok"
		if !ok {
			status = "FAILED"
			failed = true
		}
		fmt.Printf("seed %d: %s (%d operations)\n", seed, status, *nFlag)
		if failed {
			break
		}
	}
	if failed {
		os.Exit(1)
	}
}
