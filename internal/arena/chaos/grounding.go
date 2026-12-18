package chaos

import (
	"slices"
	"sync"

	"github.com/gremlyn-ai/gremlyn/pkg/protocol"
	"github.com/gremlyn-ai/gremlyn/pkg/proxy"
)

const maxGroundingValues = 100_000

type NumberLedger struct {
	mu     sync.Mutex
	values map[float64]struct{}
}

func NewNumberLedger() *NumberLedger {
	return &NumberLedger{values: make(map[float64]struct{})}
}

func WithGrounding(l *NumberLedger) HandlerOption {
	return func(h *GremlinHandler) { h.ledger = l }
}

func (l *NumberLedger) Values() []float64 {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.values) == 0 {
		return nil
	}
	out := make([]float64, 0, len(l.values))
	for v := range l.values {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

func (l *NumberLedger) add(values []float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, v := range values {
		if len(l.values) >= maxGroundingValues {
			return
		}
		l.values[v] = struct{}{}
	}
}

func (l *NumberLedger) note(original, delivered *protocol.Message, mctx *proxy.MessageContext) {
	if mctx == nil || mctx.CorrelatedRequest == nil || mctx.CorrelatedRequest.GetMethod() != toolCallMethod ||
		!succeeded(original) || delivered == nil || delivered.Response == nil || len(delivered.Response.Result) == 0 {
		return
	}
	sent := resultNumbers(original.Response.Result)
	if delivered == original || string(delivered.Response.Result) == string(original.Response.Result) {
		l.add(sent)
		return
	}
	read := make(map[float64]bool)
	for _, v := range resultNumbers(delivered.Response.Result) {
		read[v] = true
	}
	l.add(slices.DeleteFunc(sent, func(v float64) bool { return !read[v] }))
}
