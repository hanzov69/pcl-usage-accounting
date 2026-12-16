// Package energy reads the electricity a print used from the extension that
// meters the printers' power plugs, Connect Power Control.
//
// This module meters no electricity of its own. Where that extension is
// installed and a printer has a plug with a meter, it says what each print
// drew and what that cost, and this module copies the figures onto the print.
// Where it is not, every question here answers "not there" and a print has
// no electricity, which is how every print read before.
package energy

import (
	"context"
	"encoding/json"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/partner"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
)

// Module is the namespace of the extension asked.
const Module = "com.github.aux.pixelplanet.connect-power-control"

// Source is how a print's electricity names this extension as where it was
// measured.
const Source = "power-control"

// EventType is the event that extension publishes when it has entered a
// print, as the host's stream names it.
const EventType = Module + ".print.recorded"

// maxCost is the most one print's electricity is taken to cost, in units of
// the currency, and maxPerKWh the most a kilowatt-hour is taken to cost,
// which holds in every currency a farm prices in. A larger figure is a fault
// of whatever reported it. maxMeteredS is the longest a print is metered
// for, a year, and maxPrints the most prints read of one day's answer.
const (
	maxCost     = 1_000_000
	maxPerKWh   = 100_000
	maxMeteredS = 366 * 24 * 60 * 60
	maxPrints   = 5000
)

// day is how the extension names a day.
const day = "2006-01-02"

// Reading is what the extension says of one print.
type Reading struct {
	JobID string `json:"job_id"`
	// Wh is the energy in watt-hours, and MeteredS for how many seconds of
	// the print the plug gave a reading. Zero seconds is a plug with no
	// meter, or one that did not answer: not a print that drew nothing.
	Wh       float64 `json:"energy_wh"`
	MeteredS int64   `json:"metered_sec"`
	// Cost is in units of Currency, and nil where no price is set.
	Cost     *float64 `json:"cost"`
	Currency string   `json:"currency"`
}

// FromEvent reads the extension's event of a print it entered. It answers
// false for anything that is not one.
func FromEvent(data json.RawMessage) (Reading, bool) {
	var r Reading
	if json.Unmarshal(data, &r) != nil || r.JobID == "" {
		return Reading{}, false
	}

	return r, true
}

// Energy is the reading as the ledger keeps it. It answers false for a print
// the plug did not measure, and for a figure no print can have: the print
// then has no electricity, which is said as that and never as zero.
func (r Reading) Energy() (ledger.Energy, bool) {
	if r.JobID == "" || r.MeteredS <= 0 || r.MeteredS > maxMeteredS ||
		math.IsNaN(r.Wh) || r.Wh < 0 || r.Wh > ledger.MaxEnergyWh {
		return ledger.Energy{}, false
	}

	out := ledger.Energy{JobID: r.JobID, Wh: r.Wh, MeteredS: r.MeteredS, Source: Source, Currency: label(r.Currency)}

	// A cost that cannot be one is dropped and the energy kept: none is
	// more than the energy could cost at any price.
	if r.Cost != nil && !math.IsNaN(*r.Cost) && *r.Cost >= 0 && *r.Cost <= maxCost &&
		*r.Cost <= r.Wh/1000*maxPerKWh {
		out.Priced, out.CostMicros = true, int64(math.Round(*r.Cost*pricing.MicrosPerUnit))
	}

	return out, true
}

// label is a currency as that extension writes it, a free label, made fit to
// show: without control characters and no longer than one is.
func label(currency string) string {
	currency = strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return -1
		}

		return c
	}, currency))

	if runes := []rune(currency); len(runes) > ledger.MaxEnergyCurrency {
		currency = string(runes[:ledger.MaxEnergyCurrency])
	}

	return currency
}

// Client asks the extension through the host, as this module itself.
type Client struct {
	asks *partner.Client
}

// New returns a client. warn is told of a question that went unanswered,
// which includes the extension simply not being installed, and may be nil.
func New(caller partner.Caller, warn func(ctx context.Context, route, why string)) *Client {
	return &Client{asks: partner.New(caller, Module, "the power extension", warn)}
}

// Of answers what the extension measured for one print that ended at ended
// on a printer. found is false for a print it holds nothing for, and asked
// false when it could not be asked at all.
//
// The extension lists the prints of a day of its own time zone, which this
// module does not know, so the day the print ended in UTC is read first and
// then the days either side of it.
func (c *Client) Of(ctx context.Context, deviceID, jobID string, ended time.Time) (reading Reading, found, asked bool) {
	ended = ended.UTC()

	for _, at := range []time.Time{ended, ended.AddDate(0, 0, -1), ended.AddDate(0, 0, 1)} {
		var body struct {
			Currency string    `json:"currency"`
			Prints   []Reading `json:"prints"`
		}

		query := url.Values{"span": {"day"}, "at": {at.Format(day)}, "device": {deviceID}}
		if !c.asks.Get(ctx, "/energy", query.Encode(), &body) {
			return Reading{}, false, asked
		}

		asked = true

		for i, p := range body.Prints {
			if i == maxPrints {
				break
			}

			if p.JobID == jobID {
				// The currency is said once for the whole answer.
				p.Currency = body.Currency

				return p, true, true
			}
		}
	}

	return Reading{}, false, asked
}
