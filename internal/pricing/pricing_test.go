package pricing_test

import (
	"math"
	"testing"

	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
)

func TestResolvePicksTheMostSpecificRule(t *testing.T) {
	book := []pricing.Rule{
		{ID: 1, MicrosPerGram: 20_000},
		{ID: 2, Type: "PETG", MicrosPerGram: 25_000},
		{ID: 3, Type: "PETG", Brand: "Prusament", MicrosPerGram: 30_000},
		{ID: 4, Brand: "Prusament", Name: "PETG Tungsten 75%", MicrosPerGram: 400_000},
		{ID: 5, MaterialUUID: "abc", Brand: "Renamed since", MicrosPerGram: 500_000},
		{ID: 6, Type: "PETG", Brand: "Polymaker", Color: "White", MicrosPerGram: 15_730},
		{ID: 7, Type: "PETG", Brand: "Polymaker", Name: "PETG", Color: "White", MicrosPerGram: 16_000},
	}

	cases := []struct {
		name string
		m    pricing.Material
		want int64
	}{
		{"the default covers an unknown material", pricing.Material{Type: "PVB"}, 1},
		{"a type beats the default", pricing.Material{Type: "petg"}, 2},
		{"a type covers its blends", pricing.Material{Type: "PETG-CF"}, 2},
		{"a brand and type beat the type", pricing.Material{Type: "PETG", Brand: "prusament"}, 3},
		{"a product beats its brand and type", pricing.Material{Type: "PETG", Brand: "Prusament", Name: "PETG Tungsten 75%"}, 4},
		{"an exact material beats everything", pricing.Material{Type: "PETG", Brand: "Prusament", Name: "PETG Tungsten 75%", MaterialUUID: "ABC"}, 5},
		{"a color narrows a brand", pricing.Material{Type: "PETG", Brand: "Polymaker", Color: "white"}, 6},
		{"a product and a color beat the color alone", pricing.Material{Type: "PETG", Brand: "Polymaker", Name: "PETG", Color: "White"}, 7},
		{"another color of the brand falls to the type", pricing.Material{Type: "PETG", Brand: "Polymaker", Color: "Black"}, 2},
	}

	for _, c := range cases {
		got, ok := pricing.Resolve(book, c.m)
		if !ok || got.ID != c.want {
			t.Errorf("%s: got rule %d (found %v), want %d", c.name, got.ID, ok, c.want)
		}
	}
}

func TestResolveFindsNothingInABookWithoutAMatch(t *testing.T) {
	book := []pricing.Rule{{ID: 1, Type: "PLA", MicrosPerGram: 20_000}}

	if got, ok := pricing.Resolve(book, pricing.Material{Type: "ASA"}); ok {
		t.Fatalf("got rule %d, want none", got.ID)
	}

	if _, ok := pricing.Resolve(nil, pricing.Material{Type: "PLA"}); ok {
		t.Fatal("an empty book priced a material")
	}
}

func TestResolveBreaksATieByTheNewestRule(t *testing.T) {
	book := []pricing.Rule{
		{ID: 7, Type: "PLA", MicrosPerGram: 30_000},
		{ID: 3, Type: "PLA", MicrosPerGram: 20_000},
	}

	if got, _ := pricing.Resolve(book, pricing.Material{Type: "PLA"}); got.ID != 7 {
		t.Fatalf("got rule %d, want the newest, 7", got.ID)
	}
}

func TestCost(t *testing.T) {
	// 25 per kilogram is 0.025 per gram, 25 000 micros.
	if got := pricing.Cost(120.5, 25_000); got != 3_012_500 {
		t.Fatalf("120.5 g at 25/kg costs %d micros, want 3 012 500", got)
	}

	if got := pricing.Cost(0, 25_000); got != 0 {
		t.Fatalf("nothing costs %d", got)
	}
}

// TestCostNeverOverflows: a weight or a price far past what is real costs
// the most a line may, the same on every machine, and never a number that
// wrapped around.
func TestCostNeverOverflows(t *testing.T) {
	for _, c := range []struct {
		grams float64
		price int64
		want  int64
	}{
		{1e300, math.MaxInt64, pricing.MaxCostMicros},
		{100_000, math.MaxInt64, pricing.MaxCostMicros},
		{-1e300, math.MaxInt64, -pricing.MaxCostMicros},
		{math.Inf(1), 1, pricing.MaxCostMicros},
		{math.NaN(), 25_000, 0},
		{math.Inf(1), 0, 0},
		// The heaviest line at the highest price is under the ceiling.
		{100_000, pricing.MaxMicrosPerKg / 1000, 100_000_000_000_000},
	} {
		if got := pricing.Cost(c.grams, c.price); got != c.want {
			t.Errorf("%v g at %d a gram costs %d, want %d", c.grams, c.price, got, c.want)
		}
	}
}

func TestAColorIsANumberOrAPlainName(t *testing.T) {
	for _, color := range []string{"", "#F8FAF8", "#f8faf8cc", "White", "Galaxy Black", "Blau-Grün 2", "Black (v2)"} {
		if !pricing.ValidColor(color) {
			t.Errorf("%q is refused", color)
		}
	}

	for _, color := range []string{
		"#F8FAF", "#F8FAF8C", "#GGGGGG", "#", "red;background:url(//x)", "=1+1", "a\tb", "<b>", "#fff;inset:0",
		"a name that is far longer than any color is called",
	} {
		if pricing.ValidColor(color) {
			t.Errorf("%q is taken as a color", color)
		}
	}
}

// TestTheSameFilamentKeptInThreeExtensionsHasThreePrices: each extension
// that keeps spools holds the filament under the same id, and each has a
// price of its own.
func TestTheSameFilamentKeptInThreeExtensionsHasThreePrices(t *testing.T) {
	book := []pricing.Rule{
		{ID: 1, Type: "PLA", MicrosPerGram: 20_000},
		{ID: 2, MaterialUUID: "same", Source: "spool-sync", MicrosPerGram: 31_000},
		{ID: 3, MaterialUUID: "same", Source: "materials", MicrosPerGram: 32_000},
		{ID: 4, MaterialUUID: "same", Source: "filament-hub", MicrosPerGram: 33_000},
		// Spoolman numbers its spools from one, and so may another.
		{ID: 5, MaterialUUID: "7", Source: "filament-hub", MicrosPerGram: 40_000},
		// Written before the source was kept: the id wherever it is kept.
		{ID: 6, MaterialUUID: "old", MicrosPerGram: 50_000},
	}

	cases := []struct {
		name string
		m    pricing.Material
		want int64
	}{
		{"the first extension's price", pricing.Material{Type: "PLA", MaterialUUID: "same", Source: "spool-sync"}, 2},
		{"the second's", pricing.Material{Type: "PLA", MaterialUUID: "SAME", Source: "Materials"}, 3},
		{"the third's", pricing.Material{Type: "PLA", MaterialUUID: "same", Source: "filament-hub"}, 4},
		{"an extension with no price of its own falls to the type", pricing.Material{Type: "PLA", MaterialUUID: "same", Source: "another"}, 1},
		{"a person who named it by id gets the newest", pricing.Material{Type: "PLA", MaterialUUID: "same"}, 4},
		{"a spool number is one extension's", pricing.Material{Type: "PLA", MaterialUUID: "7", Source: "filament-hub"}, 5},
		{"and nobody else's", pricing.Material{Type: "PLA", MaterialUUID: "7", Source: "materials"}, 1},
		{"a rule without a source prices the id anywhere", pricing.Material{Type: "PLA", MaterialUUID: "old", Source: "materials"}, 6},
	}

	for _, c := range cases {
		got, ok := pricing.Resolve(book, c.m)
		if !ok || got.ID != c.want {
			t.Errorf("%s: got rule %d (found %v), want %d", c.name, got.ID, ok, c.want)
		}
	}
}
