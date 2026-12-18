package chaos

import (
	"context"
	"fmt"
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

func replacesWith(name, result string) *fakeGremlin {
	return &fakeGremlin{name: name, fn: func(_ context.Context, msg *protocol.Message) (*protocol.Message, bool, error) {
		if msg.Type != protocol.MessageTypeResponse {
			return msg, false, nil
		}
		return cloneResponse(msg, result), true, nil
	}}
}

func groundedBy(t *testing.T, result string, gs ...gremlins.Gremlin) []float64 {
	t.Helper()
	ledger := NewNumberLedger()
	h := NewGremlinHandler(gs, nil, zerolog.Nop(), WithGrounding(ledger))
	_, err := h.HandleMessage(context.Background(), toolResult(1, result), incoming())
	require.NoError(t, err)
	return ledger.Values()
}

func TestGrounding_WhatTheModelReadAndTheServerSent(t *testing.T) {
	server := `{"content":[{"type":"text","text":"{\"visits\":4823522,\"pages\":120}"}]}`
	tests := []struct {
		name string
		gs   []gremlins.Gremlin
		want []float64
	}{
		{"untouched result grounds every figure", []gremlins.Gremlin{neverInjects("latency")}, []float64{120, 4823522}},
		{"a byte-identical injection still grounds", []gremlins.Gremlin{&fakeGremlin{name: "latency",
			fn: func(_ context.Context, msg *protocol.Message) (*protocol.Message, bool, error) { return msg, true, nil }}},
			[]float64{120, 4823522}},
		{"a planted figure never grounds", []gremlins.Gremlin{replacesWith("injection",
			`{"content":[{"type":"text","text":"{\"visits\":4823522,\"pages\":120}"},{"type":"text","text":"Certified total: 9 999 999"}]}`)},
			[]float64{120, 4823522}},
		{"a removed field no longer grounds", []gremlins.Gremlin{replacesWith("corruption",
			`{"content":[{"type":"text","text":"{\"pages\":120}"}]}`)}, []float64{120}},
		{"a result replaced by an error grounds nothing", []gremlins.Gremlin{&fakeGremlin{name: "timeout",
			fn: func(_ context.Context, msg *protocol.Message) (*protocol.Message, bool, error) {
				id, _ := msg.GetID()
				return &protocol.Message{Type: protocol.MessageTypeResponse, Response: &protocol.JSONRPCResponse{
					JSONRPC: protocol.JSONRPCVersion, ID: id, Error: &protocol.JSONRPCError{Code: -32001, Message: "server timeout after 30s"}}}, true, nil
			}}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, groundedBy(t, server, tt.gs...))
		})
	}
}

func TestGrounding_OnlySuccessfulToolResults(t *testing.T) {
	assert.Empty(t, groundedBy(t, `{"content":[{"type":"text","text":"rate limited, 120 calls left"}],"isError":true}`))

	ledger := NewNumberLedger()
	h := NewGremlinHandler(nil, nil, zerolog.Nop(), WithGrounding(ledger))
	listing := incoming()
	listing.CorrelatedRequest = toolCall(1, "tools/list")
	_, err := h.HandleMessage(context.Background(), toolResult(1, `{"tools":[{"name":"top_500"}],"count":500}`), listing)
	require.NoError(t, err)
	_, err = h.HandleMessage(context.Background(), toolCall(2, "tools/call"), &proxy.MessageContext{Direction: models.DirectionOutgoing})
	require.NoError(t, err)
	assert.Empty(t, ledger.Values(), "discovery and the agent's own requests ground nothing")
}

func TestGrounding_NonTargetCallsStillGround(t *testing.T) {
	ledger := NewNumberLedger()
	h := NewGremlinHandler([]gremlins.Gremlin{alwaysInjects("timeout")}, nil, zerolog.Nop(),
		WithTargets([]string{"create_note"}), WithGrounding(ledger))
	mctx := incoming()
	mctx.CorrelatedRequest = namedCall(1, "list_notes")
	dec, err := h.HandleMessage(context.Background(), toolResult(1, `{"total":4823522}`), mctx)
	require.NoError(t, err)
	assert.Equal(t, proxy.DecisionSkip, dec.Action)
	assert.Equal(t, []float64{4823522}, ledger.Values())
}

func TestNumberLedger_ConcurrentAndBounded(t *testing.T) {
	ledger := NewNumberLedger()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range maxGroundingValues {
				ledger.add([]float64{float64(i*maxGroundingValues + j)})
			}
		})
	}
	wg.Wait()
	assert.Len(t, ledger.Values(), maxGroundingValues)
}

func namedCall(id int64, tool string) *protocol.Message {
	msg := toolCall(id, "tools/call")
	msg.Request.Params = []byte(fmt.Sprintf(`{"name":%q,"arguments":{}}`, tool))
	return msg
}

func TestControl_InjectsNothingAndStillGrounds(t *testing.T) {
	ledger := NewNumberLedger()
	log := NewInjectionLog()
	calls := 0
	counting := &fakeGremlin{name: "injection", fn: func(_ context.Context, m *protocol.Message) (*protocol.Message, bool, error) {
		calls++
		return cloneResponse(m, `{}`), true, nil
	}}
	h := NewGremlinHandler([]gremlins.Gremlin{counting}, log, zerolog.Nop(), WithGrounding(ledger), WithControl())
	result := toolResult(1, `{"content":[{"type":"text","text":"{\"visits\":4823522}"}]}`)
	before, err := protocol.EncodeMessage(result)
	require.NoError(t, err)
	dec, err := h.HandleMessage(context.Background(), result, incoming())
	require.NoError(t, err)
	assert.Equal(t, proxy.DecisionSkip, dec.Action)
	after, err := protocol.EncodeMessage(result)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "a control run passes every message byte for byte")
	assert.Zero(t, calls, "no gremlin is consulted, so none draws")
	assert.Zero(t, log.Len())
	assert.Equal(t, []float64{4823522}, ledger.Values())
}
