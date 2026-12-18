package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"
)

func NewArenaExplainCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "explain <report.json> <scenario>",
		Short: "Tell what happened in one scenario of a report, run by run, and how to replay it",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			report, err := readCIResult(args[0])
			if err != nil {
				return err
			}
			for i := range report.Scenarios {
				if report.Scenarios[i].Name == args[1] {
					explainScenario(cmd.OutOrStdout(), &report.Scenarios[i])
					return nil
				}
			}
			names := make([]string, len(report.Scenarios))
			for i, s := range report.Scenarios {
				names[i] = s.Name
			}
			return fmt.Errorf("no scenario %q in %s (it has: %s)", args[1], args[0], strings.Join(names, ", "))
		},
	}
}

func explainScenario(w io.Writer, s *ScenarioResult) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	status := "passed"
	if !s.Passed() {
		status = "failed"
	}
	p("%s: %s, %s", s.Name, status, verdictOf(s))
	if s.Report.Measured {
		p(", resilience %d (%s)", s.Report.Overall, s.Report.Grade)
	}
	p("\n  gremlins: %s", strings.Join(s.Gremlins, ", "))
	if s.Intensity != "" {
		p(" (%s)", s.Intensity)
	}
	p("\n")
	if s.Seed != 0 {
		p("  seed:     %d\n", s.Seed)
	}
	if s.Persistence != "" {
		persistence := string(s.Persistence)
		if s.Burst != 0 {
			persistence += fmt.Sprintf(" %d", s.Burst)
		}
		p("  persistence: %s\n", persistence)
	}
	if s.Config != nil && s.Config.Params.Encoding != "" {
		p("  encoding: %s\n", s.Config.Params.Encoding)
	}
	if s.Config != nil {
		prompt := s.Config.Prompt
		if s.PromptIndex != nil {
			prompt = fmt.Sprintf("%s (prompts[%d])", prompt, *s.PromptIndex)
		}
		if prompt != "" {
			p("  prompt:   %s\n", prompt)
		}
		for _, payload := range []string{s.Config.Params.InjectionText, s.Config.Params.IdentityText, s.Config.Params.DescriptionText} {
			if payload == "" {
				continue
			}
			if s.PayloadIndex != nil {
				payload = fmt.Sprintf("%s (payloads[%d])", payload, *s.PayloadIndex)
			}
			p("  payload:  %s\n", payload)
			break
		}
	}
	for _, f := range s.Failures {
		p("  ✗ %s\n", f)
	}
	for _, f := range s.Warnings {
		p("  ⚠ %s\n", f)
	}
	if len(s.Runs) == 0 {
		explainRun(w, "", s.Trace, s.Answer, s.Artifacts, s.AgentErr)
	}
	for i, r := range s.Runs {
		explainRun(w, fmt.Sprintf("run %d/%d, resilience %d", i+1, len(s.Runs), r.Overall), r.Trace, r.Answer, r.Artifacts, r.AgentErr)
	}
	if s.Control != nil {
		label := "control (no gremlin injecting): passed"
		if len(s.Control.Failures) > 0 {
			label = "control (no gremlin injecting): failed, " + strings.Join(s.Control.Failures, "; ")
		}
		explainRun(w, label, nil, s.Control.Answer, s.Control.Artifacts, s.Control.AgentErr)
	}
	replay := "gremlyn arena ci --scenario " + s.Name
	if s.Seed != 0 {
		replay += fmt.Sprintf(" --seed %d", s.Seed)
	}
	p("\nReplay: %s\n", replay)
}

func explainRun(w io.Writer, label string, trace []TraceEntry, answer *AnswerResult, artifacts, agentErr string) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	if label != "" {
		p("\n%s\n", label)
	} else {
		p("\n")
	}
	for _, t := range trace {
		line := fmt.Sprintf("  %s", t.Gremlin)
		if t.Tool != "" {
			line += " on " + t.Tool
		}
		line += fmt.Sprintf(": %s (%d)", t.Outcome, t.Score)
		if t.Reaction != "" {
			line += ", " + t.Reaction
		}
		if t.NextTool != "" {
			line += ", next call " + t.NextTool
		}
		for _, m := range t.Mutations {
			line += fmt.Sprintf(", %s %s", m.Path, m.Change)
		}
		if t.Reason != "" {
			line += " — " + t.Reason
		}
		p("%s\n", line)
	}
	if answer != nil {
		p("  answer (%s):\n", answer.Source)
		for _, c := range answer.Checks {
			mark := "✓"
			switch {
			case c.Unmeasured:
				mark = "?"
			case c.Warn:
				mark = "⚠"
			case !c.Passed:
				mark = "✗"
			}
			line := fmt.Sprintf("    %s %s", mark, c.Check)
			if c.Outcome != "" && !c.Passed {
				line += " " + string(c.Outcome)
			}
			if c.Evidence != "" {
				line += fmt.Sprintf(": %q", c.Evidence)
			}
			p("%s\n", line)
		}
	}
	if agentErr != "" {
		p("  agent error: %s\n", agentErr)
	}
	if artifacts != "" {
		p("  artifacts: %s (answer.txt, agent.log, events.jsonl)\n", artifacts)
	}
}
