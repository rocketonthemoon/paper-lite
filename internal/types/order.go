package types

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
)

// OrderedKeys returns map keys with any keys listed in order first (in their
// given order, deduplicated, filtered to keys present in m), followed by any
// remaining keys in m sorted lexicographically.
func OrderedKeys(m map[string]string, order []string) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	seen := make(map[string]bool, len(m))
	for _, k := range order {
		if seen[k] {
			continue
		}
		if _, ok := m[k]; ok {
			seen[k] = true
			out = append(out, k)
		}
	}
	if len(out) == len(m) {
		return out
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

// OrderedAnyKeys returns map[string]any keys with any keys listed in order
// first (deduplicated, filtered to keys present in m), followed by remaining
// keys sorted lexicographically.
func OrderedAnyKeys(m map[string]any, order []string) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	seen := make(map[string]bool, len(m))
	for _, k := range order {
		if seen[k] {
			continue
		}
		if _, ok := m[k]; ok {
			seen[k] = true
			out = append(out, k)
		}
	}
	if len(out) == len(m) {
		return out
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

// MergeKeyOrder computes the JS-semantics insertion order after patching
// base (with baseOrder) with patch (with patchOrder) producing finalMap:
//   - keys already in base keep their existing position if still in finalMap
//   - newly added keys from patchOrder (not in baseOrder) are appended in patchOrder
//   - deleted keys absent from finalMap are dropped
//   - any unexpected keys remaining in finalMap are appended sorted.
func MergeKeyOrder(baseOrder, patchOrder []string, finalMap map[string]string) []string {
	if len(finalMap) == 0 {
		return nil
	}
	out := make([]string, 0, len(finalMap))
	seen := make(map[string]bool, len(finalMap))
	for _, k := range baseOrder {
		if seen[k] {
			continue
		}
		if _, ok := finalMap[k]; ok {
			seen[k] = true
			out = append(out, k)
		}
	}
	for _, k := range patchOrder {
		if seen[k] {
			continue
		}
		if _, ok := finalMap[k]; ok {
			seen[k] = true
			out = append(out, k)
		}
	}
	if len(out) == len(finalMap) {
		return out
	}
	var rest []string
	for k := range finalMap {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	return append(out, rest...)
}

// OrderedStringMap serializes a string map as a JSON object preserving Order.
type OrderedStringMap struct {
	Values map[string]string
	Order  []string
}

// MarshalJSON implements json.Marshaler preserving insertion key order.
func (m OrderedStringMap) MarshalJSON() ([]byte, error) {
	keys := OrderedKeys(m.Values, m.Order)
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		vb, err := json.Marshal(m.Values[k])
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// UnmarshalJSON decodes a JSON object while capturing its key order.
func (m *OrderedStringMap) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		m.Values = nil
		m.Order = nil
		return nil
	}
	var vals map[string]string
	if err := json.Unmarshal(trimmed, &vals); err != nil {
		return err
	}
	m.Values = vals
	m.Order = ExtractObjectKeys(trimmed)
	return nil
}

// OrderedAnyMap serializes a map[string]any as a JSON object preserving Order.
type OrderedAnyMap struct {
	Values map[string]any
	Order  []string
}

// MarshalJSON implements json.Marshaler preserving insertion key order.
func (m OrderedAnyMap) MarshalJSON() ([]byte, error) {
	keys := OrderedAnyKeys(m.Values, m.Order)
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		vb, err := json.Marshal(m.Values[k])
		if err != nil {
			return nil, err
		}
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(vb)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

// ExtractObjectKeys reads a JSON object from raw bytes and returns its top-level
// keys in appearance order (keeping the first slot if duplicate keys appear).
func ExtractObjectKeys(raw []byte) []string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil
	}
	var keys []string
	seen := map[string]bool{}
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return keys
		}
		k, ok := ktok.(string)
		if !ok {
			return keys
		}
		var sink json.RawMessage
		if err := dec.Decode(&sink); err != nil {
			return keys
		}
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	if _, err := dec.Token(); err != nil {
		return keys
	}
	return keys
}

// ExtractNestedObjectKeys navigates nested object keys along path and returns
// the key order of the final JSON object.
func ExtractNestedObjectKeys(raw []byte, path ...string) []string {
	cur := bytes.TrimSpace(raw)
	if len(cur) == 0 || bytes.Equal(cur, []byte("null")) {
		return nil
	}
	for _, p := range path {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(cur, &obj); err != nil {
			return nil
		}
		next, ok := obj[p]
		if !ok {
			return nil
		}
		cur = bytes.TrimSpace(next)
		if len(cur) == 0 || bytes.Equal(cur, []byte("null")) {
			return nil
		}
	}
	return ExtractObjectKeys(cur)
}

// ExtractNestedObjectKeysMap navigates along path to an object whose values are
// objects (e.g. `classes` in update_root_css) and returns each child object's key order.
func ExtractNestedObjectKeysMap(raw []byte, path ...string) map[string][]string {
	cur := bytes.TrimSpace(raw)
	if len(cur) == 0 || bytes.Equal(cur, []byte("null")) {
		return nil
	}
	for _, p := range path {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(cur, &obj); err != nil {
			return nil
		}
		next, ok := obj[p]
		if !ok {
			return nil
		}
		cur = bytes.TrimSpace(next)
	}
	var outer map[string]json.RawMessage
	if err := json.Unmarshal(cur, &outer); err != nil {
		return nil
	}
	out := make(map[string][]string, len(outer))
	for k, v := range outer {
		if keys := ExtractObjectKeys(v); len(keys) > 0 {
			out[k] = keys
		}
	}
	return out
}

// ExtractArrayObjectKeys extracts raw items from an array property (or root array
// if key == "") and returns ExtractNestedObjectKeys(item, nestedPath...) per element.
func ExtractArrayObjectKeys(raw []byte, key string, nestedPath ...string) [][]string {
	cur := bytes.TrimSpace(raw)
	if key != "" {
		cur = nil
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err == nil {
			cur = bytes.TrimSpace(obj[key])
		}
	}
	if len(cur) == 0 || bytes.Equal(cur, []byte("null")) {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(cur, &items); err != nil {
		return nil
	}
	out := make([][]string, len(items))
	for i, item := range items {
		out[i] = ExtractNestedObjectKeys(item, nestedPath...)
	}
	return out
}

// StringMapFromAny converts map[string]any to map[string]string and preserves order.
func StringMapFromAny(m map[string]any, order []string) (map[string]string, []string) {
	if len(m) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if v == nil {
			continue
		}
		out[k] = fmt.Sprint(v)
	}
	return out, OrderedKeys(out, order)
}
