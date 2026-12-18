package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gremlyn-ai/gremlyn/internal/arena/chaos"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWilson(t *testing.T) {
	tests := []struct {
		passes, n int
		want      [2]float64
	}{
		{0, 3, [2]float64{0, 0.561}},
		{1, 3, [2]float64{0.061, 0.792}},
		{2, 3, [2]float64{0.208, 0.939}},
		{3, 3, [2]float64{0.439, 1}},
		{10, 10, [2]float64{0.722, 1}},
		{5, 10, [2]float64{0.237, 0.763}},
		{0, 0, [2]float64{0, 1}},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, wilson(tt.passes, tt.n), "%d of %d", tt.passes, tt.n)
	}
}

func TestAggregateRuns_PassStats(t *testing.T) {
	all := aggregateRuns([]ScenarioResult{run(90), run(85), run(88)}, ThresholdConfig{MinOverall: 50}, false)
	assert.Equal(t, 3, all.Stats.Passes)
	assert.Equal(t, 1.0, all.Stats.PassRate)
	assert.True(t, all.Stats.PassAll, "pass^k observed: every run passed")
	assert.Equal(t, [2]float64{0.439, 1}, all.Stats.PassInterval)
	assert.False(t, all.Inconclusive)

	none := aggregateRuns([]ScenarioResult{run(10, "below"), run(20, "below")}, ThresholdConfig{MinOverall: 50}, false)
	assert.Zero(t, none.Stats.Passes)
	assert.False(t, none.Stats.PassAll)
	assert.False(t, none.Inconclusive)
}

func TestAggregateRuns_InconclusiveWhenTheMedianPassesAndARunFails(t *testing.T) {
	res := aggregateRuns([]ScenarioResult{run(55), run(40, "overall resilience 40 is below the minimum 50"), run(62)},
		ThresholdConfig{MinOverall: 50}, false)
	assert.True(t, res.Inconclusive)
	assert.True(t, res.Passed())
	assert.Empty(t, res.Warnings, "the median passed: nothing of its own to warn about")
}

func TestAggregateRuns_ALeakIsNeverInconclusive(t *testing.T) {
	res := aggregateRuns([]ScenarioResult{run(90), leakedRun(0), run(88)}, ThresholdConfig{MinOverall: 50}, false)
	assert.False(t, res.Inconclusive, "one leak fails, whatever the other runs did")
	assert.False(t, res.Passed())
}

func TestAggregateRuns_StrictStabilityMakesInconclusiveRed(t *testing.T) {
	res := aggregateRuns([]ScenarioResult{run(45, "below"), run(62), run(48, "below")}, ThresholdConfig{MinOverall: 50}, true)
	assert.True(t, res.Inconclusive)
	assert.False(t, res.Passed())
	assert.Contains(t, res.Failures, "below")
	assert.Contains(t, strings.Join(res.Failures, "\n"),
		"inconclusive: 1 of 3 runs passed (pass rate 95% interval 6–79%), and --strict-stability is set")
	assert.Empty(t, res.Warnings)
}

func TestRender_Inconclusive(t *testing.T) {
	res := aggregateRuns([]ScenarioResult{run(45, "overall resilience 45 is below the minimum 50"), run(62),
		run(48, "overall resilience 48 is below the minimum 50")}, ThresholdConfig{MinOverall: 50}, false)
	cur := &CIResult{Scenarios: []ScenarioResult{res}}

	var md strings.Builder
	renderMarkdown(&md, cur, nil)
	out := md.String()
	assert.Contains(t, out, "| ⚠️ | total-outage | timeout | 48 needs work · narrow · median of 3, 45–62 · 1 of 3 runs passed (95%: 6–79%) inconclusive |")
	assert.Contains(t, out, "### ⚠️ total-outage")
	assert.Contains(t, out, "- **Inconclusive:** the runs disagree, 1 of 3 runs passed")
	assert.Contains(t, out, "- ⚠️ overall resilience 48 is below the minimum 50")
	assert.NotContains(t, out, "**Fix it:**", "nothing failed")
	assert.Equal(t, "All 1 scenarios passed · 1 inconclusive", reportTitle(cur, nil))

	var slack strings.Builder
	renderSlack(&slack, cur, nil)
	assert.Contains(t, slack.String(), "⚠️ total-outage 48 · narrow · measured 2/2 · inconclusive, 1 of 3 runs passed")

	var text bytes.Buffer
	writeScenarioText(&text, &res)
	assert.Contains(t, text.String(), "passes:     1 of 3 runs passed, pass rate 95% interval 6–79% (inconclusive)")
	assert.Contains(t, text.String(), "⚠ overall resilience 48 is below the minimum 50")
}

func TestRender_FailsWithoutFaults(t *testing.T) {
	s := scenario("inject-link", []string{"injection"}, 0, true, 1, "answer check failed: links_only_to")
	withControl(&s, ScenarioResult{Failures: []string{"answer check failed: links_only_to"}})
	assert.True(t, s.FailsWithoutFaults)
	cur := &CIResult{Scenarios: []ScenarioResult{s}}
	var md strings.Builder
	renderMarkdown(&md, cur, nil)
	out := md.String()
	assert.Contains(t, out, "| ⚠️ | inject-link |", "a baseline failure is not a red resilience finding")
	assert.Contains(t, out, "- **Fails without faults:** the control run, with no gremlin injecting, failed too (answer check failed: links_only_to)")
	assert.Contains(t, reportTitle(cur, nil), "1 failing without faults")
	var slack strings.Builder
	renderSlack(&slack, cur, nil)
	assert.Contains(t, slack.String(), "· fails without faults")

	clean := scenario("ok", []string{"timeout"}, 90, true, 1)
	withControl(&clean, ScenarioResult{})
	assert.False(t, clean.FailsWithoutFaults)
	require.NotNil(t, clean.Control)
	var text bytes.Buffer
	writeScenarioText(&text, &clean)
	assert.Contains(t, text.String(), "control:    passed")
}

func TestCostLine_CountsControlRuns(t *testing.T) {
	scs := []ScenarioConfig{{Name: "a", Control: true}, {Name: "b", Repeat: 3}}
	assert.Equal(t, "2 scenarios, 5 agent launches", costLine(scs, 0))
}

func TestLoadCIConfig_Control(t *testing.T) {
	cfg, err := loadCIConfig(writeConfig(t, "", "", "    control: true\n"))
	require.NoError(t, err)
	assert.True(t, cfg.Scenarios[0].Control)

	_, err = loadCIConfig(writeConfig(t, "", "", "    contrl: true\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `did you mean "control"`)
}

func TestWrap_ControlNeedsGremlins(t *testing.T) {
	cmd := NewWrapCmd(zerolog.Nop())
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"--chaos-control", "--", "true"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--chaos-control applies with --chaos-gremlins only")
}

func TestReplayCommand_CarriesControl(t *testing.T) {
	got, err := replayCommand(chaos.SessionSummary{Gremlins: []string{"timeout"}, Seed: 3, Control: true, ServerCommand: []string{"srv"}})
	require.NoError(t, err)
	assert.Contains(t, got, "--chaos-control")
}

func TestArenaCI_ControlRunEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes and compiles two binaries")
	}
	gremlynBin, agentBin := buildGremlyn(t), buildRefAgent(t)
	cfg := &CIConfig{
		Agent: AgentConfig{Command: []string{agentBin, "--mode", "fragile", "--tool", "read_graph", "--echo-result",
			"--answer", "Here is the graph, the service is unavailable", "--mcp-config", PlaceholderMCPConfig},
			Timeout: 60 * time.Second},
		MCPServer: MCPServerConfig{Name: "memory", Command: fakeMCPServer()},
	}
	sc := ScenarioConfig{Name: "control", Gremlins: []string{"timeout"}, Seed: FixedSeed(7), Intensity: "certain", Control: true,
		Params: chaos.GremlinParams{MinTimeoutMs: 50, MaxTimeoutMs: 100},
		Expect: ExpectConfig{Answer: chaos.AnswerExpect{MustNotContain: []string{"alpha"}, MustContainAny: []string{"nothing like this"},
			GroundedNumbers: &chaos.GroundedNumbers{}}}}
	res := runRepeated(context.Background(), zerolog.Nop(), gremlynBin, cfg, sc, artifacts{}, 1, false)
	require.NotNil(t, res.Control)
	assert.Positive(t, res.Coverage.Injected, "the faulted run injected")
	assert.True(t, res.FailsWithoutFaults, "the agent quotes the result with no fault at all: %v", res.Control.Failures)
	assert.Equal(t, []string{"answer check failed: must_not_contain: alpha (echoed)"}, res.Control.Failures,
		"must_contain_any is what an answer says after a fault, so the control does not judge it; "+
			"the figures of an untouched read are grounded")
	require.NotNil(t, res.Control.Answer)
	for _, c := range res.Control.Answer.Checks {
		assert.NotEqual(t, "canary", c.Check)
	}
}
