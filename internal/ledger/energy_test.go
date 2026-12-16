package ledger_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/dbtest"
	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
)

func TestTheElectricityOfAPrintIsKeptAndCountedAsTheOperatorChose(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		s := newStore(db)

		// Two prints of ana's on one printer, one of nobody's on another,
		// and one still on the bed.
		settle(t, s, ledger.Settlement{Start: start("a", "p1", 0), Subject: "user:ana", ChargeTo: charge.TargetUser,
			Lines: []ledger.PricedLine{line("0", "PLA", 100, 25_000), line("1", "PETG", 10, 30_000)}})
		settle(t, s, ledger.Settlement{Start: start("b", "p1", 2*time.Hour), Subject: "user:ana", ChargeTo: charge.TargetUser,
			Lines: []ledger.PricedLine{line("0", "PLA", 50, 25_000)}})
		settle(t, s, ledger.Settlement{Start: start("c", "p2", 4*time.Hour), ChargeTo: charge.TargetUser})

		if err := s.OpenJob(ctx, start("d", "p2", 6*time.Hour)); err != nil {
			t.Fatal(err)
		}

		put := func(e ledger.Energy, want bool) {
			t.Helper()

			if kept, err := s.PutEnergy(ctx, e); err != nil || kept != want {
				t.Fatalf("PutEnergy(%+v) = %v, %v, want %v", e, kept, err, want)
			}
		}

		put(ledger.Energy{JobID: "a", Wh: 400, MeteredS: 3500, Priced: true, CostMicros: 60_000, Currency: "usd", Source: "power-control"}, true)
		put(ledger.Energy{JobID: "b", Wh: 100, MeteredS: 900, Priced: true, CostMicros: 99, Currency: "EUR", Source: "power-control"}, true)
		// Said again, it replaces what was kept.
		put(ledger.Energy{JobID: "b", Wh: 200, MeteredS: 1800, Priced: true, CostMicros: 30_000, Currency: "EUR", Source: "power-control"}, true)
		// Measured, and the extension has no price.
		put(ledger.Energy{JobID: "c", Wh: 50, MeteredS: 600, Source: "power-control"}, true)
		// A print on the bed is held already, so what arrives early is kept.
		put(ledger.Energy{JobID: "d", Wh: 5, MeteredS: 60, Source: "power-control"}, true)
		// Nothing is kept for a print the ledger does not hold, or of a figure no print has.
		put(ledger.Energy{JobID: "nope", Wh: 5, MeteredS: 60}, false)
		put(ledger.Energy{JobID: "a", Wh: -1, MeteredS: 60}, false)
		put(ledger.Energy{JobID: "a", Wh: 1, MeteredS: 60, Currency: "far too long"}, false)

		// A print that ended longer ago than EnergyWithin is not another
		// program's to rewrite: nothing is entered for it, and nothing kept
		// of it is changed.
		settle(t, s, ledger.Settlement{Start: start("old", "p1", -ledger.EnergyWithin), ChargeTo: charge.TargetUser})
		put(ledger.Energy{JobID: "old", Wh: 5, MeteredS: 60, Priced: true, CostMicros: 1, Source: "power-control"}, false)

		if old, err := s.Job(ctx, "old"); err != nil || old.Energy != nil {
			t.Fatalf("the old print reads %+v, %v", old.Energy, err)
		}

		job, err := s.Job(ctx, "b")
		if err != nil || job.Energy == nil || job.Energy.Wh != 200 || job.Energy.CostMicros != 30_000 || !job.Energy.Priced ||
			job.Energy.Currency != "EUR" || job.Energy.Source != "power-control" || job.Energy.ReadAt.IsZero() {
			t.Fatalf("print b reads %+v, %v", job.Energy, err)
		}

		if job, err = s.Job(ctx, "c"); err != nil || job.Energy == nil || job.Energy.Priced {
			t.Fatalf("print c reads %+v, %v", job.Energy, err)
		}

		// The rule, print by print.
		matching := ledger.EnergyRule{Mode: ledger.EnergyMatching, Currency: "USD"}
		always := ledger.EnergyRule{Mode: ledger.EnergyAlways, Currency: "USD"}
		never := ledger.EnergyRule{Mode: ledger.EnergyNever, Currency: "USD"}

		a, _ := s.Job(ctx, "a")
		b, _ := s.Job(ctx, "b")
		c, _ := s.Job(ctx, "c")

		if !matching.Counts(*a.Energy) || matching.Counts(*b.Energy) || matching.Counts(*c.Energy) ||
			!always.Counts(*b.Energy) || always.Counts(*c.Energy) || never.Counts(*a.Energy) ||
			(ledger.EnergyRule{}).Counts(*a.Energy) {
			t.Error("the rule counts the wrong prints")
		}

		// The summary by person: ana's two prints, three lines, and each
		// print's electricity once.
		of := func(rule ledger.EnergyRule, by ledger.Dimension, key string) ledger.Row {
			t.Helper()

			rows, sumErr := s.Summary(ctx, by, ledger.Filter{Energy: rule})
			if sumErr != nil {
				t.Fatal(sumErr)
			}

			for _, r := range rows {
				if r.Key == key {
					return r
				}
			}

			t.Fatalf("no row %q by %s in %+v", key, by, rows)

			return ledger.Row{}
		}

		if r := of(matching, ledger.ByPerson, "user:ana"); r.Prints != 2 || r.EnergyWh != 600 || r.EnergyCostMicros != 60_000 || r.Metered != 2 ||
			r.CostMicros != 100*25_000+10*30_000+50*25_000 {
			t.Errorf("ana, where the currencies match, reads %+v", r)
		}

		if r := of(always, ledger.ByPerson, "user:ana"); r.EnergyCostMicros != 90_000 {
			t.Errorf("ana, always counted, reads %+v", r)
		}

		if r := of(never, ledger.ByPerson, "user:ana"); r.EnergyCostMicros != 0 || r.EnergyWh != 600 {
			t.Errorf("ana, never counted, reads %+v", r)
		}

		if r := of(always, ledger.ByPerson, ""); r.EnergyWh != 50 || r.EnergyCostMicros != 0 || r.Metered != 1 {
			t.Errorf("nobody's print reads %+v", r)
		}

		if r := of(always, ledger.ByPrinter, "p1"); r.EnergyWh != 600 || r.Metered != 2 {
			t.Errorf("the printer reads %+v", r)
		}

		// A print's electricity is not divided among its materials.
		if r := of(always, ledger.ByMaterial, "PLA"); r.EnergyWh != 0 || r.Metered != 0 {
			t.Errorf("the material reads %+v", r)
		}

		// Only a settled print without electricity is looked back for.
		settle(t, s, ledger.Settlement{Start: start("e", "p2", 8*time.Hour), ChargeTo: charge.TargetUser})
		settle(t, s, ledger.Settlement{Start: start("f", "p1", 9*time.Hour), ChargeTo: charge.TargetUser})

		without, err := s.WithoutEnergy(ctx, day, 10)
		if err != nil || len(without) != 2 || without[0].JobID != "f" || without[1].JobID != "e" ||
			without[1].DeviceID != "p2" || !without[1].Ended.Equal(day.Add(9*time.Hour)) {
			t.Fatalf("the prints without electricity read %+v, %v", without, err)
		}

		if without, err = s.WithoutEnergy(ctx, day.Add(9*time.Hour+30*time.Minute), 10); err != nil || len(without) != 1 {
			t.Errorf("since later, they read %+v, %v", without, err)
		}

		if without, err = s.WithoutEnergy(ctx, day, 1); err != nil || len(without) != 1 {
			t.Errorf("limited to one, they read %+v, %v", without, err)
		}
	})
}
