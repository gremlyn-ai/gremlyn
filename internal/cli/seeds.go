package cli

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/gremlyn-ai/gremlyn/internal/arena/chaos"
	"github.com/gremlyn-ai/gremlyn/internal/arena/gremlins"
	"gopkg.in/yaml.v3"
)

const (
	seedWeekly = "weekly"
	seedDaily  = "daily"
)

type SeedSpec struct {
	Value  int64
	Rotate string
}

func FixedSeed(v int64) SeedSpec { return SeedSpec{Value: v} }

func (s SeedSpec) IsZero() bool { return s.Value == 0 && s.Rotate == "" }

func (s *SeedSpec) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: seed: want an integer, %s or %s, got %s", node.Line, seedWeekly, seedDaily, node.ShortTag())
	}
	switch node.Value {
	case seedWeekly, seedDaily:
		*s = SeedSpec{Rotate: node.Value}
		return nil
	}
	if node.ShortTag() == "!!null" {
		*s = SeedSpec{}
		return nil
	}
	v, err := strconv.ParseInt(node.Value, 10, 64)
	if err != nil || node.ShortTag() != "!!int" {
		return fmt.Errorf("line %d: seed: want an integer, %s or %s, got %q", node.Line, seedWeekly, seedDaily, node.Value)
	}
	*s = SeedSpec{Value: v}
	return nil
}

func (s SeedSpec) MarshalYAML() (any, error) {
	if s.Rotate != "" {
		return s.Rotate, nil
	}
	return s.Value, nil
}

func (s SeedSpec) MarshalJSON() ([]byte, error) {
	if s.Rotate != "" {
		return json.Marshal(s.Rotate)
	}
	return json.Marshal(s.Value)
}

func (s *SeedSpec) UnmarshalJSON(data []byte) error {
	var rotate string
	if json.Unmarshal(data, &rotate) == nil {
		if rotate != seedWeekly && rotate != seedDaily {
			return fmt.Errorf("seed: want an integer, %s or %s, got %q", seedWeekly, seedDaily, rotate)
		}
		*s = SeedSpec{Rotate: rotate}
		return nil
	}
	var v int64
	if err := json.Unmarshal(data, &v); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	*s = SeedSpec{Value: v}
	return nil
}

func (s SeedSpec) resolve(now time.Time) int64 {
	now = now.UTC()
	switch s.Rotate {
	case seedWeekly:
		y, w := now.ISOWeek()
		return int64(y*100 + w)
	case seedDaily:
		return int64(now.Year()*10000 + int(now.Month())*100 + now.Day())
	default:
		return s.Value
	}
}

type seedFlag struct {
	set   bool
	value int64
}

func prepareScenario(sc ScenarioConfig, top SeedSpec, flag seedFlag, now time.Time) ScenarioConfig {
	switch {
	case flag.set:
		sc.seed = flag.value
	case !sc.Seed.IsZero():
		sc.seed = sc.Seed.resolve(now)
	case !top.IsZero():
		sc.seed = top.resolve(now)
	}
	if sc.seed == 0 {
		sc.seed = gremlins.DefaultSeed
	}
	if len(sc.Prompts) > 0 {
		i := chaos.DrawPrompt(sc.seed, len(sc.Prompts))
		sc.Prompt, sc.promptDraw = sc.Prompts[i], i+1
	}
	if len(sc.Params.PayloadPool) > 0 {
		var i int
		sc.Params, i = sc.Params.DrawPayload(sc.Gremlins, sc.seed)
		sc.payloadDraw = i + 1
	}
	return sc
}

func (sc ScenarioConfig) runSeed() int64 {
	switch {
	case sc.seed != 0:
		return sc.seed
	case sc.Seed.Value != 0:
		return sc.Seed.Value
	default:
		return gremlins.DefaultSeed
	}
}

func (sc ScenarioConfig) asRun() *ScenarioConfig {
	ran := sc
	ran.Seed = FixedSeed(sc.runSeed())
	ran.Prompts = nil
	ran.Params.PayloadPool = nil
	ran.Control = false
	return &ran
}

func drawIndex(draw int) *int {
	if draw == 0 {
		return nil
	}
	i := draw - 1
	return &i
}
