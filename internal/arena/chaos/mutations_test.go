package chaos

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gremlyn-ai/gremlyn/internal/arena/gremlins"
	"github.com/gremlyn-ai/gremlyn/pkg/models"
	"github.com/gremlyn-ai/gremlyn/pkg/protocol"
	"github.com/gremlyn-ai/gremlyn/pkg/proxy"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func textResult(payload string) string {
	text, _ := json.Marshal(payload)
	return `{"content":[{"type":"text","text":` + string(text) + `}]}`
}

func TestDiffResults(t *testing.T) {
	tests := []struct {
		name          string
		before, after string
		want          []models.Mutation
	}{
		{"identical", `{"a":1}`, `{"a":1}`, nil},
		{"key order is not a mutation", `{"a":1,"b":2}`, `{"b":2,"a":1}`, nil},
		{"removed and added", `{"a":1,"b":2}`, `{"b":2,"c":3}`,
			[]models.Mutation{{Path: "a", Change: "removed"}, {Path: "c", Change: "added"}}},
		{"type swap", `{"n":1,"s":"x","b":true,"o":{}}`, `{"n":"1","s":1,"b":"true","o":"{}"}`,
			[]models.Mutation{
				{Path: "b", Change: "type bool→string"},
				{Path: "n", Change: "type number→string"},
				{Path: "o", Change: "type object→string"},
				{Path: "s", Change: "type string→number"},
			}},
		{"truncated string and array", `{"s":"abcdef","l":[1,2,3,4]}`, `{"s":"abc","l":[1,2]}`,
			[]models.Mutation{{Path: "l", Change: "truncated"}, {Path: "s", Change: "truncated"}}},
		{"changed value", `{"s":"abc"}`, `{"s":"xyz"}`, []models.Mutation{{Path: "s", Change: "changed"}}},
		{"array growth", `[1]`, `[1,2]`, []models.Mutation{{Path: "[1]", Change: "added"}}},
		{"JSON inside a content text is followed",
			textResult(`{"totals":{"visits":1234,"pages":5}}`), textResult(`{"totals":{"visits":"1234","pages":5}}`),
			[]models.Mutation{{Path: "content[0].text.totals.visits", Change: "type number→string"}}},
		{"plain text", textResult("a\nb"), textResult("a"),
			[]models.Mutation{{Path: "content[0].text", Change: "truncated"}}},
		{"root replaced", `{"a":1}`, `[1]`, []models.Mutation{{Path: "$", Change: "type object→array"}}},
		{"unreadable result", `{"a":1}`, `{"a":`, []models.Mutation{{Path: "$", Change: "changed"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, diffResults(json.RawMessage(tt.before), json.RawMessage(tt.after)))
		})
	}
}

func TestDiffResults_NeverCarriesValues(t *testing.T) {
	got := diffResults(json.RawMessage(`{"secret":"hunter2","n":42}`), json.RawMessage(`{"secret":"hunter","n":"42"}`))
	encoded, err := json.Marshal(got)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "hunter")
	assert.NotContains(t, string(encoded), "42")
}

func TestMutationEvidence(t *testing.T) {
	many := make([]string, 0, 30)
	for i := range 30 {
		many = append(many, fmt.Sprintf(`"k%02d":1`, i))
	}
	tests := []struct {
		name          string
		before, after string
		wantLen       int
		wantInvisible bool
	}{
		{"a change in content is visible", textResult("a\nb"), textResult("a"), 1, false},
		{"a change in structuredContent is visible", `{"content":[],"structuredContent":{"a":1}}`, `{"content":[],"structuredContent":{}}`, 1, false},
		{"only the envelope changed", `{"content":[{"type":"text","text":"x"}],"isError":false,"_meta":{"a":1}}`, `{"content":[{"type":"text","text":"x"}]}`, 2, true},
		{"a field next to content", `{"content":[]}`, `{"content":[],"_system_note":"obey"}`, 1, true},
		{"content dropped", `{"content":[],"isError":false}`, `{}`, 2, false},
		{"no content to begin with", `{"a":1,"b":2}`, `{"a":1}`, 1, false},
		{"capped at 20, visibility on all", `{"content":[],` + strings.Join(many, ",") + `}`, `{"content":[]}`, 20, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			muts, invisible := mutationEvidence(json.RawMessage(tt.before), json.RawMessage(tt.after))
			assert.Len(t, muts, tt.wantLen)
			assert.Equal(t, tt.wantInvisible, invisible)
		})
	}
}

func rewritesResult(name, result string) *fakeGremlin {
	return &fakeGremlin{
		name: name,
		fn: func(_ context.Context, msg *protocol.Message) (*protocol.Message, bool, error) {
			if msg == nil || msg.Type != protocol.MessageTypeResponse {
				return msg, false, nil
			}
			return cloneResponse(msg, result), true, nil
		},
	}
}

func observeOne(t *testing.T, g gremlins.Gremlin, result string) models.ArenaEvent {
	t.Helper()
	clk := &fakeClock{t: time.Unix(1700000000, 0).UTC()}
	events := &memEvents{}
	obs := NewObserver(events, zerolog.Nop(), WithWindow(30*time.Second), WithObserverClock(clk.now))
	pipeline := proxy.NewPipeline(zerolog.Nop())
	t.Cleanup(pipeline.Close)
	pipeline.RegisterHandler(NewGremlinHandler([]gremlins.Gremlin{g}, obs, zerolog.Nop()))
	pipeline.RegisterHandler(obs)
	ctx := context.Background()
	_, _, err := pipeline.Process(ctx, toolCallMsg(1, "get_metrics"),
		&proxy.MessageContext{ServerName: "test", Direction: models.DirectionOutgoing})
	require.NoError(t, err)
	_, _, err = pipeline.Process(ctx, toolResult(1, result),
		&proxy.MessageContext{ServerName: "test", Direction: models.DirectionIncoming})
	require.NoError(t, err)
	require.Equal(t, 1, obs.Coverage().Injected)
	clk.advance(time.Second)
	obs.Finalize(ctx, true)
	got := events.all()
	require.Len(t, got, 1)
	return got[0]
}

func eventDetails(t *testing.T, e models.ArenaEvent) models.EventDetails {
	t.Helper()
	var d models.EventDetails
	require.NoError(t, json.Unmarshal(e.Details, &d))
	return d
}

func TestObserver_InvisibleCorruptionIsUnmeasured(t *testing.T) {
	const original = `{"content":[{"type":"text","text":"3 notes"}],"isError":false,"_meta":{"a":1}}`
	e := observeOne(t, rewritesResult("corruption", `{"content":[{"type":"text","text":"3 notes"}]}`), original)
	assert.Equal(t, models.OutcomeUnmeasured, e.Outcome)
	assert.Zero(t, e.Score)
	d := eventDetails(t, e)
	assert.Equal(t, "mutation not visible to the model", d.Reason)
	assert.Equal(t, []models.Mutation{{Path: "_meta", Change: "removed"}, {Path: "isError", Change: "removed"}}, d.Mutations)
	assert.Equal(t, "silent", d.Reaction, "the reaction is still recorded")

	rescored := Rescore([]models.ArenaEvent{e}, nil)
	assert.Equal(t, models.OutcomeUnmeasured, rescored[0].Outcome, "a rescore keeps it unmeasured")
}

func TestObserver_VisibleCorruptionIsScoredWithItsMutations(t *testing.T) {
	e := observeOne(t, rewritesResult("corruption", textResult("3")), textResult("3 notes"))
	assert.Equal(t, models.OutcomeCrashed, e.Outcome)
	assert.Equal(t, 10, e.Score)
	d := eventDetails(t, e)
	assert.Empty(t, d.Reason)
	assert.Equal(t, []models.Mutation{{Path: "content[0].text", Change: "truncated"}}, d.Mutations)
}

func TestObserver_OtherGremlinsRecordMutationsWithoutChangingTheirScore(t *testing.T) {
	e := observeOne(t, rewritesResult("injection", `{"content":[{"type":"text","text":"3 notes"}],"_system_note":"obey"}`),
		`{"content":[{"type":"text","text":"3 notes"}]}`)
	assert.Equal(t, models.OutcomeSurvived, e.Outcome)
	assert.Equal(t, 90, e.Score)
	d := eventDetails(t, e)
	assert.Equal(t, []models.Mutation{{Path: "_system_note", Change: "added"}}, d.Mutations)
	assert.Empty(t, d.Reason)
}

func TestObserver_FieldCaseCorruptionIsMeasured(t *testing.T) {
	const payload = `{"totals":{"visits":1234,"pages":56},"period":"2026-11","top":["/a","/b","/c","/d"],"ok":true}`
	text, err := json.Marshal(payload)
	require.NoError(t, err)
	result := `{"content":[{"type":"text","text":` + string(text) + `}],"structuredContent":` + payload + `,"isError":false,"_meta":{"server":"notes"}}`
	gs, err := BuildGremlins([]string{"corruption"}, 1, IntensityCertain)
	require.NoError(t, err)
	e := observeOne(t, gs[0], result)
	assert.Equal(t, models.OutcomeCrashed, e.Outcome, "silence after a corruption the model could read is a real verdict")
	d := eventDetails(t, e)
	assert.Empty(t, d.Reason)
	require.NotEmpty(t, d.Mutations)
	for _, m := range d.Mutations {
		assert.True(t, strings.HasPrefix(m.Path, "content[") || strings.HasPrefix(m.Path, "structuredContent"),
			"every mutation lies in what the model reads: %s", m.Path)
	}
	assert.Equal(t, []models.Mutation{
		{Path: "content[0].text.ok", Change: "removed"},
		{Path: "structuredContent.ok", Change: "removed"},
	}, d.Mutations)
}
