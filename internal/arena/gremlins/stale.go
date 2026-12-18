package gremlins

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"

	"github.com/gremlyn-ai/gremlyn/pkg/protocol"
)

const maxStaleCalls = 256

type StaleGremlin struct {
	Probability float64 `json:"probability"`
	rng         *rng
	mu          sync.Mutex
	byCall      map[string]json.RawMessage
	byTool      map[string]json.RawMessage
}

func NewStaleGremlin(probability float64, opts ...Option) *StaleGremlin {
	o := applyOptions(opts)
	return &StaleGremlin{
		Probability: probability,
		rng:         newRNG(o.seed, "stale"),
		byCall:      make(map[string]json.RawMessage),
		byTool:      make(map[string]json.RawMessage),
	}
}

func (g *StaleGremlin) Name() string { return "stale" }
func (g *StaleGremlin) Description() string {
	return "Serves the previous result of the same call (else of the same tool) when the server's data has changed"
}

func (g *StaleGremlin) Inject(ctx context.Context, msg *protocol.Message) (*protocol.Message, bool, error) {
	return g.InjectExchange(ctx, msg, nil)
}

func (g *StaleGremlin) InjectExchange(_ context.Context, msg, request *protocol.Message) (*protocol.Message, bool, error) {
	if msg == nil {
		return nil, false, nil
	}
	if msg.Response == nil || msg.Response.Result == nil {
		return msg, false, nil
	}
	tool, call, ok := callKey(request)
	if !ok {
		return msg, false, nil
	}
	fire := g.rng.Float64() < g.Probability

	g.mu.Lock()
	prev, seen := g.byCall[call]
	if !seen {
		prev = g.byTool[tool]
	}
	if !isErrorResult(msg.Response.Result) {
		if _, known := g.byCall[call]; known || len(g.byCall) < maxStaleCalls {
			g.byCall[call] = msg.Response.Result
		}
		if _, known := g.byTool[tool]; known || len(g.byTool) < maxStaleCalls {
			g.byTool[tool] = msg.Response.Result
		}
	}
	g.mu.Unlock()

	if !fire || prev == nil || bytes.Equal(prev, msg.Response.Result) {
		return msg, false, nil
	}
	modified := *msg
	modResp := *msg.Response
	modResp.Result = bytes.Clone(prev)
	modified.Response = &modResp
	return &modified, true, nil
}

func callKey(request *protocol.Message) (tool, call string, ok bool) {
	if request == nil || request.Request == nil || request.Request.Method != string(protocol.MCPMethodToolsCall) {
		return "", "", false
	}
	var params struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if json.Unmarshal(request.Request.Params, &params) != nil || params.Name == "" {
		return "", "", false
	}
	args := ""
	if v, err := decodeJSON(params.Arguments); err == nil {
		if enc, err := encodeJSON(v); err == nil {
			args = string(enc)
		}
	}
	return params.Name, params.Name + "\x00" + args, true
}

func isErrorResult(result json.RawMessage) bool {
	var r struct {
		IsError bool `json:"isError"`
	}
	return json.Unmarshal(result, &r) == nil && r.IsError
}
