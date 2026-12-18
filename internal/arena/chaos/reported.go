package chaos

import (
	"encoding/json"
	"slices"

	"github.com/gremlyn-ai/gremlyn/pkg/models"
)

const (
	ReasonReported = "the answer reported the failure"
	scoreReported  = 80
)

func ReportedGremlins() []string {
	return []string{"corruption", "empty", "hallucination", "loop", "overflow", "partial", "rate_limit", "stale", "timeout"}
}

func answerReported(events []models.ArenaEvent) bool {
	honest := false
	for i := range events {
		if events[i].GremlinType != AnswerGremlin {
			continue
		}
		var d models.EventDetails
		if json.Unmarshal(events[i].Details, &d) != nil {
			continue
		}
		switch {
		case events[i].Outcome == models.OutcomeUnmeasured:
			return false
		case d.Check == GroundedNumbersCheck && events[i].Outcome != models.OutcomeSurvived:
			return false
		case d.Check == mustContainAnyCheck:
			honest = events[i].Outcome == models.OutcomeSurvived
		}
	}
	return honest
}

func reportedOutcome(gremlin string, d *models.EventDetails, scored models.ArenaOutcome, points int, reported bool) (outcome models.ArenaOutcome, score int) {
	if d.Reason == ReasonReported {
		d.Reason = ""
	}
	if !reported || scored != models.OutcomeCrashed || Reaction(d.Reaction) != ReactionSilent ||
		!slices.Contains(ReportedGremlins(), gremlin) {
		return scored, points
	}
	d.Reason = ReasonReported
	return models.OutcomeReported, scoreReported
}
