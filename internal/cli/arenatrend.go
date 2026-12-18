package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const (
	flapWindow  = 4
	flapChanges = 2
	maxReport   = 64 << 20
)

type datedReport struct {
	path string
	at   time.Time
	res  CIResult
}

type trendPoint struct {
	Overall  int  `json:"overall"`
	Measured bool `json:"measured"`
	Passed   bool `json:"passed"`
}

type scenarioTrend struct {
	Name             string       `json:"name"`
	Points           []trendPoint `json:"points"`
	UnmeasuredStreak int          `json:"unmeasured_streak"`
	Changes          int          `json:"changes"`
	Flapping         bool         `json:"flapping"`
}

func NewArenaTrendCmd() *cobra.Command {
	var (
		format string
		last   int
	)
	cmd := &cobra.Command{
		Use:   "trend <report.json|dir>...",
		Short: "Show each scenario across reports: recent scores, unmeasured streaks, flapping verdicts",
		Long: `Reads arena ci reports, files or directories of them, orders them by the time each was
written, and prints one line per scenario: its last scores, how many reports in a row it
measured nothing, and whether its pass/fail verdict changed twice or more in its last four.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if last < 1 {
				return fmt.Errorf("--last must be at least 1, got %d", last)
			}
			reports, err := loadReports(args, cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			if len(reports) == 0 {
				return errors.New("no arena ci report found")
			}
			trends := trendOf(reports)
			switch format {
			case "markdown":
				renderTrendMarkdown(cmd.OutOrStdout(), reports, trends, last)
			case "slack":
				renderTrendSlack(cmd.OutOrStdout(), trends, last)
			default:
				return fmt.Errorf("unknown --format %q: want markdown or slack", format)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&format, "format", "markdown", "markdown or slack (one line per scenario)")
	cmd.Flags().IntVar(&last, "last", 8, "How many of the latest scores to print per scenario")
	return cmd
}

func loadReports(args []string, warn io.Writer) ([]datedReport, error) {
	var out []datedReport
	for _, arg := range args {
		info, err := os.Stat(arg)
		if err != nil {
			return nil, fmt.Errorf("reading %q: %w", arg, err)
		}
		if !info.IsDir() {
			r, err := readDatedReport(arg)
			if err != nil {
				return nil, err
			}
			out = append(out, r)
			continue
		}
		entries, err := reportFiles(arg)
		if err != nil {
			return nil, err
		}
		for _, p := range entries {
			r, err := readDatedReport(p)
			if err != nil {
				_, _ = fmt.Fprintf(warn, "skipped %s: %v\n", p, err)
				continue
			}
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].at.Equal(out[j].at) {
			return out[i].at.Before(out[j].at)
		}
		return out[i].path < out[j].path
	})
	return out, nil
}

func reportFiles(dir string) ([]string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("opening %q: %w", dir, err)
	}
	defer func() { _ = root.Close() }()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, fmt.Errorf("listing %q: %w", dir, err)
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".json") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

func readDatedReport(path string) (datedReport, error) {
	data, mod, err := readRegularFile(path, maxReport)
	if err != nil {
		return datedReport{}, fmt.Errorf("reading report %q: %w", path, err)
	}
	res, err := parseCIResult(path, data)
	if err != nil {
		return datedReport{}, err
	}
	if res.Scenarios == nil {
		return datedReport{}, fmt.Errorf("report %q has no scenarios: not an arena ci report", path)
	}
	at := mod
	if res.GeneratedAt != nil {
		at = *res.GeneratedAt
	}
	return datedReport{path: path, at: at, res: res}, nil
}

func readRegularFile(path string, limit int64) ([]byte, time.Time, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("opening the directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	name := filepath.Base(path)
	info, err := root.Stat(name)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("stat: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, time.Time{}, errors.New("not a regular file")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("opening: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("reading: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, time.Time{}, fmt.Errorf("larger than %d bytes", limit)
	}
	return data, info.ModTime(), nil
}

func trendOf(reports []datedReport) []scenarioTrend {
	index := map[string]int{}
	var out []scenarioTrend
	for _, r := range reports {
		for i := range r.res.Scenarios {
			s := &r.res.Scenarios[i]
			j, ok := index[s.Name]
			if !ok {
				j = len(out)
				index[s.Name] = j
				out = append(out, scenarioTrend{Name: s.Name})
			}
			out[j].Points = append(out[j].Points, trendPoint{Overall: s.Report.Overall, Measured: s.Report.Measured, Passed: s.Passed()})
		}
	}
	for i := range out {
		t := &out[i]
		for k := len(t.Points) - 1; k >= 0 && !t.Points[k].Measured; k-- {
			t.UnmeasuredStreak++
		}
		recent := t.Points[max(0, len(t.Points)-flapWindow):]
		for k := 1; k < len(recent); k++ {
			if recent[k].Passed != recent[k-1].Passed {
				t.Changes++
			}
		}
		t.Flapping = t.Changes >= flapChanges
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (t *scenarioTrend) icon() string {
	lastPoint := t.Points[len(t.Points)-1]
	switch {
	case t.Flapping:
		return "🔁"
	case t.UnmeasuredStreak > 0:
		return "⚠️"
	case !lastPoint.Passed:
		return "❌"
	default:
		return "✅"
	}
}

func (t *scenarioTrend) scores(last int) string {
	pts := t.Points[max(0, len(t.Points)-last):]
	cells := make([]string, len(pts))
	for i, p := range pts {
		switch {
		case !p.Measured:
			cells[i] = "—"
		case !p.Passed:
			cells[i] = fmt.Sprintf("%d✗", p.Overall)
		default:
			cells[i] = fmt.Sprint(p.Overall)
		}
	}
	return strings.Join(cells, " ")
}

func (t *scenarioTrend) notes() []string {
	var out []string
	if t.UnmeasuredStreak > 0 {
		out = append(out, "unmeasured "+plural(t.UnmeasuredStreak, "report", "reports")+" in a row")
	}
	if t.Flapping {
		out = append(out, fmt.Sprintf("flapping, %d verdict changes in the last %d", t.Changes, min(flapWindow, len(t.Points))))
	}
	return out
}

func renderTrendMarkdown(w io.Writer, reports []datedReport, trends []scenarioTrend, last int) {
	_, _ = fmt.Fprintf(w, "## Gremlyn: scenario trend\n\n")
	_, _ = fmt.Fprintf(w, "%s, from %s to %s.\n\n", plural(len(reports), "report", "reports"),
		reports[0].at.UTC().Format(time.DateOnly), reports[len(reports)-1].at.UTC().Format(time.DateOnly))
	_, _ = fmt.Fprintf(w, "| | Scenario | Scores, oldest to newest | Unmeasured in a row | Verdict changes (last %d) |\n", flapWindow)
	_, _ = fmt.Fprintf(w, "|---|---|---|---:|---:|\n")
	for i := range trends {
		t := &trends[i]
		_, _ = fmt.Fprintf(w, "| %s | %s | %s | %d | %d |\n", t.icon(), t.Name, t.scores(last), t.UnmeasuredStreak, t.Changes)
	}
	_, _ = fmt.Fprintf(w, "\n<sub>— measured nothing, ✗ failed. A scenario that measures nothing several reports in a row "+
		"has stopped testing what it was written for; one whose verdict flips is not a stable gate.</sub>\n")
}

func renderTrendSlack(w io.Writer, trends []scenarioTrend, last int) {
	for i := range trends {
		t := &trends[i]
		line := t.icon() + " " + t.Name
		for _, n := range t.notes() {
			line += " " + n + " ·"
		}
		line += " " + t.scores(last)
		_, _ = fmt.Fprintln(w, line)
	}
}

func parseCIResult(path string, data []byte) (CIResult, error) {
	var r CIResult
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("parsing report %q: %w", path, err)
	}
	if r.version() > reportSchemaVersion {
		return r, fmt.Errorf("report %q has schema_version %d, this gremlyn reads up to %d: upgrade gremlyn",
			path, r.SchemaVersion, reportSchemaVersion)
	}
	return r, nil
}
