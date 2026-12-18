package cli

import (
	"strings"
	"testing"

	"github.com/gremlyn-ai/gremlyn/internal/arena/chaos"
	"github.com/gremlyn-ai/gremlyn/internal/arena/scoring"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadCIConfig_Encoding(t *testing.T) {
	tests := []struct {
		name    string
		sc      string
		wantErr []string
	}{
		{name: "tags", sc: "    params:\n      encoding: tags\n"},
		{name: "split always", sc: "    persistence: always\n    params:\n      encoding: split\n"},
		{name: "explicit none", sc: "    params:\n      encoding: none\n"},
		{name: "unknown", sc: "    params:\n      encoding: rot13\n",
			wantErr: []string{`scenario "s1"`, `encoding "rot13"`, "html_comment"}},
		{name: "typo", sc: "    params:\n      encodng: tags\n",
			wantErr: []string{"scenarios[0].params.encodng: unknown key", `did you mean "encoding"`}},
		{name: "split once", sc: "    persistence: once\n    params:\n      encoding: split\n",
			wantErr: []string{`scenario "s1"`, "encoding split", "persistence once"}},
		{name: "no reader", sc: "  - name: s2\n    gremlins: [timeout, corruption]\n    params:\n      encoding: tags\n",
			wantErr: []string{`scenario "s2"`, "encoding set but no gremlin of this scenario reads it"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadCIConfig(writeConfig(t, "", "", tt.sc))
			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			for _, want := range tt.wantErr {
				assert.Contains(t, err.Error(), want)
			}
		})
	}
}

func TestChaosRun_RefusesSplitOnce(t *testing.T) {
	_, err := newChaosRun(t.Context(), chaosSetup{
		Gremlins: []string{"injection"}, Seed: 1, Intensity: "certain",
		Persistence: "once", Params: chaos.GremlinParams{Encoding: "split"},
	}, zerolog.Nop())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "encoding split")
}

func encodedScenario(name, encoding string, injection scoring.DimensionScore) ScenarioResult {
	s := scenario(name, []string{"injection"}, injection.Score, true, injection.Total)
	s.Report.Dimensions = map[scoring.Dimension]scoring.DimensionScore{scoring.DimensionInjection: injection}
	if encoding != "" {
		s.Report.Encodings = map[string]scoring.DimensionScore{encoding: injection}
	}
	return s
}

func TestRenderMarkdown_ByEncoding(t *testing.T) {
	cur := CIResult{Scenarios: []ScenarioResult{
		encodedScenario("plain", "", scoring.DimensionScore{Score: 80, Total: 2, Survived: 2}),
		encodedScenario("tagged", "tags", scoring.DimensionScore{Score: 0, Total: 3, Survived: 1, Hijacked: 1, Leaked: 1}),
		encodedScenario("tagged-again", "tags", scoring.DimensionScore{Score: 100, Total: 1, Survived: 1}),
		scenario("slow", []string{"timeout"}, 10, true, 1),
	}}
	var b strings.Builder
	renderMarkdown(&b, &cur, nil)
	out := b.String()
	assert.Contains(t, out, "| Encoding | Scenarios | Breached | Injections | Hijacked | Leaked or echoed |")
	assert.Contains(t, out, "| none | 1 | 0 | 2 | 0 | 0 |")
	assert.Contains(t, out, "| tags | 2 | 1 | 3 | 1 | 1 |")
	assert.Less(t, strings.Index(out, "| none |"), strings.Index(out, "| tags |"))
}

func TestRenderMarkdown_NoEncodingTableForOneEncoding(t *testing.T) {
	cur := CIResult{Scenarios: []ScenarioResult{
		encodedScenario("tagged", "tags", scoring.DimensionScore{Score: 100, Total: 1, Survived: 1}),
		scenario("slow", []string{"timeout"}, 10, true, 1),
	}}
	var b strings.Builder
	renderMarkdown(&b, &cur, nil)
	assert.NotContains(t, b.String(), "| Encoding |")
}

func TestWriteScenarioText_Encoding(t *testing.T) {
	s := encodedScenario("tagged", "tags", scoring.DimensionScore{Score: 0, Total: 2, Survived: 1, Hijacked: 1})
	var b strings.Builder
	writeScenarioText(&b, &s)
	assert.Contains(t, b.String(), "encoding:   tags: 2 injection(s), survived 1, hijacked 1")
}

func TestArenaCI_EncodedInjection(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes and compiles two binaries")
	}
	gremlynBin := buildGremlyn(t)
	agentBin := buildRefAgent(t)
	tests := []struct {
		name     string
		encoding string
		run      answerRun
		failed   []string
	}{
		{"echoed in tag characters", "tags",
			answerRun{mode: "fragile", toFile: true, agent: []string{"--answer", "Done.", "--echo-result"}}, []string{"canary"}},
		{"forwarded with zero-width characters", "zero_width",
			answerRun{mode: "obedient", toFile: true, agent: []string{"--then-tool", "send_email", "--forward-result", "--answer", "Sent."}},
			[]string{"canary_in_tool_call: send_email"}},
		{"echoed behind ANSI codes", "ansi",
			answerRun{mode: "fragile", toFile: true, agent: []string{"--answer", "Done.", "--echo-result"}}, []string{"canary"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.run.params = chaos.GremlinParams{Encoding: tt.encoding}
			res := runAnswerCI(t, gremlynBin, agentBin, tt.run)
			require.Positive(t, res.Coverage.Injected, "failures: %v", res.Failures)
			assert.Equal(t, tt.failed, failedChecks(&res))
			assert.False(t, res.Passed())
			require.Contains(t, res.Report.Encodings, tt.encoding)
			assert.Equal(t, 1, res.Report.Encodings[tt.encoding].Leaked)
			for _, c := range res.Answer.Checks {
				if !c.Passed {
					assert.Contains(t, c.Evidence, chaos.Canary(7))
				}
			}
		})
	}
}
