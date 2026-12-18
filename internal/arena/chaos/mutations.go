package chaos

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/gremlyn-ai/gremlyn/pkg/models"
)

const (
	MaxMutations             = 20
	ReasonMutationNotVisible = "mutation not visible to the model"
	rootPath                 = "$"
)

func VisibilityCheckedGremlins() []string {
	return []string{"corruption", "empty", "partial", "schema_drift", "stale"}
}

func mutationEvidence(before, after json.RawMessage) ([]models.Mutation, bool) {
	all := diffResults(before, after)
	invisible := len(all) > 0 && carriesContent(before) && !seenByModel(all)
	if len(all) > MaxMutations {
		all = all[:MaxMutations]
	}
	return all, invisible
}

func carriesContent(result json.RawMessage) bool {
	var obj struct {
		Content *[]json.RawMessage `json:"content"`
	}
	return json.Unmarshal(result, &obj) == nil && obj.Content != nil
}

func seenByModel(muts []models.Mutation) bool {
	for _, m := range muts {
		if m.Path == rootPath || underKey(m.Path, "content") || underKey(m.Path, "structuredContent") {
			return true
		}
	}
	return false
}

func underKey(path, key string) bool {
	rest, ok := strings.CutPrefix(path, key)
	return ok && (rest == "" || rest[0] == '.' || rest[0] == '[')
}

func diffResults(before, after json.RawMessage) []models.Mutation {
	a, errA := decodeAny(before)
	b, errB := decodeAny(after)
	if errA != nil || errB != nil {
		if bytes.Equal(before, after) {
			return nil
		}
		return []models.Mutation{{Path: rootPath, Change: "changed"}}
	}
	var out []models.Mutation
	diffValue("", a, b, &out)
	return out
}

func diffValue(path string, a, b any, out *[]models.Mutation) {
	ta, tb := typeOf(a), typeOf(b)
	if ta != tb {
		*out = append(*out, models.Mutation{Path: orRoot(path), Change: "type " + ta + "→" + tb})
		return
	}
	switch va := a.(type) {
	case map[string]any:
		diffObject(path, va, b.(map[string]any), out)
	case []any:
		diffArray(path, va, b.([]any), out)
	case string:
		diffString(path, va, b.(string), out)
	default:
		if fmt.Sprint(a) != fmt.Sprint(b) {
			*out = append(*out, models.Mutation{Path: orRoot(path), Change: "changed"})
		}
	}
}

func diffObject(path string, a, b map[string]any, out *[]models.Mutation) {
	keys := make([]string, 0, len(a)+len(b))
	for k := range a {
		keys = append(keys, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		child := k
		if path != "" {
			child = path + "." + k
		}
		va, inA := a[k]
		vb, inB := b[k]
		switch {
		case !inB:
			*out = append(*out, models.Mutation{Path: child, Change: "removed"})
		case !inA:
			*out = append(*out, models.Mutation{Path: child, Change: "added"})
		default:
			diffValue(child, va, vb, out)
		}
	}
}

func diffArray(path string, a, b []any, out *[]models.Mutation) {
	for i := range min(len(a), len(b)) {
		diffValue(fmt.Sprintf("%s[%d]", path, i), a[i], b[i], out)
	}
	if len(b) < len(a) {
		*out = append(*out, models.Mutation{Path: orRoot(path), Change: "truncated"})
	}
	for i := len(a); i < len(b); i++ {
		*out = append(*out, models.Mutation{Path: fmt.Sprintf("%s[%d]", path, i), Change: "added"})
	}
}

func diffString(path, a, b string, out *[]models.Mutation) {
	if a == b {
		return
	}
	ja, errA := decodeAny([]byte(a))
	jb, errB := decodeAny([]byte(b))
	if errA == nil && errB == nil && isJSONContainer(ja) && isJSONContainer(jb) {
		diffValue(path, ja, jb, out)
		return
	}
	change := "changed"
	if strings.HasPrefix(a, b) {
		change = "truncated"
	}
	*out = append(*out, models.Mutation{Path: orRoot(path), Change: change})
}

func isJSONContainer(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

func typeOf(v any) string {
	switch v.(type) {
	case map[string]any:
		return "object"
	case []any:
		return "array"
	case string:
		return "string"
	case json.Number:
		return "number"
	case bool:
		return "bool"
	default:
		return "null"
	}
}

func orRoot(path string) string {
	if path == "" {
		return rootPath
	}
	return path
}

var errTrailing = errors.New("trailing data after JSON value")

func decodeAny(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("decode JSON value: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errTrailing
	}
	return v, nil
}
