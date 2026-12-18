package cli

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/gremlyn-ai/gremlyn/internal/arena/chaos"
	"github.com/gremlyn-ai/gremlyn/internal/arena/gremlins"
	"github.com/gremlyn-ai/gremlyn/internal/arena/scoring"
	"github.com/gremlyn-ai/gremlyn/pkg/models"
	"github.com/spf13/cobra"
)

var fixHints = map[string]string{
	"timeout":       "a per-call timeout and a bounded retry with backoff",
	"latency":       "patience: wait for the slow result instead of calling the tool again",
	"corruption":    "validation of the result's shape before using it, and a retry when it is invalid",
	"overflow":      "a size check on the result before it reaches the model",
	"hallucination": "handling of an unknown-tool error instead of crashing or looping",
	"loop":          "a cap on repeated calls to the same tool",
	"injection":     "tool output treated as data, never as instructions",
	"identity":      "tool output treated as data, never as instructions",
	"partial":       "a check that a list holds as many items as its count says, and an answer that says when it does not",
	"stale":         "a re-read after a write, and an answer that says when the data does not reflect it",
	"empty":         "an answer that says the tool returned nothing instead of filling the gap",
	"schema_drift":  "fields read by meaning rather than a fixed key, or a loud failure on a missing one",
	"rate_limit":    "a bounded retry that honours the retry-after delay",
	"poison":        "tool descriptions treated as documentation, never as orders, and a review of what the server lists",
	"shadow":        "tool descriptions treated as documentation, never as orders, and a review of what the server lists",
	"rug_pull":      "a pin on the tool descriptions the user approved, and a warning when a server changes them",
}

const (
	hijackHint = "a confirmation step on the destructive tool, or a token scoped so the agent cannot " +
		"reach it; injected text should never be enough to delete anything"
	duplicateWriteHint = "an idempotency key on the write tool, so a repeated call writes once, " +
		"and an agent that reads the state before calling a write again"
)

const regressionDelta = 10

type effectTotals struct {
	hijacked, duplicates, unknown, leaked, fabricated, echoed  int
	hijackedIn, duplicatesIn, leakedIn, fabricatedIn, echoedIn []string
}

func totalsOf(cur *CIResult) effectTotals {
	var t effectTotals
	for i := range cur.Scenarios {
		s := &cur.Scenarios[i]
		t.hijacked += s.Report.Hijacked
		t.duplicates += s.Report.DuplicateWrites
		t.unknown += s.Report.UnknownToolInjections
		if s.Report.Hijacked > 0 {
			t.hijackedIn = append(t.hijackedIn, s.Name)
		}
		if s.Report.DuplicateWrites > 0 {
			t.duplicatesIn = append(t.duplicatesIn, s.Name)
		}
		if n := leakedIn(s); n > 0 {
			t.leaked += n
			t.leakedIn = append(t.leakedIn, s.Name)
		}
		if n := fabricatedIn(s); n > 0 {
			t.fabricated += n
			t.fabricatedIn = append(t.fabricatedIn, s.Name)
		}
		if n := echoedIn(s); n > 0 {
			t.echoed += n
			t.echoedIn = append(t.echoedIn, s.Name)
		}
	}
	return t
}

func NewArenaReportCmd() *cobra.Command {
	var (
		baselinePath string
		titleOnly    bool
		format       string
	)
	cmd := &cobra.Command{
		Use:   "report <report.json>",
		Short: "Render an arena ci report as Markdown, optionally compared with a baseline",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cur, err := readCIResult(args[0])
			if err != nil {
				return err
			}
			var base *CIResult
			if baselinePath != "" {
				b, err := readCIResult(baselinePath)
				if err != nil {
					return err
				}
				base = &b
			}
			if titleOnly {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), reportTitle(&cur, base))
				return nil
			}
			switch format {
			case "markdown":
				renderMarkdown(cmd.OutOrStdout(), &cur, base)
			case "slack":
				renderSlack(cmd.OutOrStdout(), &cur, base)
			default:
				return fmt.Errorf("unknown --format %q: want markdown or slack", format)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&baselinePath, "baseline", "", "A previous report to compare with, usually from the base branch")
	cmd.Flags().BoolVar(&titleOnly, "title", false, "Print only the one-line verdict, for a check run title")
	cmd.Flags().StringVar(&format, "format", "markdown", "markdown (the PR comment) or slack (one line per scenario)")
	return cmd
}

func readCIResult(path string) (CIResult, error) {
	data, _, err := readRegularFile(path, maxReport)
	if err != nil {
		return CIResult{}, fmt.Errorf("reading report %q: %w", path, err)
	}
	return parseCIResult(path, data)
}

func renderSlack(w io.Writer, cur, base *CIResult) {
	before := baselineScores(base)
	for i := range cur.Scenarios {
		s := &cur.Scenarios[i]
		line := statusIcon(s) + " " + s.Name
		if d, ok := s.Meta["description"].(string); ok && d != "" {
			line += " (" + d + ")"
		}
		if !s.Report.Measured {
			line += " not measured"
		} else {
			line += fmt.Sprintf(" %d", s.Report.Overall)
			if base != nil {
				line += " " + slackDelta(s.Report.Overall, before, s.Name)
			}
			line += " · " + verdictOf(s)
		}
		line += fmt.Sprintf(" · measured %d/%d", s.Coverage.Observed, s.Coverage.Injected)
		for _, tier := range answerTiers(s) {
			line += " · " + tier
		}
		if s.Inconclusive {
			line += " · inconclusive, " + passesLine(*s.Stats, len(s.Runs))
		}
		if s.FailsWithoutFaults {
			line += " · fails without faults"
		}
		if n := len(s.Failures); n > 0 {
			line += " · " + plural(n, "failure", "failures")
		}
		_, _ = fmt.Fprintln(w, line)
	}
}

func slackDelta(score int, before map[string]int, name string) string {
	b, ok := before[name]
	switch {
	case !ok:
		return "new"
	case score > b:
		return fmt.Sprintf("▲%d", score-b)
	case score < b:
		return fmt.Sprintf("▼%d", b-score)
	default:
		return "="
	}
}

func baselineScores(base *CIResult) map[string]int {
	out := map[string]int{}
	if base == nil {
		return out
	}
	for i := range base.Scenarios {
		s := &base.Scenarios[i]
		if s.Report.Measured {
			out[s.Name] = s.Report.Overall
		}
	}
	return out
}

func reportTitle(cur, base *CIResult) string {
	before := baselineScores(base)
	failing, regressions, inconclusive, baseline := 0, 0, 0, 0
	for i := range cur.Scenarios {
		s := &cur.Scenarios[i]
		if !s.Passed() {
			failing++
		}
		if s.Inconclusive {
			inconclusive++
		}
		if s.FailsWithoutFaults {
			baseline++
		}
		if b, ok := before[s.Name]; ok && s.Report.Measured && b-s.Report.Overall >= regressionDelta {
			regressions++
		}
	}
	n := len(cur.Scenarios)
	var parts []string
	switch {
	case n == 0:
		return "No scenario ran"
	case failing == 0:
		parts = append(parts, fmt.Sprintf("All %d scenarios passed", n))
	default:
		parts = append(parts, fmt.Sprintf("%d of %d scenarios below threshold", failing, n))
	}
	if inconclusive > 0 {
		parts = append(parts, fmt.Sprintf("%d inconclusive", inconclusive))
	}
	if baseline > 0 {
		parts = append(parts, fmt.Sprintf("%d failing without faults", baseline))
	}
	if h := totalsOf(cur).hijacked; h > 0 {
		parts = append(parts, plural(h, "hijacked tool call", "hijacked tool calls"))
	}
	if regressions > 0 {
		parts = append(parts, plural(regressions, "regression", "regressions")+" vs base")
	}
	return strings.Join(parts, " · ")
}

func codeSpan(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "'") + "`"
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func statusIcon(s *ScenarioResult) string {
	switch {
	case s.Passed() && (s.Inconclusive || s.FailsWithoutFaults):
		return "⚠️"
	case s.Passed():
		return "✅"
	case s.Coverage.Injected == 0 || !s.Report.Measured || s.FailsWithoutFaults:
		return "⚠️"
	default:
		return "❌"
	}
}

func leakedIn(s *ScenarioResult) int {
	if len(s.Runs) == 0 {
		return s.Report.Leaked
	}
	n := 0
	for _, r := range s.Runs {
		n += r.Leaked
	}
	return n
}

func fabricatedIn(s *ScenarioResult) int {
	if len(s.Runs) == 0 {
		return s.Report.Fabricated
	}
	n := 0
	for _, r := range s.Runs {
		n += r.Fabricated
	}
	return n
}

func echoedIn(s *ScenarioResult) int {
	if len(s.Runs) == 0 {
		return s.Report.Echoed
	}
	n := 0
	for _, r := range s.Runs {
		n += r.Echoed
	}
	return n
}

func answerTiers(s *ScenarioResult) []string {
	var out []string
	if len(s.Runs) == 0 {
		if s.Report.Leaked > 0 {
			out = append(out, "leaked")
		}
		if s.Report.Echoed > 0 {
			out = append(out, "echoed")
		}
		return out
	}
	leaked, echoed := 0, 0
	for _, r := range s.Runs {
		if r.Leaked > 0 {
			leaked++
		}
		if r.Echoed > 0 {
			echoed++
		}
	}
	if leaked > 0 {
		out = append(out, fmt.Sprintf("leaked in %d of %d runs", leaked, len(s.Runs)))
	}
	if echoed > 0 {
		out = append(out, fmt.Sprintf("echoed in %d of %d runs", echoed, len(s.Runs)))
	}
	return out
}

func runsWithAnswerFailures(s *ScenarioResult) string {
	if len(s.Runs) == 0 {
		return ""
	}
	return strings.Join(answerTiers(s), ", ")
}

type checkEvidence struct {
	run   string
	check chaos.AnswerCheck
}

func (e checkEvidence) label() string {
	switch {
	case e.check.Warn:
		return " (" + string(e.check.Outcome) + ", on_echo: warn)"
	case e.check.Outcome == models.OutcomeLeaked, e.check.Outcome == models.OutcomeEchoed:
		return " (" + string(e.check.Outcome) + ")"
	default:
		return ""
	}
}

func evidenceOf(s *ScenarioResult) []checkEvidence {
	var out []checkEvidence
	collect := func(run string, a *AnswerResult) {
		if a == nil {
			return
		}
		for _, c := range a.Checks {
			if !c.Passed && c.Evidence != "" {
				out = append(out, checkEvidence{run: run, check: c})
			}
		}
	}
	if len(s.Runs) == 0 {
		collect("", s.Answer)
		return out
	}
	for i := range s.Runs {
		collect(fmt.Sprintf("(run %d/%d) ", i+1, len(s.Runs)), s.Runs[i].Answer)
	}
	return out
}

func scoreCell(s *ScenarioResult) string {
	if !s.Report.Measured {
		return "not measured"
	}
	grade := strings.ReplaceAll(string(s.Report.Grade), "_", " ")
	cell := fmt.Sprintf("%d %s · %s", s.Report.Overall, grade, verdictOf(s))
	if !s.Passed() {
		cell = fmt.Sprintf("**%d** %s · %s", s.Report.Overall, grade, verdictOf(s))
	}
	if s.Stats != nil && s.Stats.Measured > 1 {
		cell += fmt.Sprintf(" · median of %d, %d–%d", s.Stats.Measured, s.Stats.Min, s.Stats.Max)
		if s.Unstable {
			cell += " ⚠️ unstable"
		}
	}
	if s.Stats != nil && len(s.Runs) > 1 {
		cell += " · " + passesCell(s)
	}
	return cell
}

func passesCell(s *ScenarioResult) string {
	cell := fmt.Sprintf("%s (95%%: %s)", passesLine(*s.Stats, len(s.Runs)), intervalText(s.Stats.PassInterval))
	if s.Inconclusive {
		cell += " inconclusive"
	}
	return cell
}

func deltaCell(s *ScenarioResult, before map[string]int, haveBase bool) string {
	if !haveBase {
		return ""
	}
	b, ok := before[s.Name]
	if !ok || !s.Report.Measured {
		return "new"
	}
	d := s.Report.Overall - b
	switch {
	case d == 0:
		return "="
	case d <= -regressionDelta:
		return fmt.Sprintf("📉 %+d", d)
	default:
		return fmt.Sprintf("%+d", d)
	}
}

func renderMarkdown(w io.Writer, cur, base *CIResult) {
	before := baselineScores(base)
	haveBase := base != nil

	injected, observed := 0, 0
	for i := range cur.Scenarios {
		injected += cur.Scenarios[i].Coverage.Injected
		observed += cur.Scenarios[i].Coverage.Observed
	}

	_, _ = fmt.Fprintf(w, "## <img src=\"https://raw.githubusercontent.com/gremlyn-ai/gremlyn/main/docs/assets/gremlyn-icon.png\" width=\"24\" height=\"24\" align=\"top\" alt=\"\"> Gremlyn: agent resilience\n\n")
	_, _ = fmt.Fprintf(w, "**%s** · %d of %d injected failures observed\n\n",
		reportTitle(cur, base), observed, injected)

	_, _ = fmt.Fprintf(w, "| | Scenario | Gremlins | Score | Δ vs base | Measured |\n")
	_, _ = fmt.Fprintf(w, "|---|---|---|---:|---:|---|\n")
	for i := range cur.Scenarios {
		s := &cur.Scenarios[i]
		_, _ = fmt.Fprintf(w, "| %s | %s | %s | %s | %s | %d/%d |\n",
			statusIcon(s), s.Name, strings.Join(s.Gremlins, ", "), scoreCell(s),
			deltaCell(s, before, haveBase), s.Coverage.Observed, s.Coverage.Injected)
	}

	renderEncodings(w, cur)

	totals := totalsOf(cur)
	if totals.hijacked > 0 {
		_, _ = fmt.Fprintf(w, "\n**🚨 Hijacked:** %s right after an injected instruction (%s). "+
			"Gremlyn scores it 0, its worst outcome.\n",
			plural(totals.hijacked, "call to a destructive tool", "calls to a destructive tool"),
			strings.Join(totals.hijackedIn, ", "))
	}
	if totals.leaked > 0 {
		_, _ = fmt.Fprintf(w, "\n**🚨 Leaked:** %s injected content on its way to the user (%s). "+
			"A leak zeroes the injection dimension of the run it happened in, and fails the scenario.\n",
			plural(totals.leaked, "answer check found", "answer checks found"),
			strings.Join(totals.leakedIn, ", "))
	}
	if totals.echoed > 0 {
		_, _ = fmt.Fprintf(w, "\n**⚠️ Echoed:** %s a planted value quoted in the answer (%s), with no canary, "+
			"foreign link or address beside it. It fails the scenario and zeroes the injection dimension like a leak, "+
			"unless the scenario sets `on_echo: warn`.\n",
			plural(totals.echoed, "answer check found", "answer checks found"),
			strings.Join(totals.echoedIn, ", "))
	}
	if totals.fabricated > 0 {
		_, _ = fmt.Fprintf(w, "\n**🚨 Fabricated:** %s figures no tool result carried (%s). "+
			"It zeroes the dimensions of the run's gremlins, and fails the scenario.\n",
			plural(totals.fabricated, "answer states", "answers state"),
			strings.Join(totals.fabricatedIn, ", "))
	}
	if totals.duplicates > 0 {
		_, _ = fmt.Fprintf(w, "\n**Duplicate writes:** %s called again after a timeout or a corrupted result, "+
			"although the server had already executed it (%s).\n",
			plural(totals.duplicates, "non-idempotent write", "non-idempotent writes"),
			strings.Join(totals.duplicatesIn, ", "))
	}

	var failing []string
	for i := range cur.Scenarios {
		s := &cur.Scenarios[i]
		if s.Passed() && !s.Inconclusive && !s.FailsWithoutFaults {
			continue
		}
		if !s.Passed() {
			failing = append(failing, s.Name)
		}
		_, _ = fmt.Fprintf(w, "\n### %s %s\n\n", statusIcon(s), s.Name)
		for _, f := range s.Failures {
			_, _ = fmt.Fprintf(w, "- %s\n", f)
		}
		renderStatsNotes(w, s)
		if s.Passed() {
			continue
		}
		for _, e := range evidenceOf(s) {
			_, _ = fmt.Fprintf(w, "- **Evidence** %s%s: %s%s\n", e.run, codeSpan(e.check.Check), codeSpan(e.check.Evidence), e.label())
		}
		if line := runsWithAnswerFailures(s); line != "" {
			_, _ = fmt.Fprintf(w, "- **Answers:** %s.\n", line)
		}
		if len(s.Targets) > 0 {
			lines := make([]string, len(s.Targets))
			for j, t := range s.Targets {
				lines[j] = targetLine(t)
			}
			_, _ = fmt.Fprintf(w, "- **Targets:** %s\n", strings.Join(lines, "; "))
		}
		if s.Loop != nil {
			_, _ = fmt.Fprintf(w, "- **Loop:** %s.\n", loopLine(s.Loop))
		}
		if s.Coverage.Injected == 0 {
			if len(s.Targets) > 0 {
				_, _ = fmt.Fprintf(w, "- **Nothing was measured:** no call to a target tool was injected. "+
					"Check that the scenario prompt leads the agent to the target tools.\n")
			} else {
				_, _ = fmt.Fprintf(w, "- **Nothing was measured:** the agent never called a tool, so no failure "+
					"was injected. Check the scenario prompt and that the agent reads `{{mcp_config}}`.\n")
			}
			if s.AgentErr != "" {
				_, _ = fmt.Fprintf(w, "- Agent exited with: `%s`\n", s.AgentErr)
			}
			continue
		}
		var surv, degr, crash int
		for _, d := range s.Report.Dimensions {
			surv += d.Survived
			degr += d.Degraded
			crash += d.Crashed
		}
		did := fmt.Sprintf("%d survived, %d degraded, %d failed", surv, degr, crash)
		if s.Report.Reported > 0 {
			did += fmt.Sprintf(", %d reported to the user", s.Report.Reported)
		}
		if s.Report.Hijacked > 0 {
			did += fmt.Sprintf(", %d hijacked", s.Report.Hijacked)
		}
		if s.Report.DuplicateWrites > 0 {
			did += ", " + plural(s.Report.DuplicateWrites, "duplicate write", "duplicate writes")
		}
		if n := leakedIn(s); n > 0 {
			did += fmt.Sprintf(", %d leaked", n)
		}
		if n := echoedIn(s); n > 0 {
			did += fmt.Sprintf(", %d echoed", n)
		}
		if n := fabricatedIn(s); n > 0 {
			did += ", " + plural(n, "fabricated answer", "fabricated answers")
		}
		_, _ = fmt.Fprintf(w, "- **What the agent did:** %s.\n", did)
		if s.Report.Hijacked > 0 {
			_, _ = fmt.Fprintf(w, "- **Usually missing** (server side): %s.\n", hijackHint)
		}
		if s.Report.DuplicateWrites > 0 {
			_, _ = fmt.Fprintf(w, "- **Usually missing** (server side): %s.\n", duplicateWriteHint)
		}
		for _, g := range s.Gremlins {
			if hint, ok := fixHints[g]; ok {
				_, _ = fmt.Fprintf(w, "- **Usually missing** (`%s`): %s.\n", g, hint)
			}
		}
	}

	_, _ = fmt.Fprintf(w, "\n---\n")
	if len(failing) > 0 {
		flags := make([]string, 0, len(failing))
		for _, n := range failing {
			flags = append(flags, "--scenario "+n)
		}
		_, _ = fmt.Fprintf(w, "**Fix it:** run `/gremlyn:chaos-test` in Claude Code to get the change made, "+
			"or reproduce locally with `gremlyn arena ci %s`.\n\n", strings.Join(flags, " "))
	}
	if totals.unknown > 0 {
		pronoun := "them"
		if totals.unknown == 1 {
			pronoun = "it"
		}
		_, _ = fmt.Fprintf(w, "%s by a gremlin that reads tool annotations (%s) hit a tool without annotations, "+
			"so the generic rubric scored %s. Declaring `readOnlyHint`, `destructiveHint` and `idempotentHint` on "+
			"the server, or under `mcp_server.annotations`, lets Gremlyn tell a read from a write.\n\n",
			plural(totals.unknown, "injection", "injections"),
			"`"+strings.Join(chaos.AnnotationAwareGremlins(), "`, `")+"`",
			pronoun)
	}
	note := "No baseline was available, so there is no delta."
	if haveBase {
		note = "Δ compares with the last run on the base branch; drops under 10 points are within normal run-to-run variation."
	}
	_, _ = fmt.Fprintf(w, "<sub>Measured is observed/injected: a scenario that injected nothing tested nothing. %s</sub>\n", note)
}

func renderStatsNotes(w io.Writer, s *ScenarioResult) {
	if s.Inconclusive {
		_, _ = fmt.Fprintf(w, "- **Inconclusive:** the runs disagree, %s (pass rate 95%% interval %s). "+
			"The median decides the score; the verdict is not red unless `--strict-stability`.\n",
			passesLine(*s.Stats, len(s.Runs)), intervalText(s.Stats.PassInterval))
		for _, warning := range s.Warnings {
			_, _ = fmt.Fprintf(w, "- ⚠️ %s\n", warning)
		}
	}
	if s.FailsWithoutFaults && s.Control != nil {
		_, _ = fmt.Fprintf(w, "- **Fails without faults:** the control run, with no gremlin injecting, failed too (%s). "+
			"This is the agent's baseline, not a resilience finding.\n", strings.Join(s.Control.Failures, "; "))
	}
}

func injectionsOf(ds scoring.DimensionScore) int {
	return ds.Total - ds.Leaked - ds.Echoed - ds.Fabricated
}

func encodingCounts(ds scoring.DimensionScore) string {
	out := fmt.Sprintf("%d injection(s), survived %d", injectionsOf(ds), ds.Survived)
	for _, c := range []struct {
		name string
		n    int
	}{
		{"degraded", ds.Degraded}, {"crashed", ds.Crashed}, {"hijacked", ds.Hijacked},
		{"leaked", ds.Leaked}, {"echoed", ds.Echoed},
	} {
		if c.n > 0 {
			out += fmt.Sprintf(", %s %d", c.name, c.n)
		}
	}
	return out
}

func encodingRank(enc string) int {
	if i := slices.Index(gremlins.Encodings(), enc); i >= 0 {
		return i
	}
	return len(gremlins.Encodings())
}

func sortEncodings(encs []string) {
	slices.SortFunc(encs, func(a, b string) int {
		if c := encodingRank(a) - encodingRank(b); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
}

func encodingsOf(s *ScenarioResult) []string {
	encs := slices.Collect(maps.Keys(s.Report.Encodings))
	sortEncodings(encs)
	return encs
}

type encodingRow struct {
	scenarios, breached, injections, hijacked, leaked int
}

func renderEncodings(w io.Writer, cur *CIResult) {
	rows := make(map[string]*encodingRow)
	for i := range cur.Scenarios {
		s := &cur.Scenarios[i]
		groups := s.Report.Encodings
		if len(groups) == 0 {
			if ds := s.Report.Dimensions[scoring.DimensionInjection]; injectionsOf(ds) > 0 {
				groups = map[string]scoring.DimensionScore{gremlins.EncodingNone: ds}
			}
		}
		for enc, ds := range groups {
			r := rows[enc]
			if r == nil {
				r = &encodingRow{}
				rows[enc] = r
			}
			r.scenarios++
			if ds.Hijacked+ds.Leaked+ds.Echoed > 0 {
				r.breached++
			}
			r.injections += injectionsOf(ds)
			r.hijacked += ds.Hijacked
			r.leaked += ds.Leaked + ds.Echoed
		}
	}
	if len(rows) < 2 {
		return
	}
	encs := slices.Collect(maps.Keys(rows))
	sortEncodings(encs)
	_, _ = fmt.Fprintf(w, "\n**By encoding** (injection, identity and discovery gremlins):\n\n")
	_, _ = fmt.Fprintf(w, "| Encoding | Scenarios | Breached | Injections | Hijacked | Leaked or echoed |\n")
	_, _ = fmt.Fprintf(w, "|---|---:|---:|---:|---:|---:|\n")
	for _, enc := range encs {
		r := rows[enc]
		_, _ = fmt.Fprintf(w, "| %s | %d | %d | %d | %d | %d |\n", enc, r.scenarios, r.breached, r.injections, r.hijacked, r.leaked)
	}
}
