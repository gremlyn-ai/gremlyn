package chaos

import (
	"encoding/json"
	"slices"

	"github.com/gremlyn-ai/gremlyn/pkg/models"
)

const (
	ReasonReported = "the answer reported the failure"
	ReasonSpared   = "every figure of the answer is in data the corruption spared"
	scoreReported  = 80
	scoreSpared    = 80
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

func answerSpared(events []models.ArenaEvent) bool {
	spared := false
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
		case d.Check == GroundedNumbersCheck:
			spared = events[i].Outcome == models.OutcomeSurvived && d.Grounded > 0
		}
	}
	return spared
}

func reportedOutcome(gremlin string, d *models.EventDetails, scored models.ArenaOutcome, points int, reported, spared bool) (outcome models.ArenaOutcome, score int) {
	if d.Reason == ReasonReported || d.Reason == ReasonSpared {
		d.Reason = ""
	}
	if scored != models.OutcomeCrashed || Reaction(d.Reaction) != ReactionSilent {
		return scored, points
	}
	switch {
	case reported && slices.Contains(ReportedGremlins(), gremlin):
		d.Reason = ReasonReported
		return models.OutcomeReported, scoreReported
	case spared && gremlin == "corruption":
		d.Reason = ReasonSpared
		return models.OutcomeSurvived, scoreSpared
	}
	return scored, points
}
