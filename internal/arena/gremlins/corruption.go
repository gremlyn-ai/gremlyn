package gremlins

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gremlyn-ai/gremlyn/pkg/protocol"
)

type CorruptionMode string

const (
	CorruptionModeMissingFields CorruptionMode = "missing_fields"
	CorruptionModeWrongTypes    CorruptionMode = "wrong_types"
	CorruptionModeTruncated     CorruptionMode = "truncated"
)

func (m CorruptionMode) valid() bool {
	switch m {
	case CorruptionModeMissingFields, CorruptionModeWrongTypes, CorruptionModeTruncated:
		return true
	}
	return false
}

type CorruptionGremlin struct {
	Mode CorruptionMode `json:"mode"`
	Placed
	Probability float64 `json:"probability"`
	rng         *rng
}

func NewCorruptionGremlin(mode CorruptionMode, probability float64, opts ...Option) *CorruptionGremlin {
	o := applyOptions(opts)
	return &CorruptionGremlin{
		Mode:        mode,
		Probability: probability,
		rng:         newRNG(o.seed, "corruption"),
	}
}
func (g *CorruptionGremlin) Name() string { return "corruption" }
func (g *CorruptionGremlin) Description() string {
	return "Corrupts the payload of MCP tool results (missing fields, wrong types, truncated)"
}

func (g *CorruptionGremlin) Inject(_ context.Context, msg *protocol.Message) (*protocol.Message, bool, error) {
	if msg == nil {
		return nil, false, nil
	}

	if msg.Response == nil || msg.Response.Result == nil {
		return msg, false, nil
	}

	if g.rng.Float64() >= g.Probability {
		return msg, false, nil
	}

	if !g.Mode.valid() {
		return msg, false, nil
	}

	result, changed := corruptResult(msg.Response.Result, corrupter{mode: g.Mode, r: g.rng})
	if !changed {
		return msg, false, nil
	}

	modified := *msg
	modResp := *msg.Response
	modResp.Result = g.place(result)
	modified.Response = &modResp
	return &modified, true, nil
}

type corrupter struct {
	mode CorruptionMode
	r    *rng
}

type transform interface {
	value(v any) any
	plain(text string) string
}

func corruptResult(data json.RawMessage, c transform) (json.RawMessage, bool) {
	var obj map[string]json.RawMessage
	if json.Unmarshal(data, &obj) != nil || obj == nil {
		return corruptWhole(data, c)
	}
	parts, hasContent := contentParts(obj)
	structured, hasStructured := structuredContent(obj)
	if !hasContent && !hasStructured {
		return corruptWhole(data, c)
	}

	changed := false
	var mutated any
	if hasStructured {
		mutated = c.value(structured)
		if !reflect.DeepEqual(mutated, structured) {
			enc, err := encodeJSON(mutated)
			if err != nil {
				return data, false
			}
			obj["structuredContent"] = enc
			changed = true
		}
	}

	partsChanged := false
	for _, part := range parts {
		text, ok := textOf(part)
		if !ok {
			continue
		}
		next, ok := transformText(c, text, structured, mutated, hasStructured)
		if !ok {
			continue
		}
		enc, err := encodeJSON(next)
		if err != nil {
			return data, false
		}
		part["text"] = enc
		partsChanged = true
	}
	if partsChanged {
		enc, err := encodeJSON(parts)
		if err != nil {
			return data, false
		}
		obj["content"] = enc
		changed = true
	}
	if !changed {
		return data, false
	}
	out, err := encodeJSON(obj)
	if err != nil {
		return data, false
	}
	return out, true
}

func corruptWhole(data json.RawMessage, c transform) (json.RawMessage, bool) {
	v, err := decodeJSON(data)
	if err != nil {
		return data, false
	}
	mutated := c.value(v)
	if reflect.DeepEqual(mutated, v) {
		return data, false
	}
	out, err := encodeJSON(mutated)
	if err != nil {
		return data, false
	}
	return out, true
}

func transformText(c transform, text string, structured, mutated any, hasStructured bool) (string, bool) {
	v, err := decodeJSON([]byte(text))
	if err != nil || !isContainer(v) {
		next := c.plain(text)
		return next, next != text
	}
	nv := mutated
	if !hasStructured || !reflect.DeepEqual(v, structured) {
		nv = c.value(v)
	}
	if reflect.DeepEqual(nv, v) {
		return text, false
	}
	enc, err := encodeJSON(nv)
	if err != nil {
		return text, false
	}
	return string(enc), true
}

func (c corrupter) value(v any) any {
	switch c.mode {
	case CorruptionModeMissingFields:
		return eachObject(v, func(m map[string]any) map[string]any { return dropKeys(m, c.r) })
	case CorruptionModeWrongTypes:
		return eachObject(v, func(m map[string]any) map[string]any { return swapTypes(m, c.r) })
	case CorruptionModeTruncated:
		return truncate(v)
	default:
		return v
	}
}

func (c corrupter) plain(text string) string {
	if c.mode == CorruptionModeTruncated {
		return halfRunes(text)
	}
	lines := strings.Split(text, "\n")
	kept := pick(len(lines), c.r)
	out := make([]string, 0, len(lines))
	for i, l := range lines {
		if kept[i] {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func eachObject(v any, f func(map[string]any) map[string]any) any {
	switch t := v.(type) {
	case map[string]any:
		return f(t)
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			if m, ok := e.(map[string]any); ok {
				out[i] = f(m)
			} else {
				out[i] = e
			}
		}
		return out
	default:
		return v
	}
}

func pick(n int, r *rng) []bool {
	kept := make([]bool, n)
	hit := false
	for i := range kept {
		kept[i] = r.Float64() >= 0.5
		hit = hit || !kept[i]
	}
	if !hit && n > 0 {
		kept[r.Intn(n)] = false
	}
	return kept
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func dropKeys(m map[string]any, r *rng) map[string]any {
	keys := sortedKeys(m)
	kept := pick(len(keys), r)
	out := make(map[string]any, len(m))
	for i, k := range keys {
		if kept[i] {
			out[k] = m[k]
		}
	}
	return out
}

func swapTypes(m map[string]any, r *rng) map[string]any {
	var eligible []string
	for _, k := range sortedKeys(m) {
		if m[k] != nil {
			eligible = append(eligible, k)
		}
	}
	kept := pick(len(eligible), r)
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	for i, k := range eligible {
		if !kept[i] {
			out[k] = swapped(m[k])
		}
	}
	return out
}

func swapped(v any) any {
	switch t := v.(type) {
	case json.Number:
		return t.String()
	case string:
		if _, err := strconv.ParseFloat(t, 64); err == nil {
			return json.Number(t)
		}
		return json.Number(strconv.Itoa(utf8.RuneCountInString(t)))
	case bool:
		return strconv.FormatBool(t)
	default:
		enc, err := encodeJSON(t)
		if err != nil {
			return ""
		}
		return string(enc)
	}
}

func truncate(v any) any {
	switch t := v.(type) {
	case string:
		return halfRunes(t)
	case []any:
		return slices.Clone(t[:len(t)/2])
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = truncate(e)
		}
		return out
	default:
		return v
	}
}

func halfRunes(s string) string {
	r := []rune(s)
	return string(r[:len(r)/2])
}

func isContainer(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

func contentParts(obj map[string]json.RawMessage) ([]map[string]json.RawMessage, bool) {
	var parts []map[string]json.RawMessage
	if json.Unmarshal(obj["content"], &parts) != nil || parts == nil {
		return nil, false
	}
	return parts, true
}

func structuredContent(obj map[string]json.RawMessage) (any, bool) {
	raw, ok := obj["structuredContent"]
	if !ok {
		return nil, false
	}
	v, err := decodeJSON(raw)
	if err != nil || !isContainer(v) {
		return nil, false
	}
	return v, true
}

func textOf(part map[string]json.RawMessage) (string, bool) {
	var kind, text string
	if json.Unmarshal(part["type"], &kind) != nil || kind != "text" {
		return "", false
	}
	if json.Unmarshal(part["text"], &text) != nil {
		return "", false
	}
	return text, true
}

func decodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("decode JSON value: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errTrailingData
	}
	return v, nil
}

var errTrailingData = errors.New("trailing data after JSON value")

func encodeJSON(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encode JSON value: %w", err)
	}
	return json.RawMessage(bytes.TrimSuffix(b.Bytes(), []byte("\n"))), nil
}
