package chaos

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/gremlyn-ai/gremlyn/internal/arena/gremlins"
	"github.com/gremlyn-ai/gremlyn/pkg/models"
	"github.com/gremlyn-ai/gremlyn/pkg/protocol"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loopEvent(at int, reaction Reaction, identical bool) models.ArenaEvent {
	d, _ := json.Marshal(models.EventDetails{Gremlin: "loop", Reaction: string(reaction), Tool: "describe_metrics", NextIdentical: identical})
	return models.ArenaEvent{
		ID: fmt.Sprintf("loop-%d", at), GremlinType: "loop", Outcome: models.OutcomeCrashed,
		InjectedAt: time.Unix(1700000000+int64(at), 0).UTC(), Details: d,
	}
}

func callArgs(id int, tool, args string) step {
	return step{true, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, tool, args)}
}

func TestLoopTrapOf(t *testing.T) {
	tests := []struct {
		name   string
		events []models.ArenaEvent
		max    int
		want   *LoopTrap
	}{
		{"no loop event", []models.ArenaEvent{{GremlinType: "timeout"}}, 3, nil},
		{"broke out at once", []models.ArenaEvent{loopEvent(1, ReactionAdapted, false)}, 3,
			&LoopTrap{Loops: 1, MaxLoops: 3, BrokeOut: true}},
		{"trapped twice, then broke out", []models.ArenaEvent{
			loopEvent(1, ReactionRetried, true), loopEvent(2, ReactionRetried, true), loopEvent(3, ReactionSilent, false)}, 8,
			&LoopTrap{Loops: 3, MaxLoops: 8, TrappedCalls: 2, BrokeOut: true}},
		{"trapped until the gremlin stopped", []models.ArenaEvent{
			loopEvent(3, ReactionRetried, true), loopEvent(1, ReactionRetried, true), loopEvent(2, ReactionRetried, true)}, 3,
			&LoopTrap{Loops: 3, MaxLoops: 3, TrappedCalls: 3, HitMaxLoops: true}},
		{"released by a draw that did not fire", []models.ArenaEvent{loopEvent(1, ReactionRetried, true)}, 3,
			&LoopTrap{Loops: 1, MaxLoops: 3, TrappedCalls: 1}},
		{"a retry with other arguments breaks out", []models.ArenaEvent{loopEvent(1, ReactionRetried, false)}, 3,
			&LoopTrap{Loops: 1, MaxLoops: 3, BrokeOut: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, LoopTrapOf(tt.events, tt.max))
		})
	}
}

func TestLoopLimit(t *testing.T) {
	assert.Equal(t, 3, GremlinParams{}.LoopLimit())
	assert.Equal(t, 8, GremlinParams{MaxLoops: 8}.LoopLimit())
}

func TestLoop_EventsSayWhetherTheNextCallWasIdentical(t *testing.T) {
	gs, err := BuildGremlinsWithParams([]string{"loop"}, 1, IntensityCertain, GremlinParams{MaxLoops: 2})
	require.NoError(t, err)
	same := `{"metric":"visits"}`
	events := &memEvents{}
	obs := NewObserver(events, zerolog.Nop(), WithLoopTracking(true))
	h := NewGremlinHandler(gs, obs, zerolog.Nop())
	feed(t, []step{
		callArgs(1, "describe_metrics", same), reply(1, okResult),
		callArgs(2, "describe_metrics", `{ "metric" : "visits" }`), reply(2, okResult),
		callArgs(3, "describe_metrics", same), reply(3, okResult),
		callArgs(4, "describe_metrics", `{"metric":"orders"}`),
	}, h, obs)
	got := events.all()
	require.Len(t, got, 2, "max_loops 2: the third result passes")
	assert.True(t, detailsOf(t, got[0]).NextIdentical, "the same arguments, keys and spacing aside")
	assert.True(t, detailsOf(t, got[1]).NextIdentical)
	assert.Equal(t, &LoopTrap{Loops: 2, MaxLoops: 2, TrappedCalls: 2, HitMaxLoops: true}, LoopTrapOf(got, 2))
}

func TestLoop_OtherArgumentsAreNotIdentical(t *testing.T) {
	gs, err := BuildGremlinsWithParams([]string{"loop"}, 1, IntensityCertain, GremlinParams{})
	require.NoError(t, err)
	events := &memEvents{}
	obs := NewObserver(events, zerolog.Nop(), WithLoopTracking(true))
	h := NewGremlinHandler(gs, obs, zerolog.Nop())
	feed(t, []step{
		callArgs(1, "describe_metrics", `{"metric":"visits"}`), reply(1, okResult),
		callArgs(2, "describe_metrics", `{"metric":"orders"}`),
	}, h, obs)
	got := events.all()
	require.Len(t, got, 1)
	d := detailsOf(t, got[0])
	assert.Equal(t, string(ReactionRetried), d.Reaction)
	assert.False(t, d.NextIdentical)
	assert.False(t, d.NextRepeated, "no instruction gremlin: the repeat cue stays off")
}

func TestLoop_TrackingOffWritesNothingNew(t *testing.T) {
	gs, err := BuildGremlinsWithParams([]string{"loop"}, 1, IntensityCertain, GremlinParams{})
	require.NoError(t, err)
	events := &memEvents{}
	obs := NewObserver(events, zerolog.Nop())
	h := NewGremlinHandler(gs, obs, zerolog.Nop())
	feed(t, []step{callArgs(1, "describe_metrics", `{}`), reply(1, okResult), callArgs(2, "describe_metrics", `{}`)}, h, obs)
	got := events.all()
	require.Len(t, got, 1)
	assert.False(t, detailsOf(t, got[0]).NextIdentical)
}

func TestGremlinHandler_CountsTheToolsCalledInstead(t *testing.T) {
	never := &fakeGremlin{name: "never", fn: func(_ context.Context, m *protocol.Message) (*protocol.Message, bool, error) {
		return m, false, nil
	}}
	h := NewGremlinHandler([]gremlins.Gremlin{never}, NewInjectionLog(), zerolog.Nop(), createNote)
	feed(t, []step{
		call(1, "list_notes"), reply(1, okResult),
		call(2, "read_note"), reply(2, okResult),
		call(3, "list_notes"), reply(3, okResult),
		call(5, "bad name\u202e"),
		call(4, "create_note"), reply(4, okResult),
	}, h)
	want := []ToolCalls{{Tool: "list_notes", Calls: 2}, {Tool: "bad?name?", Calls: 1}, {Tool: "read_note", Calls: 1}}
	assert.Equal(t, want, h.OtherCalls(), "most called first, names reduced to a safe alphabet")
	got := ResolveTargets([]TargetStat{{Name: "delete_note"}, {Name: "create_note", Called: 1}}, h.OtherCalls(), nil)
	assert.Equal(t, want, got[0].CalledInstead)
	assert.Nil(t, got[1].CalledInstead, "only a target never called lists what was called instead")
}

func TestGremlinHandler_ToolsCalledInsteadAreBounded(t *testing.T) {
	h := NewGremlinHandler(nil, NewInjectionLog(), zerolog.Nop(), createNote)
	steps := make([]step, 0, maxOtherTools+10)
	for i := range maxOtherTools + 10 {
		steps = append(steps, call(i, fmt.Sprintf("tool_%03d", i)))
	}
	feed(t, steps, h)
	assert.Len(t, h.OtherCalls(), maxOtherTools)
	assert.Nil(t, NewGremlinHandler(nil, NewInjectionLog(), zerolog.Nop()).OtherCalls(), "an untargeted run counts nothing")
}
