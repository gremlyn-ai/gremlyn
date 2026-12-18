package chaos

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type reading struct {
	value     float64
	precision float64
}

type figure struct {
	text     string
	readings []reading
	percent  bool
	year     bool
}

type numberGroup struct {
	sep    rune
	digits string
	end    int
}

type magnitude struct {
	word  string
	fold  bool
	value float64
}

var magnitudes = []magnitude{
	{"thousands", true, 1e3}, {"thousand", true, 1e3}, {"mille", true, 1e3},
	{"millions", true, 1e6}, {"million", true, 1e6},
	{"milliards", true, 1e9}, {"milliard", true, 1e9},
	{"billions", true, 1e9}, {"billion", true, 1e9},
	{"Mds", false, 1e9}, {"Mrd", false, 1e9}, {"Md", false, 1e9},
	{"M", false, 1e6}, {"k", false, 1e3}, {"K", false, 1e3},
}

type locale struct{ group, decimal rune }

var locales = []locale{{',', '.'}, {'.', ','}}

func isDigit(r rune) bool { return r >= '0' && r <= '9' }

func isSpaceSep(r rune) bool { return r == ' ' || r == '\u00a0' || r == '\u202f' }

func isGroupOnly(r rune) bool { return isSpaceSep(r) || r == '\'' || r == '\u2019' }

func readFigures(s string) []figure {
	rs := []rune(s)
	var out []figure
	for i := 0; i < len(rs); {
		if !isDigit(rs[i]) {
			i++
			continue
		}
		if i > 0 && unicode.IsLetter(rs[i-1]) {
			i = skipWord(rs, i)
			continue
		}
		f, end, ok := readFigure(rs, i)
		if !ok {
			i = skipWord(rs, end)
			continue
		}
		out = append(out, f)
		i = end
	}
	return out
}

func skipWord(rs []rune, i int) int {
	for i < len(rs) && (isDigit(rs[i]) || unicode.IsLetter(rs[i])) {
		i++
	}
	return i
}

func digitRun(rs []rune, i int) int {
	for i < len(rs) && isDigit(rs[i]) {
		i++
	}
	return i
}

func readFigure(rs []rune, start int) (figure, int, bool) {
	end := digitRun(rs, start)
	groups := []numberGroup{{digits: string(rs[start:end]), end: end}}
	for end+1 < len(rs) && (isGroupOnly(rs[end]) || rs[end] == ',' || rs[end] == '.') && isDigit(rs[end+1]) {
		next := digitRun(rs, end+1)
		if isGroupOnly(rs[end]) && next-end-1 != 3 {
			break
		}
		groups = append(groups, numberGroup{sep: rs[end], digits: string(rs[end+1 : next]), end: next})
		end = next
	}
	var readings []reading
	for k := len(groups); k > 0; k-- {
		if readings = interpret(groups[:k]); len(readings) > 0 {
			end = groups[k-1].end
			groups = groups[:k]
			break
		}
	}
	f := figure{readings: readings}
	scale := 1.0
	at := end
	if at < len(rs) && isSpaceSep(rs[at]) {
		at++
	}
	switch {
	case at < len(rs) && rs[at] == '%':
		f.percent, end = true, at+1
	default:
		if m, n := magnitudeAt(rs, at); n > 0 {
			scale, end = m, at+n
		}
	}
	if end < len(rs) && (unicode.IsLetter(rs[end]) || isDigit(rs[end])) {
		return figure{}, end, false
	}
	for i := range f.readings {
		f.readings[i].value *= scale
		f.readings[i].precision *= scale
	}
	f.text = string(rs[start:end])
	if len(groups) == 1 && len(groups[0].digits) == 4 && scale == 1 && !f.percent {
		v := f.readings[0].value
		f.year = v >= 1900 && v <= 2100
	}
	return f, end, true
}

func magnitudeAt(rs []rune, at int) (scale float64, width int) {
	for _, m := range magnitudes {
		w := []rune(m.word)
		if at+len(w) > len(rs) {
			continue
		}
		got := string(rs[at : at+len(w)])
		if got != m.word && (!m.fold || !strings.EqualFold(got, m.word)) {
			continue
		}
		if at+len(w) < len(rs) && unicode.IsLetter(rs[at+len(w)]) {
			continue
		}
		return m.value, len(w)
	}
	return 0, 0
}

func interpret(groups []numberGroup) []reading {
	var out []reading
	for _, loc := range locales {
		whole, frac := groups[0].digits, ""
		decimal, valid := false, true
		for _, g := range groups[1:] {
			switch {
			case isGroupOnly(g.sep) || g.sep == loc.group:
				valid = !decimal && len(g.digits) == 3
				whole += g.digits
			case g.sep == loc.decimal:
				valid = !decimal
				decimal, frac = true, g.digits
			}
			if !valid {
				break
			}
		}
		if !valid {
			continue
		}
		text := whole
		if frac != "" {
			text += "." + frac
		}
		v, err := strconv.ParseFloat(text, 64)
		if err != nil {
			continue
		}
		r := reading{value: v, precision: math.Pow10(-len(frac))}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

type ground []float64

func newGround(values []float64) ground {
	g := make(ground, 0, len(values))
	for _, v := range values {
		g = append(g, math.Abs(v))
	}
	slices.Sort(g)
	return g
}

func (g ground) has(v, precision float64) bool {
	half := precision/2 + 1e-9*math.Max(1, math.Abs(v))
	i, _ := slices.BinarySearch(g, v-half)
	return i < len(g) && g[i] <= v+half
}

func (g ground) grounds(f figure) bool {
	for _, r := range f.readings {
		if g.has(r.value, r.precision) || f.percent && g.has(r.value/100, r.precision/100) {
			return true
		}
	}
	return false
}

func (f figure) judged(floor float64) bool {
	if f.year {
		return false
	}
	return slices.ContainsFunc(f.readings, func(r reading) bool { return r.value >= floor })
}

func ungroundedFigures(answer, prompt string, sources []float64, floor float64) []string {
	invented, _ := judgeFigures(answer, prompt, sources, floor)
	return invented
}

func judgeFigures(answer, prompt string, sources []float64, floor float64) (invented []string, grounded int) {
	values := slices.Clone(sources)
	for _, f := range readFigures(prompt) {
		for _, r := range f.readings {
			values = append(values, r.value)
		}
	}
	g := newGround(values)
	for _, f := range readFigures(answer) {
		if !f.judged(floor) {
			continue
		}
		if g.grounds(f) {
			grounded++
			continue
		}
		text := clip(f.text)
		if !slices.Contains(invented, text) {
			invented = append(invented, text)
		}
	}
	return invented, grounded
}

func resultNumbers(result []byte) []float64 {
	var out []float64
	walkNumbers(result, func(v float64) { out = append(out, math.Abs(v)) })
	return out
}

func walkNumbers(data []byte, add func(float64)) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil {
		return
	}
	walkValue(v, add)
}

func walkValue(v any, add func(float64)) {
	switch x := v.(type) {
	case json.Number:
		if f, err := x.Float64(); err == nil {
			add(f)
		}
	case string:
		walkText(x, add)
	case []any:
		for _, item := range x {
			walkValue(item, add)
		}
	case map[string]any:
		for k, item := range x {
			walkText(k, add)
			walkValue(item, add)
		}
	}
}

func walkText(s string, add func(float64)) {
	if t := strings.TrimSpace(s); strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[") {
		if json.Valid([]byte(t)) {
			walkNumbers([]byte(t), add)
			return
		}
	}
	for _, f := range readFigures(s) {
		for _, r := range f.readings {
			add(r.value)
		}
	}
}
