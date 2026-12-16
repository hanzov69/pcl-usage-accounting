package energy_test

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/energy"
)

func cost(v float64) *float64 { return &v }

func TestAReadingIsKeptOnlyWhenAPlugMeasuredThePrint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		reading energy.Reading
		kept    bool
		priced  bool
		micros  int64
		label   string
	}{
		{name: "measured and priced", reading: energy.Reading{JobID: "j", Wh: 412.5, MeteredS: 3600, Cost: cost(0.0619), Currency: " usd "}, kept: true, priced: true, micros: 61_900, label: "usd"},
		{name: "measured, no price", reading: energy.Reading{JobID: "j", Wh: 412.5, MeteredS: 3600}, kept: true},
		{name: "a real zero", reading: energy.Reading{JobID: "j", Wh: 0, MeteredS: 60, Cost: cost(0)}, kept: true, priced: true},
		{name: "not measured", reading: energy.Reading{JobID: "j", Wh: 0, MeteredS: 0}},
		{name: "no print", reading: energy.Reading{Wh: 10, MeteredS: 60}},
		{name: "negative energy", reading: energy.Reading{JobID: "j", Wh: -1, MeteredS: 60}},
		{name: "not a number", reading: energy.Reading{JobID: "j", Wh: math.NaN(), MeteredS: 60}},
		{name: "more than any print", reading: energy.Reading{JobID: "j", Wh: 1e9, MeteredS: 60}},
		{name: "a cost that cannot be one", reading: energy.Reading{JobID: "j", Wh: 10, MeteredS: 60, Cost: cost(-3)}, kept: true},
		{name: "a cost no price gives that energy", reading: energy.Reading{JobID: "j", Wh: 1, MeteredS: 60, Cost: cost(1_000_000)}, kept: true},
		{name: "the dearest a kilowatt-hour is taken to be", reading: energy.Reading{JobID: "j", Wh: 1000, MeteredS: 60, Cost: cost(100_000)}, kept: true, priced: true, micros: 100_000_000_000},
		{name: "metered for longer than a year", reading: energy.Reading{JobID: "j", Wh: 10, MeteredS: 400 * 24 * 60 * 60}},
		{name: "a label too long and with a control character", reading: energy.Reading{JobID: "j", Wh: 10, MeteredS: 60, Currency: "Kč\x07 per unit"}, kept: true, label: "Kč per u"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, kept := test.reading.Energy()
			if kept != test.kept {
				t.Fatalf("kept = %v, want %v", kept, test.kept)
			}

			if !kept {
				return
			}

			if got.Priced != test.priced || got.CostMicros != test.micros || got.Currency != test.label || got.Source != energy.Source {
				t.Errorf("the reading is kept as %+v", got)
			}
		})
	}
}

func TestTheEventOfAnEnteredPrintIsRead(t *testing.T) {
	t.Parallel()

	reading, ok := energy.FromEvent(json.RawMessage(
		`{"device_id":"p1","job_id":"j-7","energy_wh":88.125,"cost":0.0132,"currency":"EUR","metered_sec":1790,"outcome":"finished"}`))
	if !ok || reading.JobID != "j-7" || reading.Wh != 88.125 || reading.MeteredS != 1790 || reading.Cost == nil || reading.Currency != "EUR" {
		t.Fatalf("the event reads %+v, %v", reading, ok)
	}

	for _, not := range []string{`{}`, `[]`, `{"job_id":""}`, `nonsense`} {
		if _, ok = energy.FromEvent(json.RawMessage(not)); ok {
			t.Errorf("%s was read as a print", not)
		}
	}
}

// extension is the power extension: the prints it lists for each day, and
// the days it was asked for.
type extension struct {
	days  map[string]string
	asked []string
	err   error
}

func (e *extension) Call(_ context.Context, params routesapi.CallParams) (routesapi.Response, error) {
	if e.err != nil {
		return routesapi.Response{}, e.err
	}

	query, _ := url.ParseQuery(params.Query)
	e.asked = append(e.asked, query.Get("at")+" "+query.Get("span")+" "+query.Get("device"))

	body, ok := e.days[query.Get("at")]
	if !ok {
		body = `{"currency":"EUR","prints":[]}`
	}

	return routesapi.Response{Status: http.StatusOK, Body: []byte(body)}, nil
}

func TestAPrintIsLookedForOnTheDayItEndedAndTheDaysEitherSide(t *testing.T) {
	t.Parallel()

	ended := time.Date(2026, 12, 15, 23, 50, 0, 0, time.FixedZone("x", -5*3600)) // the 16th in UTC

	// The extension's own day is the 15th: the print is on the second day asked.
	held := &extension{days: map[string]string{
		"2026-12-16": `{"currency":"USD","prints":[{"job_id":"other","energy_wh":1,"metered_sec":5}]}`,
		"2026-12-15": `{"currency":"USD","prints":[{"job_id":"j-1","energy_wh":250.5,"metered_sec":900,"cost":0.04}]}`,
	}}

	reading, found, asked := energy.New(held, nil).Of(context.Background(), "p1", "j-1", ended)
	if !found || !asked || reading.Wh != 250.5 || reading.Currency != "USD" || reading.Cost == nil {
		t.Fatalf("the print reads %+v, found %v, asked %v", reading, found, asked)
	}

	if len(held.asked) != 2 || held.asked[0] != "2026-12-16 day p1" || held.asked[1] != "2026-12-15 day p1" {
		t.Errorf("the extension was asked for %v", held.asked)
	}

	// A print it holds nothing for is asked for on three days, and no more.
	held.asked = nil

	if _, found, asked = energy.New(held, nil).Of(context.Background(), "p1", "j-9", ended); found || !asked || len(held.asked) != 3 {
		t.Errorf("found %v, asked %v, over %v", found, asked, held.asked)
	}

	// An extension that is not there was not asked.
	gone := &extension{err: routesapi.ErrCallUnavailable}
	if _, found, asked = energy.New(gone, nil).Of(context.Background(), "p1", "j-1", ended); found || asked {
		t.Errorf("an absent extension answered found %v, asked %v", found, asked)
	}
}
