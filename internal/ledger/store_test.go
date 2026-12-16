package ledger_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/dbtest"
	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

var day = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func newStore(db *sql.DB) *ledger.Store {
	return ledger.New(db, func() time.Time { return day.Add(48 * time.Hour) })
}

func start(id, device string, offset time.Duration) ledger.Start {
	return ledger.Start{
		JobID: id, DeviceID: device, DeviceName: "Printer " + device, DisplayName: id + ".bgcode",
		CommandID: "cmd-" + id, Started: day.Add(offset),
	}
}

func line(tool, material string, grams float64, microsPerGram int64) ledger.PricedLine {
	l := ledger.PricedLine{Line: usage.Line{
		Tool: tool, Material: material, MM: grams * 335, Grams: grams, Source: usage.SourceOdometer,
	}}

	if microsPerGram > 0 {
		l.Priced, l.RuleID, l.MicrosPerGram = true, 1, microsPerGram
		l.CostMicros, l.Currency = pricing.Cost(grams, microsPerGram), "USD"
	}

	return l
}

func settle(t *testing.T, s *ledger.Store, j ledger.Settlement) {
	t.Helper()

	if j.Ended.IsZero() {
		j.Ended = j.Started.Add(time.Hour)
	}

	if j.Outcome == "" {
		j.Outcome = "finished"
	}

	if j.Attribution == "" {
		j.Attribution = charge.SourceNone
		if j.Subject != "" {
			j.Attribution = charge.SourceAudit
		}
	}

	if j.ChargeTo == "" {
		j.ChargeTo = charge.TargetUser
	}

	if j.Review == "" {
		j.Review = charge.ReviewNone
	}

	recorded, err := s.SettleJob(context.Background(), j)
	if err != nil || !recorded {
		t.Fatalf("settle %s: recorded %v, %v", j.JobID, recorded, err)
	}
}

func TestAPrintIsOpenedAndSettledOnce(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx, s := context.Background(), newStore(db)
		begun := start("a", "p1", 0)

		for range 2 {
			if err := s.OpenJob(ctx, begun); err != nil {
				t.Fatal(err)
			}
		}

		if open, found, err := s.OpenJobOn(ctx, "p1"); err != nil || !found || open.JobID != "a" || !open.Started.Equal(day) {
			t.Fatalf("the open print is %+v, found %v, %v", open, found, err)
		}

		if err := s.PutMeter(ctx, ledger.Meter{DeviceID: "p1", Tool: "0", JobID: "a"}); err != nil {
			t.Fatal(err)
		}

		printing := int64(3600)
		ended := ledger.Settlement{
			Start: begun, Ended: day.Add(time.Hour), Outcome: "finished", Progress: 100, TimePrintingS: &printing,
			Subject: "user:ana", Attribution: charge.SourceAudit, ChargeTo: charge.TargetUser, Review: charge.ReviewNone,
			Lines: []ledger.PricedLine{line("0", "PLA", 100, 25_000), line("1", "PETG", 10, 0)},
		}

		if recorded, err := s.SettleJob(ctx, ended); err != nil || !recorded {
			t.Fatalf("the first settle: recorded %v, %v", recorded, err)
		}

		// The frame read a second time must not double the charge.
		if recorded, err := s.SettleJob(ctx, ended); err != nil || recorded {
			t.Fatalf("the second settle: recorded %v, %v", recorded, err)
		}

		got, err := s.Job(ctx, "a")
		if err != nil {
			t.Fatal(err)
		}

		if got.Subject != "user:ana" || got.Outcome != "finished" || got.Ended == nil || len(got.Lines) != 2 ||
			got.TimePrintingS == nil || *got.TimePrintingS != 3600 {
			t.Fatalf("the print reads %+v", got)
		}

		if l := got.Lines[0]; !l.Priced || l.CostMicros != 2_500_000 || l.Currency != "USD" {
			t.Errorf("the priced line reads %+v", l)
		}

		if l := got.Lines[1]; l.Priced || l.CostMicros != 0 {
			t.Errorf("the unpriced line reads %+v", l)
		}

		if _, found, _ := s.OpenJobOn(ctx, "p1"); found {
			t.Error("the settled print is still open")
		}

		if meters, _ := s.Meters(ctx, "p1"); len(meters) != 0 {
			t.Errorf("the meters were kept: %+v", meters)
		}
	})
}

func TestAPrintWhoseStartWasMissedIsStillSettled(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		s := newStore(db)
		settle(t, s, ledger.Settlement{Start: start("late", "p1", 0), Lines: []ledger.PricedLine{line("0", "PLA", 5, 0)}})

		if _, err := s.Job(context.Background(), "late"); err != nil {
			t.Fatal(err)
		}

		if _, err := s.Job(context.Background(), "never"); !errors.Is(err, ledger.ErrNoJob) {
			t.Fatalf("an unknown print answered %v", err)
		}
	})
}

func TestMetersAreKept(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx, s := context.Background(), newStore(db)
		e, id := 120.5, int64(7)

		m := ledger.Meter{DeviceID: "p1", Tool: "0.2", JobID: "a"}
		m.Last, m.MM = usage.Reading{E: &e, ID: &id}, 33

		for range 2 {
			if err := s.PutMeter(ctx, m); err != nil {
				t.Fatal(err)
			}
		}

		if err := s.PutMeter(ctx, ledger.Meter{DeviceID: "p1", Tool: "1", JobID: "a"}); err != nil {
			t.Fatal(err)
		}

		meters, err := s.Meters(ctx, "p1")
		if err != nil || len(meters) != 2 {
			t.Fatalf("got %+v, %v", meters, err)
		}

		got := meters["0.2"]
		if got.MM != 33 || got.Last.E == nil || *got.Last.E != 120.5 || got.Last.ID == nil || *got.Last.ID != 7 {
			t.Errorf("the meter reads %+v", got)
		}

		if blank := meters["1"]; blank.Last.E != nil || blank.Last.ID != nil {
			t.Errorf("a meter without a reading reads %+v", blank)
		}

		if err = s.ClearMeters(ctx, "p1"); err != nil {
			t.Fatal(err)
		}

		if meters, _ = s.Meters(ctx, "p1"); len(meters) != 0 {
			t.Errorf("the meters were kept: %+v", meters)
		}
	})
}

func TestAuthorizationsAreJoinedByCommand(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx, s := context.Background(), newStore(db)

		if err := s.Authorized(ctx, "cmd-1", "user:ana"); err != nil {
			t.Fatal(err)
		}

		for command, want := range map[string]string{"cmd-1": "user:ana", "cmd-2": "", "": ""} {
			if got, err := s.AuthorizedBy(ctx, command); err != nil || got != want {
				t.Errorf("AuthorizedBy(%q) = %q, %v; want %q", command, got, err, want)
			}
		}
	})
}

func TestThePriceBook(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx, s := context.Background(), newStore(db)

		first, err := s.AddRule(ctx, pricing.Rule{Type: "PLA", MicrosPerGram: 20_000}, "user:admin")
		if err != nil {
			t.Fatal(err)
		}

		// A new price for the same fields replaces the old rule.
		second, err := s.AddRule(ctx, pricing.Rule{Type: "pla", MicrosPerGram: 25_000}, "user:admin")
		if err != nil {
			t.Fatal(err)
		}

		tungsten, err := s.AddRule(ctx, pricing.Rule{Type: "PETG", Brand: "Prusament", Color: "Tungsten", MicrosPerGram: 400_000}, "user:admin")
		if err != nil {
			t.Fatal(err)
		}

		book, err := s.Book(ctx)
		if err != nil || len(book) != 2 {
			t.Fatalf("the book in force is %+v, %v", book, err)
		}

		if rule, ok := pricing.Resolve(book, pricing.Material{Type: "PLA"}); !ok || rule.ID != second.ID || rule.MicrosPerGram != 25_000 {
			t.Errorf("PLA is priced by %+v", rule)
		}

		all, err := s.Rules(ctx, true)
		if err != nil || len(all) != 3 {
			t.Fatalf("the whole book is %+v, %v", all, err)
		}

		for _, r := range all {
			if (r.ID == first.ID) != (r.RetiredAt != nil) {
				t.Errorf("rule %d retired: %v", r.ID, r.RetiredAt != nil)
			}
		}

		if err = s.RetireRule(ctx, tungsten.ID); err != nil {
			t.Fatal(err)
		}

		if err = s.RetireRule(ctx, tungsten.ID); !errors.Is(err, ledger.ErrNoRule) {
			t.Errorf("retiring a retired rule answered %v", err)
		}
	})
}

func TestUnpricedLinesArePricedLater(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx, s := context.Background(), newStore(db)
		settle(t, s, ledger.Settlement{Start: start("a", "p1", 0), Lines: []ledger.PricedLine{
			line("0", "PLA", 100, 0), line("1", "ASA", 50, 0),
		}})

		if _, err := s.AddRule(ctx, pricing.Rule{Type: "PLA", MicrosPerGram: 30_000}, ""); err != nil {
			t.Fatal(err)
		}

		priced, err := s.PriceUnpriced(ctx, "EUR", nil)
		if err != nil || priced != 1 {
			t.Fatalf("priced %d lines, %v; want 1", priced, err)
		}

		got, _ := s.Job(ctx, "a")
		if l := got.Lines[0]; !l.Priced || l.CostMicros != 3_000_000 || l.Currency != "EUR" {
			t.Errorf("the PLA line reads %+v", l)
		}

		if l := got.Lines[1]; l.Priced {
			t.Errorf("the ASA line was priced: %+v", l)
		}

		if priced, _ = s.PriceUnpriced(ctx, "EUR", nil); priced != 0 {
			t.Errorf("a second run priced %d lines", priced)
		}
	})
}

func TestPrinterDefaults(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx, s := context.Background(), newStore(db)

		for _, subject := range []string{"user:lab", "user:shop"} {
			if err := s.SetPrinterDefault(ctx, "p1", subject, "user:admin"); err != nil {
				t.Fatal(err)
			}
		}

		if got, err := s.PrinterDefault(ctx, "p1"); err != nil || got != "user:shop" {
			t.Fatalf("the default owner is %q, %v", got, err)
		}

		if all, _ := s.PrinterDefaults(ctx); len(all) != 1 || all["p1"] != "user:shop" {
			t.Errorf("the default owners are %+v", all)
		}

		if err := s.SetPrinterDefault(ctx, "p1", "", "user:admin"); err != nil {
			t.Fatal(err)
		}

		if got, _ := s.PrinterDefault(ctx, "p1"); got != "" {
			t.Errorf("the cleared default owner is %q", got)
		}
	})
}

func TestAdjustingAPrintRecordsTheChange(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx, s := context.Background(), newStore(db)

		if err := s.OpenJob(ctx, start("open", "p2", 0)); err != nil {
			t.Fatal(err)
		}

		settle(t, s, ledger.Settlement{Start: start("a", "p1", 0), Outcome: "failed", Review: charge.ReviewPending})

		ana, overhead := "user:ana", charge.TargetOverhead

		if _, err := s.Adjust(ctx, "open", "user:admin", ledger.Change{Subject: &ana}); !errors.Is(err, ledger.ErrNotSettled) {
			t.Errorf("adjusting a print on the bed answered %v", err)
		}

		if _, err := s.Adjust(ctx, "none", "user:admin", ledger.Change{Subject: &ana}); !errors.Is(err, ledger.ErrNoJob) {
			t.Errorf("adjusting an unknown print answered %v", err)
		}

		changed, err := s.Adjust(ctx, "a", "user:admin", ledger.Change{Subject: &ana, ChargeTo: &overhead, Resolve: true, Note: "test print"})
		if err != nil || changed != 3 {
			t.Fatalf("changed %d fields, %v; want 3", changed, err)
		}

		// The same change again changes nothing.
		if changed, err = s.Adjust(ctx, "a", "user:admin", ledger.Change{Subject: &ana, ChargeTo: &overhead, Resolve: true}); err != nil || changed != 0 {
			t.Fatalf("the repeat changed %d fields, %v", changed, err)
		}

		got, _ := s.Job(ctx, "a")
		if got.Subject != "user:ana" || got.Attribution != charge.SourceManual ||
			got.ChargeTo != charge.TargetOverhead || got.Review != charge.ReviewResolved {
			t.Errorf("the print reads %+v", got)
		}

		history, err := s.Adjustments(ctx, "a")
		if err != nil || len(history) != 3 {
			t.Fatalf("the history is %+v, %v", history, err)
		}

		if h := history[0]; h.Field != "subject" || h.Old != "" || h.New != "user:ana" || h.By != "user:admin" || h.Note != "test print" {
			t.Errorf("the first change reads %+v", h)
		}
	})
}

func TestPeopleAndValues(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx, s := context.Background(), newStore(db)

		for _, p := range [][2]string{{"user:b", "Bo"}, {"user:a", "Ana"}, {"user:b", ""}, {"", "nobody"}} {
			if err := s.SeePerson(ctx, p[0], p[1]); err != nil {
				t.Fatal(err)
			}
		}

		people, err := s.People(ctx)
		if err != nil || len(people) != 2 || people[0].Name != "Ana" || people[1].Name != "Bo" {
			t.Fatalf("the people are %+v, %v", people, err)
		}

		if v, _ := s.Value(ctx, "cursor"); v != "" {
			t.Errorf("an unset value reads %q", v)
		}

		for _, v := range []string{"one", "two"} {
			if err = s.SetValue(ctx, "cursor", v); err != nil {
				t.Fatal(err)
			}
		}

		if v, _ := s.Value(ctx, "cursor"); v != "two" {
			t.Errorf("the value reads %q", v)
		}
	})
}

func TestReports(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx, s := context.Background(), newStore(db)

		settle(t, s, ledger.Settlement{Start: start("a1", "p1", 0), Subject: "user:ana",
			Lines: []ledger.PricedLine{line("0", "PLA", 100, 20_000), line("1", "PETG", 40, 30_000)}})
		settle(t, s, ledger.Settlement{Start: start("a2", "p2", 2*time.Hour), Subject: "user:ana", Outcome: "failed",
			Lines: []ledger.PricedLine{line("0", "pla", 10, 0)}})
		settle(t, s, ledger.Settlement{Start: start("b1", "p1", 4*time.Hour), Subject: "user:bo",
			Lines: []ledger.PricedLine{line("0", "PLA", 50, 20_000)}})
		settle(t, s, ledger.Settlement{Start: start("n1", "p1", 6*time.Hour)})
		settle(t, s, ledger.Settlement{Start: start("o1", "p2", 8*time.Hour), Subject: "user:bo", Outcome: "cancelled",
			ChargeTo: charge.TargetOverhead, Lines: []ledger.PricedLine{line("0", "PLA", 5, 20_000)}})
		// Outside the range below.
		settle(t, s, ledger.Settlement{Start: start("old", "p1", -72*time.Hour), Subject: "user:ana",
			Lines: []ledger.PricedLine{line("0", "PLA", 999, 20_000)}})

		if err := s.OpenJob(ctx, start("printing", "p1", 10*time.Hour)); err != nil {
			t.Fatal(err)
		}

		window := ledger.Filter{From: day, To: day.Add(24 * time.Hour)}

		people, err := s.Summary(ctx, ledger.ByPerson, window)
		if err != nil {
			t.Fatal(err)
		}

		rows := map[string]ledger.Row{}
		for _, r := range people {
			rows[r.Key] = r
		}

		if len(rows) != 4 {
			t.Fatalf("the summary by person is %+v", people)
		}

		if r := rows["user:ana"]; r.Prints != 2 || r.Failed != 1 || r.Grams != 150 || r.UnpricedGrams != 10 || r.CostMicros != 3_200_000 {
			t.Errorf("ana reads %+v", r)
		}

		if r := rows["user:bo"]; r.Prints != 1 || r.CostMicros != 1_000_000 {
			t.Errorf("bo reads %+v", r)
		}

		if r := rows[""]; r.Prints != 1 || r.UnknownUsage != 1 || r.Grams != 0 {
			t.Errorf("nobody reads %+v", r)
		}

		if r := rows[ledger.Overhead]; r.Prints != 1 || r.Failed != 1 || r.CostMicros != 100_000 {
			t.Errorf("the overhead reads %+v", r)
		}

		if people[0].Key != "user:ana" {
			t.Errorf("the costliest group is %q, want ana first", people[0].Key)
		}

		printers, err := s.Summary(ctx, ledger.ByPrinter, window)
		if err != nil || len(printers) != 2 || printers[0].Key != "p1" || printers[0].Label != "Printer p1" || printers[0].Prints != 3 {
			t.Errorf("the summary by printer is %+v, %v", printers, err)
		}

		materials, err := s.Summary(ctx, ledger.ByMaterial, window)
		if err != nil || len(materials) != 2 || materials[0].Key != "PLA" || materials[0].Grams != 165 || materials[0].Prints != 4 {
			t.Errorf("the summary by material is %+v, %v", materials, err)
		}

		if _, err = s.Summary(ctx, ledger.Dimension("colour"), window); err == nil {
			t.Error("an unknown dimension was summarized")
		}

		jobs, total, err := s.Jobs(ctx, window)
		if err != nil || total != 5 || len(jobs) != 5 || jobs[0].JobID != "o1" || jobs[4].JobID != "a1" || len(jobs[4].Lines) != 2 {
			t.Fatalf("the listing is %d of %d, %v", len(jobs), total, err)
		}

		nobody := ""
		paged := window
		paged.Limit, paged.Offset = 2, 1

		cases := []struct {
			name  string
			f     ledger.Filter
			total int
			first string
		}{
			{"one person", ledger.Filter{Subject: new("user:bo")}, 2, "o1"},
			{"nobody", ledger.Filter{Subject: &nobody}, 1, "n1"},
			{"one printer", ledger.Filter{DeviceID: "p2"}, 2, "o1"},
			{"the overhead", ledger.Filter{ChargeTo: charge.TargetOverhead}, 1, "o1"},
			{"not finished", ledger.Filter{OnlyFailed: true}, 2, "o1"},
			{"with the one on the bed", ledger.Filter{OpenToo: true, From: day}, 6, "printing"},
			{"the second page", paged, 5, "n1"},
		}

		for _, c := range cases {
			got, n, listErr := s.Jobs(ctx, c.f)
			if listErr != nil || n != c.total || len(got) == 0 || got[0].JobID != c.first {
				t.Errorf("%s: %d prints, first %v, %v; want %d, first %s", c.name, n, got, listErr, c.total, c.first)
			}
		}
	})
}

func TestAPrintsFilamentIsNamedAfterwardsAndPricedAgain(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx, s := context.Background(), newStore(db)

		plain, err := s.AddRule(ctx, pricing.Rule{Type: "PETG", MicrosPerGram: 20_000}, "")
		if err != nil {
			t.Fatal(err)
		}

		white, err := s.AddRule(ctx, pricing.Rule{Type: "PETG", Brand: "Polymaker", Color: "White", MicrosPerGram: 15_730}, "")
		if err != nil {
			t.Fatal(err)
		}

		// A filament the spool extension holds, priced by its id.
		linked, err := s.AddRule(ctx, pricing.Rule{
			MaterialUUID: "f-1", Type: "PETG", Brand: "Polymaker", Name: "PETG", Color: "Teal", MicrosPerGram: 30_000,
		}, "", "spool-sync")
		if err != nil {
			t.Fatal(err)
		}

		settle(t, s, ledger.Settlement{Start: start("a", "p1", 0), Lines: []ledger.PricedLine{line("0", "PETG", 100, 20_000)}})

		if err = s.OpenJob(ctx, start("open", "p2", 0)); err != nil {
			t.Fatal(err)
		}

		job, _ := s.Job(ctx, "a")
		id := job.Lines[0].ID

		if id == 0 {
			t.Fatal("the line has no id")
		}

		if err = s.SetLineMaterial(ctx, "a", id, ledger.Filament{Brand: "polymaker", Color: "white"}, "user:admin", "USD", true); err != nil {
			t.Fatal(err)
		}

		job, _ = s.Job(ctx, "a")
		if l := job.Lines[0]; l.Brand != "polymaker" || l.Color != "white" || l.RuleID != white.ID || l.CostMicros != 1_573_000 {
			t.Errorf("the named line reads %+v", l)
		}

		history, _ := s.Adjustments(ctx, "a")
		if len(history) != 2 || history[0].Field != "material" || history[0].Old != "" || history[0].New != "polymaker white" ||
			history[1].Field != "cost" || history[1].Old != "2.0000 USD" || history[1].New != "1.5730 USD" {
			t.Errorf("the history reads %+v", history)
		}

		// A line that has a price is not changed without the word to.
		if err = s.SetLineMaterial(ctx, "a", id, ledger.Filament{Brand: "x"}, "user:lee", "USD", false); !errors.Is(err, ledger.ErrPriced) {
			t.Errorf("changing a priced line without the word to answered %v", err)
		}

		// Named by the filament's id, whatever it is called now.
		if err = s.SetLineMaterial(ctx, "a", id, ledger.Filament{MaterialUUID: "F-1", Brand: "Polymaker", Name: "Renamed"}, "user:admin", "USD", true); err != nil {
			t.Fatal(err)
		}

		job, _ = s.Job(ctx, "a")
		if l := job.Lines[0]; l.RuleID != linked.ID || l.MaterialUUID != "F-1" || l.CostMicros != 3_000_000 {
			t.Errorf("the line named by id reads %+v", l)
		}

		// A product no rule knows falls back to the price of its type, and
		// clearing the names puts the line back to what the printer reported.
		for _, f := range []ledger.Filament{{Brand: "Acme", Color: "Glitter"}, {}} {
			if err = s.SetLineMaterial(ctx, "a", id, f, "user:admin", "USD", true); err != nil {
				t.Fatal(err)
			}

			job, _ = s.Job(ctx, "a")
			if l := job.Lines[0]; l.RuleID != plain.ID || l.CostMicros != 2_000_000 {
				t.Errorf("as %+v the line reads %+v", f, l)
			}
		}

		if err = s.SetLineMaterial(ctx, "a", 9999, ledger.Filament{Brand: "x"}, "", "USD", true); !errors.Is(err, ledger.ErrNoLine) {
			t.Errorf("a missing line answered %v", err)
		}

		if err = s.SetLineMaterial(ctx, "nope", id, ledger.Filament{Brand: "x"}, "", "USD", true); !errors.Is(err, ledger.ErrNoJob) {
			t.Errorf("a missing print answered %v", err)
		}

		if err = s.SetLineMaterial(ctx, "open", id, ledger.Filament{Brand: "x"}, "", "USD", true); !errors.Is(err, ledger.ErrNotSettled) {
			t.Errorf("a print on the bed answered %v", err)
		}

		// A new price for the same filament id replaces the old rule, even
		// under another name.
		if _, err = s.AddRule(ctx, pricing.Rule{MaterialUUID: "f-1", Brand: "Polymaker", Name: "Renamed", MicrosPerGram: 31_000}, "", "spool-sync"); err != nil {
			t.Fatal(err)
		}

		book, _ := s.Book(ctx)
		if len(book) != 3 {
			t.Errorf("the book in force holds %d rules, want the three", len(book))
		}

		settle(t, s, ledger.Settlement{Start: start("u", "p1", time.Hour), Lines: []ledger.PricedLine{line("0", "asa", 5, 0), line("1", "ASA", 5, 0), line("2", "PP", 1, 0)}})

		if types, typesErr := s.UnpricedTypes(ctx, nil); typesErr != nil || len(types) != 2 || types[0] != "ASA" || types[1] != "PP" {
			t.Errorf("the unpriced types read %v, %v", types, typesErr)
		}
	})
}

func TestEarlierPrintsAreStampedWithAGroupOnce(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx, s := context.Background(), newStore(db)

		settle(t, s, ledger.Settlement{Start: start("a1", "p1", 0), Subject: "user:ana"})
		settle(t, s, ledger.Settlement{Start: start("a2", "p1", time.Hour), Subject: "user:ana", GroupID: 9, GroupName: "Old"})
		settle(t, s, ledger.Settlement{Start: start("b1", "p1", 2*time.Hour), Subject: "user:bo"})
		settle(t, s, ledger.Settlement{Start: start("n1", "p1", 3*time.Hour)})

		lookup := func(_ context.Context, subject string) (int64, string) {
			if subject == "user:ana" {
				return 4, "Lab"
			}

			return 0, ""
		}

		stamped, err := s.StampGroups(ctx, nil, lookup)
		if err != nil || stamped != 1 {
			t.Fatalf("stamped %d prints, %v; want the one of ana's without a group", stamped, err)
		}

		for job, want := range map[string]string{"a1": "Lab", "a2": "Old", "b1": "", "n1": ""} {
			if got, _ := s.Job(ctx, job); got.GroupName != want {
				t.Errorf("%s is under %q, want %q", job, got.GroupName, want)
			}
		}

		if stamped, _ = s.StampGroups(ctx, nil, lookup); stamped != 0 {
			t.Errorf("a second run stamped %d prints", stamped)
		}

		rows, err := s.Summary(ctx, ledger.ByGroup, ledger.Filter{})
		if err != nil || len(rows) != 3 {
			t.Fatalf("the summary by group is %+v, %v", rows, err)
		}
	})
}

func TestALineIsNamedByAnExtensionOnlyWhileNobodyNamedIt(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		s := newStore(db)

		byType, err := s.AddRule(ctx, pricing.Rule{Type: "PLA", MicrosPerGram: 20_000}, "")
		if err != nil {
			t.Fatal(err)
		}

		byBrand, err := s.AddRule(ctx, pricing.Rule{Brand: "Prusament", Type: "PLA", MicrosPerGram: 30_000}, "")
		if err != nil {
			t.Fatal(err)
		}

		priced := line("0", "PLA", 100, 20_000)
		priced.RuleID = byType.ID
		// A line with no type, which no rule priced, and one a person named.
		bare := ledger.PricedLine{Line: usage.Line{Tool: "1", MM: 500, Grams: 1.5, Source: usage.SourceOdometer}}
		said := line("2", "PLA", 10, 20_000)
		said.Brand = "Polymaker"

		settle(t, s, ledger.Settlement{Start: start("a", "p1", 0), Subject: "user:ana", ChargeTo: charge.TargetUser,
			Lines: []ledger.PricedLine{priced, bare, said}})

		if err = s.OpenJob(ctx, start("open", "p1", 3*time.Hour)); err != nil {
			t.Fatal(err)
		}

		job, err := s.Job(ctx, "a")
		if err != nil || len(job.Lines) != 3 {
			t.Fatalf("the print reads %+v, %v", job.Lines, err)
		}

		spool := ledger.Named{
			Filament: ledger.Filament{Brand: "Prusament", Name: "Galaxy Black", Color: "#101014"},
			Material: "PLA", SpoolID: "7", Source: "filament-hub",
		}

		name := func(jobID string, lineID int64, want bool) {
			t.Helper()

			if named, nameErr := s.NameLine(ctx, jobID, lineID, spool, "USD"); nameErr != nil || named != want {
				t.Fatalf("NameLine(%s, %d) = %v, %v, want %v", jobID, lineID, named, nameErr, want)
			}
		}

		name("a", job.Lines[0].ID, true)
		name("a", job.Lines[1].ID, true)
		// What a person said stands, and so does what was just named.
		name("a", job.Lines[2].ID, false)
		name("a", job.Lines[0].ID, false)
		// A line of another print, a line that is not there, a print on the bed.
		name("b", job.Lines[0].ID, false)
		name("a", 9999, false)
		name("open", job.Lines[0].ID, false)

		job, err = s.Job(ctx, "a")
		if err != nil {
			t.Fatal(err)
		}

		// Named, with its weight as it was, and priced by the maker's price.
		if l := job.Lines[0]; l.Brand != "Prusament" || l.Name != "Galaxy Black" || l.Color != "#101014" || l.SpoolID != "7" ||
			l.SpoolSource != "filament-hub" || l.Grams != 100 || l.Source != usage.SourceOdometer ||
			l.RuleID != byBrand.ID || l.CostMicros != 3_000_000 || l.Currency != "USD" {
			t.Errorf("the priced line reads %+v", l)
		}

		// The line with no type takes the spool's, and with it a price.
		if l := job.Lines[1]; l.Material != "PLA" || l.SpoolID != "7" || !l.Priced || l.RuleID != byBrand.ID {
			t.Errorf("the bare line reads %+v", l)
		}

		if l := job.Lines[2]; l.Brand != "Polymaker" || l.SpoolID != "" {
			t.Errorf("the line a person named reads %+v", l)
		}

		changes, err := s.Adjustments(ctx, "a")
		if err != nil || len(changes) != 4 {
			t.Fatalf("the changes read %+v, %v", changes, err)
		}

		for _, c := range changes {
			if c.By != "filament-hub" {
				t.Errorf("a change is recorded under %q", c.By)
			}
		}
	})
}
