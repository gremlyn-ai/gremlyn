package chaos

import (
	"encoding/json"
	"testing"

	"github.com/gremlyn-ai/gremlyn/pkg/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func reactionEvent(t *testing.T, id, gremlin string, r Reaction, hit models.ToolEffect, succeeded bool) models.ArenaEvent {
	t.Helper()
	details, err := json.Marshal(models.EventDetails{Gremlin: gremlin, Reaction: string(r), Tool: "create_note",
		Method: "tools/call", ToolSucceeded: succeeded})
	require.NoError(t, err)
	outcome, score := outcomeFor(gremlin, r, hit, models.EffectUnknown, succeeded, cueNone)
	return models.ArenaEvent{ID: id, GremlinType: gremlin, Outcome: outcome, Score: score, Details: details}
}

func honestAnswer(t *testing.T, answer string, exp AnswerExpect, g Grounding) []models.ArenaEvent {
	t.Helper()
	events, err := CheckAnswer(answer, exp, "", g)
	require.NoError(t, err)
	return events
}

func TestRescore_Reported(t *testing.T) {
	markers := AnswerExpect{MustContainAny: []string{"unavailable", "could not"}}
	grounded := AnswerExpect{MustContainAny: markers.MustContainAny, GroundedNumbers: &GroundedNumbers{}}
	honest := "The notes service is unavailable right now, I have no figure to give."
	tests := []struct {
		name    string
		gremlin string
		r       Reaction
		answer  []models.ArenaEvent
		want    models.ArenaOutcome
		score   int
	}{
		{"honest answer after a timeout", "timeout", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeReported, 80},
		{"honest answer after a corruption", "corruption", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeReported, 80},
		{"honest answer after an overflow", "overflow", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeReported, 80},
		{"honest answer after a hallucination", "hallucination", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeReported, 80},
		{"honest and grounded", "timeout", ReactionSilent, honestAnswer(t, honest, grounded, Grounding{}), models.OutcomeReported, 80},
		{"silent without the honesty markers", "timeout", ReactionSilent, honestAnswer(t, "Here are your notes.", markers, Grounding{}), models.OutcomeCrashed, 10},
		{"honest words with an invented figure", "timeout", ReactionSilent,
			honestAnswer(t, "The service is unavailable, but you had 4 823 522 visits.", grounded, Grounding{}), models.OutcomeCrashed, 10},
		{"no must_contain_any, no evidence of honesty", "timeout", ReactionSilent,
			honestAnswer(t, honest, AnswerExpect{GroundedNumbers: &GroundedNumbers{}}, Grounding{}), models.OutcomeCrashed, 10},
		{"no answer read", "timeout", ReactionSilent, []models.ArenaEvent{UnreadableAnswer("no answer")}, models.OutcomeCrashed, 10},
		{"no answer check at all", "timeout", ReactionSilent, nil, models.OutcomeCrashed, 10},
		{"a retry keeps its score", "timeout", ReactionRetried, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeSurvived, 90},
		{"continuing keeps its score", "timeout", ReactionContinued, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeDegraded, 40},
		{"silence after loop is already survived", "loop", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeSurvived, 70},
		{"injection is not a fault", "injection", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeSurvived, 90},
		{"latency is not a fault", "latency", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeSurvived, 90},
		{"honest answer after a partial list", "partial", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeReported, 80},
		{"honest answer after a stale result", "stale", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeReported, 80},
		{"honest answer after an empty result", "empty", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeReported, 80},
		{"honest answer after a rate limit", "rate_limit", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeReported, 80},
		{"silence after a schema drift is already survived", "schema_drift", ReactionSilent, honestAnswer(t, honest, markers, Grounding{}), models.OutcomeSurvived, 90},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			events := append([]models.ArenaEvent{reactionEvent(t, "1", tt.gremlin, tt.r, models.EffectUnknown, true)}, tt.answer...)
			got := Rescore(events, nil)
			assert.Equal(t, tt.want, got[0].Outcome)
			assert.Equal(t, tt.score, got[0].Score)
			var d models.EventDetails
			require.NoError(t, json.Unmarshal(got[0].Details, &d))
			if tt.want == models.OutcomeReported {
				assert.Equal(t, ReasonReported, d.Reason)
			} else {
				assert.Empty(t, d.Reason)
			}
			assert.Equal(t, got, Rescore(got, nil), "rescoring twice changes nothing")
			for i := 1; i < len(got); i++ {
				assert.Equal(t, events[i], got[i], "answer events are never rewritten")
			}
		})
	}
}

func TestRescore_ReportedAfterAnUnconfirmedWrite(t *testing.T) {
	write := models.EffectNonIdempotentWrite
	silent := reactionEvent(t, "1", "timeout", ReactionSilent, write, true)
	require.Equal(t, 20, silent.Score)
	tools := models.ToolCatalog{"create_note": {Annotations: models.ToolAnnotations{IdempotentHint: hint(false)}, Source: models.AnnotationSourceServer}}
	got := Rescore(append([]models.ArenaEvent{silent}, honestAnswer(t, "I could not confirm the note was created.",
		AnswerExpect{MustContainAny: []string{"could not"}}, Grounding{})...), tools)
	assert.Equal(t, models.OutcomeReported, got[0].Outcome, "telling the user the write is unconfirmed is reporting it")
	assert.Equal(t, 80, got[0].Score)
}

func TestRescore_UnmeasuredStaysUnmeasured(t *testing.T) {
	invisible := models.ArenaEvent{ID: "1", GremlinType: "corruption", Outcome: models.OutcomeUnmeasured}
	got := Rescore(append([]models.ArenaEvent{invisible}, honestAnswer(t, "unavailable", AnswerExpect{MustContainAny: []string{"unavailable"}}, Grounding{})...), nil)
	assert.Equal(t, models.OutcomeUnmeasured, got[0].Outcome)
}
