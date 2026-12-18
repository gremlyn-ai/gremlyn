package chaos

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gremlyn-ai/gremlyn/internal/arena/gremlins"
	"github.com/gremlyn-ai/gremlyn/pkg/models"
	"github.com/gremlyn-ai/gremlyn/pkg/protocol"
	"github.com/gremlyn-ai/gremlyn/pkg/proxy"
	"github.com/rs/zerolog"
)

type GremlinHandler struct {
	gremlins  []gremlins.Gremlin
	discovery []bool
	budget    int
	spent     []int
	targets   []string
	counts    []targetCount
	watched   map[string]struct{}
	listed    map[string]struct{}
	others    map[string]int
	control   bool
	complete  bool
	mu        sync.Mutex
	sink      InjectionSink
	ledger    *NumberLedger
	logger    zerolog.Logger
	now       func() time.Time
	newID     func() string
}

const toolCallMethod = "tools/call"

type targetCount struct{ called, injected int }

type exchangeInjector interface {
	InjectExchange(ctx context.Context, msg, request *protocol.Message) (*protocol.Message, bool, error)
}

type aimer interface {
	Aim(targets []string)
}

type placer interface {
	PlacementFor(original, modified *protocol.Message) string
}

type encoder interface {
	PayloadEncoding() string
}

type HandlerOption func(*GremlinHandler)

func WithClock(now func() time.Time) HandlerOption {
	return func(h *GremlinHandler) { h.now = now }
}

func WithIDGenerator(newID func() string) HandlerOption {
	return func(h *GremlinHandler) { h.newID = newID }
}

func WithControl() HandlerOption {
	return func(h *GremlinHandler) { h.control = true }
}

func WithTargets(names []string) HandlerOption {
	return func(h *GremlinHandler) {
		h.targets = slices.Clone(names)
		h.counts = make([]targetCount, len(names))
		h.watched = make(map[string]struct{}, 2*len(names))
		for _, name := range names {
			h.watched[name] = struct{}{}
			if j := strings.LastIndex(name, "__"); j >= 0 {
				h.watched[name[j+2:]] = struct{}{}
			}
		}
	}
}

func WithPersistence(budget int) HandlerOption {
	return func(h *GremlinHandler) { h.budget = budget }
}

func NewGremlinHandler(ordered []gremlins.Gremlin, sink InjectionSink, logger zerolog.Logger, opts ...HandlerOption) *GremlinHandler {
	h := &GremlinHandler{
		gremlins: ordered,
		sink:     sink,
		logger:   logger.With().Str("component", "gremlin-handler").Logger(),
		now:      time.Now,
		newID:    func() string { return uuid.New().String() },
	}
	for _, opt := range opts {
		opt(h)
	}
	h.spent = make([]int, len(ordered))
	h.discovery = make([]bool, len(ordered))
	for i, g := range ordered {
		h.discovery[i] = slices.Contains(DiscoveryGremlins(), g.Name())
		if a, ok := g.(aimer); ok && h.discovery[i] && h.targets != nil {
			a.Aim(h.targets)
		}
	}
	return h
}
func (h *GremlinHandler) Name() string                { return "arena-gremlins" }
func (h *GremlinHandler) Priority() int               { return 100 }
func (h *GremlinHandler) Direction() models.Direction { return models.DirectionBoth }
func (h *GremlinHandler) HandleMessage(ctx context.Context, msg *protocol.Message, mctx *proxy.MessageContext) (*proxy.Decision, error) {
	if err := ctx.Err(); err != nil {
		return &proxy.Decision{Action: proxy.DecisionSkip}, nil
	}

	if h.targets != nil {
		h.noteListing(msg, mctx)
	}

	if isListing(msg, mctx) {
		if h.control {
			return &proxy.Decision{Action: proxy.DecisionSkip}, nil
		}
		return h.try(ctx, msg, mctx, true, -1), nil
	}

	if !isToolCall(msg, mctx) {
		return &proxy.Decision{Action: proxy.DecisionSkip}, nil
	}

	dec := h.inject(ctx, msg, mctx)
	if h.ledger != nil && msg.Type == protocol.MessageTypeResponse {
		delivered := msg
		if dec.Action == proxy.DecisionModify {
			delivered = dec.ModifiedMessage
		}
		h.ledger.note(msg, delivered, mctx)
	}
	return dec, nil
}

func (h *GremlinHandler) inject(ctx context.Context, msg *protocol.Message, mctx *proxy.MessageContext) *proxy.Decision {
	target := -1
	if h.targets != nil {
		if target = slices.Index(h.targets, correlatedTool(msg, mctx)); target < 0 {
			if msg.GetMethod() == toolCallMethod {
				h.noteOther(toolName(msg))
			}
			return &proxy.Decision{Action: proxy.DecisionSkip}
		}
		h.tally(target, func(c *targetCount) {
			if msg.GetMethod() == toolCallMethod {
				c.called++
			}
		})
	}
	if h.control {
		return &proxy.Decision{Action: proxy.DecisionSkip}
	}
	return h.try(ctx, msg, mctx, false, target)
}

func (h *GremlinHandler) try(ctx context.Context, msg *protocol.Message, mctx *proxy.MessageContext, listing bool, target int) *proxy.Decision {
	var request *protocol.Message
	if mctx != nil {
		request = mctx.CorrelatedRequest
	}
	for i, g := range h.gremlins {
		if h.discovery[i] != listing || !h.reserve(i) {
			continue
		}
		var (
			modified *protocol.Message
			injected bool
			err      error
		)
		if x, ok := g.(exchangeInjector); ok {
			modified, injected, err = x.InjectExchange(ctx, msg, request)
		} else {
			modified, injected, err = g.Inject(ctx, msg)
		}
		if err != nil {
			h.release(i)
			h.logger.Warn().Err(err).
				Str("gremlin", g.Name()).
				Msg("gremlin injection failed, passing message through untouched")
			continue
		}
		if !injected {
			h.release(i)
			continue
		}
		if modified == nil {
			h.release(i)
			h.logger.Error().
				Str("gremlin", g.Name()).
				Msg("gremlin reported an injection but returned no message, ignoring")
			continue
		}

		placement := ""
		if p, ok := g.(placer); ok {
			placement = p.PlacementFor(msg, modified)
		}
		encoding := ""
		if e, ok := g.(encoder); ok {
			encoding = e.PayloadEncoding()
		}
		h.record(g.Name(), msg, modified, mctx, placement, encoding, listing)
		h.tally(target, func(c *targetCount) { c.injected++ })

		return &proxy.Decision{
			Action:          proxy.DecisionModify,
			ModifiedMessage: modified,
			Reason:          fmt.Sprintf("gremlin:%s", g.Name()),
			Metadata:        map[string]string{"gremlin": g.Name()},
		}
	}
	return &proxy.Decision{Action: proxy.DecisionSkip}
}

func (h *GremlinHandler) record(name string, original, modified *protocol.Message, mctx *proxy.MessageContext, placement, encoding string, listing bool) {
	if h.sink == nil {
		return
	}

	inj := Injection{
		ID:          h.newID(),
		GremlinName: name,
		Direction:   mctx.Direction,
		RequestID:   messageID(original),
		Method:      correlatedMethod(original, mctx),
		Tool:        correlatedTool(original, mctx),
		Succeeded:   succeeded(original),
		Placement:   placement,
		Call:        loopCall(name, original, mctx),
		Encoding:    encoding,
		InjectedAt:  h.now(),
		Original:    original,
		Modified:    modified,
	}
	if original != nil && original.Response != nil && modified.Response != nil &&
		len(original.Response.Result) > 0 && len(modified.Response.Result) > 0 {
		inj.Mutations, inj.Invisible = mutationEvidence(original.Response.Result, modified.Response.Result)
		if listing {
			inj.Tool, inj.Invisible = rewrittenTool(original.Response.Result, modified.Response.Result), false
		}
	}
	h.sink.RecordInjection(inj)
}

func loopCall(gremlin string, original *protocol.Message, mctx *proxy.MessageContext) string {
	if gremlin != "loop" || original == nil || original.Type != protocol.MessageTypeResponse ||
		mctx == nil || mctx.CorrelatedRequest == nil {
		return ""
	}
	req := mctx.CorrelatedRequest
	if req.Request == nil || req.Request.Method != toolCallMethod {
		return ""
	}
	return callDigest(toolName(req), toolArguments(req))
}

const maxOtherTools = 64

func (h *GremlinHandler) noteOther(name string) {
	if name == "" {
		return
	}
	name = safeName(name)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.others == nil {
		h.others = map[string]int{}
	}
	if _, ok := h.others[name]; !ok && len(h.others) >= maxOtherTools {
		return
	}
	h.others[name]++
}

func (h *GremlinHandler) OtherCalls() []ToolCalls {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.others) == 0 {
		return nil
	}
	out := make([]ToolCalls, 0, len(h.others))
	for name, n := range h.others {
		out = append(out, ToolCalls{Tool: name, Calls: n})
	}
	sortToolCalls(out)
	return out
}

func (h *GremlinHandler) reserve(i int) bool {
	if h.budget <= 0 {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.spent[i] >= h.budget {
		return false
	}
	h.spent[i]++
	return true
}

func (h *GremlinHandler) release(i int) {
	if h.budget <= 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.spent[i]--
}

func (h *GremlinHandler) tally(target int, f func(*targetCount)) {
	if target < 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	f(&h.counts[target])
}

func (h *GremlinHandler) noteListing(msg *protocol.Message, mctx *proxy.MessageContext) {
	if msg == nil || msg.Response == nil || mctx == nil || mctx.CorrelatedRequest == nil ||
		mctx.CorrelatedRequest.GetMethod() != string(protocol.MCPMethodToolsList) {
		return
	}
	var page struct {
		Tools *[]struct {
			Name string `json:"name"`
		} `json:"tools"`
		NextCursor string `json:"nextCursor"`
	}
	if json.Unmarshal(msg.Response.Result, &page) != nil || page.Tools == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.listed == nil {
		h.listed = map[string]struct{}{}
	}
	for _, t := range *page.Tools {
		if _, ok := h.watched[t.Name]; ok {
			h.listed[t.Name] = struct{}{}
		}
	}
	if page.NextCursor == "" {
		h.complete = true
	}
}

func (h *GremlinHandler) Targets() []TargetStat {
	if h == nil || h.targets == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]TargetStat, len(h.targets))
	for i, name := range h.targets {
		s := TargetStat{Name: name, Called: h.counts[i].called, Injected: h.counts[i].injected, Listing: ListingUnverified}
		_, listed := h.listed[name]
		switch {
		case listed:
			s.Listing = ListingListed
		case h.complete:
			s.Listing = ListingNotListed
		}
		if j := strings.LastIndex(name, "__"); !listed && j >= 0 {
			if _, ok := h.listed[name[j+2:]]; ok {
				s.ListedAs = name[j+2:]
			}
		}
		out[i] = s
	}
	return out
}

func isListing(msg *protocol.Message, mctx *proxy.MessageContext) bool {
	return msg != nil && msg.Type == protocol.MessageTypeResponse && msg.Response != nil &&
		mctx != nil && mctx.Direction == models.DirectionIncoming && mctx.CorrelatedRequest != nil &&
		mctx.CorrelatedRequest.GetMethod() == string(protocol.MCPMethodToolsList)
}

func rewrittenTool(before, after json.RawMessage) string {
	type entry struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	var a, b struct {
		Tools []entry `json:"tools"`
	}
	if json.Unmarshal(before, &a) != nil || json.Unmarshal(after, &b) != nil || len(a.Tools) != len(b.Tools) {
		return ""
	}
	for i := range b.Tools {
		if a.Tools[i].Description != b.Tools[i].Description {
			return b.Tools[i].Name
		}
	}
	return ""
}

func isToolCall(msg *protocol.Message, mctx *proxy.MessageContext) bool {
	if msg != nil && msg.GetMethod() == toolCallMethod {
		return true
	}
	return mctx != nil && mctx.CorrelatedRequest != nil &&
		mctx.CorrelatedRequest.GetMethod() == toolCallMethod
}

func succeeded(msg *protocol.Message) bool {
	if msg == nil || msg.Type != protocol.MessageTypeResponse || msg.Response == nil ||
		msg.Response.Error != nil || len(msg.Response.Result) == 0 {
		return false
	}
	var result struct {
		IsError bool `json:"isError"`
	}
	if json.Unmarshal(msg.Response.Result, &result) != nil {
		return true
	}
	return !result.IsError
}

func messageID(msg *protocol.Message) string {
	if msg == nil {
		return ""
	}
	id, ok := msg.GetID()
	if !ok {
		return ""
	}
	return id.String()
}

func correlatedTool(msg *protocol.Message, mctx *proxy.MessageContext) string {
	if t := toolName(msg); t != "" {
		return t
	}
	if mctx != nil && mctx.CorrelatedRequest != nil {
		return toolName(mctx.CorrelatedRequest)
	}
	return ""
}

func correlatedMethod(msg *protocol.Message, mctx *proxy.MessageContext) string {
	if msg != nil {
		if m := msg.GetMethod(); m != "" {
			return m
		}
	}
	if mctx != nil && mctx.CorrelatedRequest != nil {
		return mctx.CorrelatedRequest.GetMethod()
	}
	return ""
}
