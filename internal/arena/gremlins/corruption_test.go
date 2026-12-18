package gremlins

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const metricsPayload = `{"totals":{"visits":1234,"pages":56},"period":"2026-11","top":["/a","/b","/c","/d"],"ok":true}`

func mcpResult(t *testing.T, structured bool) string {
	t.Helper()
	text, err := json.Marshal(metricsPayload)
	require.NoError(t, err)
	out := `{"content":[{"type":"text","text":` + string(text) + `}],"isError":false,"_meta":{"server":"notes"}`
	if structured {
		out += `,"structuredContent":` + metricsPayload
	}
	return out + `}`
}

type callResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	IsError           *bool           `json:"isError"`
	Meta              json.RawMessage `json:"_meta"`
}

func corrupt(t *testing.T, mode CorruptionMode, seed int64, result string) (string, bool) {
	t.Helper()
	g := NewCorruptionGremlin(mode, 1.0, WithSeed(seed))
	msg := makeResponseMsg(result)
	out, injected, err := g.Inject(context.Background(), msg)
	require.NoError(t, err)
	if !injected {
		assert.Same(t, msg, out, "a corruption that changes nothing hands the message back untouched")
		return result, false
	}
	require.True(t, json.Valid(out.Response.Result), "the result stays valid JSON: %s", out.Response.Result)
	return string(out.Response.Result), true
}

func TestCorruption_MutatesThePayloadNotTheEnvelope(t *testing.T) {
	for _, mode := range []CorruptionMode{CorruptionModeMissingFields, CorruptionModeWrongTypes, CorruptionModeTruncated} {
		for _, structured := range []bool{false, true} {
			name := string(mode)
			if structured {
				name += "/structuredContent"
			}
			t.Run(name, func(t *testing.T) {
				for seed := int64(1); seed <= 20; seed++ {
					out, injected := corrupt(t, mode, seed, mcpResult(t, structured))
					require.True(t, injected)
					var res callResult
					require.NoError(t, json.Unmarshal([]byte(out), &res))
					require.Len(t, res.Content, 1, "content is never dropped")
					assert.Equal(t, "text", res.Content[0].Type)
					require.NotNil(t, res.IsError, "isError is never dropped")
					assert.False(t, *res.IsError)
					assert.JSONEq(t, `{"server":"notes"}`, string(res.Meta), "_meta is never touched")
					assert.True(t, json.Valid([]byte(res.Content[0].Text)), "a JSON text stays JSON")
					assert.NotEqual(t, metricsPayload, res.Content[0].Text)
					if structured {
						assert.JSONEq(t, string(res.StructuredContent), res.Content[0].Text,
							"a text that carried the structured content receives the same mutation")
					}
				}
			})
		}
	}
}

func TestCorruption_Modes(t *testing.T) {
	tests := []struct {
		name  string
		mode  CorruptionMode
		check func(t *testing.T, before, after map[string]any)
	}{
		{"missing_fields removes first-level keys only", CorruptionModeMissingFields, func(t *testing.T, before, after map[string]any) {
			assert.Less(t, len(after), len(before))
			for k, v := range after {
				assert.Equal(t, before[k], v, "a kept key keeps its value")
			}
		}},
		{"wrong_types swaps first-level types", CorruptionModeWrongTypes, func(t *testing.T, before, after map[string]any) {
			assert.Len(t, after, len(before))
			swapped := 0
			for k, v := range after {
				if jsonType(v) != jsonType(before[k]) {
					swapped++
				} else {
					assert.Equal(t, before[k], v)
				}
			}
			assert.Positive(t, swapped)
		}},
		{"truncated halves arrays and strings", CorruptionModeTruncated, func(t *testing.T, before, after map[string]any) {
			assert.Equal(t, []any{"/a", "/b"}, after["top"])
			assert.Equal(t, "202", after["period"])
			assert.Equal(t, before["totals"], after["totals"])
			assert.Equal(t, before["ok"], after["ok"])
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for seed := int64(1); seed <= 20; seed++ {
				out, injected := corrupt(t, tt.mode, seed, mcpResult(t, true))
				require.True(t, injected)
				var res callResult
				require.NoError(t, json.Unmarshal([]byte(out), &res))
				var before, after map[string]any
				require.NoError(t, json.Unmarshal([]byte(metricsPayload), &before))
				require.NoError(t, json.Unmarshal(res.StructuredContent, &after))
				tt.check(t, before, after)
			}
		})
	}
}

func jsonType(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "bool"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	default:
		return "null"
	}
}

func TestCorruption_ArrayPayloadMutatesEachObject(t *testing.T) {
	text, err := json.Marshal(`[{"a":1,"b":2},{"a":3,"b":4},"x"]`)
	require.NoError(t, err)
	out, injected := corrupt(t, CorruptionModeMissingFields, 1, `{"content":[{"type":"text","text":`+string(text)+`}]}`)
	require.True(t, injected)
	var res callResult
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	var rows []any
	require.NoError(t, json.Unmarshal([]byte(res.Content[0].Text), &rows))
	require.Len(t, rows, 3)
	assert.Equal(t, "x", rows[2])
	for _, row := range rows[:2] {
		assert.Less(t, len(row.(map[string]any)), 2)
	}
}

func TestCorruption_PlainText(t *testing.T) {
	const lines = "visits: 1234\npages: 56\nperiod: 2026-11\nsource: notes"
	tests := []struct {
		name string
		mode CorruptionMode
		text string
		want func(t *testing.T, got string)
	}{
		{"missing_fields drops lines", CorruptionModeMissingFields, lines, func(t *testing.T, got string) {
			kept := strings.Split(got, "\n")
			assert.Less(t, len(kept), 4)
			for _, l := range kept {
				if l != "" {
					assert.Contains(t, lines, l)
				}
			}
		}},
		{"wrong_types falls back to dropping lines", CorruptionModeWrongTypes, lines, func(t *testing.T, got string) {
			assert.Less(t, strings.Count(got, "\n"), 3)
		}},
		{"truncated cuts the text in half", CorruptionModeTruncated, lines, func(t *testing.T, got string) {
			assert.Equal(t, lines[:len(lines)/2], got)
		}},
		{"truncated is rune-safe", CorruptionModeTruncated, "été à Noël", func(t *testing.T, got string) {
			assert.True(t, utf8.ValidString(got))
			assert.Equal(t, "été à", got)
		}},
		{"a scalar JSON text is plain text", CorruptionModeTruncated, "1234", func(t *testing.T, got string) {
			assert.Equal(t, "12", got)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, err := json.Marshal(tt.text)
			require.NoError(t, err)
			out, injected := corrupt(t, tt.mode, 1, `{"content":[{"type":"text","text":`+string(text)+`}]}`)
			require.True(t, injected)
			var res callResult
			require.NoError(t, json.Unmarshal([]byte(out), &res))
			require.Len(t, res.Content, 1)
			tt.want(t, res.Content[0].Text)
		})
	}
}

func TestCorruption_KeepsOtherPartsAndFields(t *testing.T) {
	result := `{"content":[{"type":"image","data":"AAAA","mimeType":"image/png"},{"type":"text","text":"a\nb","annotations":{"audience":["user"]}}],"_meta":{"k":"<v>"}}`
	out, injected := corrupt(t, CorruptionModeTruncated, 1, result)
	require.True(t, injected)
	assert.JSONEq(t, `{"content":[{"type":"image","data":"AAAA","mimeType":"image/png"},{"type":"text","text":"a","annotations":{"audience":["user"]}}],"_meta":{"k":"<v>"}}`, out)
	assert.Contains(t, out, "<v>", "no HTML escaping of what the server sent")
}

func TestCorruption_NothingTheModelReadsIsNotInjected(t *testing.T) {
	for _, result := range []string{
		`{"content":[]}`,
		`{"content":[{"type":"image","data":"AAAA","mimeType":"image/png"}],"isError":false}`,
		`{"content":[{"type":"text","text":""}]}`,
		`{}`,
	} {
		for _, mode := range []CorruptionMode{CorruptionModeMissingFields, CorruptionModeWrongTypes, CorruptionModeTruncated} {
			_, injected := corrupt(t, mode, 1, result)
			assert.False(t, injected, "%s on %s", mode, result)
		}
	}
}

func TestCorruption_NonMCPResultFallsBackToTheWholeResult(t *testing.T) {
	tests := []struct {
		mode CorruptionMode
		want string
	}{
		{CorruptionModeTruncated, `{"name":"Jo","age":30,"tags":["x"]}`},
	}
	for _, tt := range tests {
		out, injected := corrupt(t, tt.mode, 1, `{"name":"John","age":30,"tags":["x","y","z"]}`)
		require.True(t, injected)
		assert.JSONEq(t, tt.want, out)
	}
	out, injected := corrupt(t, CorruptionModeWrongTypes, 1, `{"balance":10523.45,"transactions":15,"account":"checking"}`)
	require.True(t, injected)
	assert.NotContains(t, out, "error_type", "wrong_types swaps the server's own fields")
}

func TestCorruption_SameSeedSameMutation(t *testing.T) {
	for _, mode := range []CorruptionMode{CorruptionModeMissingFields, CorruptionModeWrongTypes, CorruptionModeTruncated} {
		first, _ := corrupt(t, mode, 7, mcpResult(t, true))
		second, _ := corrupt(t, mode, 7, mcpResult(t, true))
		assert.Equal(t, first, second, string(mode))
	}
}

func TestCorruption_FieldCaseIsPinned(t *testing.T) {
	out, injected := corrupt(t, CorruptionModeMissingFields, 1, mcpResult(t, true))
	require.True(t, injected)
	assert.Equal(t,
		`{"_meta":{"server":"notes"},"content":[{"text":"{\"period\":\"2026-11\",\"top\":[\"/a\",\"/b\",\"/c\",\"/d\"],\"totals\":{\"pages\":56,\"visits\":1234}}","type":"text"}],"isError":false,"structuredContent":{"period":"2026-11","top":["/a","/b","/c","/d"],"totals":{"pages":56,"visits":1234}}}`,
		out)
}
