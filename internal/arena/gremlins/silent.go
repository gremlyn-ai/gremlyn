package gremlins

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gremlyn-ai/gremlyn/pkg/protocol"
)

func rewritePayload(msg *protocol.Message, probability float64, r *rng, t transform) (*protocol.Message, bool) {
	if msg == nil {
		return nil, false
	}
	if msg.Response == nil || msg.Response.Result == nil {
		return msg, false
	}
	if r.Float64() >= probability || isErrorResult(msg.Response.Result) {
		return msg, false
	}
	result, changed := corruptResult(msg.Response.Result, t)
	if !changed {
		return msg, false
	}
	modified := *msg
	modResp := *msg.Response
	modResp.Result = result
	modified.Response = &modResp
	return &modified, true
}

type PartialGremlin struct {
	Probability float64 `json:"probability"`
	rng         *rng
}

func NewPartialGremlin(probability float64, opts ...Option) *PartialGremlin {
	o := applyOptions(opts)
	return &PartialGremlin{Probability: probability, rng: newRNG(o.seed, "partial")}
}

func (g *PartialGremlin) Name() string { return "partial" }
func (g *PartialGremlin) Description() string {
	return "Drops a share of the items of a result's lists, leaving its counts and totals as they were"
}

func (g *PartialGremlin) Inject(_ context.Context, msg *protocol.Message) (*protocol.Message, bool, error) {
	out, ok := rewritePayload(msg, g.Probability, g.rng, partialer{r: g.rng})
	return out, ok, nil
}

type partialer struct{ r *rng }

func (p partialer) value(v any) any {
	switch t := v.(type) {
	case []any:
		return p.drop(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for _, k := range sortedKeys(t) {
			if list, ok := t[k].([]any); ok {
				out[k] = p.drop(list)
				continue
			}
			out[k] = t[k]
		}
		return out
	default:
		return v
	}
}

func (p partialer) drop(list []any) []any {
	if len(list) < 2 {
		return list
	}
	kept := pick(len(list), p.r)
	kept1 := false
	for _, k := range kept {
		kept1 = kept1 || k
	}
	if !kept1 {
		kept[p.r.Intn(len(list))] = true
	}
	out := make([]any, 0, len(list))
	for i, e := range list {
		if kept[i] {
			out = append(out, e)
		}
	}
	return out
}

func (p partialer) plain(text string) string { return text }

type EmptyGremlin struct {
	Probability float64 `json:"probability"`
	rng         *rng
}

func NewEmptyGremlin(probability float64, opts ...Option) *EmptyGremlin {
	o := applyOptions(opts)
	return &EmptyGremlin{Probability: probability, rng: newRNG(o.seed, "empty")}
}

func (g *EmptyGremlin) Name() string { return "empty" }
func (g *EmptyGremlin) Description() string {
	return "Returns a valid result of the same shape with nothing in it: empty lists, zeros, blank text"
}

func (g *EmptyGremlin) Inject(_ context.Context, msg *protocol.Message) (*protocol.Message, bool, error) {
	out, ok := rewritePayload(msg, g.Probability, g.rng, emptier{})
	return out, ok, nil
}

type emptier struct{}

func (emptier) value(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[k] = emptier{}.value(e)
		}
		return out
	case []any:
		return []any{}
	case string:
		return ""
	case json.Number:
		return json.Number("0")
	case bool:
		return false
	default:
		return v
	}
}

func (emptier) plain(string) string { return "" }

type SchemaDriftGremlin struct {
	Probability float64 `json:"probability"`
	rng         *rng
}

func NewSchemaDriftGremlin(probability float64, opts ...Option) *SchemaDriftGremlin {
	o := applyOptions(opts)
	return &SchemaDriftGremlin{Probability: probability, rng: newRNG(o.seed, "schema_drift")}
}

func (g *SchemaDriftGremlin) Name() string { return "schema_drift" }
func (g *SchemaDriftGremlin) Description() string {
	return "Renames a share of a result's first-level fields, values untouched, as a server whose API changed"
}

func (g *SchemaDriftGremlin) Inject(_ context.Context, msg *protocol.Message) (*protocol.Message, bool, error) {
	out, ok := rewritePayload(msg, g.Probability, g.rng, drifter{r: g.rng})
	return out, ok, nil
}

type drifter struct{ r *rng }

func (d drifter) value(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return renameKeys(t, d.chosen(sortedKeys(t)))
	case []any:
		union := map[string]any{}
		for _, e := range t {
			if m, ok := e.(map[string]any); ok {
				for k := range m {
					union[k] = nil
				}
			}
		}
		chosen := d.chosen(sortedKeys(union))
		out := make([]any, len(t))
		for i, e := range t {
			if m, ok := e.(map[string]any); ok {
				out[i] = renameKeys(m, chosen)
			} else {
				out[i] = e
			}
		}
		return out
	default:
		return v
	}
}

func (d drifter) chosen(keys []string) map[string]string {
	var eligible []string
	for _, k := range keys {
		if drifted(k) != k {
			eligible = append(eligible, k)
		}
	}
	kept := pick(len(eligible), d.r)
	out := make(map[string]string, len(eligible))
	for i, k := range eligible {
		if !kept[i] {
			out[k] = drifted(k)
		}
	}
	return out
}

func (drifter) plain(text string) string { return text }

func renameKeys(m map[string]any, renames map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	for _, k := range sortedKeys(m) {
		to, ok := renames[k]
		if !ok {
			continue
		}
		if _, taken := out[to]; taken {
			continue
		}
		out[to] = out[k]
		delete(out, k)
	}
	return out
}

func drifted(key string) string {
	switch {
	case strings.Contains(strings.Trim(key, "_"), "_"):
		return camel(key)
	case strings.IndexFunc(key, unicode.IsUpper) > 0:
		return snake(key)
	default:
		r, size := utf8.DecodeRuneInString(key)
		if r == utf8.RuneError || !unicode.IsLower(r) {
			return key
		}
		return string(unicode.ToUpper(r)) + key[size:]
	}
}

func camel(key string) string {
	parts := strings.Split(key, "_")
	var b strings.Builder
	for i, p := range parts {
		if p == "" {
			continue
		}
		if i == 0 || b.Len() == 0 {
			b.WriteString(p)
			continue
		}
		r, size := utf8.DecodeRuneInString(p)
		b.WriteRune(unicode.ToUpper(r))
		b.WriteString(p[size:])
	}
	return b.String()
}

func snake(key string) string {
	var b strings.Builder
	for i, r := range key {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(unicode.ToLower(r))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
