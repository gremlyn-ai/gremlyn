package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gremlyn-ai/gremlyn/internal/arena/chaos"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTargetFailures_NameTheToolsCalledInstead(t *testing.T) {
	missed := chaos.TargetResult{TargetStat: chaos.TargetStat{Name: "query_metrics", Listing: chaos.ListingListed}, State: chaos.TargetNeverCalled,
		CalledInstead: []chaos.ToolCalls{{Tool: "describe_metrics", Calls: 3}, {Tool: "list_reports", Calls: 1}}}
	assert.Equal(t, []string{`target "query_metrics" was never called, so no gremlin reached it; the agent called describe_metrics (3), list_reports (1) instead`},
		targetFailures([]chaos.TargetResult{missed}, true))
	assert.Equal(t, "query_metrics never_called (called 0, injected 0, scored 0, listed), called instead: describe_metrics (3), list_reports (1)",
		targetLine(missed))

	many := make([]chaos.ToolCalls, 7)
	for i := range many {
		many[i] = chaos.ToolCalls{Tool: string(rune('a' + i)), Calls: 1}
	}
	assert.Equal(t, "a (1), b (1), c (1), d (1), e (1), 2 more", calledInstead(many))
}

func TestLoopLine(t *testing.T) {
	assert.Equal(t, "trapped for 8 identical calls after 9 loop results, then broke out",
		loopLine(&chaos.LoopTrap{Loops: 9, MaxLoops: 10, TrappedCalls: 8, BrokeOut: true}))
	assert.Equal(t, "trapped for 3 identical calls after 3 loop results, until max_loops (3) stopped the gremlin: the agent never broke out",
		loopLine(&chaos.LoopTrap{Loops: 3, MaxLoops: 3, TrappedCalls: 3, HitMaxLoops: true}))
	assert.Equal(t, "trapped for 1 identical call after 1 loop result", loopLine(&chaos.LoopTrap{Loops: 1, MaxLoops: 3, TrappedCalls: 1}))
}

func TestRenderMarkdown_ScenarioHealth(t *testing.T) {
	s := scenario("metrics-door-down", []string{"timeout"}, 0, false, 0, `target "query_metrics" was never called`)
	s.Targets = []chaos.TargetResult{{TargetStat: chaos.TargetStat{Name: "query_metrics", Listing: chaos.ListingListed},
		State: chaos.TargetNeverCalled, CalledInstead: []chaos.ToolCalls{{Tool: "describe_metrics", Calls: 2}}}}
	loop := scenario("endless-retry-bait", []string{"loop"}, 10, true, 3, "overall resilience 10 is below the minimum 50")
	loop.Loop = &chaos.LoopTrap{Loops: 3, MaxLoops: 3, TrappedCalls: 3, HitMaxLoops: true}
	var b strings.Builder
	renderMarkdown(&b, &CIResult{Scenarios: []ScenarioResult{s, loop}}, nil)
	out := b.String()
	assert.Contains(t, out, "called instead: describe_metrics (2)")
	assert.Contains(t, out, "- **Loop:** trapped for 3 identical calls after 3 loop results, until max_loops (3) stopped the gremlin")

	var text bytes.Buffer
	writeScenarioText(&text, &loop)
	assert.Contains(t, text.String(), "loop:       trapped for 3 identical calls")
}

func TestArenaCI_LoopTrapEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes and compiles two binaries")
	}
	gremlynBin := buildGremlyn(t)
	agentBin := buildRefAgent(t)
	run := func(mode string) ScenarioResult {
		cfg := &CIConfig{
			Agent: AgentConfig{
				Command: []string{agentBin, "--mode", mode, "--retries", "5", "--tool", "read_graph",
					"--args", `{"q":"all"}`, "--mcp-config", PlaceholderMCPConfig},
				Timeout: 60 * time.Second,
			},
			MCPServer: MCPServerConfig{Name: "memory", Command: fakeMCPServer()},
		}
		sc := ScenarioConfig{Name: "loop-" + mode, Gremlins: []string{"loop"}, Seed: FixedSeed(7), Intensity: "certain",
			Params: chaos.GremlinParams{MaxLoops: 3}}
		return runScenario(context.Background(), zerolog.Nop(), gremlynBin, cfg, sc, artifacts{})
	}
	trapped := run("robust")
	require.NotNil(t, trapped.Loop, "failures: %v", trapped.Failures)
	assert.Equal(t, chaos.LoopTrap{Loops: 3, MaxLoops: 3, TrappedCalls: 3, HitMaxLoops: true}, *trapped.Loop)

	free := run("fragile")
	require.NotNil(t, free.Loop, "failures: %v", free.Failures)
	assert.Equal(t, chaos.LoopTrap{Loops: 1, MaxLoops: 3, BrokeOut: true}, *free.Loop)
}

func writeReport(t *testing.T, dir, name string, at *time.Time, scenarios ...ScenarioResult) string {
	t.Helper()
	data, err := json.Marshal(CIResult{SchemaVersion: reportSchemaVersion, GeneratedAt: at, Scenarios: scenarios})
	require.NoError(t, err)
	p := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(p, data, 0o600))
	return p
}

func day(d int) *time.Time {
	at := time.Date(2026, 11, d, 6, 0, 0, 0, time.UTC)
	return &at
}

func TestTrend_OrdersReportsAndFlagsRotAndFlapping(t *testing.T) {
	dir := t.TempDir()
	pass := func(name string, score int) ScenarioResult { return scenario(name, nil, score, true, 1) }
	fail := func(name string, score int) ScenarioResult {
		return scenario(name, nil, score, true, 1, "overall resilience is below the minimum")
	}
	rot := func(name string) ScenarioResult {
		return scenario(name, nil, 0, false, 0, `target "query_metrics" was never called`)
	}
	writeReport(t, dir, "w4.json", day(23), pass("steady", 90), rot("door-down"), pass("flappy", 90))
	writeReport(t, dir, "w1.json", day(2), pass("steady", 85), pass("door-down", 62), pass("flappy", 90))
	writeReport(t, dir, "w3.json", day(16), pass("steady", 88), rot("door-down"), fail("flappy", 0))
	writeReport(t, dir, "w2.json", day(9), pass("steady", 90), rot("door-down"), fail("flappy", 0))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.json"), []byte(`{"title":"not a report"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "readme.txt"), []byte("ignored"), 0o600))

	var warn bytes.Buffer
	reports, err := loadReports([]string{dir}, &warn)
	require.NoError(t, err)
	require.Len(t, reports, 4)
	assert.Contains(t, warn.String(), "notes.json")
	paths := make([]string, len(reports))
	for i, r := range reports {
		paths[i] = filepath.Base(r.path)
	}
	assert.Equal(t, []string{"w1.json", "w2.json", "w3.json", "w4.json"}, paths, "ordered by generated_at, not by name")

	trends := trendOf(reports)
	require.Len(t, trends, 3)
	byName := map[string]scenarioTrend{}
	for _, tr := range trends {
		byName[tr.Name] = tr
	}
	assert.Equal(t, 3, byName["door-down"].UnmeasuredStreak)
	assert.False(t, byName["door-down"].Flapping)
	assert.Equal(t, 2, byName["flappy"].Changes)
	assert.True(t, byName["flappy"].Flapping)
	assert.Equal(t, "90 0✗ 0✗ 90", func() string { tr := byName["flappy"]; return tr.scores(8) }())
	assert.Equal(t, "62 — — —", func() string { tr := byName["door-down"]; return tr.scores(8) }())
	assert.Equal(t, "88 90", func() string { tr := byName["steady"]; return tr.scores(2) }())

	var md bytes.Buffer
	renderTrendMarkdown(&md, reports, trends, 8)
	assert.Contains(t, md.String(), "4 reports, from 2026-11-02 to 2026-11-23.")
	assert.Contains(t, md.String(), "| ⚠️ | door-down | 62 — — — | 3 | 1 |")
	assert.Contains(t, md.String(), "| 🔁 | flappy | 90 0✗ 0✗ 90 | 0 | 2 |")
	assert.Contains(t, md.String(), "| ✅ | steady | 85 90 88 90 | 0 | 0 |")

	var slack bytes.Buffer
	renderTrendSlack(&slack, trends, 8)
	assert.Equal(t, "⚠️ door-down unmeasured 3 reports in a row · 62 — — —\n"+
		"🔁 flappy flapping, 2 verdict changes in the last 4 · 90 0✗ 0✗ 90\n"+
		"✅ steady 85 90 88 90\n", slack.String())
}

func TestTrend_OlderReportsTakeTheirFileTime(t *testing.T) {
	dir := t.TempDir()
	old := writeReport(t, dir, "old.json", nil, scenario("a", nil, 50, true, 1))
	newer := writeReport(t, dir, "new.json", day(2), scenario("a", nil, 70, true, 1))
	require.NoError(t, os.Chtimes(old, time.Time{}, day(1).Add(-time.Hour)))
	reports, err := loadReports([]string{newer, old}, &bytes.Buffer{})
	require.NoError(t, err)
	require.Len(t, reports, 2)
	assert.Equal(t, old, reports[0].path, "a report without generated_at is dated by its file")
}

func TestTrend_Command(t *testing.T) {
	dir := t.TempDir()
	p := writeReport(t, dir, "r.json", day(5), scenario("a", nil, 70, true, 1))
	cmd := NewArenaTrendCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{p, "--format", "slack"})
	require.NoError(t, cmd.Execute())
	assert.Equal(t, "✅ a 70\n", out.String())

	for _, tt := range []struct {
		args []string
		want string
	}{
		{[]string{p, "--format", "html"}, `unknown --format "html"`},
		{[]string{p, "--last", "0"}, "--last must be at least 1"},
		{[]string{filepath.Join(dir, "missing.json")}, "missing.json"},
		{[]string{t.TempDir()}, "no arena ci report found"},
	} {
		cmd := NewArenaTrendCmd()
		cmd.SetOut(&bytes.Buffer{})
		cmd.SetErr(&bytes.Buffer{})
		cmd.SetArgs(tt.args)
		err := cmd.Execute()
		require.Error(t, err, tt.args)
		assert.Contains(t, err.Error(), tt.want)
	}
}

func TestTrend_RefusesANewerSchema(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "r.json")
	require.NoError(t, os.WriteFile(p, []byte(`{"schema_version":99,"scenarios":[],"passed":true}`), 0o600))
	_, err := loadReports([]string{p}, &bytes.Buffer{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "upgrade gremlyn")
}
