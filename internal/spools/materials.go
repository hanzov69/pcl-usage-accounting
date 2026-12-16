package spools

import (
	"context"
	"net/url"
	"strconv"

	"github.com/hanzov69/pcl-usage-accounting/internal/partner"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
)

// MaterialsModule is the namespace of Prusa's own Materials extension.
const MaterialsModule = "com.github.aux.prusa3d.materials"

// MaterialsSource is how a line and a price rule name Materials as where
// their spool or filament is kept.
const MaterialsSource = "materials"

// maxTools is the most tools of one printer that are read. A printer with a
// feeder on every head has a few dozen.
const maxTools = 64

// Materials asks Prusa's Materials extension which filament is on each tool
// of a printer.
//
// Materials keeps the stock and what is loaded where, and counts nothing per
// print. So it names the filament of a print and leaves the weight to what
// this module measured: the brand, the product, the color and the spool on
// each tool as the print ended. It keeps no history, so a spool changed
// during a print names the print by the spool it ended on.
type Materials struct {
	asks *partner.Client
}

// NewMaterials returns a client for Materials. warn is told of a question
// that went unanswered, which includes Materials simply not being installed,
// and may be nil.
func NewMaterials(caller Caller, warn func(ctx context.Context, what, why string)) *Materials {
	return &Materials{asks: partner.New(caller, MaterialsModule, "the materials extension", warn)}
}

// Source is how a line and a price rule name this extension.
func (m *Materials) Source() string { return MaterialsSource }

// Usage answers the filament on each tool of the print's printer that has
// one assigned, with no weight. It answers false when Materials could not be
// asked, or does not hold the printer.
func (m *Materials) Usage(ctx context.Context, print Print) ([]Use, bool) {
	if print.DeviceID == "" {
		return nil, false
	}

	var body struct {
		Tools []struct {
			ID         string `json:"id"`
			Assignment *struct {
				MaterialUUID string `json:"material_uuid"`
				MaterialName string `json:"material_name"`
				BrandName    string `json:"brand_name"`
				Type         string `json:"type"`
				Abbreviation string `json:"abbreviation"`
				ColorRGBA    string `json:"color_rgba"`
				SpoolID      *int64 `json:"spool_id"`
			} `json:"assignment"`
		} `json:"tools"`
	}

	if !m.asks.Get(ctx, "/printers/"+url.PathEscape(print.DeviceID)+"/tools", "", &body) {
		return nil, false
	}

	var uses []Use

	for i, tool := range body.Tools {
		if i == maxTools {
			break
		}

		held := tool.Assignment
		if held == nil || tool.ID == "" {
			continue
		}

		u := Use{
			Tool: tool.ID, Name: text(held.MaterialName), Brand: text(held.BrandName),
			Material: text(held.Type), MaterialUUID: text(held.MaterialUUID), Source: MaterialsSource,
		}

		if u.Material == "" {
			u.Material = text(held.Abbreviation)
		}

		if pricing.ValidColor(held.ColorRGBA) {
			u.ColorRGBA = held.ColorRGBA
		}

		if held.SpoolID != nil && *held.SpoolID > 0 {
			u.SpoolID = strconv.FormatInt(*held.SpoolID, 10)
		}

		// A tool with a material type and nothing else names no filament
		// the printer did not name already.
		if u.Name == "" && u.Brand == "" && u.MaterialUUID == "" && u.SpoolID == "" {
			continue
		}

		uses = append(uses, u)
	}

	return uses, true
}

// Filaments answers the filaments Materials has stock of, the ones a price
// can be written for, and false when it could not be asked.
func (m *Materials) Filaments(ctx context.Context) ([]Filament, bool) {
	return filaments(ctx, m.asks)
}

// maxText is the longest name kept of what another extension says, in
// characters. A product is named in far fewer.
const maxText = 120

// text is a name another extension gave, cut to what a line keeps.
func text(s string) string {
	if runes := []rune(s); len(runes) > maxText {
		return string(runes[:maxText])
	}

	return s
}
