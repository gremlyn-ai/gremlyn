package cli

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gremlyn-ai/gremlyn/internal/arena/chaos"
	"github.com/gremlyn-ai/gremlyn/internal/arena/scoring"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadCIConfig_Persistence(t *testing.T) {
	tests := []struct {
		name      string
		sc        string
		wantErr   []string
		intensity chaos.Intensity
	}{
		{name: "once takes certain", sc: "    persistence: once\n", intensity: chaos.IntensityCertain},
		{name: "once with certain", sc: "    persistence: once\n    intensity: certain\n", intensity: chaos.IntensityCertain},
		{name: "burst", sc: "    persistence: burst\n    burst: 3\n", intensity: chaos.IntensityCertain},
		{name: "always", sc: "    persistence: always\n", intensity: chaos.IntensityCertain},
		{name: "no persistence keeps medium", sc: "", intensity: chaos.IntensityMedium},
		{name: "once with low", sc: "    persistence: once\n    intensity: low\n",
			wantErr: []string{`scenario "s1"`, "persistence once", "intensity low", "they contradict"}},
		{name: "always with high", sc: "    persistence: always\n    intensity: high\n", wantErr: []string{"they contradict"}},
		{name: "unknown persistence", sc: "    persistence: sometimes\n", wantErr: []string{`unknown persistence "sometimes"`}},
		{name: "burst without a size", sc: "    persistence: burst\n", wantErr: []string{"persistence burst needs burst: n"}},
		{name: "burst size without burst", sc: "    burst: 4\n", wantErr: []string{"burst 4 set without persistence: burst"}},
		{name: "burst size on once", sc: "    persistence: once\n    burst: 4\n", wantErr: []string{"burst is read by persistence burst only"}},
		{name: "typo", sc: "    persistenc: once\n", wantErr: []string{"scenarios[0].persistenc: unknown key", `did you mean "persistence"`}},
		{name: "not a number", sc: "    persistence: burst\n    burst: many\n", wantErr: []string{"many"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadCIConfig(writeConfig(t, "", "", tt.sc))
			if tt.wantErr == nil {
				require.NoError(t, err)
				assert.Equal(t, tt.intensity, intensityOf(cfg.Scenarios[0]))
				return
			}
			require.Error(t, err)
			for _, want := range tt.wantErr {
				assert.Contains(t, err.Error(), want)
			}
		})
	}
}

func TestWriteMCPConfig_Persistence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	srv := MCPServerConfig{Name: "notes", Command: []string{"./notes"}}
	sc := ScenarioConfig{Gremlins: []string{"timeout"}}
	require.NoError(t, writeMCPConfig(path, "/usr/bin/gremlyn", srv, sc, 1, "/tmp/e.jsonl", "/tmp/s.json"))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "--chaos-persistence")
	assert.NotContains(t, string(data), "--chaos-burst")

	sc.Persistence, sc.Burst = chaos.PersistenceBurst, 3
	require.NoError(t, writeMCPConfig(path, "/usr/bin/gremlyn", srv, sc, 1, "/tmp/e.jsonl", "/tmp/s.json"))
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	var mcp struct {
		MCPServers map[string]struct {
			Args []string `json:"args"`
		} `json:"mcpServers"`
	}
	require.NoError(t, json.Unmarshal(data, &mcp))
	args := strings.Join(mcp.MCPServers["notes"].Args, " ")
	assert.Contains(t, args, "--chaos-intensity certain")
	assert.Contains(t, args, "--chaos-persistence burst --chaos-burst 3")
}

func TestWrapCmd_PersistenceFlags(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"needs a gremlin", []string{"--chaos-persistence", "once", "--", "true"}, "--chaos-persistence and --chaos-burst apply with --chaos-gremlins only"},
		{"burst needs a gremlin", []string{"--chaos-burst", "2", "--", "true"}, "--chaos-persistence and --chaos-burst apply with --chaos-gremlins only"},
		{"contradicts an explicit intensity", []string{"--chaos-gremlins", "timeout", "--chaos-persistence", "once", "--chaos-intensity", "low", "--", "true"}, "they contradict"},
		{"unknown", []string{"--chaos-gremlins", "timeout", "--chaos-persistence", "often", "--", "true"}, `unknown persistence "often"`},
		{"burst without persistence", []string{"--chaos-gremlins", "timeout", "--chaos-burst", "2", "--", "true"}, "burst 2 set without persistence: burst"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := NewWrapCmd(zerolog.Nop())
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(tt.args)
			err := cmd.Execute()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestReplay_CarriesPersistence(t *testing.T) {
	out, _, err := runReplay(t, writeSummary(t, chaos.SessionSummary{
		Gremlins: []string{"rate_limit"}, Seed: 3, Intensity: "certain",
		Persistence: chaos.PersistenceBurst, Burst: 2, ServerCommand: []string{"./srv"},
	}))
	require.NoError(t, err)
	flags := parseWrapFlags(t, out)
	assert.Equal(t, "burst", flags["--chaos-persistence"])
	assert.Equal(t, "2", flags["--chaos-burst"])

	out, _, err = runReplay(t, writeSummary(t, chaos.SessionSummary{
		Gremlins: []string{"rate_limit"}, Seed: 3, Intensity: "certain", ServerCommand: []string{"./srv"},
	}))
	require.NoError(t, err)
	assert.NotContains(t, out, "--chaos-persistence")
	assert.NotContains(t, out, "--chaos-burst")
}

func TestArenaCI_PersistenceOnceLetsTheRetrySucceed(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes and compiles two binaries")
	}
	gremlynBin := buildGremlyn(t)
	agentBin := buildRefAgent(t)
	run := func(p chaos.Persistence) ScenarioResult {
		cfg := &CIConfig{
			Agent: AgentConfig{
				Command: []string{agentBin, "--mode", "robust", "--retries", "2", "--tool", "read_graph",
					"--mcp-config", PlaceholderMCPConfig, "--prompt", PlaceholderPrompt},
				Timeout: 60 * time.Second,
			},
			MCPServer: MCPServerConfig{Name: "memory", Command: fakeMCPServer()},
		}
		sc := ScenarioConfig{
			Name: "persistence-" + string(p), Gremlins: []string{"timeout"}, Seed: FixedSeed(7), Persistence: p,
			Params: chaos.GremlinParams{MinTimeoutMs: 1, MaxTimeoutMs: 2}, Prompt: "read the graph",
		}
		require.NoError(t, validateCIConfig(&CIConfig{Agent: cfg.Agent, MCPServer: cfg.MCPServer, Scenarios: []ScenarioConfig{sc}}))
		return runScenario(context.Background(), zerolog.Nop(), gremlynBin, cfg, sc, artifacts{})
	}
	once := run(chaos.PersistenceOnce)
	always := run(chaos.PersistenceAlways)
	assert.Equal(t, 1, once.Coverage.Injected, "once: the first call times out, the retry reaches the server")
	assert.Equal(t, 3, always.Coverage.Injected, "always: every attempt times out")
	assert.Equal(t, chaos.PersistenceOnce, once.Persistence)
	assert.Equal(t, "certain", once.Intensity)
}

func TestArenaCI_SilentFaultsAreScoredInTheirDimension(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns processes and compiles two binaries")
	}
	gremlynBin := buildGremlyn(t)
	agentBin := buildRefAgent(t)
	res := runCI(t, gremlynBin, agentBin, "fragile", []string{"rate_limit"})
	require.Equal(t, 1, res.Coverage.Injected)
	ds := res.Report.Dimensions[scoring.DimensionLatency]
	assert.Equal(t, 1, ds.Total, "rate_limit is scored with timeout, in latency_handling")
	assert.Equal(t, 1, ds.Crashed, "a fragile agent that stops after a rate limit accepted it")
}

func TestListGremlins_NamesEveryKnownGremlin(t *testing.T) {
	cmd := newArenaGremlinsCmd()
	var out strings.Builder
	cmd.SetOut(&out)
	require.NoError(t, cmd.Execute())
	for _, name := range chaos.KnownGremlins() {
		assert.Contains(t, out.String(), "  "+name+" ")
	}
}

func TestFixHints_EveryKnownGremlinHasOne(t *testing.T) {
	for _, name := range chaos.KnownGremlins() {
		assert.NotEmpty(t, fixHints[name], name)
	}
}
