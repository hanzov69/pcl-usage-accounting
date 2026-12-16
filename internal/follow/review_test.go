package follow_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/event"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/dbtest"
	"github.com/hanzov69/pcl-usage-accounting/internal/follow"
	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

// through runs the windows past a follower built by with, calling between
// after each window, does the work it left for later, and answers the store.
func through(t *testing.T, db *sql.DB, tools []string, first follow.Spools, with func(*follow.Follower) *follow.Follower,
	between func(i int), windows ...busapi.Window,
) *ledger.Store {
	t.Helper()

	ctx := context.Background()
	store := ledger.New(db, func() time.Time { return begun.Add(24 * time.Hour) })
	devices := &fleet{devices: map[string]deviceapi.Device{
		"p1": printer("p1", func(s map[string]json.RawMessage) {
			for _, id := range tools {
				tool(s, id, connectorapi.MaterialAbbreviation, "PLA")
				tool(s, id, connectorapi.OdometerE, 0.0)
				tool(s, id, connectorapi.OdometerID, 1)
			}
		}),
	}}

	runCtx, cancel := context.WithCancel(ctx)
	follower := with(follow.NewWithSpools(devices,
		func(_ context.Context, _ busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
			defer cancel()

			for i, w := range windows {
				if err := onWindow(w); err != nil {
					t.Errorf("a window was refused: %v", err)
				}

				if between != nil {
					between(i)
				}
			}

			return nil
		},
		store, func() follow.Settings { return follow.Settings{Currency: "USD", Policy: charge.PolicyChargeUser} },
		nil, nil, first, nil, slog.New(slog.NewTextHandler(io.Discard, nil))))
	follower.SetPause(func(context.Context) {})

	var held []func(context.Context)

	follower.SetLater(func(_ context.Context, _ time.Duration, work func(context.Context)) { held = append(held, work) })
	follower.Run(runCtx)

	for len(held) > 0 {
		work := held[0]
		held = held[1:]
		work(ctx)
	}

	return store
}

func settledAfter(job string, telemetry ...json.RawMessage) []busapi.Window {
	return []busapi.Window{
		{Events: []json.RawMessage{envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: job, Started: begun})}},
		{Telemetry: telemetry},
		{Events: []json.RawMessage{envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
			JobID: job, Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
		})}},
	}
}

// TestAToolThatTookFromTwoSpoolsHasALineForEach: a spool ran out and the
// print went on from another. The extension that counts says both, and both
// are entered.
func TestAToolThatTookFromTwoSpoolsHasALineForEach(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		counts := &counted{asked: map[string]int{}, uses: map[string][]spools.Use{"j1": {
			{Tool: "0", SpoolID: "A", Material: "PLA", Grams: 180, Source: spools.Source, Measure: usage.SourceSpoolSync},
			{Tool: "0", SpoolID: "B", Material: "PLA", Grams: 60, Source: spools.Source, Measure: usage.SourceSpoolSync},
		}}}
		// A second extension names tool 0 too, and is not heard.
		names := &naming{uses: []spools.Use{{Tool: "0", SpoolID: "9", Brand: "Other", Source: "other"}}}

		store := through(t, db, []string{"0"}, counts,
			func(f *follow.Follower) *follow.Follower { return f.AlsoSpools(names) }, nil,
			settledAfter("j1", sample("p1", "0", connectorapi.OdometerE, 3000.0))...)

		job, err := store.Job(context.Background(), "j1")
		if err != nil || len(job.Lines) != 2 {
			t.Fatalf("the print reads %+v, %v", job.Lines, err)
		}

		if a, b := job.Lines[0], job.Lines[1]; a.SpoolID != "A" || a.Grams != 180 || b.SpoolID != "B" || b.Grams != 60 ||
			a.MM != 3000 || b.MM != 0 {
			t.Errorf("the lines read %+v and %+v", a, b)
		}
	})
}

// TestASpoolThatNamedOneLineIsNotGivenToAnother: the hub knows one spool
// of two, and never the other. The line left over stays unnamed.
func TestASpoolThatNamedOneLineIsNotGivenToAnother(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		one := spools.Use{SpoolID: "7", Brand: "Prusament", Material: "PLA", LengthMM: 2990, Source: "filament-hub"}
		hub := &slow{turns: []turn{{uses: []spools.Use{one}}, {final: true, uses: []spools.Use{one}}}}

		store := through(t, db, []string{"0", "1"}, nil,
			func(f *follow.Follower) *follow.Follower { return f.AlsoLate(hub) }, nil,
			settledAfter("j1", sample("p1", "0", connectorapi.OdometerE, 3000.0), sample("p1", "1", connectorapi.OdometerE, 500.0))...)

		job, err := store.Job(context.Background(), "j1")
		if err != nil || len(job.Lines) != 2 {
			t.Fatalf("the print reads %+v, %v", job.Lines, err)
		}

		if job.Lines[0].SpoolID != "7" || job.Lines[1].SpoolID != "" || job.Lines[1].Brand != "" || hub.asked < 2 {
			t.Errorf("the lines read %+v and %+v after %d askings", job.Lines[0], job.Lines[1], hub.asked)
		}
	})
}

// away is a queue that stops answering.
type away struct {
	*lined
	gone bool
}

func (a *away) QueuedBy(ctx context.Context, deviceID, jobID, commandID string) (string, bool, bool) {
	if a.gone {
		return "", false, false
	}

	return a.lined.QueuedBy(ctx, deviceID, jobID, commandID)
}

// TestWhatTheQueueSaidAtTheStartStandsWhenItCannotBeAskedAtTheEnd, and who
// named the person follows the person when a print is given to another.
func TestWhatTheQueueSaidAtTheStartStandsWhenItCannotBeAskedAtTheEnd(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		queue := &away{lined: &lined{byCommand: map[string]string{"c1": "user:ana"}, byJob: map[string]string{"j1": "user:ana"}}}

		store := through(t, db, []string{"0"}, nil,
			func(f *follow.Follower) *follow.Follower { return f.WithQueue(queue) },
			func(i int) { queue.gone = i == 0 },
			busapi.Window{Events: []json.RawMessage{
				envelope(event.TypeDeviceCommandAuthorized, "x", event.CommandAuthorized{CommandID: "c1", AuthType: "sink", AuthID: "simple-queue"}),
				envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: "j1", CommandID: "c1", Started: begun}),
			}},
			busapi.Window{Events: []json.RawMessage{envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
				JobID: "j1", Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
			})}})

		job, err := store.Job(ctx, "j1")
		if err != nil || job.Subject != "user:ana" || job.Attribution != charge.SourceExtension || job.NamedBy != "print-queue" {
			t.Fatalf("the print reads %q, %s, %q, %v", job.Subject, job.Attribution, job.NamedBy, err)
		}

		// A person gives the print to another: no extension named them.
		bo := "user:bo"
		if _, err = store.Adjust(ctx, "j1", "user:admin", ledger.Change{Subject: &bo}); err != nil {
			t.Fatal(err)
		}

		if job, err = store.Job(ctx, "j1"); err != nil || job.Subject != bo || job.NamedBy != "" {
			t.Errorf("given to another the print reads %q, named by %q, %v", job.Subject, job.NamedBy, err)
		}

		// An extension claims it afterwards: it is the one that named them.
		cy := "user:cy"
		if _, err = store.Adjust(ctx, "j1", "sink:requests", ledger.Change{Subject: &cy, As: charge.SourceExtension}); err != nil {
			t.Fatal(err)
		}

		if job, err = store.Job(ctx, "j1"); err != nil || job.NamedBy != "sink:requests" {
			t.Errorf("claimed afterwards the print is named by %q, %v", job.NamedBy, err)
		}
	})
}

// TestTheQueueNamesNobodyForAPrintAnotherProgramStarted: the queue's record
// is its word on its own prints. One that lists a print another extension
// started, by fault or on purpose, does not put that print on a person, and
// is not asked about it. A print the audit trail names nobody for is still
// the queue's to name, which is all this module sees without the role that
// reads the trail.
func TestTheQueueNamesNobodyForAPrintAnotherProgramStarted(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		queue := &lined{
			byCommand: map[string]string{"c1": "user:ana", "c2": "user:ana"},
			byJob:     map[string]string{"j1": "user:ana", "j2": "user:ana"},
		}

		store := through(t, db, []string{"0"}, nil,
			func(f *follow.Follower) *follow.Follower { return f.WithQueue(queue) }, nil,
			busapi.Window{Events: []json.RawMessage{
				envelope(event.TypeDeviceCommandAuthorized, "p1", event.CommandAuthorized{CommandID: "c1", AuthType: "sink", AuthID: "requests"}),
				envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: "j1", CommandID: "c1", Started: begun}),
			}},
			busapi.Window{Events: []json.RawMessage{
				envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
					JobID: "j1", Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
				}),
				envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: "j2", CommandID: "c2", Started: begun.Add(2 * time.Hour)}),
			}},
			busapi.Window{Events: []json.RawMessage{
				envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
					JobID: "j2", Started: begun.Add(2 * time.Hour), Ended: begun.Add(3 * time.Hour), Outcome: event.JobFinished, Progress: 100,
				}),
			}})

		job, err := store.Job(ctx, "j1")
		if err != nil || job.Subject != "sink:requests" || job.Attribution != charge.SourceAudit || job.NamedBy != "" {
			t.Errorf("another program's print reads %q, %s, named by %q, %v", job.Subject, job.Attribution, job.NamedBy, err)
		}

		for _, asked := range queue.asked {
			if strings.Contains(asked, "/j1/") {
				t.Errorf("the queue was asked about another program's print: %s", asked)
			}
		}

		if job, err = store.Job(ctx, "j2"); err != nil || job.Subject != "user:ana" || job.NamedBy != "print-queue" {
			t.Errorf("a print nobody is named for reads %q, named by %q, %v", job.Subject, job.NamedBy, err)
		}
	})
}

// TestAPriceThatNamesNoExtensionReplacesEveryPriceOfTheId: it prices the id
// wherever it is kept, so none is left in force beside it.
func TestAPriceThatNamesNoExtensionReplacesEveryPriceOfTheId(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		store := ledger.New(db, func() time.Time { return begun })

		for _, source := range []string{"spool-sync", "materials", ""} {
			if _, err := store.AddRule(ctx, pricing.Rule{MaterialUUID: "x", MicrosPerGram: 25_000}, "", source); err != nil {
				t.Fatal(err)
			}
		}

		book, err := store.Book(ctx)
		if err != nil || len(book) != 1 || book[0].Source != "" {
			t.Errorf("the book reads %+v, %v", book, err)
		}
	})
}
