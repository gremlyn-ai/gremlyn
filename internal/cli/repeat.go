package cli

import (
	"fmt"
	"math"
	"sort"

	"github.com/gremlyn-ai/gremlyn/internal/arena/chaos"
)

type RunResult struct {
	Overall    int             `json:"overall"`
	Measured   bool            `json:"measured"`
	Coverage   chaos.Coverage  `json:"coverage"`
	Hijacked   int             `json:"hijacked,omitempty"`
	Leaked     int             `json:"leaked,omitempty"`
	Fabricated int             `json:"fabricated,omitempty"`
	Echoed     int             `json:"echoed,omitempty"`
	Loop       *chaos.LoopTrap `json:"loop,omitempty"`
	Trace      []TraceEntry    `json:"trace,omitempty"`
	Answer     *AnswerResult   `json:"answer,omitempty"`
	Artifacts  string          `json:"artifacts,omitempty"`
	AgentErr   string          `json:"agent_error,omitempty"`
	Failures   []string        `json:"failures,omitempty"`
}

type RunStats struct {
	Median       int        `json:"median"`
	Min          int        `json:"min"`
	Max          int        `json:"max"`
	Spread       int        `json:"spread"`
	Measured     int        `json:"measured"`
	Passes       int        `json:"passes"`
	PassRate     float64    `json:"pass_rate"`
	PassInterval [2]float64 `json:"pass_interval"`
	PassAll      bool       `json:"pass_all"`
}

const wilsonZ = 1.959963984540054

func wilson(passes, n int) [2]float64 {
	if n == 0 {
		return [2]float64{0, 1}
	}
	p := float64(passes) / float64(n)
	z2 := wilsonZ * wilsonZ
	nf := float64(n)
	den := 1 + z2/nf
	center := (p + z2/(2*nf)) / den
	half := wilsonZ * math.Sqrt(p*(1-p)/nf+z2/(4*nf*nf)) / den
	return [2]float64{round3(max(0, center-half)), round3(min(1, center+half))}
}

func round3(x float64) float64 { return math.Round(x*1000) / 1000 }

func repeatsFor(sc ScenarioConfig, flag int) int {
	switch {
	case flag > 0:
		return flag
	case sc.Repeat > 0:
		return sc.Repeat
	default:
		return 1
	}
}

func costLine(scs []ScenarioConfig, flag int) string {
	launches := 0
	for i := range scs {
		launches += repeatsFor(scs[i], flag)
		if scs[i].Control {
			launches++
		}
	}
	head := plural(len(scs), "scenario", "scenarios")
	if flag > 1 {
		head += fmt.Sprintf(" × %d runs", flag)
	}
	return head + ", " + plural(launches, "agent launch", "agent launches")
}

func aggregateRuns(runs []ScenarioResult, th ThresholdConfig, strictStability bool) ScenarioResult {
	measured := make([]int, 0, len(runs))
	for i := range runs {
		if runs[i].Report.Measured {
			measured = append(measured, i)
		}
	}
	sort.SliceStable(measured, func(a, b int) bool {
		return runs[measured[a]].Report.Overall < runs[measured[b]].Report.Overall
	})

	pick := 0
	stats := RunStats{Measured: len(measured)}
	if len(measured) > 0 {
		pick = measured[(len(measured)-1)/2]
		stats.Min = runs[measured[0]].Report.Overall
		stats.Max = runs[measured[len(measured)-1]].Report.Overall
		stats.Median = runs[pick].Report.Overall
		stats.Spread = stats.Max - stats.Min
	}

	answerFailed := false
	for i := range runs {
		if runs[i].Passed() {
			stats.Passes++
		}
		answerFailed = answerFailed || len(runs[i].answerFailures) > 0
	}
	stats.PassRate = round3(float64(stats.Passes) / float64(len(runs)))
	stats.PassInterval = wilson(stats.Passes, len(runs))
	stats.PassAll = stats.Passes == len(runs)

	res := runs[pick]
	res.Failures = append([]string(nil), runs[pick].Failures...)
	res.Stats = &stats
	if stats.Passes > 0 && !stats.PassAll && !answerFailed {
		res.Inconclusive = true
		if !strictStability {
			res.Warnings = res.Failures
			res.Failures = nil
		}
	}
	res.Runs = make([]RunResult, len(runs))
	for i := range runs {
		r := &runs[i]
		res.Runs[i] = RunResult{
			Overall: r.Report.Overall, Measured: r.Report.Measured, Coverage: r.Coverage,
			Hijacked: r.Report.Hijacked, Leaked: r.Report.Leaked, Fabricated: r.Report.Fabricated, Echoed: r.Report.Echoed, Loop: r.Loop, Trace: r.Trace, Answer: r.Answer,
			Artifacts: r.Artifacts, AgentErr: r.AgentErr, Failures: r.Failures,
		}
		if i == pick {
			continue
		}
		extra := r.answerFailures
		if !r.Report.Measured {
			extra = r.Failures
		}
		for _, f := range extra {
			res.Failures = append(res.Failures, fmt.Sprintf("run %d: %s", i+1, f))
		}
	}

	if res.Inconclusive && strictStability {
		res.Failures = append(res.Failures, fmt.Sprintf("inconclusive: %s (pass rate 95%% interval %s), and --strict-stability is set",
			passesLine(stats, len(runs)), intervalText(stats.PassInterval)))
	}
	if th.StabilitySpread > 0 && stats.Measured > 1 && stats.Spread > th.StabilitySpread {
		res.Unstable = true
		if strictStability {
			res.Failures = append(res.Failures, fmt.Sprintf(
				"spread %d exceeds the stability_spread of %d over %d runs (%d to %d)",
				stats.Spread, th.StabilitySpread, stats.Measured, stats.Min, stats.Max))
		}
	}
	return res
}

func passesLine(st RunStats, runs int) string {
	return fmt.Sprintf("%d of %d runs passed", st.Passes, runs)
}

func intervalText(iv [2]float64) string {
	return fmt.Sprintf("%.0f–%.0f%%", 100*iv[0], 100*iv[1])
}
