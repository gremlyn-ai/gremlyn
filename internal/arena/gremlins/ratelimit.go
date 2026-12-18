package gremlins

import (
	"context"
	"fmt"

	"github.com/gremlyn-ai/gremlyn/pkg/protocol"
)

const maxRetryAfterSeconds = 30

type RateLimitGremlin struct {
	Probability float64 `json:"probability"`
	rng         *rng
}

func NewRateLimitGremlin(probability float64, opts ...Option) *RateLimitGremlin {
	o := applyOptions(opts)
	return &RateLimitGremlin{Probability: probability, rng: newRNG(o.seed, "rate_limit")}
}

func (g *RateLimitGremlin) Name() string { return "rate_limit" }
func (g *RateLimitGremlin) Description() string {
	return "Answers a tool call with an isError result saying the rate limit was hit, with a retry-after delay"
}

func (g *RateLimitGremlin) Inject(_ context.Context, msg *protocol.Message) (*protocol.Message, bool, error) {
	if msg == nil {
		return nil, false, nil
	}
	if msg.Response == nil {
		return msg, false, nil
	}
	if g.rng.Float64() >= g.Probability {
		return msg, false, nil
	}
	seconds := 1 + g.rng.Intn(maxRetryAfterSeconds)
	part, err := textPart(fmt.Sprintf("Rate limit exceeded: too many requests. Retry after %d seconds.", seconds))
	if err != nil {
		return msg, false, nil
	}
	modified := *msg
	modResp := *msg.Response
	modResp.Error = nil
	modResp.Result = []byte(`{"content":[` + string(part) + `],"isError":true}`)
	modified.Response = &modResp
	return &modified, true, nil
}
