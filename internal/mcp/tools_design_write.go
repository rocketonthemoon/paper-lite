package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rocketonthemoon/weft/internal/app"
	"github.com/rocketonthemoon/weft/internal/components"
	"github.com/rocketonthemoon/weft/internal/designsystem"
	"github.com/rocketonthemoon/weft/internal/designtokens"
	"github.com/rocketonthemoon/weft/internal/history"
	"github.com/rocketonthemoon/weft/internal/types"
)

func registerDesignAndWriteTools(srv *sdkmcp.Server, a *app.App) {
	// 14. get_root_css
	rootCssIncludeFields := []string{"vars", "classes", "rules", "definedClasses", "css", "usage", "unused", "unusedClasses", "unusedVars"}
	rootCssFormats := []string{"summary", "names", "css", "full"}
	registerTool(srv, "get_root_css",
		"The project's root CSS: variables (vars), plain classes (classes), contextual rules (rules), definedClasses, nested CSS text (css), class usage counts (usage), and unreferenced unusedClasses / unusedVars. Optionally filter by classes, select fields via include, or use format: summary | css | full.",
		objSchema(map[string]any{
			"include": arrProp(enumProp(rootCssIncludeFields, ""), intPtr(1), nil, "Subset of fields to return"),
			"classes": arrProp(strProp(""), intPtr(1), nil, "Scope to these classes and their referenced variables"),
			"format":  enumProp(rootCssFormats, "names = counts + name lists only (cheapest); summary = compact counts/names + per-class usage map; css = scoped CSS string + counts; full = full object (default)"),
		}),
		readAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Include []string `json:"include"`
				Classes []string `json:"classes"`
				Format  string   `json:"format"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"include", "classes", "format"}, &in); err != nil {
				return errResult(err)
			}
			if rawPresent(req.Params.Arguments, "include") && len(in.Include) == 0 {
				return errMsgResult("include must have at least 1 item")
			}
			for _, f := range in.Include {
				if err := checkEnum("include", f, rootCssIncludeFields...); err != nil {
					return errResult(err)
				}
			}
			if rawPresent(req.Params.Arguments, "classes") && len(in.Classes) == 0 {
				return errMsgResult("classes must have at least 1 item")
			}
			if err := checkEnum("format", in.Format, rootCssFormats...); err != nil {
				return errResult(err)
			}
			res, err := a.DesignSystem.GetRootCss(designsystem.GetRootCssOptions{
				Include: in.Include,
				Classes: in.Classes,
				Format:  in.Format,
			}, a.PublishedState())
			if err != nil {
				return errResult(err)
			}
			return textResult(res)
		},
	)

	// 15. update_root_css
	registerTool(srv, "update_root_css",
		`Add or change the root CSS in one undo step. Pass css text, real CSS with nesting, states and @media (":root { --x: 1px; } .card { padding: var(--x); &:hover { opacity: .9; } @media (max-width: 640px) { padding: 8px; } }"), and/or vars { "--name": value | null } and classes { name: { camelCase: value | null } | null }. Merges into the existing root CSS unless replace: true. Pass pruneUnused: true to remove unreferenced classes and variables. Returns a concise confirmation summary (addedClasses, updatedClasses, removedClasses, warnings, classCount, varsCount, rulesCount) by default — pass verbose: true to also include definedClasses (the full list of every class name defined in the project, which can be 200+ names in a mid-size project).`,
		objSchema(map[string]any{
			"css": strProp(":root { --name: value; } plus .class { prop: value; } blocks"),
			"vars": map[string]any{
				"type": "object",
				"additionalProperties": map[string]any{
					"type": []string{"string", "number", "null"},
				},
			},
			"classes": map[string]any{
				"type": "object",
				"additionalProperties": map[string]any{
					"oneOf": []any{
						styleMapProp(""),
						map[string]any{"type": "null"},
					},
				},
			},
			"replace":     boolProp("Start from an empty root CSS (classes no longer defined are removed from layers)"),
			"pruneUnused": boolProp("Remove unreferenced classes and variables in one undo step"),
			"verbose":     boolProp("Include the full definedClasses list in the response (off by default; can be 200+ names)"),
		}),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				CSS         *string        `json:"css"`
				Vars        map[string]any `json:"vars"`
				Classes     map[string]any `json:"classes"`
				Replace     bool           `json:"replace"`
				PruneUnused bool           `json:"pruneUnused"`
				Verbose     bool           `json:"verbose"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"css", "vars", "classes", "replace", "pruneUnused", "verbose"}, &in); err != nil {
				return errResult(err)
			}
			res, err := a.UpdateRootCss(ctx, designsystem.UpdateRootCssOptions{
				CSS:         in.CSS,
				Vars:        in.Vars,
				VarOrder:    types.ExtractNestedObjectKeys(req.Params.Arguments, "vars"),
				Classes:     in.Classes,
				ClassOrders: types.ExtractNestedObjectKeysMap(req.Params.Arguments, "classes"),
				Replace:     in.Replace,
				PruneUnused: in.PruneUnused,
				Verbose:     in.Verbose,
			}, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, res)
		},
	)

	// 16. import_root_css
	importModes := []string{"merge", "replace"}
	registerTool(srv, "import_root_css",
		"Import root CSS variables, shared classes, states and @media rules from another project into the open project (one undo step). Optionally pass varsOnly: true or classes: [...] to scope the import. Pass verbose: true to also include the full definedClasses list in the response.",
		objSchema(map[string]any{
			"sourceProjectId": strProp("Id of the source project (e.g. a Design System / UI Kit project)"),
			"mode":            enumProp(importModes, "merge (default) preserves existing vars/rules not overwritten; replace starts from empty"),
			"varsOnly":        boolProp("Import :root variables only (skip classes and rules)"),
			"classes":         arrProp(strProp(""), nil, nil, "Import only these class names (plus any rules and :root variables they reference)"),
			"verbose":         boolProp("Include the full definedClasses list in the response (off by default)"),
		}, "sourceProjectId"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				SourceProjectID *string  `json:"sourceProjectId"`
				Mode            string   `json:"mode"`
				VarsOnly        bool     `json:"varsOnly"`
				Classes         []string `json:"classes"`
				Verbose         bool     `json:"verbose"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"sourceProjectId", "mode", "varsOnly", "classes", "verbose"}, &in); err != nil {
				return errResult(err)
			}
			if in.SourceProjectID == nil {
				return errMsgResult("sourceProjectId is required")
			}
			mode := "merge"
			if in.Mode != "" {
				if err := checkEnum("mode", in.Mode, importModes...); err != nil {
					return errResult(err)
				}
				mode = in.Mode
			}
			res, err := a.ImportRootCss(ctx, designsystem.ImportRootCssOptions{
				SourceProjectID: *in.SourceProjectID,
				Mode:            mode,
				VarsOnly:        in.VarsOnly,
				Classes:         in.Classes,
				Verbose:         in.Verbose,
			}, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, res)
		},
	)

	// 17. export_design_tokens
	registerTool(srv, "export_design_tokens",
		"Export the open project's :root CSS variables as a W3C Design Tokens (DTCG) JSON object ($value, $type, {group.token} references). Also included as tokens.json in the project .zip export.",
		emptySchema(),
		readAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			if err := decodeStrictArgs(req.Params.Arguments, nil, nil); err != nil {
				return errResult(err)
			}
			return textResult(designtokens.ExportDesignTokens(a.PublishedState()))
		},
	)

	// 18. import_design_tokens
	registerTool(srv, "import_design_tokens",
		"Import W3C Design Tokens (DTCG JSON object or JSON string with $value / $type / {token.ref}) into the open project's :root CSS variables in one undo step. Pass verbose: true to also include the full definedClasses list in the response.",
		objSchema(map[string]any{
			"tokens": map[string]any{
				"oneOf": []any{
					map[string]any{"type": "string"},
					map[string]any{"type": "object", "additionalProperties": true},
				},
				"description": "W3C Design Tokens JSON object or serialized JSON string",
			},
			"mode":    enumProp(importModes, "merge (default) adds/updates variables; replace removes existing :root variables not in the imported tokens while keeping classes"),
			"verbose": boolProp("Include the full definedClasses list in the response (off by default)"),
		}, "tokens"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Tokens  any    `json:"tokens"`
				Mode    string `json:"mode"`
				Verbose bool   `json:"verbose"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"tokens", "mode", "verbose"}, &in); err != nil {
				return errResult(err)
			}
			if !rawPresent(req.Params.Arguments, "tokens") || in.Tokens == nil {
				return errMsgResult("tokens is required")
			}
			switch in.Tokens.(type) {
			case string, map[string]any:
			default:
				return errMsgResult("tokens must be a JSON string or object")
			}
			mode := "merge"
			if in.Mode != "" {
				if err := checkEnum("mode", in.Mode, importModes...); err != nil {
					return errResult(err)
				}
				mode = in.Mode
			}
			res, err := a.ApplyDesignTokens(ctx, designsystem.ApplyDesignTokensOptions{
				Tokens:  in.Tokens,
				Mode:    mode,
				Verbose: in.Verbose,
			}, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, res)
		},
	)

	// start_section: a placeholder for the one section the agent is about to write.
	registerTool(srv, "start_section",
		`Show where your next section will go before you write it: draws a plain wireframe of thin lines, labelled with name and about height px tall, in the layout at the end of parentId (or at index) on the user's canvas while you compose the HTML. Your next write_html replaces it (write the section into the same parentId), as does finish_working_on_nodes; it disappears after 2 minutes otherwise. Call it once per section, right before that section's write_html. It changes nothing in the design and adds no undo step.`,
		objSchema(map[string]any{
			"parentId": minStrProp(1, "The artboard or frame the section will be written into"),
			"name":     minStrProp(1, "What the section is, as the user will see it: Hero, Pricing table, Footer"),
			"height":   numProp(floatPtr(16), floatPtr(4000), false, "Roughly how tall the section will be, in px (default 240)"),
			"index":    intProp(intPtr(0), nil, "Position among parentId's children (default: end)"),
		}, "parentId", "name"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				ParentID string   `json:"parentId"`
				Name     string   `json:"name"`
				Height   *float64 `json:"height"`
				Index    *int     `json:"index"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"parentId", "name", "height", "index"}, &in); err != nil {
				return errResult(err)
			}
			name := strings.TrimSpace(in.Name)
			if name == "" {
				return errMsgResult("name is required")
			}
			if len([]rune(name)) > 80 {
				name = string([]rune(name)[:80])
			}
			if _, err := a.GetNode(in.ParentID); err != nil {
				return errResult(err)
			}
			if a.IsPage(in.ParentID) {
				return errMsgResult("parentId is a page: create_artboard first, then start_section inside it")
			}
			height := 240.0
			if in.Height != nil {
				height = *in.Height
			}
			a.Presence.StartSection(ctx, in.ParentID, in.Index, name, height)
			return writeNullHistory(map[string]any{
				"ok":   true,
				"next": fmt.Sprintf("Placeholder %q is on the canvas. Now write_html({ parentId: %q, html }) with that section; it replaces the placeholder.", name, in.ParentID),
			})
		},
	)

	// 19. write_html
	// bigWriteLayers: above this many layers, write_html's result asks the agent to work in sections.
	const bigWriteLayers = 80
	writeModes := []string{"insert-children", "replace"}
	registerTool(srv, "write_html",
		`Add designs by writing HTML: class="card" for shared root CSS classes, inline style="" for overrides (use var(--name) for root variables). Default: append the parsed elements as children of parentId (omit parentId to create top-level artboards). mode=replace swaps targetNodeId for the parsed elements. Returns created ids. Write one section per call (a nav, a hero, a card grid: about 10–40 layers) rather than a whole screen at once; screenshot the first section and the finished screen, not every section. See get_guide for the HTML rules.`,
		objSchema(map[string]any{
			"html":         minStrProp(1, ""),
			"parentId":     strProp(""),
			"targetNodeId": strProp(""),
			"mode":         enumProp(writeModes, ""),
			"index":        intProp(nil, nil, "Insert position among siblings (default: end)"),
			"lint":         boolProp("Design system lint hints for un-tokenized spacing, radii, font sizes and colors (default: true)"),
		}, "html"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				HTML         *string `json:"html"`
				ParentID     string  `json:"parentId"`
				TargetNodeID string  `json:"targetNodeId"`
				Mode         string  `json:"mode"`
				Index        *int    `json:"index"`
				Lint         *bool   `json:"lint"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"html", "parentId", "targetNodeId", "mode", "index", "lint"}, &in); err != nil {
				return errResult(err)
			}
			if in.HTML == nil || len(*in.HTML) == 0 {
				return errMsgResult("html is required and cannot be empty")
			}
			mode := "insert-children"
			if in.Mode != "" {
				if err := checkEnum("mode", in.Mode, writeModes...); err != nil {
					return errResult(err)
				}
				mode = in.Mode
			}
			res, err := a.WriteHTML(ctx, app.WriteHTMLOpts{
				HTML:         *in.HTML,
				ParentID:     in.ParentID,
				TargetNodeID: in.TargetNodeID,
				Mode:         mode,
				Index:        in.Index,
				Lint:         in.Lint,
			}, "mcp")
			if err != nil {
				return errResult(err)
			}
			createdIDs := make([]string, len(res.Created))
			firstName := ""
			for i, c := range res.Created {
				createdIDs[i] = c.ID
				if i == 0 {
					firstName = c.Name
				}
			}
			a.Presence.ClearPending(ctx)
			a.Presence.Touch(ctx, createdIDs, "write_html", firstName)
			if res.Layers > bigWriteLayers {
				res.Warnings = append(res.Warnings, fmt.Sprintf("This call created %d layers. Build screens one section per write_html call (about 10–40 layers: a nav, a hero, a card grid) back to back: smaller pieces show up sooner and are easier to get right.", res.Layers))
			}
			out := map[string]any{
				"layers":   res.Layers,
				"parentId": res.ParentID,
				"warnings": res.Warnings,
			}
			for k, v := range CapSlice(res.Created, "created") {
				out[k] = v
			}
			return writeResult(a, out)
		},
	)

	// 20. create_artboard
	numOrStr := map[string]any{"oneOf": []any{map[string]any{"type": "number"}, map[string]any{"type": "string"}}}
	registerTool(srv, "create_artboard",
		`Create an empty top-level artboard (screen) on the current page (unless pageId is passed). Placed to the right of existing artboards unless x/y are given. Height may be "fit-content". Pass linkedTo: <artboardId> to make the new artboard a sibling that shares the source's layer tree at a different width (every write to one shows up in every member of the group). Pass previewWidths: [768, 1280] to store extra widths the canvas can render as additional frames of the same artboard.`,
		objSchema(map[string]any{
			"name":          strProp(""),
			"width":         numOrStr,
			"height":        numOrStr,
			"x":             numProp(nil, nil, false, ""),
			"y":             numProp(nil, nil, false, ""),
			"styles":        styleMapProp(""),
			"pageId":        strProp("Default: the current page at call time"),
			"linkedTo":      strProp("Artboard id whose layer tree the new artboard shares (edits to either show up in both)"),
			"previewWidths": arrProp(intProp(intPtr(200), intPtr(4096), ""), nil, nil, "Extra widths the canvas can show as additional frames of this artboard (purely visual)"),
		}),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Name          string         `json:"name"`
				Width         any            `json:"width"`
				Height        any            `json:"height"`
				X             *float64       `json:"x"`
				Y             *float64       `json:"y"`
				Styles        map[string]any `json:"styles"`
				PageID        string         `json:"pageId"`
				LinkedTo      string         `json:"linkedTo"`
				PreviewWidths []int          `json:"previewWidths"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"name", "width", "height", "x", "y", "styles", "pageId", "linkedTo", "previewWidths"}, &in); err != nil {
				return errResult(err)
			}
			for _, pw := range in.PreviewWidths {
				if pw < 200 || pw > 4096 {
					return errMsgResult("previewWidths values must be between 200 and 4096")
				}
			}
			node, err := a.CreateArtboard(ctx, app.CreateArtboardOpts{
				Name:          in.Name,
				Width:         in.Width,
				Height:        in.Height,
				X:             in.X,
				Y:             in.Y,
				Styles:        in.Styles,
				StyleOrder:    types.ExtractNestedObjectKeys(req.Params.Arguments, "styles"),
				PageID:        in.PageID,
				LinkedTo:      in.LinkedTo,
				PreviewWidths: in.PreviewWidths,
			}, "mcp")
			if err != nil {
				return errResult(err)
			}
			a.Presence.Touch(ctx, []string{node.ID}, "create_artboard", node.Name)
			sum := SummaryOf(a.PublishedState(), node.ID)
			if sum == nil {
				return textResult(map[string]any{"error": "Node not found", "id": node.ID})
			}
			return writeResult(a, summaryToMap(sum))
		},
	)

	// 21. create_node
	registerTool(srv, "create_node",
		"Create a single layer (prefer write_html for anything with children).",
		objSchema(map[string]any{
			"parentId": strProp(""),
			"name":     strProp(""),
			"tag":      strProp(""),
			"text":     strProp(""),
			"classes":  classesProp(""),
			"styles":   styleMapProp(""),
			"attrs":    strMapProp(""),
			"index":    intProp(nil, nil, ""),
		}, "parentId"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				ParentID *string           `json:"parentId"`
				Name     string            `json:"name"`
				Tag      string            `json:"tag"`
				Text     string            `json:"text"`
				Classes  []string          `json:"classes"`
				Styles   map[string]any    `json:"styles"`
				Attrs    map[string]string `json:"attrs"`
				Index    *int              `json:"index"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"parentId", "name", "tag", "text", "classes", "styles", "attrs", "index"}, &in); err != nil {
				return errResult(err)
			}
			if in.ParentID == nil {
				return errMsgResult("parentId is required")
			}
			if len(in.Classes) > 12 {
				return errMsgResult("classes may have at most 12 entries")
			}
			var attrsAny map[string]any
			if in.Attrs != nil {
				attrsAny = make(map[string]any, len(in.Attrs))
				for k, v := range in.Attrs {
					attrsAny[k] = v
				}
			}
			n, err := a.CreateNode(ctx, app.CreateNodeInput{
				ParentID:   *in.ParentID,
				Name:       in.Name,
				Tag:        in.Tag,
				Text:       in.Text,
				HasText:    rawPresent(req.Params.Arguments, "text"),
				Classes:    in.Classes,
				HasClass:   rawPresent(req.Params.Arguments, "classes"),
				Styles:     in.Styles,
				StyleOrder: types.ExtractNestedObjectKeys(req.Params.Arguments, "styles"),
				Attrs:      attrsAny,
				AttrOrder:  types.ExtractNestedObjectKeys(req.Params.Arguments, "attrs"),
				Index:      in.Index,
			}, "mcp", nil)
			if err != nil {
				return errResult(err)
			}
			a.Presence.Touch(ctx, []string{n.ID}, "create_node", n.Name)
			var hints []string
			if len(in.Styles) > 0 {
				props := make(map[string]struct{}, len(in.Styles))
				for k := range in.Styles {
					props[k] = struct{}{}
				}
				hints = a.DesignSystem.RootCssHints([]string{n.ID}, a.PublishedState(), designtokens.LintOptions{Props: props})
			}
			sum := SummaryOf(a.PublishedState(), n.ID)
			if sum == nil {
				return textResult(map[string]any{"error": "Node not found", "id": n.ID})
			}
			m := summaryToMap(sum)
			if len(hints) > 0 {
				m["hints"] = hints
			}
			return writeResult(a, m)
		},
	)

	// 22. update_styles
	styleUpdateItemSchema := objSchema(map[string]any{
		"nodeIds": idsProp(""),
		"styles":  styleMapProp(""),
	}, "nodeIds", "styles")
	registerTool(srv, "update_styles",
		`Batch style changes in one undo step: [{ nodeIds: [...], styles: { camelCase: value | null } }]. Put every style change you have in one call. Takes camelCase keys (`+"`fontSize`"+`); get_computed_styles returns kebab-case — copy-pasting its output into styles is a silent no-op until you rename. For "every layer matching a filter" (e.g. class X, or under nodeId Y) prefer update_nodes_matching — it saves a find_nodes round-trip.`,
		objSchema(map[string]any{
			"updates": arrProp(styleUpdateItemSchema, intPtr(1), nil, ""),
			"lint":    boolProp("Design system lint hints for un-tokenized spacing, radii, font sizes and colors (default: true)"),
		}, "updates"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Updates []json.RawMessage `json:"updates"`
				Lint    *bool             `json:"lint"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"updates", "lint"}, &in); err != nil {
				return errResult(err)
			}
			if len(in.Updates) == 0 {
				return errMsgResult("updates must have at least 1 entry")
			}
			if err := validateStrictRawObjects(in.Updates, []string{"nodeIds", "styles"}); err != nil {
				return errResult(err)
			}
			items := make([]app.StyleUpdateItem, len(in.Updates))
			for i, raw := range in.Updates {
				var item struct {
					NodeIDs []string       `json:"nodeIds"`
					Styles  map[string]any `json:"styles"`
				}
				if err := json.Unmarshal(raw, &item); err != nil {
					return errResult(err)
				}
				if len(item.NodeIDs) == 0 {
					return errMsgResult("each update requires nodeIds with at least 1 id")
				}
				if item.Styles == nil {
					return errMsgResult("each update requires styles")
				}
				items[i] = app.StyleUpdateItem{
					NodeIDs:    item.NodeIDs,
					Styles:     item.Styles,
					StyleOrder: types.ExtractNestedObjectKeys(raw, "styles"),
				}
			}
			lint := true
			if in.Lint != nil {
				lint = *in.Lint
			}
			touched, hints, err := a.UpdateStyles(ctx, items, lint, "mcp")
			if err != nil {
				return errResult(err)
			}
			out := map[string]any{"updated": len(touched)}
			if len(hints) > 0 {
				out["hints"] = hints
			}
			return writeResult(a, out)
		},
	)

	// 23. update_node
	nodePatchSchemaProps := map[string]any{
		"name":            strProp(""),
		"tag":             strProp(""),
		"text":            strProp(""),
		"classes":         classesProp(""),
		"addClasses":      classesProp("Append shared classes without replacing existing ones"),
		"removeClasses":   arrProp(strProp(""), nil, intPtr(12), "Remove shared classes from the layer"),
		"styles":          styleMapProp(""),
		"replaceStyles":   boolProp(""),
		"attrs":           nullableStrMapProp(""),
		"detachComponent": boolProp("Detach this layer's component instance link so master updates no longer affect it"),
	}
	updateNodeKnown := []string{"nodeId", "name", "tag", "text", "classes", "addClasses", "removeClasses", "styles", "replaceStyles", "attrs", "detachComponent", "updates"}
	updateNodePatchKnown := []string{"name", "tag", "text", "classes", "addClasses", "removeClasses", "styles", "replaceStyles", "attrs", "detachComponent"}
	updateItemSchemaProps := map[string]any{"nodeId": strProp("")}
	maps.Copy(updateItemSchemaProps, nodePatchSchemaProps)
	updateNodeSchemaProps := map[string]any{"nodeId": strProp("")}
	maps.Copy(updateNodeSchemaProps, nodePatchSchemaProps)
	updateNodeSchemaProps["updates"] = arrProp(objSchema(updateItemSchemaProps, "nodeId"), intPtr(1), nil, "Batch multiple node updates in one undo step")
	registerTool(srv, "update_node",
		"Patch one layer (nodeId, ...) or many layers in one undo step (updates: [{ nodeId, ... }]). Supports name, tag, text, classes, addClasses, removeClasses, styles (merged unless replaceStyles), attrs, detachComponent.",
		objSchema(updateNodeSchemaProps),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				NodeID  *string           `json:"nodeId"`
				Updates []json.RawMessage `json:"updates"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, updateNodeKnown, &in); err != nil {
				return errResult(err)
			}
			if rawPresent(req.Params.Arguments, "updates") && rawPresent(req.Params.Arguments, "nodeId") {
				return errMsgResult("Pass either nodeId or updates, not both")
			}
			if rawPresent(req.Params.Arguments, "updates") {
				if len(in.Updates) == 0 {
					return errMsgResult("updates must have at least 1 entry")
				}
				updateItemKnown := append([]string{"nodeId"}, updateNodePatchKnown...)
				if err := validateStrictRawObjects(in.Updates, updateItemKnown); err != nil {
					return errResult(err)
				}
				items := make([]app.NodeBatchUpdateItem, len(in.Updates))
				for i, raw := range in.Updates {
					var m map[string]any
					if err := json.Unmarshal(raw, &m); err != nil {
						return errResult(err)
					}
					nid, _ := m["nodeId"].(string)
					if nid == "" {
						return errMsgResult("each update requires nodeId")
					}
					delete(m, "nodeId")
					if err := validatePatchClassBounds(m); err != nil {
						return errResult(err)
					}
					items[i] = app.NodeBatchUpdateItem{
						NodeID:     nid,
						Patch:      m,
						StyleOrder: types.ExtractNestedObjectKeys(raw, "styles"),
						AttrOrder:  types.ExtractNestedObjectKeys(raw, "attrs"),
					}
				}
				updated, hints, err := a.UpdateNodeBatch(ctx, items, "mcp")
				if err != nil {
					return errResult(err)
				}
				doc := a.PublishedState()
				sums := make([]*LayerSummary, 0, len(updated))
				for _, u := range updated {
					if sum := SummaryOf(doc, u.ID); sum != nil {
						sums = append(sums, sum)
					}
				}
				out := map[string]any{"updated": len(updated), "nodes": sums}
				if len(hints) > 0 {
					out["hints"] = hints
				}
				return writeResult(a, out)
			}

			if in.NodeID == nil || *in.NodeID == "" {
				if in.NodeID == nil {
					return errMsgResult("Provide nodeId or updates")
				}
			}
			var rawObj map[string]any
			if req.Params.Arguments != nil {
				_ = json.Unmarshal(req.Params.Arguments, &rawObj)
			}
			patch := map[string]any{}
			for _, k := range updateNodePatchKnown {
				if v, ok := rawObj[k]; ok && v != nil {
					patch[k] = v
				}
			}
			if len(patch) == 0 {
				return errMsgResult("Nothing to update: pass name, tag, text, classes, addClasses, removeClasses, styles, attrs or detachComponent")
			}
			if err := validatePatchClassBounds(patch); err != nil {
				return errResult(err)
			}
			targetName, _ := patch["name"].(string)
			if targetName == "" {
				if doc := a.PublishedState(); doc != nil && doc.Nodes[*in.NodeID] != nil {
					targetName = doc.Nodes[*in.NodeID].Name
				}
			}
			styleOrder := types.ExtractNestedObjectKeys(req.Params.Arguments, "styles")
			attrOrder := types.ExtractNestedObjectKeys(req.Params.Arguments, "attrs")
			n, err := a.UpdateNode(ctx, *in.NodeID, patch, "mcp", &app.UpdateNodeOpts{
				StyleOrder: styleOrder,
				AttrOrder:  attrOrder,
				Meta: &history.EditMeta{
					Tool:    "update_node",
					Target:  targetName,
					NodeIDs: []string{*in.NodeID},
				},
			})
			if err != nil {
				return errResult(err)
			}
			detail := n.Name
			if st, ok := patch["styles"].(map[string]any); ok && len(st) > 0 {
				ks := types.OrderedAnyKeys(st, styleOrder)
				if len(ks) > 2 {
					ks = ks[:2]
				}
				detail = strings.Join(ks, ", ")
			}
			a.Presence.Touch(ctx, []string{*in.NodeID}, "update_node", detail)
			sum := SummaryOf(a.PublishedState(), *in.NodeID)
			if sum == nil {
				return textResult(map[string]any{"error": "Node not found", "id": *in.NodeID})
			}
			return writeResult(a, summaryToMap(sum))
		},
	)

	// 24. update_nodes_matching
	registerTool(srv, "update_nodes_matching",
		"Patch every layer matching filters (artboardIds, pageId, query, tag, hasClass) in one undo step. Supports addClasses, removeClasses, classes, styles, replaceStyles, attrs.",
		objSchema(map[string]any{
			"artboardIds":   idsProp(""),
			"pageId":        strProp(""),
			"query":         strProp(""),
			"tag":           strProp(""),
			"hasClass":      strProp(""),
			"classes":       classesProp(""),
			"addClasses":    classesProp(""),
			"removeClasses": arrProp(strProp(""), nil, intPtr(12), ""),
			"styles":        styleMapProp(""),
			"replaceStyles": boolProp(""),
			"attrs":         nullableStrMapProp(""),
		}),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				ArtboardIDs   []string       `json:"artboardIds"`
				PageID        string         `json:"pageId"`
				Query         string         `json:"query"`
				Tag           string         `json:"tag"`
				HasClass      string         `json:"hasClass"`
				Classes       []string       `json:"classes"`
				AddClasses    []string       `json:"addClasses"`
				RemoveClasses []string       `json:"removeClasses"`
				Styles        map[string]any `json:"styles"`
				ReplaceStyles bool           `json:"replaceStyles"`
				Attrs         map[string]any `json:"attrs"`
			}
			known := []string{"artboardIds", "pageId", "query", "tag", "hasClass", "classes", "addClasses", "removeClasses", "styles", "replaceStyles", "attrs"}
			if err := decodeStrictArgs(req.Params.Arguments, known, &in); err != nil {
				return errResult(err)
			}
			if rawPresent(req.Params.Arguments, "artboardIds") && len(in.ArtboardIDs) == 0 {
				return errMsgResult("artboardIds must have at least 1 id")
			}
			if len(in.Classes) > 12 || len(in.AddClasses) > 12 || len(in.RemoveClasses) > 12 {
				return errMsgResult("classes/addClasses/removeClasses may have at most 12 entries")
			}
			res, err := a.UpdateNodesMatching(ctx, app.UpdateNodesMatchingOpts{
				ArtboardIDs:   in.ArtboardIDs,
				PageID:        in.PageID,
				Query:         in.Query,
				Tag:           in.Tag,
				HasClass:      in.HasClass,
				Classes:       in.Classes,
				HasClasses:    rawPresent(req.Params.Arguments, "classes"),
				AddClasses:    in.AddClasses,
				RemoveClasses: in.RemoveClasses,
				Styles:        in.Styles,
				StyleOrder:    types.ExtractNestedObjectKeys(req.Params.Arguments, "styles"),
				ReplaceStyles: in.ReplaceStyles,
				Attrs:         in.Attrs,
				AttrOrder:     types.ExtractNestedObjectKeys(req.Params.Arguments, "attrs"),
			}, "mcp")
			if err != nil {
				return errResult(err)
			}
			if len(res.NodeIDs) > 0 {
				a.Presence.Touch(ctx, res.NodeIDs, "update_nodes_matching", fmt.Sprintf("%d layers", res.Updated))
			}
			out := map[string]any{
				"matched": res.Matched,
				"updated": res.Updated,
			}
			for k, v := range CapSlice(res.NodeIDs, "nodeIds") {
				out[k] = v
			}
			if len(in.Styles) > 0 && len(res.NodeIDs) > 0 {
				props := make(map[string]struct{}, len(in.Styles))
				for k := range in.Styles {
					props[k] = struct{}{}
				}
				if hints := a.DesignSystem.RootCssHints(res.NodeIDs, a.PublishedState(), designtokens.LintOptions{Props: props}); len(hints) > 0 {
					out["hints"] = hints
				}
			}
			return writeResult(a, out)
		},
	)

	// 25. set_text_content
	registerTool(srv, "set_text_content",
		"Set the text of text layers in one undo step: [{ nodeId, text }].",
		objSchema(map[string]any{
			"updates": arrProp(objSchema(map[string]any{
				"nodeId": strProp(""),
				"text":   strProp(""),
			}, "nodeId", "text"), intPtr(1), nil, ""),
		}, "updates"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Updates []json.RawMessage `json:"updates"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"updates"}, &in); err != nil {
				return errResult(err)
			}
			if len(in.Updates) == 0 {
				return errMsgResult("updates must have at least 1 entry")
			}
			if err := validateStrictRawObjects(in.Updates, []string{"nodeId", "text"}); err != nil {
				return errResult(err)
			}
			items := make([]app.TextUpdateItem, len(in.Updates))
			for i, raw := range in.Updates {
				var it struct {
					NodeID *string `json:"nodeId"`
					Text   *string `json:"text"`
				}
				if err := json.Unmarshal(raw, &it); err != nil {
					return errResult(err)
				}
				if it.NodeID == nil || it.Text == nil {
					return errMsgResult("each update requires nodeId and text")
				}
				items[i] = app.TextUpdateItem{NodeID: *it.NodeID, Text: *it.Text}
			}
			n, err := a.SetTextContent(ctx, items, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, map[string]any{"updated": n})
		},
	)

	// 26. rename_nodes
	registerTool(srv, "rename_nodes",
		"Rename layers in one undo step: [{ nodeId, name }].",
		objSchema(map[string]any{
			"updates": arrProp(objSchema(map[string]any{
				"nodeId": strProp(""),
				"name":   minStrProp(1, ""),
			}, "nodeId", "name"), intPtr(1), nil, ""),
		}, "updates"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Updates []json.RawMessage `json:"updates"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"updates"}, &in); err != nil {
				return errResult(err)
			}
			if len(in.Updates) == 0 {
				return errMsgResult("updates must have at least 1 entry")
			}
			if err := validateStrictRawObjects(in.Updates, []string{"nodeId", "name"}); err != nil {
				return errResult(err)
			}
			items := make([]app.RenameUpdateItem, len(in.Updates))
			for i, raw := range in.Updates {
				var it struct {
					NodeID *string `json:"nodeId"`
					Name   *string `json:"name"`
				}
				if err := json.Unmarshal(raw, &it); err != nil {
					return errResult(err)
				}
				if it.NodeID == nil || it.Name == nil || len(*it.Name) == 0 {
					return errMsgResult("each update requires nodeId and non-empty name")
				}
				items[i] = app.RenameUpdateItem{NodeID: *it.NodeID, Name: *it.Name}
			}
			n, err := a.RenameNodes(ctx, items, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, map[string]any{"renamed": n})
		},
	)

	// 27. duplicate_nodes
	registerTool(srv, "duplicate_nodes",
		"Duplicate layers (with children) next to the originals. Returns the new ids in the same order.",
		objSchema(map[string]any{"nodeIds": idsProp("")}, "nodeIds"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				NodeIDs []string `json:"nodeIds"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"nodeIds"}, &in); err != nil {
				return errResult(err)
			}
			if len(in.NodeIDs) == 0 {
				return errMsgResult("nodeIds must have at least 1 id")
			}
			created, err := a.DuplicateNodes(ctx, in.NodeIDs, "mcp")
			if err != nil {
				return errResult(err)
			}
			doc := a.PublishedState()
			out := make([]*LayerSummary, 0, len(created))
			for _, c := range created {
				if sum := SummaryOf(doc, c.ID); sum != nil {
					out = append(out, sum)
				}
			}
			return textResult(out)
		},
	)

	// 28. delete_artboard
	registerTool(srv, "delete_artboard",
		"Delete a top-level artboard and every layer inside it (one undo step). Refuses to delete a page or a layer that's nested inside an artboard — pass an artboard id (direct child of a page, the same id you'd see in get_basic_info's `artboards` list).",
		objSchema(map[string]any{"nodeId": strProp("")}, "nodeId"),
		destructiveAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				NodeID *string `json:"nodeId"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"nodeId"}, &in); err != nil {
				return errResult(err)
			}
			if in.NodeID == nil {
				return errMsgResult("nodeId is required")
			}
			deleted, err := a.DeleteArtboard(ctx, *in.NodeID, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, map[string]any{"deleted": len(deleted)})
		},
	)

	// 29. delete_nodes
	registerTool(srv, "delete_nodes",
		"Delete layers and their descendants (one undo step). Ids already removed with an ancestor are skipped.",
		objSchema(map[string]any{"nodeIds": idsProp("")}, "nodeIds"),
		destructiveAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				NodeIDs []string `json:"nodeIds"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"nodeIds"}, &in); err != nil {
				return errResult(err)
			}
			if len(in.NodeIDs) == 0 {
				return errMsgResult("nodeIds must have at least 1 id")
			}
			deleted, err := a.DeleteNodes(ctx, in.NodeIDs, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, map[string]any{"deleted": len(deleted)})
		},
	)

	// 30. move_nodes
	registerTool(srv, "move_nodes",
		"Move layers into a new parent (in order), optionally at a sibling index.",
		objSchema(map[string]any{
			"nodeIds":  idsProp(""),
			"parentId": strProp(""),
			"index":    intProp(nil, nil, ""),
		}, "nodeIds", "parentId"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				NodeIDs  []string `json:"nodeIds"`
				ParentID *string  `json:"parentId"`
				Index    *int     `json:"index"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"nodeIds", "parentId", "index"}, &in); err != nil {
				return errResult(err)
			}
			if len(in.NodeIDs) == 0 {
				return errMsgResult("nodeIds must have at least 1 id")
			}
			if in.ParentID == nil {
				return errMsgResult("parentId is required")
			}
			moved, err := a.MoveNodes(ctx, in.NodeIDs, *in.ParentID, in.Index, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, map[string]any{"moved": moved, "parentId": *in.ParentID})
		},
	)

	// 31. list_components
	registerTool(srv, "list_components",
		"List reusable components in the open project (id, name, rootTag, classes, slots, instanceCount).",
		emptySchema(),
		readAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			if err := decodeStrictArgs(req.Params.Arguments, nil, nil); err != nil {
				return errResult(err)
			}
			return textResult(a.Components.List(a.PublishedState()))
		},
	)

	// 32. create_component
	registerTool(srv, "create_component",
		`Define a reusable component from an existing nodeId or from single-root html (use data-slot="..." for overridable slots). When nodeId is passed, linkSource (default true) turns that subtree into the first linked instance.`,
		objSchema(map[string]any{
			"name":       minStrProp(1, `Component identifier, e.g. "nf-card"`),
			"nodeId":     strProp(""),
			"html":       strProp(""),
			"linkSource": boolProp(""),
			"overwrite":  boolProp(""),
		}, "name"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Name       *string `json:"name"`
				NodeID     string  `json:"nodeId"`
				HTML       string  `json:"html"`
				LinkSource *bool   `json:"linkSource"`
				Overwrite  bool    `json:"overwrite"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"name", "nodeId", "html", "linkSource", "overwrite"}, &in); err != nil {
				return errResult(err)
			}
			if in.Name == nil || len(*in.Name) == 0 {
				return errMsgResult("name is required and cannot be empty")
			}
			res, err := a.CreateComponent(ctx, components.CreateOptions{
				Name:       *in.Name,
				NodeID:     in.NodeID,
				HTML:       in.HTML,
				LinkSource: in.LinkSource,
				Overwrite:  in.Overwrite,
			}, "mcp")
			if err != nil {
				return errResult(err)
			}
			if in.NodeID != "" {
				a.Presence.Touch(ctx, []string{in.NodeID}, "create_component", res.ID)
			}
			return writeResult(a, res)
		},
	)

	// 33. instantiate_component
	overrideSlotObjSchema := objSchema(map[string]any{
		"name":    strProp(""),
		"tag":     strProp(""),
		"text":    strProp(""),
		"classes": classesProp(""),
		"styles":  styleMapProp(""),
		"attrs":   nullableStrMapProp(""),
	})
	registerTool(srv, "instantiate_component",
		"Place a linked instance of a component into parentId (default: current page), optionally overriding slots (by data-slot, key, or layer name) with { text, styles, attrs, classes, tag, name } or a string shorthand for text.",
		objSchema(map[string]any{
			"component": minStrProp(1, ""),
			"parentId":  strProp(""),
			"index":     intProp(nil, nil, ""),
			"name":      strProp(""),
			"overrides": map[string]any{
				"type": "object",
				"additionalProperties": map[string]any{
					"oneOf": []any{
						map[string]any{"type": "string"},
						overrideSlotObjSchema,
					},
				},
			},
		}, "component"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Component *string                    `json:"component"`
				ParentID  string                     `json:"parentId"`
				Index     *int                       `json:"index"`
				Name      string                     `json:"name"`
				Overrides map[string]json.RawMessage `json:"overrides"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"component", "parentId", "index", "name", "overrides"}, &in); err != nil {
				return errResult(err)
			}
			if in.Component == nil || len(*in.Component) == 0 {
				return errMsgResult("component is required and cannot be empty")
			}
			overrideKnown := []string{"name", "tag", "text", "classes", "styles", "attrs"}
			var overrides components.Overrides
			if len(in.Overrides) > 0 {
				overrides = make(components.Overrides, len(in.Overrides))
				for slotKey, raw := range in.Overrides {
					var s string
					if err := json.Unmarshal(raw, &s); err == nil {
						overrides[slotKey] = s
						continue
					}
					if err := validateStrictRawObject(raw, overrideKnown); err != nil {
						return errResult(err)
					}
					var obj map[string]any
					if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
						return errMsgResult(fmt.Sprintf("overrides[%q] must be a string or slot override object", slotKey))
					}
					if err := validatePatchClassBounds(obj); err != nil {
						return errResult(err)
					}
					if styleOrder := types.ExtractNestedObjectKeys(raw, "styles"); len(styleOrder) > 0 {
						obj["__styleOrder"] = styleOrder
					}
					if attrOrder := types.ExtractNestedObjectKeys(raw, "attrs"); len(attrOrder) > 0 {
						obj["__attrOrder"] = attrOrder
					}
					overrides[slotKey] = obj
				}
			}
			res, err := a.InstantiateComponent(ctx, components.InstantiateOptions{
				Component: *in.Component,
				ParentID:  in.ParentID,
				Index:     in.Index,
				Name:      in.Name,
				Overrides: overrides,
			}, "mcp")
			if err != nil {
				return errResult(err)
			}
			a.Presence.Touch(ctx, []string{res.ID}, "instantiate_component", res.Component)
			return writeResult(a, res)
		},
	)

	// 34. update_component
	compPatchKnown := []string{"name", "tag", "text", "classes", "addClasses", "removeClasses", "styles", "replaceStyles", "attrs"}
	compPatchSchema := objSchema(map[string]any{
		"name":          strProp(""),
		"tag":           strProp(""),
		"text":          strProp(""),
		"classes":       classesProp(""),
		"addClasses":    classesProp(""),
		"removeClasses": classesProp(""),
		"styles":        styleMapProp(""),
		"replaceStyles": boolProp(""),
		"attrs":         nullableStrMapProp(""),
	})
	registerTool(srv, "update_component",
		`Update a master component (via new html, or slot + patch / patches / appendHtml / removeSlot) and propagate changes to every linked instance across all pages/artboards in one undo step, preserving per-instance text, style and attribute overrides. Pass patches: [{ slot, patch }] to change several slots in one call instead of repeating the same slot. Returns slotCount and changedSlots by default — pass verbose: true to also include the full slots list.`,
		objSchema(map[string]any{
			"component": minStrProp(1, ""),
			"html":      strProp(""),
			"slot":      strProp(`Target slot, key, or layer name in master (default: "root")`),
			"patch": func() map[string]any {
				m := maps.Clone(compPatchSchema)
				m["description"] = "Changes for the layer named by slot. Unknown keys are refused (a patch keyed by slot name is a mistake: pass slot instead)"
				return m
			}(),
			"patches": arrProp(objSchema(map[string]any{
				"slot":  strProp(`Slot, key, or layer name to patch (default: "root")`),
				"patch": compPatchSchema,
			}, "patch"), intPtr(1), nil, "Batch multiple { slot, patch } items in one call so the slot list isn't echoed per edit"),
			"appendHtml": objSchema(map[string]any{
				"html":       minStrProp(1, ""),
				"parentSlot": strProp(""),
				"index":      intProp(nil, nil, ""),
			}, "html"),
			"removeSlot": strProp(""),
			"verbose":    boolProp("Include the full slots list in the response (off by default; can be 100+ entries)"),
		}, "component"),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Component  *string           `json:"component"`
				HTML       *string           `json:"html"`
				Slot       string            `json:"slot"`
				Patch      json.RawMessage   `json:"patch"`
				Patches    []json.RawMessage `json:"patches"`
				AppendHtml json.RawMessage   `json:"appendHtml"`
				RemoveSlot string            `json:"removeSlot"`
				Verbose    bool              `json:"verbose"`
			}
			known := []string{"component", "html", "slot", "patch", "patches", "appendHtml", "removeSlot", "verbose"}
			if err := decodeStrictArgs(req.Params.Arguments, known, &in); err != nil {
				return errResult(err)
			}
			if in.Component == nil || len(*in.Component) == 0 {
				return errMsgResult("component is required and cannot be empty")
			}

			var patchMap map[string]any
			if rawPresent(req.Params.Arguments, "patch") {
				if err := validateStrictRawObject(in.Patch, compPatchKnown); err != nil {
					return errResult(err)
				}
				if err := json.Unmarshal(in.Patch, &patchMap); err != nil {
					return errResult(err)
				}
				if err := validatePatchClassBounds(patchMap); err != nil {
					return errResult(err)
				}
			}

			var patchesList []components.UpdatePatchItem
			if rawPresent(req.Params.Arguments, "patches") {
				if len(in.Patches) == 0 {
					return errMsgResult("patches must have at least 1 entry")
				}
				if err := validateStrictRawObjects(in.Patches, []string{"slot", "patch"}); err != nil {
					return errResult(err)
				}
				patchesList = make([]components.UpdatePatchItem, len(in.Patches))
				for i, raw := range in.Patches {
					var it struct {
						Slot  string          `json:"slot"`
						Patch json.RawMessage `json:"patch"`
					}
					if err := json.Unmarshal(raw, &it); err != nil {
						return errResult(err)
					}
					if len(strings.TrimSpace(string(it.Patch))) == 0 || strings.TrimSpace(string(it.Patch)) == "null" {
						return errMsgResult("each patches item requires patch")
					}
					if err := validateStrictRawObject(it.Patch, compPatchKnown); err != nil {
						return errResult(err)
					}
					var pm map[string]any
					if err := json.Unmarshal(it.Patch, &pm); err != nil || pm == nil {
						return errMsgResult("patches[].patch must be an object")
					}
					if err := validatePatchClassBounds(pm); err != nil {
						return errResult(err)
					}
					patchesList[i] = components.UpdatePatchItem{
						Slot:       it.Slot,
						Patch:      pm,
						StyleOrder: types.ExtractNestedObjectKeys(it.Patch, "styles"),
						AttrOrder:  types.ExtractNestedObjectKeys(it.Patch, "attrs"),
					}
				}
			}

			var appendSpec *components.AppendHtmlSpec
			if rawPresent(req.Params.Arguments, "appendHtml") {
				if err := validateStrictRawObject(in.AppendHtml, []string{"html", "parentSlot", "index"}); err != nil {
					return errResult(err)
				}
				var sp struct {
					HTML       *string `json:"html"`
					ParentSlot string  `json:"parentSlot"`
					Index      *int    `json:"index"`
				}
				if err := json.Unmarshal(in.AppendHtml, &sp); err != nil {
					return errResult(err)
				}
				if sp.HTML == nil || len(*sp.HTML) == 0 {
					return errMsgResult("appendHtml.html is required and cannot be empty")
				}
				appendSpec = &components.AppendHtmlSpec{
					HTML:       *sp.HTML,
					ParentSlot: sp.ParentSlot,
					Index:      sp.Index,
				}
			}

			res, err := a.UpdateComponent(ctx, components.UpdateOptions{
				Component:  *in.Component,
				HTML:       in.HTML,
				Slot:       in.Slot,
				Patch:      patchMap,
				StyleOrder: types.ExtractNestedObjectKeys(in.Patch, "styles"),
				AttrOrder:  types.ExtractNestedObjectKeys(in.Patch, "attrs"),
				Patches:    patchesList,
				AppendHtml: appendSpec,
				RemoveSlot: in.RemoveSlot,
				Verbose:    in.Verbose,
			}, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, res)
		},
	)

	// 35. delete_component
	registerTool(srv, "delete_component",
		"Delete a component definition (by default detaches existing instances so their layers remain on the canvas).",
		objSchema(map[string]any{
			"component": minStrProp(1, ""),
			"detach":    boolProp(""),
		}, "component"),
		destructiveAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Component *string `json:"component"`
				Detach    *bool   `json:"detach"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"component", "detach"}, &in); err != nil {
				return errResult(err)
			}
			if in.Component == nil || len(*in.Component) == 0 {
				return errMsgResult("component is required and cannot be empty")
			}
			res, err := a.RemoveComponent(ctx, components.RemoveOptions{
				Component: *in.Component,
				Detach:    in.Detach,
			}, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, res)
		},
	)

	// 36. register_icons
	registerTool(srv, "register_icons",
		`Register reusable SVG icons for the open project (one undo step). Once registered, write_html can use <icon name="icon-name" /> anywhere (repeating cards, nav items) without repeating inline <svg> markup. Icons are strictly sanitised (SVG shapes + presentation attrs only; no scripts, href, or url()).`,
		objSchema(map[string]any{
			"icons": arrProp(objSchema(map[string]any{
				"name": minStrProp(1, ""),
				"svg":  minStrProp(1, ""),
			}, "name", "svg"), intPtr(1), nil, "Batch list of { name, svg } icons to register"),
			"name":    strProp("Single icon name (alternative to icons array)"),
			"svg":     strProp("Single <svg>...</svg> markup (alternative to icons array)"),
			"replace": boolProp("Replace the entire project icon registry instead of merging"),
		}),
		writeAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Icons   []json.RawMessage `json:"icons"`
				Name    string            `json:"name"`
				SVG     string            `json:"svg"`
				Replace bool              `json:"replace"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"icons", "name", "svg", "replace"}, &in); err != nil {
				return errResult(err)
			}
			var iconsList []designsystem.IconInput
			if rawPresent(req.Params.Arguments, "icons") {
				if len(in.Icons) == 0 {
					return errMsgResult("icons must have at least 1 entry when provided")
				}
				if err := validateStrictRawObjects(in.Icons, []string{"name", "svg"}); err != nil {
					return errResult(err)
				}
				iconsList = make([]designsystem.IconInput, len(in.Icons))
				for i, raw := range in.Icons {
					var ic struct {
						Name *string `json:"name"`
						SVG  *string `json:"svg"`
					}
					if err := json.Unmarshal(raw, &ic); err != nil {
						return errResult(err)
					}
					if ic.Name == nil || len(*ic.Name) == 0 || ic.SVG == nil || len(*ic.SVG) == 0 {
						return errMsgResult("each icon requires non-empty name and svg")
					}
					iconsList[i] = designsystem.IconInput{Name: *ic.Name, SVG: *ic.SVG}
				}
			}
			res, err := a.RegisterIcons(ctx, designsystem.RegisterIconsOptions{
				Icons:   iconsList,
				Name:    in.Name,
				SVG:     in.SVG,
				Replace: in.Replace,
			}, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, res)
		},
	)

	// 37. list_icons
	registerTool(srv, "list_icons",
		"List registered SVG icons in the open project (name, viewBox, shape count).",
		emptySchema(),
		readAnnotations,
		func(_ context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			if err := decodeStrictArgs(req.Params.Arguments, nil, nil); err != nil {
				return errResult(err)
			}
			return textResult(a.DesignSystem.ListIcons(a.PublishedState()))
		},
	)

	// 38. delete_icon
	registerTool(srv, "delete_icon",
		"Remove a registered SVG icon from the project's icon registry (one undo step).",
		objSchema(map[string]any{"name": minStrProp(1, "")}, "name"),
		destructiveAnnotations,
		func(ctx context.Context, req *sdkmcp.CallToolRequest) (*sdkmcp.CallToolResult, error) {
			var in struct {
				Name *string `json:"name"`
			}
			if err := decodeStrictArgs(req.Params.Arguments, []string{"name"}, &in); err != nil {
				return errResult(err)
			}
			if in.Name == nil || len(*in.Name) == 0 {
				return errMsgResult("name is required and cannot be empty")
			}
			res, err := a.DeleteIcon(ctx, *in.Name, "mcp")
			if err != nil {
				return errResult(err)
			}
			return writeResult(a, res)
		},
	)
}

func validatePatchClassBounds(m map[string]any) error {
	for _, key := range []string{"classes", "addClasses", "removeClasses"} {
		if arr, ok := m[key].([]any); ok && len(arr) > 12 {
			return fmt.Errorf("%s may have at most 12 entries", key)
		}
	}
	return nil
}
