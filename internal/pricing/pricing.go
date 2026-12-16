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
	"unicode"
	"unicode/utf8"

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
	// Source is the extension that keeps the filament MaterialUUID names,
	// such as spool-sync. Two extensions may give different filaments the
	// same id, so a rule that names one prices only what that extension
	// said. It is empty for a rule written before the source was kept,
	// which matches the id wherever it is kept.
	Source string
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
	// Source is the extension that said which filament this is, and empty
	// where a person said it.
	Source string
	Brand  string
	Name   string
	Color  string
	Type   string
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

		// The same id in another extension is another filament. Where
		// either side does not say where it is kept, the id decides.
		if r.Source != "" && m.Source != "" && !strings.EqualFold(r.Source, m.Source) {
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

// The bounds of a price, per kilogram as people write it. A price below the
// lowest is less than one micro a gram, which this module cannot hold. Zero
// is still a price: the filament is free.
const (
	MinMicrosPerKg = 1_000
	MaxMicrosPerKg = 1_000_000_000_000
)

// MaxCostMicros is the most one line is said to cost: a billion units of
// the currency. The heaviest line at the highest price costs a tenth of it.
const MaxCostMicros = 1_000_000_000 * MicrosPerUnit

// Cost is what grams of a material cost at a price per gram, in micros,
// rounded to the nearest one. It never answers more than MaxCostMicros or
// less than its negative, and a weight that is not a number costs nothing,
// so no figure a printer or a person gave can overflow a total.
func Cost(grams float64, microsPerGram int64) int64 {
	cost := math.Round(grams * float64(microsPerGram))

	switch {
	case math.IsNaN(cost):
		return 0
	case cost >= MaxCostMicros:
		return MaxCostMicros
	case cost <= -MaxCostMicros:
		return -MaxCostMicros
	}

	return int64(cost)
}

// The longest color a line or a price carries, counted in characters.
const maxColor = 40

// ValidColor says the text is a color this module keeps: nothing, a number
// as # and six or eight hexadecimal digits, or a plain name of letters,
// digits, spaces and the punctuation a product name carries. Anything else could be read as markup or as a
// formula by whatever shows it.
func ValidColor(color string) bool {
	if color == "" {
		return true
	}

	if digits, numbered := strings.CutPrefix(color, "#"); numbered {
		if len(digits) != 6 && len(digits) != 8 {
			return false
		}

		for _, c := range digits {
			if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
				return false
			}
		}

		return true
	}

	if utf8.RuneCountInString(color) > maxColor {
		return false
	}

	for _, c := range color {
		if !unicode.IsLetter(c) && !unicode.IsDigit(c) && !strings.ContainsRune(" -_.,()/&+'", c) {
			return false
		}
	}

	return true
}
