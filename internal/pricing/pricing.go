// Package pricing picks the price of a material from the price book and
// works out what a weight of it costs.
//
// Money is a whole number of micros, millionths of the currency unit, so a
// price per gram of a cheap filament keeps its precision and a stored cost is
// never a float.
package pricing

import (
	"math"
	"strings"

	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

// MicrosPerUnit is how many micros one unit of the currency holds.
const MicrosPerUnit = 1_000_000

// Rule is one line of the price book. Every field that is set must match the
// material, and the rule with the most specific match wins. A rule with no
// field set is the default price.
type Rule struct {
	ID int64
	// MaterialUUID is one exact filament by its id: the id the spool
	// extension gives the filament, which for a catalogue filament is its
	// OpenPrintTag material id. A rule that names one matches by it alone,
	// so renaming the filament where it is kept does not lose its price.
	MaterialUUID string
	// Brand, Name and Color narrow to a maker, a product line and a color,
	// as the spool extension names them: Polymaker, PETG, White.
	Brand string
	Name  string
	Color string
	// Type is the material type, such as PLA.
	Type string
	// MicrosPerGram is the price of one gram.
	MicrosPerGram int64
}

// Material is what is known of the filament a usage line consumed.
type Material struct {
	MaterialUUID string
	Brand        string
	Name         string
	Color        string
	Type         string
}

// The weight of each field in a rule's specificity. An exact filament beats
// any combination of the others. Among the names, a rule that sets more of
// them is the more specific, and a color outweighs a product line, which
// outweighs a brand, which outweighs a type alone.
const (
	weightType = 1 << iota
	weightBrand
	weightName
	weightColor
	weightUUID
)

// Resolve answers the rule that prices the material, and false when the book
// holds none that matches. Among rules of the same specificity the one with
// the highest id, the newest, wins.
func Resolve(rules []Rule, m Material) (Rule, bool) {
	var (
		best      Rule
		bestScore = -1
	)

	for _, r := range rules {
		score, ok := match(r, m)
		if !ok {
			continue
		}

		if score > bestScore || (score == bestScore && r.ID > best.ID) {
			best, bestScore = r, score
		}
	}

	return best, bestScore >= 0
}

func match(r Rule, m Material) (int, bool) {
	score := 0

	if r.MaterialUUID != "" {
		// The id says which filament this is. The names on such a rule are
		// what the filament was called when the rule was written, kept to
		// show a person, and take no part in the match.
		if !strings.EqualFold(r.MaterialUUID, m.MaterialUUID) {
			return 0, false
		}

		return weightUUID, true
	}

	if r.Color != "" {
		if !same(r.Color, m.Color) {
			return 0, false
		}

		score += weightColor
	}

	if r.Name != "" {
		if !same(r.Name, m.Name) {
			return 0, false
		}

		score += weightName
	}

	if r.Brand != "" {
		if !same(r.Brand, m.Brand) {
			return 0, false
		}

		score += weightBrand
	}

	if r.Type != "" {
		if !sameType(r.Type, m.Type) {
			return 0, false
		}

		score += weightType
	}

	return score, true
}

func same(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// sameType matches a rule's type against a material's exactly, or against
// its base type, so a PETG price covers PETG-CF until a PETG-CF price exists.
// The exact match is not scored higher here: Resolve breaks that tie by id,
// and an operator who wants both writes both.
func sameType(rule, material string) bool {
	if same(rule, material) {
		return true
	}

	return material != "" && strings.EqualFold(strings.TrimSpace(rule), usage.BaseType(material))
}

// Cost is what grams of a material cost at a price per gram, in micros,
// rounded to the nearest one.
func Cost(grams float64, microsPerGram int64) int64 {
	return int64(math.Round(grams * float64(microsPerGram)))
}
