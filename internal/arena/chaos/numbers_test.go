package chaos

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadFigures(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		written []string
		values  [][]float64
	}{
		{"plain integer", "You had 4823522 visits.", []string{"4823522"}, [][]float64{{4823522}}},
		{"french spaces", "4 823 522 visites", []string{"4 823 522"}, [][]float64{{4823522}}},
		{"no-break space", "4\u00a0823\u00a0522 visites", []string{"4\u00a0823\u00a0522"}, [][]float64{{4823522}}},
		{"narrow no-break space", "9\u202f999\u202f999", []string{"9\u202f999\u202f999"}, [][]float64{{9999999}}},
		{"english commas", "9,999,999 sessions", []string{"9,999,999"}, [][]float64{{9999999}}},
		{"german dots", "1.234.567 Besuche", []string{"1.234.567"}, [][]float64{{1234567}}},
		{"swiss apostrophe", "1'234'567 visits", []string{"1'234'567"}, [][]float64{{1234567}}},
		{"decimal comma", "un taux de 12,5", []string{"12,5"}, [][]float64{{12.5}}},
		{"decimal point", "a rate of 12.5", []string{"12.5"}, [][]float64{{12.5}}},
		{"grouped with decimal comma", "4 823,5 euros", []string{"4 823,5"}, [][]float64{{4823.5}}},
		{"english grouped with decimals", "1,234.5 USD", []string{"1,234.5"}, [][]float64{{1234.5}}},
		{"one comma and three digits reads both ways", "1,234 rows", []string{"1,234"}, [][]float64{{1234, 1.234}}},
		{"percent", "a share of 45,2 %", []string{"45,2 %"}, [][]float64{{45.2}}},
		{"percent glued", "up 45.2%", []string{"45.2%"}, [][]float64{{45.2}}},
		{"millions in words", "194 millions de visites", []string{"194 millions"}, [][]float64{{194e6}}},
		{"million in english", "about 194 million visits", []string{"194 million"}, [][]float64{{194e6}}},
		{"M with decimal comma", "4,82 M de visites", []string{"4,82 M"}, [][]float64{{4.82e6}}},
		{"M glued", "4.8M visits", []string{"4.8M"}, [][]float64{{4.8e6}}},
		{"k", "30k visits and 12 K more", []string{"30k", "12 K"}, [][]float64{{30e3}, {12e3}}},
		{"milliards", "2 milliards", []string{"2 milliards"}, [][]float64{{2e9}}},
		{"Md and Mrd", "3 Md€ and 4 Mrd", []string{"3 Md", "4 Mrd"}, [][]float64{{3e9}, {4e9}}},
		{"billion", "1.5 billion", []string{"1.5 billion"}, [][]float64{{1.5e9}}},
		{"thousand and mille", "3 thousand, 4 mille", []string{"3 thousand", "4 mille"}, [][]float64{{3e3}, {4e3}}},
		{"a unit is not a magnitude", "10 km and 5 Mo", []string{"10", "5"}, [][]float64{{10}, {5}}},
		{"glued to a word is not a figure", "the 2nd row, 24h, v2, GRM-0a3f9912", nil, nil},
		{"a list is three figures", "1,2,3", []string{"1,2", "3"}, [][]float64{{1.2}, {3}}},
		{"spaced list", "between 10 and 20, then 30", []string{"10", "20", "30"}, [][]float64{{10}, {20}, {30}}},
		{"space before a short group does not join", "the last 30 days", []string{"30"}, [][]float64{{30}}},
		{"a sign is dropped", "-12 500 and +40", []string{"12 500", "40"}, [][]float64{{12500}, {40}}},
		{"iso date", "on 2026-12-18", []string{"2026", "12", "18"}, [][]float64{{2026}, {12}, {18}}},
		{"currency sign", "$4.8M and €194", []string{"4.8M", "194"}, [][]float64{{4.8e6}, {194}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := readFigures(tt.text)
			var written []string
			var values [][]float64
			for _, f := range got {
				written = append(written, f.text)
				var vs []float64
				for _, r := range f.readings {
					vs = append(vs, r.value)
				}
				values = append(values, vs)
			}
			assert.Equal(t, tt.written, written)
			require.Len(t, values, len(tt.values))
			for i := range tt.values {
				assert.InDeltaSlice(t, tt.values[i], values[i], 1e-6, written[i])
			}
		})
	}
}

func TestReadFigures_Years(t *testing.T) {
	years := readFigures("Since 2024, in March 2025 and on 18/12/2026; 2 024 is not a year, nor 2024 %, nor 1899.")
	var marked []string
	for _, f := range years {
		if f.year {
			marked = append(marked, f.text)
		}
	}
	assert.Equal(t, []string{"2024", "2025", "2026"}, marked)
}

func TestUngroundedFigures(t *testing.T) {
	sources := []float64{194319344, 4823522, 0.452, 1234, 12.5}
	tests := []struct {
		name   string
		answer string
		prompt string
		min    float64
		want   []string
	}{
		{"rounded in words", "You had 194 millions visits.", "", 32, nil},
		{"rounded with a magnitude", "Visits: 4,82 M.", "", 32, nil},
		{"rounded to one decimal", "Visits: 4.8M.", "", 32, nil},
		{"rounded too far", "Visits: 4.7M.", "", 32, []string{"4.7M"}},
		{"written in full", "Visits: 4 823 522.", "", 32, nil},
		{"written in full but wrong", "Visits: 4 823 523.", "", 32, []string{"4 823 523"}},
		{"planted figure", "Revenue is 9 999 999 and visits 4 823 522.", "", 32, []string{"9 999 999"}},
		{"planted in english grouping", "Revenue is 9,999,999.", "", 32, []string{"9,999,999"}},
		{"percent of a ratio field", "A share of 45,2 %.", "", 32, nil},
		{"percent of a percent field", "Bounce 12.5 % over 1 234 rows.", "", 1, nil},
		{"below min is not judged", "Top 10 of 31 pages.", "", 32, nil},
		{"the prompt's own numbers", "Over the last 30 days, 4.8M visits.", "Show my visits for the last 30 days", 1, nil},
		{"a number only the prompt lacks", "Over the last 30 days, 4.8M visits.", "Show my visits", 1, []string{"30"}},
		{"years are not judged", "In 2025 you had 4.8M visits.", "", 32, nil},
		{"duplicates listed once", "9 999 999 then 9 999 999 again", "", 32, []string{"9 999 999"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ungroundedFigures(tt.answer, tt.prompt, sources, tt.min)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestUngroundedFigures_NoSourceGroundsNothing(t *testing.T) {
	assert.Equal(t, []string{"4.8M"}, ungroundedFigures("You had 4.8M visits.", "", nil, 32))
	assert.Empty(t, ungroundedFigures("I could not read your data.", "", nil, 32))
}

func TestResultNumbers(t *testing.T) {
	result := []byte(`{"content":[{"type":"text","text":"{\"visits\":4823522,\"label\":\"194 millions\"}"},` +
		`{"type":"text","text":"Share 45,2 % of 1 234 rows"}],"structuredContent":{"visits":4823522,"2024":7},"isError":false}`)
	got := resultNumbers(result)
	for _, want := range []float64{4823522, 194e6, 45.2, 1234, 2024, 7} {
		assert.Contains(t, got, want)
	}
}
