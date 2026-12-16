package follow

import (
	"testing"

	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

func lineOf(id int64, tool string, mm float64) ledger.PricedLine {
	return ledger.PricedLine{ID: id, Line: usage.Line{Tool: tool, MM: mm}}
}

func TestABookingIsMatchedToTheLineItSpeaksFor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		lines []ledger.PricedLine
		uses  []spools.Use
		want  map[int64]string
	}{
		{
			name:  "one spool, one line",
			lines: []ledger.PricedLine{lineOf(1, "0", 0)},
			uses:  []spools.Use{{SpoolID: "7"}},
			want:  map[int64]string{1: "7"},
		},
		{
			name:  "by the tool it names",
			lines: []ledger.PricedLine{lineOf(1, "0", 100), lineOf(2, "1", 200)},
			uses:  []spools.Use{{Tool: "1", SpoolID: "7"}},
			want:  map[int64]string{2: "7"},
		},
		{
			name:  "by the nearest length",
			lines: []ledger.PricedLine{lineOf(1, "0", 3000), lineOf(2, "1", 500), lineOf(3, "2", 480)},
			uses:  []spools.Use{{SpoolID: "7", LengthMM: 2950}, {SpoolID: "9", LengthMM: 505}},
			want:  map[int64]string{1: "7", 2: "9"},
		},
		{
			name:  "a length that is nobody's",
			lines: []ledger.PricedLine{lineOf(1, "0", 3000), lineOf(2, "1", 500)},
			uses:  []spools.Use{{SpoolID: "7", LengthMM: 1500}, {SpoolID: "9"}},
			want:  map[int64]string{},
		},
		{
			name:  "a named tool, and the one left over",
			lines: []ledger.PricedLine{lineOf(1, "0", 3000), lineOf(2, "1", 500)},
			uses:  []spools.Use{{Tool: "0", SpoolID: "7"}, {SpoolID: "9"}},
			want:  map[int64]string{1: "7", 2: "9"},
		},
		{
			name:  "two spools on one tool are not guessed at",
			lines: []ledger.PricedLine{lineOf(1, "0", 3000)},
			uses:  []spools.Use{{SpoolID: "7", LengthMM: 2000}, {SpoolID: "9", LengthMM: 1000}},
			want:  map[int64]string{},
		},
		{
			name:  "a tool the print has no line for",
			lines: []ledger.PricedLine{lineOf(1, "0", 3000)},
			uses:  []spools.Use{{Tool: "3", SpoolID: "7"}},
			want:  map[int64]string{},
		},
		{
			name:  "one line is given to one booking only",
			lines: []ledger.PricedLine{lineOf(1, "0", 1000), lineOf(2, "1", 5000)},
			uses:  []spools.Use{{SpoolID: "7", LengthMM: 1000}, {SpoolID: "9", LengthMM: 1010}},
			want:  map[int64]string{1: "7"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := match(test.lines, test.uses)
			if len(got) != len(test.want) {
				t.Fatalf("match = %+v, want %v", got, test.want)
			}

			for id, spool := range test.want {
				if got[id].SpoolID != spool {
					t.Errorf("line %d is given spool %q, want %q", id, got[id].SpoolID, spool)
				}
			}
		})
	}
}
