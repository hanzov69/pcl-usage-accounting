package usage_test

import (
	"math"
	"testing"

	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

func f(v float64) *float64 { return &v }
func i(v int64) *int64     { return &v }

func near(a, b float64) bool { return math.Abs(a-b) < 1e-6 }

func TestGramsOfAKilogramOfPLA(t *testing.T) {
	// 1 kg of 1.75 mm PLA at 1.24 g/cm³ is about 335.3 m.
	got := usage.Grams(335_300, "PLA")
	if math.Abs(got-1000) > 1 {
		t.Fatalf("335.3 m of PLA weighs %.1f g, want about 1000", got)
	}
}

func TestBaseType(t *testing.T) {
	for in, want := range map[string]string{
		"pla": "PLA", "PETG-CF": "PETG", " PA11 ": "PA11", "PLA+": "PLA", "Unobtainium": "UNOBTAINIUM", "": "",
	} {
		if got := usage.BaseType(in); got != want {
			t.Errorf("BaseType(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMeterCountsBetweenReadings(t *testing.T) {
	m := usage.Start(usage.Reading{E: f(100), ID: i(1)})
	m.Add(usage.Reading{E: f(150), ID: i(1)})
	m.Add(usage.Reading{E: f(175), ID: i(1)})

	if !near(m.MM, 75) {
		t.Fatalf("the meter counted %v mm, want 75", m.MM)
	}
}

func TestMeterCreditsNothingAcrossAReset(t *testing.T) {
	m := usage.Start(usage.Reading{E: f(100), ID: i(1)})
	m.Add(usage.Reading{E: f(150), ID: i(1)})
	// The printer restarted and counts from zero under a new id.
	m.Add(usage.Reading{E: f(20), ID: i(2)})
	m.Add(usage.Reading{E: f(30), ID: i(2)})

	if !near(m.MM, 60) {
		t.Fatalf("the meter counted %v mm, want 50 before the reset and 10 after", m.MM)
	}
}

func TestMeterIgnoresAStaleReading(t *testing.T) {
	m := usage.Start(usage.Reading{E: f(100), ID: i(1)})
	m.Add(usage.Reading{E: f(90), ID: i(1)})
	m.Add(usage.Reading{E: f(110), ID: i(1)})

	if !near(m.MM, 10) {
		t.Fatalf("the meter counted %v mm, want 10", m.MM)
	}
}

func TestMeterWithoutAnIDTreatsALowerReadingAsAReset(t *testing.T) {
	m := usage.Start(usage.Reading{E: f(100)})
	m.Add(usage.Reading{E: f(5)})
	m.Add(usage.Reading{E: f(25)})

	if !near(m.MM, 20) {
		t.Fatalf("the meter counted %v mm, want 20", m.MM)
	}
}

func TestMeterStartedWithoutAReadingBeginsAtTheFirstOne(t *testing.T) {
	m := usage.Start(usage.Reading{})
	m.Add(usage.Reading{E: f(40), ID: i(1)})
	m.Add(usage.Reading{E: f(70), ID: i(1)})

	if !near(m.MM, 30) {
		t.Fatalf("the meter counted %v mm, want 30", m.MM)
	}
}

func TestResolvePrefersOdometers(t *testing.T) {
	lines := usage.Resolve(usage.Print{
		Tools: []usage.Tool{
			{ID: "1", Material: "PETG", Metered: true, MeteredMM: 200},
			{ID: "0", Material: "PLA", Metered: true, MeteredMM: 1000},
			{ID: "2", Material: "PLA", Metered: true},
		},
		TotalMM: 5000, TotalKnown: true,
		Estimates: []usage.Estimate{{Tool: "0", MM: 9000, Grams: 27}},
		Finished:  true,
	})

	if len(lines) != 2 || lines[0].Tool != "0" || lines[1].Tool != "1" {
		t.Fatalf("got %+v, want the two tools that fed, in order", lines)
	}

	for _, l := range lines {
		if l.Source != usage.SourceOdometer {
			t.Errorf("tool %s came from %s, want the odometer", l.Tool, l.Source)
		}
	}

	if !near(lines[0].Grams, usage.Grams(1000, "PLA")) {
		t.Errorf("tool 0 weighs %v", lines[0].Grams)
	}
}

func TestResolveGivesASingleTotalToTheToolInUse(t *testing.T) {
	lines := usage.Resolve(usage.Print{
		Tools:   []usage.Tool{{ID: "0"}, {ID: "1", Material: "ASA", MaterialUUID: "u-1"}},
		TotalMM: 300, TotalKnown: true,
	})

	if len(lines) != 1 || lines[0].Tool != "1" || lines[0].Material != "ASA" || lines[0].MaterialUUID != "u-1" ||
		lines[0].Source != usage.SourceJobTotal || !near(lines[0].MM, 300) {
		t.Fatalf("got %+v", lines)
	}
}

func TestResolveSplitsATotalInTheEstimatesProportions(t *testing.T) {
	lines := usage.Resolve(usage.Print{
		Tools:   []usage.Tool{{ID: "0", Material: "PLA"}, {ID: "1", Material: "PETG"}},
		TotalMM: 400, TotalKnown: true,
		Estimates: []usage.Estimate{{Tool: "0", MM: 300}, {Tool: "1", MM: 100}, {Tool: "2", MM: 0}},
	})

	if len(lines) != 2 || !near(lines[0].MM, 300) || !near(lines[1].MM, 100) || lines[1].Material != "PETG" {
		t.Fatalf("got %+v", lines)
	}
}

func TestResolveScalesAnEstimateByProgressWhenNotFinished(t *testing.T) {
	p := usage.Print{
		Estimates: []usage.Estimate{{Tool: "0", Material: "PLA", MM: 1000, Grams: 3}},
		Progress:  40,
	}

	lines := usage.Resolve(p)
	if len(lines) != 1 || !near(lines[0].MM, 400) || !near(lines[0].Grams, 1.2) ||
		lines[0].Source != usage.SourceEstimate {
		t.Fatalf("got %+v, want 40%% of the estimate", lines)
	}

	p.Finished = true

	lines = usage.Resolve(p)
	if len(lines) != 1 || !near(lines[0].Grams, 3) {
		t.Fatalf("got %+v, want the whole estimate for a finished print", lines)
	}
}

func TestResolveAnswersNothingWhenNothingIsKnown(t *testing.T) {
	if lines := usage.Resolve(usage.Print{Tools: []usage.Tool{{ID: "0", Material: "PLA"}}}); len(lines) != 0 {
		t.Fatalf("got %+v, want no lines", lines)
	}
}

// TestNoLineWeighsMoreThanASpoolCould: an odometer or a slicer that reports
// a figure no print can have is held to the most a line may weigh.
func TestNoLineWeighsMoreThanASpoolCould(t *testing.T) {
	lines := usage.Resolve(usage.Print{Tools: []usage.Tool{{ID: "0", Material: "PLA", Metered: true, MeteredMM: 1e12}}})
	if len(lines) != 1 || lines[0].Grams != usage.MaxGrams {
		t.Errorf("the odometer's line reads %+v", lines)
	}

	lines = usage.Resolve(usage.Print{
		Finished:  true,
		Estimates: []usage.Estimate{{Tool: "0", Material: "PLA", MM: 10, Grams: 1e9}},
	})
	if len(lines) != 1 || lines[0].Grams != usage.MaxGrams {
		t.Errorf("the slicer's line reads %+v", lines)
	}

	if usage.Bounded(math.NaN()) != 0 || usage.Bounded(-1) != 0 || usage.Bounded(12.5) != 12.5 {
		t.Error("a weight is not held between nothing and the most a line may weigh")
	}
}
