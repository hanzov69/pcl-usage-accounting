// Package usage works out how much filament a print consumed, per tool, from
// the best source the printer gave: its per-tool odometers, else its one
// total for the print, else the slicer's estimate.
//
// Nothing here reads a database or the host. The follower feeds it readings
// and the ledger stores what it answers.
package usage

import (
	"math"
	"slices"
	"strings"
)

// Source says where a usage line's millimetres came from. It is stored on
// the line, so a report can say how far to trust each number.
type Source string

const (
	// SourceOdometer is the tool's own odometer, read while the print ran.
	SourceOdometer Source = "odometer"
	// SourceJobTotal is the one total the printer reported for the print.
	SourceJobTotal Source = "job_total"
	// SourceEstimate is the slicer's estimate from the file, scaled by the
	// progress of a print that did not finish.
	SourceEstimate Source = "slicer_estimate"
	// SourceSpoolSync is the spool extension's own count of what the print
	// took off each spool.
	SourceSpoolSync Source = "spool_sync"
)

// The density and the diameter taken when the material names none.
const (
	defaultDensity    = 1.24
	defaultDiameterMM = 1.75
	cubicMMPerCM3     = 1000
	fullProgress      = 100
)

// MaxGrams is the most one line of a print is taken to weigh. A larger
// figure is a fault of whatever reported it: a full spool weighs a hundredth
// of this.
const MaxGrams = 100_000

// densities are the densities by material type, in g/cm³.
//
//nolint:gochecknoglobals,mnd // a fixed table, read-only: the numbers are the table.
var densities = map[string]float64{
	"PLA": 1.24, "PETG": 1.27, "ASA": 1.07, "PC": 1.20, "PVB": 1.10,
	"ABS": 1.04, "HIPS": 1.04, "PP": 0.90, "FLEX": 1.21, "TPU": 1.21,
	"PA": 1.14, "PA11": 1.03, "PA12": 1.01, "PCTG": 1.23, "PVA": 1.23,
}

// Grams is the weight of mm of filament of a material type. An unknown type
// weighs as PLA does.
func Grams(mm float64, materialType string) float64 {
	rho, ok := densities[BaseType(materialType)]
	if !ok {
		rho = defaultDensity
	}

	return mm * math.Pi / 4 * defaultDiameterMM * defaultDiameterMM / cubicMMPerCM3 * rho
}

// BaseType is the material type a density and a type-level price are looked
// up under: upper case, without a blend suffix, so "PETG-CF" and "petg" both
// read PETG when the longer name is not known itself.
func BaseType(materialType string) string {
	t := strings.ToUpper(strings.TrimSpace(materialType))
	if _, ok := densities[t]; ok {
		return t
	}

	if cut := strings.IndexAny(t, "-+ "); cut > 0 {
		return t[:cut]
	}

	return t
}

// Reading is one report of a tool's odometer. E is nil when the tool reports
// none. ID changes each time the printer starts counting again.
type Reading struct {
	E  *float64
	ID *int64
}

// Meter is what one tool fed during one print. The follower keeps one per
// tool of a printing machine and stores it, so a restart of this process in
// the middle of a print loses nothing already counted.
type Meter struct {
	// Last is the reading the next one is measured against.
	Last Reading
	// MM is what the tool fed since the print began.
	MM float64
}

// Start opens a meter at the reading the tool showed when the print began.
func Start(r Reading) Meter { return Meter{Last: r} }

// Add counts what the tool fed between the last reading and this one.
//
// A first reading or a changed odometer id is a reset: the printer started
// counting again and nothing is credited for the gap. Under the same id a
// lower reading is stale and is ignored, since the id changes at each reset.
// Without an id a lower reading is a reset.
func (m *Meter) Add(r Reading) {
	if r.E == nil {
		return
	}

	switch {
	case m.Last.E == nil, (m.Last.ID == nil) != (r.ID == nil), r.ID != nil && *m.Last.ID != *r.ID:
		m.Last = r
	case *r.E < *m.Last.E:
		if r.ID == nil {
			m.Last = r
		}
	default:
		m.MM += *r.E - *m.Last.E
		m.Last = r
	}
}

// Tool is one tool of the printer as the print ended.
type Tool struct {
	// ID is the tool's id in the printer's tool tree.
	ID string
	// Material is the material type loaded, empty when unknown.
	Material string
	// MaterialUUID is the OpenPrintTag material the printer read, if any.
	MaterialUUID string
	// Active says the printer named this tool as the one in use.
	Active bool
	// MeteredMM is what its odometer counted during the print, and Metered
	// says an odometer was read at all.
	MeteredMM float64
	Metered   bool
}

// Estimate is the slicer's figure for one tool, from the file.
type Estimate struct {
	Tool     string
	Material string
	MM       float64
	Grams    float64
}

// Print is everything known about one print when it settles.
type Print struct {
	Tools []Tool
	// TotalMM is the printer's one total for the print, and TotalKnown says
	// it reported one.
	TotalMM    float64
	TotalKnown bool
	// Estimates is the slicer's per-tool figures, empty when the file is not
	// known.
	Estimates []Estimate
	// Finished says the print ran to its end, and Progress is the last
	// percentage reported. An estimate is scaled by it when not finished.
	Finished bool
	Progress float64
}

// Line is the filament one tool consumed in one print.
type Line struct {
	Tool         string
	Material     string
	MaterialUUID string
	MM           float64
	Grams        float64
	Source       Source
}

// Resolve answers the usage lines of a print from the best source it has.
// It answers none when nothing is known, which the ledger records as a print
// with unknown usage and not as a print that used nothing.
//
// No line weighs more than MaxGrams, whatever the printer or the slicer
// said.
func Resolve(p Print) []Line {
	lines := fromOdometers(p.Tools)

	switch {
	case len(lines) > 0:
	case p.TotalKnown && p.TotalMM > 0:
		lines = fromTotal(p)
	default:
		lines = fromEstimates(p)
	}

	for i := range lines {
		lines[i].Grams = Bounded(lines[i].Grams)
	}

	return lines
}

// Bounded is a weight held between nothing and MaxGrams. A weight that is
// not a number reads as nothing.
func Bounded(grams float64) float64 {
	if math.IsNaN(grams) || grams < 0 {
		return 0
	}

	return math.Min(grams, MaxGrams)
}

func fromOdometers(tools []Tool) []Line {
	var lines []Line

	for _, t := range tools {
		if !t.Metered || t.MeteredMM <= 0 {
			continue
		}

		lines = append(lines, Line{
			Tool: t.ID, Material: t.Material, MaterialUUID: t.MaterialUUID,
			MM: t.MeteredMM, Grams: Grams(t.MeteredMM, t.Material), Source: SourceOdometer,
		})
	}

	sortLines(lines)

	return lines
}

// fromTotal spreads the printer's one total over the tools. With a slicer
// estimate it is split in the estimate's proportions. Without one it goes to
// the tool in use, which is right for every single-material print.
func fromTotal(p Print) []Line {
	var estimated float64
	for _, e := range p.Estimates {
		estimated += e.MM
	}

	if estimated > 0 {
		lines := make([]Line, 0, len(p.Estimates))

		for _, e := range p.Estimates {
			if e.MM <= 0 {
				continue
			}

			tool := toolOf(p.Tools, e.Tool)
			material := firstOf(tool.Material, e.Material)
			mm := p.TotalMM * e.MM / estimated
			lines = append(lines, Line{
				Tool: e.Tool, Material: material, MaterialUUID: tool.MaterialUUID,
				MM: mm, Grams: Grams(mm, material), Source: SourceJobTotal,
			})
		}

		sortLines(lines)

		return lines
	}

	tool := inUse(p.Tools)

	return []Line{{
		Tool: tool.ID, Material: tool.Material, MaterialUUID: tool.MaterialUUID,
		MM: p.TotalMM, Grams: Grams(p.TotalMM, tool.Material), Source: SourceJobTotal,
	}}
}

func fromEstimates(p Print) []Line {
	scale := 1.0
	if !p.Finished {
		scale = math.Max(0, math.Min(p.Progress, fullProgress)) / fullProgress
	}

	var lines []Line

	for _, e := range p.Estimates {
		mm, grams := e.MM*scale, e.Grams*scale
		if mm <= 0 && grams <= 0 {
			continue
		}

		tool := toolOf(p.Tools, e.Tool)
		material := firstOf(e.Material, tool.Material)

		if grams <= 0 {
			grams = Grams(mm, material)
		}

		lines = append(lines, Line{
			Tool: e.Tool, Material: material, MaterialUUID: tool.MaterialUUID,
			MM: mm, Grams: grams, Source: SourceEstimate,
		})
	}

	sortLines(lines)

	return lines
}

// inUse is the tool a single total belongs to: the one the printer names as
// active, else the only one with material loaded, else the first.
func inUse(tools []Tool) Tool {
	var loaded []Tool

	for _, t := range tools {
		if t.Active {
			return t
		}

		if t.Material != "" {
			loaded = append(loaded, t)
		}
	}

	if len(loaded) == 1 {
		return loaded[0]
	}

	if len(tools) > 0 {
		sorted := slices.Clone(tools)
		slices.SortFunc(sorted, func(a, b Tool) int { return strings.Compare(a.ID, b.ID) })

		return sorted[0]
	}

	return Tool{}
}

func toolOf(tools []Tool, id string) Tool {
	for _, t := range tools {
		if t.ID == id {
			return t
		}
	}

	return Tool{ID: id}
}

func firstOf(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}

	return ""
}

func sortLines(lines []Line) {
	slices.SortFunc(lines, func(a, b Line) int { return strings.Compare(a.Tool, b.Tool) })
}
