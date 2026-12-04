package pricing_test

import (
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
