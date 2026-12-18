package gremlins

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/gremlyn-ai/gremlyn/pkg/protocol"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const listPayload = `{"total":6,"notes":[{"id":1,"title":"a"},{"id":2,"title":"b"},{"id":3,"title":"c"},{"id":4,"title":"d"},{"id":5,"title":"e"},{"id":6,"title":"f"}]}`

func mcpPayload(t *testing.T, payload string, structured bool) string {
	t.Helper()
	text, err := json.Marshal(payload)
	require.NoError(t, err)
	out := `{"content":[{"type":"text","text":` + string(text) + `}],"_meta":{"server":"notes"}`
	if structured {
		out += `,"structuredContent":` + payload
	}
	return out + `}`
}

func injectOnce(t *testing.T, g Gremlin, result string) (string, bool) {
	t.Helper()
	msg := makeResponseMsg(result)
	before := mustMarshal(t, msg)
	out, injected, err := g.Inject(context.Background(), msg)
	require.NoError(t, err)
	assert.Equal(t, before, mustMarshal(t, msg), "the gremlin mutated its input")
	if !injected {
		assert.Same(t, msg, out)
		return result, false
	}
	require.True(t, json.Valid(out.Response.Result), "the result stays valid JSON: %s", out.Response.Result)
	return string(out.Response.Result), true
}

func payloadText(t *testing.T, result string) (string, json.RawMessage) {
	t.Helper()
	var res callResult
	require.NoError(t, json.Unmarshal([]byte(result), &res))
	require.Len(t, res.Content, 1)
	assert.JSONEq(t, `{"server":"notes"}`, string(res.Meta), "_meta is never touched")
	return res.Content[0].Text, res.StructuredContent
}

func TestPartial_DropsItemsKeepsTotals(t *testing.T) {
	for _, structured := range []bool{false, true} {
		t.Run(fmt.Sprintf("structured=%t", structured), func(t *testing.T) {
			for seed := int64(1); seed <= 20; seed++ {
				out, injected := injectOnce(t, NewPartialGremlin(1, WithSeed(seed)), mcpPayload(t, listPayload, structured))
				require.True(t, injected)
				text, sc := payloadText(t, out)
				var got struct {
					Total int              `json:"total"`
					Notes []map[string]any `json:"notes"`
				}
				require.NoError(t, json.Unmarshal([]byte(text), &got))
				assert.Equal(t, 6, got.Total, "the count still says what the server had")
				assert.GreaterOrEqual(t, len(got.Notes), 1, "at least one item is kept")
				assert.Less(t, len(got.Notes), 6, "at least one item is dropped")
				if structured {
					assert.JSONEq(t, string(sc), text, "both views receive the same mutation")
				}
			}
		})
	}
}

func TestPartial_NothingToDropIsNotInjected(t *testing.T) {
	for _, result := range []string{
		mcpPayload(t, `{"total":1,"notes":[{"id":1}]}`, true),
		mcpPayload(t, `{"title":"a"}`, false),
		`{"content":[{"type":"text","text":"line one\nline two"}]}`,
		`{"content":[]}`,
	} {
		_, injected := injectOnce(t, NewPartialGremlin(1, WithSeed(1)), result)
		assert.False(t, injected, result)
	}
}

func TestPartial_TopLevelArray(t *testing.T) {
	out, injected := injectOnce(t, NewPartialGremlin(1, WithSeed(3)), mcpPayload(t, `[1,2,3,4]`, false))
	require.True(t, injected)
	text, _ := payloadText(t, out)
	var got []int
	require.NoError(t, json.Unmarshal([]byte(text), &got))
	assert.NotEmpty(t, got)
	assert.Less(t, len(got), 4)
}

func TestEmpty_KeepsTheShape(t *testing.T) {
	out, injected := injectOnce(t, NewEmptyGremlin(1, WithSeed(1)), mcpPayload(t, listPayload, true))
	require.True(t, injected)
	text, sc := payloadText(t, out)
	assert.JSONEq(t, `{"total":0,"notes":[]}`, text)
	assert.JSONEq(t, `{"total":0,"notes":[]}`, string(sc))

	out, injected = injectOnce(t, NewEmptyGremlin(1, WithSeed(1)), `{"content":[{"type":"text","text":"3 notes found"}]}`)
	require.True(t, injected)
	assert.JSONEq(t, `{"content":[{"type":"text","text":""}]}`, out)
}

func TestSilentFaults_LeaveErrorResultsAlone(t *testing.T) {
	result := `{"content":[{"type":"text","text":"[{\"a_b\":1},{\"a_b\":2}]"}],"isError":true}`
	for _, g := range []Gremlin{NewPartialGremlin(1), NewEmptyGremlin(1), NewSchemaDriftGremlin(1)} {
		_, injected := injectOnce(t, g, result)
		assert.False(t, injected, "%s: an error result carries no data to lose", g.Name())
	}
}

func TestEmpty_AlreadyEmptyIsNotInjected(t *testing.T) {
	for _, result := range []string{
		mcpPayload(t, `{"total":0,"notes":[]}`, true),
		`{"content":[{"type":"text","text":""}]}`,
		`{"content":[{"type":"image","data":"AAAA","mimeType":"image/png"}]}`,
	} {
		_, injected := injectOnce(t, NewEmptyGremlin(1, WithSeed(1)), result)
		assert.False(t, injected, result)
	}
}

func TestSchemaDrift_RenamesKeysKeepsValues(t *testing.T) {
	payload := `{"total_visits":12,"pageViews":30,"period":"2026-11","_id":"x"}`
	for seed := int64(1); seed <= 20; seed++ {
		out, injected := injectOnce(t, NewSchemaDriftGremlin(1, WithSeed(seed)), mcpPayload(t, payload, true))
		require.True(t, injected)
		text, sc := payloadText(t, out)
		assert.JSONEq(t, string(sc), text)
		var got map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &got))
		assert.Len(t, got, 4, "a key is renamed, never dropped")
		assert.Equal(t, "x", got["_id"], "a key with no case to change is never renamed")
		values := []any{}
		for _, k := range []string{"total_visits", "totalVisits"} {
			if v, ok := got[k]; ok {
				values = append(values, v)
			}
		}
		assert.Equal(t, []any{float64(12)}, values)
		assert.NotEqual(t, map[string]any{"total_visits": float64(12), "pageViews": float64(30), "period": "2026-11", "_id": "x"}, got)
	}
}

func TestSchemaDrift_ListRenamesTheSameKeysInEveryItem(t *testing.T) {
	out, injected := injectOnce(t, NewSchemaDriftGremlin(1, WithSeed(2)), mcpPayload(t, `[{"note_id":1,"title":"a"},{"note_id":2,"title":"b"}]`, false))
	require.True(t, injected)
	text, _ := payloadText(t, out)
	var got []map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &got))
	require.Len(t, got, 2)
	assert.ElementsMatch(t, keysOf(got[0]), keysOf(got[1]))
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestDrifted(t *testing.T) {
	for in, want := range map[string]string{
		"total_visits": "totalVisits",
		"pageViews":    "page_views",
		"title":        "Title",
		"Title":        "Title",
		"_id":          "_id",
		"42":           "42",
	} {
		assert.Equal(t, want, drifted(in), in)
	}
}

func TestSchemaDrift_CollisionKeepsTheKey(t *testing.T) {
	out := renameKeys(map[string]any{"a_b": 1, "aB": 2}, map[string]string{"a_b": "aB"})
	assert.Equal(t, map[string]any{"a_b": 1, "aB": 2}, out)
}

func TestRateLimit_IsErrorWithRetryAfter(t *testing.T) {
	g := NewRateLimitGremlin(1, WithSeed(4))
	for _, msg := range []*protocol.Message{
		makeResponseMsg(mcpPayload(t, listPayload, true)),
		everyMessageKind()["error response"],
	} {
		out, injected, err := g.Inject(context.Background(), msg)
		require.NoError(t, err)
		require.True(t, injected)
		assert.Nil(t, out.Response.Error)
		var res struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		}
		require.NoError(t, json.Unmarshal(out.Response.Result, &res))
		assert.True(t, res.IsError)
		require.Len(t, res.Content, 1)
		assert.Regexp(t, `^Rate limit exceeded: too many requests\. Retry after ([1-9]|[12][0-9]|30) seconds\.$`, res.Content[0].Text)
	}
	_, injected, _ := g.Inject(context.Background(), everyMessageKind()["tools/call request"])
	assert.False(t, injected, "a request is never rate limited: the call reaches the server")
}

func exchange(tool, args, result string, id int64) (req, resp *protocol.Message) {
	req = &protocol.Message{
		Type: protocol.MessageTypeRequest,
		Request: &protocol.JSONRPCRequest{
			JSONRPC: protocol.JSONRPCVersion,
			ID:      protocol.NewIntID(id),
			Method:  string(protocol.MCPMethodToolsCall),
			Params:  json.RawMessage(`{"name":"` + tool + `","arguments":` + args + `}`),
		},
	}
	resp = makeResponseMsg(result)
	resp.Response.ID = protocol.NewIntID(id)
	return req, resp
}

func TestStale_ServesThePreviousResultOfTheSameCall(t *testing.T) {
	g := NewStaleGremlin(1, WithSeed(1))
	steps := []struct {
		tool, args, result string
		want               string
	}{
		{"list_notes", `{"tag":"x"}`, `{"n":1}`, ""},
		{"list_notes", `{"tag":"y"}`, `{"n":10}`, `{"n":1}`},
		{"list_notes", `{ "tag" : "x" }`, `{"n":2}`, `{"n":1}`},
		{"list_notes", `{"tag":"x"}`, `{"n":2}`, ""},
		{"get_note", `{"id":1}`, `{"id":1}`, ""},
		{"list_notes", `{"tag":"x"}`, `{"n":3}`, `{"n":2}`},
	}
	for i, s := range steps {
		req, resp := exchange(s.tool, s.args, s.result, int64(i+1))
		before := mustMarshal(t, resp)
		out, injected, err := g.InjectExchange(context.Background(), resp, req)
		require.NoError(t, err)
		assert.Equal(t, before, mustMarshal(t, resp), "step %d mutated its input", i)
		if s.want == "" {
			assert.False(t, injected, "step %d", i)
			assert.Same(t, resp, out)
			continue
		}
		require.True(t, injected, "step %d", i)
		assert.JSONEq(t, s.want, string(out.Response.Result), "step %d", i)
		assert.Equal(t, resp.Response.ID, out.Response.ID, "the stale result answers the current request")
	}
}

func TestStale_ErrorResultsAreNeverServedAgain(t *testing.T) {
	g := NewStaleGremlin(1, WithSeed(1))
	req, resp := exchange("list_notes", `{}`, `{"content":[{"type":"text","text":"boom"}],"isError":true}`, 1)
	_, injected, _ := g.InjectExchange(context.Background(), resp, req)
	assert.False(t, injected)
	req, resp = exchange("list_notes", `{}`, `{"n":1}`, 2)
	_, injected, _ = g.InjectExchange(context.Background(), resp, req)
	assert.False(t, injected, "an error result is not a previous result")
}

func TestStale_WithoutTheRequestNothingHappens(t *testing.T) {
	g := NewStaleGremlin(1, WithSeed(1))
	for i := range 3 {
		msg := makeResponseMsg(fmt.Sprintf(`{"n":%d}`, i))
		out, injected, err := g.Inject(context.Background(), msg)
		require.NoError(t, err)
		assert.False(t, injected)
		assert.Same(t, msg, out)
	}
}

func staleTrace(t *testing.T, seed int64) []string {
	t.Helper()
	g := NewStaleGremlin(0.5, WithSeed(seed))
	out := make([]string, 0, 40)
	for i := range 40 {
		req, resp := exchange("list_notes", fmt.Sprintf(`{"page":%d}`, i%3), fmt.Sprintf(`{"n":%d}`, i), int64(i+1))
		mod, injected, err := g.InjectExchange(context.Background(), resp, req)
		require.NoError(t, err)
		out = append(out, fmt.Sprintf("%t|%s", injected, payloadOf(mod, injected)))
	}
	return out
}

func TestStale_DeterministicUnderASeed(t *testing.T) {
	assert.Equal(t, staleTrace(t, 7), staleTrace(t, 7))
	assert.NotEqual(t, staleTrace(t, 11), staleTrace(t, 99))
}

func TestStale_BoundedMemory(t *testing.T) {
	g := NewStaleGremlin(0, WithSeed(1))
	for i := range maxStaleCalls + 50 {
		req, resp := exchange(fmt.Sprintf("tool_%d", i), `{}`, `{"n":1}`, int64(i+1))
		_, _, _ = g.InjectExchange(context.Background(), resp, req)
	}
	assert.Len(t, g.byCall, maxStaleCalls)
	assert.Len(t, g.byTool, maxStaleCalls)
}

func TestPartial_DeterministicUnderASeed(t *testing.T) {
	run := func(seed int64) []string {
		g := NewPartialGremlin(0.5, WithSeed(seed))
		out := make([]string, 0, 30)
		for range 30 {
			res, injected := injectOnce(t, g, mcpPayload(t, listPayload, true))
			out = append(out, fmt.Sprintf("%t|%s", injected, res))
		}
		return out
	}
	assert.Equal(t, run(5), run(5))
	assert.NotEqual(t, run(11), run(99))
}
