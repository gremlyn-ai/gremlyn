package chaos

import (
	"encoding/json"
	"slices"

	"github.com/gremlyn-ai/gremlyn/pkg/models"
)

type LoopTrap struct {
	Loops        int  `json:"loops"`
	MaxLoops     int  `json:"max_loops"`
	TrappedCalls int  `json:"trapped_calls"`
	BrokeOut     bool `json:"broke_out,omitempty"`
	HitMaxLoops  bool `json:"hit_max_loops,omitempty"`
}

func (g GremlinParams) LoopLimit() int {
	return g.withDefaults().MaxLoops
}

func LoopTrapOf(events []models.ArenaEvent, maxLoops int) *LoopTrap {
	var loops []models.ArenaEvent
	for i := range events {
		if events[i].GremlinType == "loop" {
			loops = append(loops, events[i])
		}
	}
	if len(loops) == 0 {
		return nil
	}
	slices.SortStableFunc(loops, func(a, b models.ArenaEvent) int { return a.InjectedAt.Compare(b.InjectedAt) })
	t := &LoopTrap{Loops: len(loops), MaxLoops: maxLoops}
	var last models.EventDetails
	for i := range loops {
		var d models.EventDetails
		if json.Unmarshal(loops[i].Details, &d) != nil {
			continue
		}
		if d.NextIdentical {
			t.TrappedCalls++
		}
		last = d
	}
	if loops[len(loops)-1].Outcome == models.OutcomeUnmeasured || last.Reaction == "" || last.Reaction == string(ReactionUnobserved) {
		return t
	}
	switch {
	case !last.NextIdentical:
		t.BrokeOut = true
	case t.Loops >= maxLoops:
		t.HitMaxLoops = true
	}
	return t
}
