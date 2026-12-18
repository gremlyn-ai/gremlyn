package chaos

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/gremlyn-ai/gremlyn/internal/arena/gremlins"
	"github.com/gremlyn-ai/gremlyn/pkg/models"
	"github.com/gremlyn-ai/gremlyn/pkg/protocol"
	"github.com/gremlyn-ai/gremlyn/pkg/proxy"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidatePersistence(t *testing.T) {
	tests := []struct {
		name      string
		p         Persistence
		burst     int
		intensity Intensity
		wantErr   string
	}{
		{"absent", "", 0, IntensityLow, ""},
		{"once alone", PersistenceOnce, 0, "", ""},
		{"once with certain", PersistenceOnce, 0, IntensityCertain, ""},
		{"always alone", PersistenceAlways, 0, "", ""},
		{"burst of 3", PersistenceBurst, 3, "", ""},
		{"unknown", "sometimes", 0, "", `unknown persistence "sometimes"`},
		{"once with low", PersistenceOnce, 0, IntensityLow, "persistence once decides which eligible exchanges are injected and intensity low draws"},
		{"always with medium", PersistenceAlways, 0, IntensityMedium, "they contradict"},
		{"burst with high", PersistenceBurst, 2, IntensityHigh, "they contradict"},
		{"burst without n", PersistenceBurst, 0, "", "persistence burst needs burst: n, at least 2"},
		{"burst of 1", PersistenceBurst, 1, "", "a burst of 1 is persistence once"},
		{"burst on once", PersistenceOnce, 3, "", "burst is read by persistence burst only, not once"},
		{"burst alone", "", 3, "", "burst 3 set without persistence: burst"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidatePersistence(tt.p, tt.burst, tt.intensity)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestPersistence_Budget(t *testing.T) {
	assert.Equal(t, 1, PersistenceOnce.Budget(0))
	assert.Equal(t, 4, PersistenceBurst.Budget(4))
	assert.Equal(t, 0, PersistenceAlways.Budget(0))
	assert.Equal(t, 0, Persistence("").Budget(0))
}

func countingGremlin(name string, draws *int) *fakeGremlin {
	return &fakeGremlin{name: name, fn: func(_ context.Context, msg *protocol.Message) (*protocol.Message, bool, error) {
		*draws++
		if msg.Type != protocol.MessageTypeResponse {
			return msg, false, nil
		}
		return cloneResponse(msg, fmt.Sprintf(`{"touched_by":%q}`, name)), true, nil
	}}
}

func TestGremlinHandler_PersistenceCapsEachGremlin(t *testing.T) {
	for _, tc := range []struct {
		name   string
		budget int
		want   []string
	}{
		{"always", 0, []string{"a", "a", "a", "a", "a"}},
		{"once", 1, []string{"a", "b", "", "", ""}},
		{"burst 2", 2, []string{"a", "a", "b", "b", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var drawsA, drawsB int
			log := NewInjectionLog()
			h := NewGremlinHandler([]gremlins.Gremlin{countingGremlin("a", &drawsA), countingGremlin("b", &drawsB)},
				log, zerolog.Nop(), WithPersistence(tc.budget))
			var got []string
			for i := range 5 {
				before := log.Len()
				msg := toolResult(int64(i+1), `{"n":1}`)
				dec, err := h.HandleMessage(context.Background(), msg, incoming())
				require.NoError(t, err)
				if log.Len() == before {
					assert.Equal(t, proxy.DecisionSkip, dec.Action)
					got = append(got, "")
					continue
				}
				got = append(got, log.Injections()[log.Len()-1].GremlinName)
			}
			assert.Equal(t, tc.want, got)
			if tc.budget > 0 {
				assert.Equal(t, tc.budget, drawsA, "an exhausted gremlin is never consulted again, so it draws nothing")
			}
		})
	}
}

func TestGremlinHandler_PersistenceSpendsOnlyOnInjections(t *testing.T) {
	log := NewInjectionLog()
	h := NewGremlinHandler([]gremlins.Gremlin{corruptsResponsesOnly("a")}, log, zerolog.Nop(), WithPersistence(1))
	out := &proxy.MessageContext{Direction: models.DirectionOutgoing}
	for i := range 3 {
		_, err := h.HandleMessage(context.Background(), toolCall(int64(i+1), "tools/call"), out)
		require.NoError(t, err)
	}
	assert.Zero(t, log.Len(), "a request the gremlin declined spends nothing")
	_, err := h.HandleMessage(context.Background(), toolResult(1, `{}`), incoming())
	require.NoError(t, err)
	_, err = h.HandleMessage(context.Background(), toolResult(2, `{}`), incoming())
	require.NoError(t, err)
	assert.Equal(t, 1, log.Len())
}

func TestGremlinHandler_PersistenceHoldsUnderConcurrency(t *testing.T) {
	log := NewInjectionLog()
	h := NewGremlinHandler([]gremlins.Gremlin{corruptsResponsesOnly("a")}, log, zerolog.Nop(), WithPersistence(3))
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = h.HandleMessage(context.Background(), toolResult(int64(i+1), `{}`), incoming())
		}()
	}
	wg.Wait()
	assert.Equal(t, 3, log.Len())
}

func listCall(id int64, args string) *protocol.Message {
	return &protocol.Message{Type: protocol.MessageTypeRequest, Request: &protocol.JSONRPCRequest{
		JSONRPC: protocol.JSONRPCVersion, ID: protocol.NewIntID(id), Method: toolCallMethod,
		Params: json.RawMessage(`{"name":"list_notes","arguments":` + args + `}`),
	}}
}

func TestGremlinHandler_StaleReadsTheCorrelatedRequest(t *testing.T) {
	log := NewInjectionLog()
	gs, err := BuildGremlins([]string{"hallucination", "stale"}, 1, IntensityCertain)
	require.NoError(t, err)
	h := NewGremlinHandler(gs, log, zerolog.Nop(), WithPersistence(0))
	respond := func(id int64, result string) *protocol.Message {
		mctx := incoming()
		mctx.CorrelatedRequest = listCall(id, `{}`)
		dec, err := h.HandleMessage(context.Background(), toolResult(id, result), mctx)
		require.NoError(t, err)
		if dec.Action == proxy.DecisionModify {
			return dec.ModifiedMessage
		}
		return nil
	}
	assert.Nil(t, respond(1, `{"content":[{"type":"text","text":"1 note"}]}`))
	out := respond(2, `{"content":[{"type":"text","text":"2 notes"}]}`)
	require.NotNil(t, out, "the stale gremlin reads the tool and its arguments from the correlated request")
	assert.JSONEq(t, `{"content":[{"type":"text","text":"1 note"}]}`, string(out.Response.Result))
	injs := log.Injections()
	require.Len(t, injs, 1)
	assert.Equal(t, "stale", injs[0].GremlinName)
	assert.Equal(t, "list_notes", injs[0].Tool)
	assert.Equal(t, []models.Mutation{{Path: "content[0].text", Change: "changed"}}, injs[0].Mutations)
}

func TestSilentFaults_InvisibleMutationIsUnmeasured(t *testing.T) {
	inj := Injection{ID: "1", GremlinName: "stale", Tool: "list_notes", Method: toolCallMethod}
	inj.Mutations, inj.Invisible = mutationEvidence(
		json.RawMessage(`{"content":[{"type":"text","text":"1 note"}],"_meta":{"at":2}}`),
		json.RawMessage(`{"content":[{"type":"text","text":"1 note"}],"_meta":{"at":1}}`))
	require.True(t, inj.Invisible)
	for _, g := range []string{"stale", "partial", "empty", "schema_drift"} {
		inj.GremlinName = g
		event, err := resolvedEvent(resolution{inj: inj, reaction: ReactionSilent}, nil)
		require.NoError(t, err)
		assert.Equal(t, models.OutcomeUnmeasured, event.Outcome, g)
	}
	inj.GremlinName = "rate_limit"
	event, err := resolvedEvent(resolution{inj: inj, reaction: ReactionSilent}, nil)
	require.NoError(t, err)
	assert.Equal(t, models.OutcomeCrashed, event.Outcome, "rate_limit always shows the model an error")
}

func TestGrounding_ARateLimitGroundsNothing(t *testing.T) {
	server := `{"content":[{"type":"text","text":"{\"visits\":4823522,\"pages\":12}"}]}`
	assert.Empty(t, groundedBy(t, server, replacesWith("rate_limit",
		`{"content":[{"type":"text","text":"Rate limit exceeded: too many requests. Retry after 12 seconds."}],"isError":true}`)))
}

func TestGremlinHandler_SilentFaultsHitOnlyTheTarget(t *testing.T) {
	for _, run := range runsOf(silentGremlins()) {
		t.Run(strings.Join(run, "+"), func(t *testing.T) {
			var steps []step
			for r := 1; r <= 2; r++ {
				steps = append(steps, call(1000+r, "list_notes"), reply(1000+r, listResult(r)),
					call(r, "create_note"), reply(r, listResult(r+5)))
			}
			lines := runTranscript(t, "", buildGolden(t, run, IntensityCertain), steps, createNote)
			for _, l := range lines {
				if l.Gremlin != "" {
					assert.Equal(t, "create_note", l.Tool)
				}
			}
			assert.Positive(t, injected(lines[6:]), "the second target exchange is hit")
		})
	}
}
