// Package icons validates, sanitizes, and expands reusable SVG icon assets.
package icons

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/rocketonthemoon/weft/internal/htmlimport"
	"github.com/rocketonthemoon/weft/internal/model"
	"github.com/rocketonthemoon/weft/internal/types"
)

const MaxIcons = 200

var reUnsafeSVGMarkup = regexp.MustCompile(`(?i)<script\b|on[a-z]+\s*=|javascript:|url\s*\(|<\s*(?:use|a|image|foreignobject)\b`)

func layerSpecToMap(sp types.LayerSpec) map[string]any {
	children := make([]any, len(sp.Children))
	for i, c := range sp.Children {
		children[i] = layerSpecToMap(c)
	}
	return map[string]any{
		"tag":          sp.Tag,
		"attrs":        sp.Attrs,
		"__attrOrder":  sp.AttrOrder,
		"styles":       sp.Styles,
		"__styleOrder": sp.StyleOrder,
		"children":     children,
	}
}

// ParseSvgIcon parses and strictly sanitizes a raw `<svg>...</svg>` string into a reusable Icon asset.
func ParseSvgIcon(rawName, svgMarkup string) (types.Icon, error) {
	name := strings.TrimSpace(rawName)
	if !model.IconNameRe.MatchString(name) {
		return types.Icon{}, model.NewHttpError(400, fmt.Sprintf(`Icon names use letters, digits, - or _ (got "%s")`, name))
	}
	markup := strings.TrimSpace(svgMarkup)
	if markup == "" {
		return types.Icon{}, model.NewHttpError(400, fmt.Sprintf(`Icon "%s": SVG markup cannot be empty`, name))
	}
	if reUnsafeSVGMarkup.MatchString(markup) {
		return types.Icon{}, model.NewHttpError(400, fmt.Sprintf(`Icon "%s": unsafe SVG construct is not allowed`, name))
	}
	specs, warnings := htmlimport.HTMLToSpecs(markup)
	if len(warnings) > 0 {
		return types.Icon{}, model.NewHttpError(400, fmt.Sprintf(`Icon "%s": %s`, name, warnings[0]))
	}
	if len(specs) != 1 || strings.ToLower(specs[0].Tag) != "svg" {
		return types.Icon{}, model.NewHttpError(400, fmt.Sprintf(`Icon "%s": markup must have a single root <svg> element`, name))
	}
	cleanRoot, err := model.SanitizeSvgSpecNode(layerSpecToMap(specs[0]), fmt.Sprintf(`Icon "%s"`, name))
	if err != nil {
		return types.Icon{}, err
	}
	if len(cleanRoot.Children) == 0 {
		return types.Icon{}, model.NewHttpError(400, fmt.Sprintf(`Icon "%s": <svg> must contain at least one shape`, name))
	}
	attrs := cleanRoot.Attrs
	if attrs == nil {
		attrs = types.StyleMap{}
	}
	icon := types.Icon{
		Name:      name,
		ViewBox:   attrs["viewBox"],
		Attrs:     attrs,
		AttrOrder: cleanRoot.AttrOrder,
		Children:  cleanRoot.Children,
	}
	if len(cleanRoot.Styles) > 0 {
		icon.Styles = cleanRoot.Styles
		icon.StyleOrder = cleanRoot.StyleOrder
	}
	return icon, nil
}

func iconNodeToLayerSpec(node types.IconNode, defaultName string) types.LayerSpec {
	styles := map[string]any{}
	for k, v := range node.Styles {
		styles[k] = v
	}
	attrs := map[string]any{}
	for k, v := range node.Attrs {
		attrs[k] = v
	}
	children := make([]types.LayerSpec, len(node.Children))
	for i, c := range node.Children {
		def := c.Tag
		if len(def) > 0 {
			def = strings.ToUpper(def[:1]) + def[1:]
		}
		children[i] = iconNodeToLayerSpec(c, def)
	}
	return types.LayerSpec{
		Tag:        node.Tag,
		Name:       model.CleanName(defaultName, node.Tag),
		Text:       "",
		Styles:     styles,
		StyleOrder: slices.Clone(node.StyleOrder),
		Attrs:      attrs,
		AttrOrder:  slices.Clone(node.AttrOrder),
		Children:   children,
	}
}

func iconToLayerSpec(asset types.Icon, defaultName string) types.LayerSpec {
	styles := map[string]any{}
	for k, v := range asset.Styles {
		styles[k] = v
	}
	attrs := map[string]any{}
	for k, v := range asset.Attrs {
		attrs[k] = v
	}
	children := make([]types.LayerSpec, len(asset.Children))
	for i, c := range asset.Children {
		def := c.Tag
		if len(def) > 0 {
			def = strings.ToUpper(def[:1]) + def[1:]
		}
		children[i] = iconNodeToLayerSpec(c, def)
	}
	return types.LayerSpec{
		Tag:        "svg",
		Name:       model.CleanName(defaultName, "SVG"),
		Text:       "",
		Styles:     styles,
		StyleOrder: slices.Clone(asset.StyleOrder),
		Attrs:      attrs,
		AttrOrder:  slices.Clone(asset.AttrOrder),
		Children:   children,
	}
}

// ExpandIconAsset expands an `<icon name="..." />` instance spec using its registered Icon asset.
func ExpandIconAsset(asset types.Icon, instanceSpec *types.LayerSpec) types.LayerSpec {
	name := asset.Name
	if instanceSpec != nil && instanceSpec.Name != "" {
		name = instanceSpec.Name
	}
	expanded := iconToLayerSpec(asset, name)
	if instanceSpec == nil {
		return expanded
	}
	if len(instanceSpec.Styles) > 0 {
		seen := map[string]bool{}
		for _, k := range expanded.StyleOrder {
			seen[k] = true
		}
		for _, k := range types.OrderedAnyKeys(instanceSpec.Styles, instanceSpec.StyleOrder) {
			if !seen[k] {
				seen[k] = true
				expanded.StyleOrder = append(expanded.StyleOrder, k)
			}
			expanded.Styles[k] = instanceSpec.Styles[k]
		}
	}
	if len(instanceSpec.Classes) > 0 {
		if clean, err := model.CleanClassList(instanceSpec.Classes); err == nil {
			expanded.Classes = clean
		}
	}
	if len(instanceSpec.Attrs) > 0 {
		overrideAttrs := map[string]any{}
		for k, v := range instanceSpec.Attrs {
			if k == "name" {
				continue
			}
			overrideAttrs[k] = v
		}
		if len(overrideAttrs) > 0 {
			base := types.StyleMap{}
			for k, v := range expanded.Attrs {
				base[k] = fmt.Sprint(v)
			}
			var ovOrder []string
			for _, k := range types.OrderedAnyKeys(instanceSpec.Attrs, instanceSpec.AttrOrder) {
				if k != "name" {
					ovOrder = append(ovOrder, k)
				}
			}
			if merged, attrOrder, err := model.MergeAttrsOrdered(base, expanded.AttrOrder, overrideAttrs, ovOrder, "svg"); err == nil {
				next := make(map[string]any, len(merged))
				for k, v := range merged {
					next[k] = v
				}
				expanded.Attrs = next
				expanded.AttrOrder = attrOrder
			}
		}
	}
	return expanded
}

// ExpandIconSpecs recursively expands `<icon>` specs across a parsed HTML spec tree.
// Unknown icons are skipped with a warning (consistent with write_html leniency).
func ExpandIconSpecs(specs []types.LayerSpec, iconsMap map[string]types.Icon, warnings *[]string) []types.LayerSpec {
	var walkList func(list []types.LayerSpec) []types.LayerSpec
	walkList = func(list []types.LayerSpec) []types.LayerSpec {
		out := make([]types.LayerSpec, 0, len(list))
		for _, sp := range list {
			if sp.Tag == "icon" {
				iconName := strings.TrimSpace(sp.IconName)
				var asset types.Icon
				var ok bool
				if iconName != "" && iconsMap != nil {
					asset, ok = iconsMap[iconName]
				}
				if !ok {
					if warnings != nil {
						namePart := ""
						if iconName != "" {
							namePart = fmt.Sprintf(` name="%s"`, iconName)
						}
						*warnings = append(*warnings, fmt.Sprintf(`<icon%s> isn't registered; register it with register_icons first. Skipped`, namePart))
					}
					continue
				}
				spCopy := sp
				spCopy.Styles = maps.Clone(sp.Styles)
				spCopy.StyleOrder = slices.Clone(sp.StyleOrder)
				spCopy.Attrs = maps.Clone(sp.Attrs)
				spCopy.AttrOrder = slices.Clone(sp.AttrOrder)
				out = append(out, ExpandIconAsset(asset, &spCopy))
				continue
			}
			next := sp
			next.StyleOrder = slices.Clone(sp.StyleOrder)
			next.AttrOrder = slices.Clone(sp.AttrOrder)
			next.Children = walkList(sp.Children)
			out = append(out, next)
		}
		return out
	}
	return walkList(specs)
}
