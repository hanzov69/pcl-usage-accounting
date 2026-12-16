package follow_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/event"
	"github.com/prusa3d/prusa-connect/sdk/storageapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/dbtest"
	"github.com/hanzov69/pcl-usage-accounting/internal/energy"
	"github.com/hanzov69/pcl-usage-accounting/internal/follow"
	"github.com/hanzov69/pcl-usage-accounting/internal/groups"
	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

var begun = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

// fleet is the host's device door, holding the printers a test gives it.
type fleet struct{ devices map[string]deviceapi.Device }

func (f *fleet) List(_ context.Context, p deviceapi.ListParams) (deviceapi.Page, error) {
	page := deviceapi.Page{Total: len(f.devices)}

	if p.Offset == 0 {
		for _, d := range f.devices {
			page.Items = append(page.Items, clone(d))
		}
	}

	return page, nil
}

func (f *fleet) Get(_ context.Context, p deviceapi.GetParams) (deviceapi.Device, error) {
	d, ok := f.devices[p.ID]
	if !ok {
		return deviceapi.Device{}, deviceapi.ErrNoDevice
	}

	return clone(d), nil
}

func clone(d deviceapi.Device) deviceapi.Device {
	state := make(map[string]json.RawMessage, len(d.State))
	for k, v := range d.State {
		state[k] = v
	}

	d.State = state

	return d
}

// sliced is the host's storage, holding one file a slicer wrote for two
// tools, of which the second is not used.
type sliced struct{}

func (sliced) Stat(_ context.Context, p storageapi.StatParams) (storageapi.FileInfo, error) {
	if p.Storage != "local" || p.Path != ".pcl-incoming/1/part.bgcode" {
		return storageapi.FileInfo{}, storageapi.ErrNoFile
	}

	unused := false

	return storageapi.FileInfo{Name: "part.bgcode", Print: &storageapi.PrintInfo{Filaments: []storageapi.PrintFilament{
		{Index: 0, Material: "PETG", FilamentMM: 1000, FilamentG: 3.1},
		{Index: 1, Material: "PLA", Used: &unused, FilamentMM: 50, FilamentG: 0.1},
	}}}, nil
}

func raw(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}

	return b
}

// tool writes one member of a tool into a state tree.
func tool(state map[string]json.RawMessage, id, member string, value any) {
	state[connectorapi.ToolPath(connectorapi.ToolID(id), member)] = raw(value)
}

func envelope(kind, device string, data any) json.RawMessage {
	return raw(event.Envelope{Type: kind, Subject: "device:" + device, Data: raw(data)})
}

func sample(device, id, member string, value any) json.RawMessage {
	return envelope(event.TypeDeviceTelemetrySampled, device, map[string]any{
		"path": connectorapi.ToolPath(connectorapi.ToolID(id), member), "value": value,
	})
}

// run feeds the windows to a follower on a fresh ledger and answers the
// ledger and what the follower told other modules.
func run(t *testing.T, db *sql.DB, devices *fleet, policy charge.Policy, prepare func(*ledger.Store),
	windows ...busapi.Window,
) (*ledger.Store, []follow.Recorded) {
	t.Helper()

	store := ledger.New(db, func() time.Time { return begun.Add(24 * time.Hour) })
	if prepare != nil {
		prepare(store)
	}

	ctx, cancel := context.WithCancel(context.Background())

	var told []follow.Recorded

	subscribe := func(_ context.Context, _ busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
		defer cancel()

		for _, w := range windows {
			if err := onWindow(w); err != nil {
				t.Errorf("a window was refused: %v", err)

				return err
			}
		}

		return nil
	}

	follow.New(devices, subscribe, store,
		func() follow.Settings { return follow.Settings{Currency: "USD", Policy: policy} },
		// Only ana is in a group.
		func(_ context.Context, subject string) groups.Group {
			if subject == "user:ana" {
				return groups.Group{ID: 4, Name: "Lab"}
			}

			return groups.Group{}
		},
		sliced{},
		func(_ context.Context, r follow.Recorded) { told = append(told, r) },
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	).Run(ctx)

	return store, told
}

func printer(id string, tools func(state map[string]json.RawMessage)) deviceapi.Device {
	state := map[string]json.RawMessage{}
	tools(state)

	return deviceapi.Device{ID: id, Name: "Printer " + id, Connected: true, State: state}
}

func TestAPrintIsMeteredPricedAndAttributed(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		devices := &fleet{devices: map[string]deviceapi.Device{
			"p1": printer("p1", func(s map[string]json.RawMessage) {
				tool(s, "0", connectorapi.MaterialAbbreviation, "PLA")
				tool(s, "0", connectorapi.OdometerE, 1000.0)
				tool(s, "0", connectorapi.OdometerID, 4)
				tool(s, "1", connectorapi.MaterialAbbreviation, "PETG")
				tool(s, "1", connectorapi.OdometerE, 50.0)
				tool(s, "1", connectorapi.OdometerID, 4)
			}),
		}}

		store, told := run(t, db, devices, charge.PolicyChargeUser,
			func(s *ledger.Store) {
				if _, err := s.AddRule(context.Background(), pricing.Rule{Type: "PLA", MicrosPerGram: 25_000}, ""); err != nil {
					t.Fatal(err)
				}
			},
			busapi.Window{Cursor: "c1", Events: []json.RawMessage{
				envelope(event.TypeDeviceCommandAuthorized, "p1",
					event.CommandAuthorized{CommandID: "cmd-1", Verb: "core.command.start_print", AuthType: "user", AuthID: "ana"}),
				envelope(event.TypeDeviceJobStarted, "p1",
					event.JobStarted{JobID: "job-1", DeviceJobID: "17", DisplayName: "bracket.bgcode", CommandID: "cmd-1", Started: begun}),
			}},
			busapi.Window{Cursor: "c2", Telemetry: []json.RawMessage{
				sample("p1", "0", connectorapi.OdometerE, 3000.0),
				sample("p1", "1", connectorapi.OdometerE, 250.0),
			}},
			busapi.Window{Cursor: "c3",
				Telemetry: []json.RawMessage{sample("p1", "0", connectorapi.OdometerE, 4350.0)},
				Events: []json.RawMessage{envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
					JobID: "job-1", DeviceJobID: "17", DisplayName: "bracket.bgcode", Started: begun, Ended: begun.Add(2 * time.Hour),
					Outcome: event.JobFinished, Progress: 100, TimePrintingS: 7100, TimePrintingKnown: true,
				})},
			},
		)

		ctx := context.Background()

		job, err := store.Job(ctx, "job-1")
		if err != nil {
			t.Fatal(err)
		}

		if job.GroupID != 4 || job.GroupName != "Lab" {
			t.Errorf("the print is under group %d %q, want ana's", job.GroupID, job.GroupName)
		}

		if job.Subject != "user:ana" || job.Attribution != charge.SourceAudit || job.ChargeTo != charge.TargetUser ||
			job.Review != charge.ReviewNone || job.DeviceName != "Printer p1" || job.Ended == nil {
			t.Fatalf("the print reads %+v", job)
		}

		if len(job.Lines) != 2 {
			t.Fatalf("the print has %d lines: %+v", len(job.Lines), job.Lines)
		}

		pla, petg := job.Lines[0], job.Lines[1]
		if pla.Tool != "0" || pla.MM != 3350 || pla.Source != usage.SourceOdometer || !pla.Priced ||
			pla.CostMicros != pricing.Cost(usage.Grams(3350, "PLA"), 25_000) || pla.Currency != "USD" {
			t.Errorf("the PLA line reads %+v", pla)
		}

		if petg.Tool != "1" || petg.MM != 200 || petg.Material != "PETG" || petg.Priced {
			t.Errorf("the PETG line reads %+v", petg)
		}

		// Other modules are told that the print is in the ledger, and
		// nothing of whose it is or what it cost: the event reaches people
		// who may not see the printer.
		if said, _ := json.Marshal(told); string(said) != `[{"job_id":"job-1"}]` {
			t.Errorf("other modules were told %s", said)
		}

		if cursor, _ := store.Value(ctx, "stream.cursor"); cursor != "c3" {
			t.Errorf("the stream resumes from %q, want c3", cursor)
		}

		if people, _ := store.People(ctx); len(people) != 1 || people[0].Subject != "user:ana" {
			t.Errorf("the people seen are %+v", people)
		}

		if meters, _ := store.Meters(ctx, "p1"); len(meters) != 0 {
			t.Errorf("the meters were kept: %+v", meters)
		}
	})
}

func TestAPrintStartedAtThePrinterGoesToItsDefaultOwnerOrNobody(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		bare := func(map[string]json.RawMessage) {}
		devices := &fleet{devices: map[string]deviceapi.Device{"p1": printer("p1", bare), "p2": printer("p2", bare)}}

		settle := func(device, job string) json.RawMessage {
			return envelope(event.TypeDeviceJobSettled, device, event.JobSettled{
				JobID: job, Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
			})
		}

		store, _ := run(t, db, devices, charge.PolicyChargeUser,
			func(s *ledger.Store) {
				if err := s.SetPrinterDefault(context.Background(), "p1", "user:lab", "user:admin"); err != nil {
					t.Fatal(err)
				}
			},
			busapi.Window{Events: []json.RawMessage{
				envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: "j1", Started: begun}),
				envelope(event.TypeDeviceJobStarted, "p2", event.JobStarted{JobID: "j2", Started: begun}),
				settle("p1", "j1"), settle("p2", "j2"),
			}},
		)

		first, _ := store.Job(context.Background(), "j1")
		if first.Subject != "user:lab" || first.Attribution != charge.SourcePrinterDefault {
			t.Errorf("the print on the printer with a default owner reads %+v", first)
		}

		second, _ := store.Job(context.Background(), "j2")
		if second.Subject != "" || second.Attribution != charge.SourceNone || len(second.Lines) != 0 {
			t.Errorf("the print on the printer without one reads %+v", second)
		}
	})
}

func TestAPrinterThatReportsOnlyATotalIsChargedToTheLoadedTool(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		devices := &fleet{devices: map[string]deviceapi.Device{
			"u1": printer("u1", func(s map[string]json.RawMessage) {
				tool(s, "2", connectorapi.MaterialAbbreviation, "ASA")
				tool(s, "2", connectorapi.MaterialType, "ASA")
			}),
		}}

		store, _ := run(t, db, devices, charge.PolicyReview, nil,
			busapi.Window{Events: []json.RawMessage{
				envelope(event.TypeDeviceJobStarted, "u1", event.JobStarted{JobID: "j1", Started: begun}),
				envelope(event.TypeDeviceJobSettled, "u1", event.JobSettled{
					JobID: "j1", Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobCancelled, Progress: 40,
					FilamentUsedMM: 800, FilamentUsedKnown: true,
				}),
			}},
		)

		job, err := store.Job(context.Background(), "j1")
		if err != nil {
			t.Fatal(err)
		}

		if len(job.Lines) != 1 || job.Lines[0].Tool != "2" || job.Lines[0].Material != "ASA" ||
			job.Lines[0].MM != 800 || job.Lines[0].Source != usage.SourceJobTotal {
			t.Errorf("the lines read %+v", job.Lines)
		}

		if job.Review != charge.ReviewPending || job.ChargeTo != charge.TargetUser {
			t.Errorf("a cancelled print under the review policy reads %s, %s", job.ChargeTo, job.Review)
		}
	})
}

func TestARestartInTheMiddleOfAPrintKeepsWhatWasCounted(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		reading := func(e float64) *fleet {
			return &fleet{devices: map[string]deviceapi.Device{
				"p1": printer("p1", func(s map[string]json.RawMessage) {
					tool(s, "0", connectorapi.MaterialAbbreviation, "PLA")
					tool(s, "0", connectorapi.OdometerE, e)
					tool(s, "0", connectorapi.OdometerID, 1)
				}),
			}}
		}

		before, _ := run(t, db, reading(100), charge.PolicyOverhead, nil,
			busapi.Window{Cursor: "c1", Events: []json.RawMessage{
				envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: "j1", Started: begun}),
			}},
			busapi.Window{Cursor: "c2", Telemetry: []json.RawMessage{sample("p1", "0", connectorapi.OdometerE, 400.0)}},
			busapi.Window{Telemetry: []json.RawMessage{sample("p1", "0", connectorapi.OdometerE, 600.0)}},
		)

		// A printer reports its odometer about once a second. The meter is
		// not written for each reading: the one a moment after the last write
		// is held in memory only.
		meters, err := before.Meters(context.Background(), "p1")
		if err != nil {
			t.Fatal(err)
		}

		if m, ok := meters["0"]; !ok || m.MM != 300 || m.Last.E == nil || *m.Last.E != 400 {
			t.Errorf("the stored meter reads %+v, want the 300 mm counted at the reading of 400", meters)
		}

		// The process stopped. The printer fed another 500 mm before it came
		// back, which the listing of the printers shows.
		store, _ := run(t, db, reading(900), charge.PolicyOverhead, nil,
			busapi.Window{Cursor: "c3", Events: []json.RawMessage{
				envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
					JobID: "j1", Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFailed, Progress: 60,
				}),
			}},
		)

		job, err := store.Job(context.Background(), "j1")
		if err != nil {
			t.Fatal(err)
		}

		if len(job.Lines) != 1 || job.Lines[0].MM != 800 {
			t.Errorf("the lines read %+v, want the 800 mm fed since the print began", job.Lines)
		}

		if job.ChargeTo != charge.TargetOverhead {
			t.Errorf("a failed print under the overhead policy is charged to %s", job.ChargeTo)
		}
	})
}

func TestAPrintAQueueStartedGoesToThePersonItClaimedFor(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		bare := func(map[string]json.RawMessage) {}
		devices := &fleet{devices: map[string]deviceapi.Device{"p1": printer("p1", bare), "p2": printer("p2", bare)}}

		// The ledger's clock in these tests reads a day after begun, which is
		// when the claim below is made. The prints start an hour after that.
		start := begun.Add(25 * time.Hour)

		print := func(device, job, command string) []json.RawMessage {
			return []json.RawMessage{
				envelope(event.TypeDeviceCommandAuthorized, device,
					event.CommandAuthorized{CommandID: command, AuthType: "sink", AuthID: "simple-queue"}),
				envelope(event.TypeDeviceJobStarted, device, event.JobStarted{JobID: job, CommandID: command, Started: start}),
				envelope(event.TypeDeviceJobSettled, device, event.JobSettled{
					JobID: job, Started: start, Ended: start.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
				}),
			}
		}

		store, _ := run(t, db, devices, charge.PolicyChargeUser,
			func(s *ledger.Store) {
				// The queue said whose the next print on p1 is. It said nothing about p2.
				if err := s.PutClaim(context.Background(), ledger.ClaimDevice, "p1", "user:ana", "sink:simple-queue"); err != nil {
					t.Fatal(err)
				}

				// Another extension claimed the next print on both printers.
				// It started neither, so its word is not taken for either.
				for _, device := range []string{"p1", "p2"} {
					if err := s.PutClaim(context.Background(), ledger.ClaimDevice, device, "user:mal", "sink:other"); err != nil {
						t.Fatal(err)
					}
				}
			},
			busapi.Window{Events: append(print("p1", "j1", "c1"), print("p2", "j2", "c2")...)},
		)

		claimed, _ := store.Job(context.Background(), "j1")
		if claimed.Subject != "user:ana" || claimed.Attribution != charge.SourceExtension {
			t.Errorf("the claimed print reads %s, %s", claimed.Subject, claimed.Attribution)
		}

		// The claim was used, so its person is one the ledger now lists. The
		// claim alone listed nobody.
		if people, _ := store.People(context.Background()); len(people) != 1 || people[0].Subject != "user:ana" {
			t.Errorf("the people read %+v", people)
		}

		// Without a claim the report still says which extension started it.
		unclaimed, _ := store.Job(context.Background(), "j2")
		if unclaimed.Subject != "sink:simple-queue" || unclaimed.Attribution != charge.SourceAudit {
			t.Errorf("the unclaimed print reads %s, %s", unclaimed.Subject, unclaimed.Attribution)
		}
	})
}

func TestAPrintOnTheBedAlreadyNamesItsOwner(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		bare := func(map[string]json.RawMessage) {}
		devices := &fleet{devices: map[string]deviceapi.Device{
			"p1": printer("p1", bare), "p2": printer("p2", bare), "p3": printer("p3", bare),
		}}

		store, _ := run(t, db, devices, charge.PolicyChargeUser,
			func(s *ledger.Store) {
				if err := s.SetPrinterDefault(context.Background(), "p3", "user:lab", "user:admin"); err != nil {
					t.Fatal(err)
				}
			},
			busapi.Window{Events: []json.RawMessage{
				// The authorization before the start, as the host publishes them.
				envelope(event.TypeDeviceCommandAuthorized, "p1",
					event.CommandAuthorized{CommandID: "c1", AuthType: "user", AuthID: "ana"}),
				envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: "j1", CommandID: "c1", Started: begun}),
				// And after it, as a reader that lost its place may see them.
				envelope(event.TypeDeviceJobStarted, "p2", event.JobStarted{JobID: "j2", CommandID: "c2", Started: begun}),
				envelope(event.TypeDeviceCommandAuthorized, "p2",
					event.CommandAuthorized{CommandID: "c2", AuthType: "user", AuthID: "bo"}),
				// Started at the printer's own screen.
				envelope(event.TypeDeviceJobStarted, "p3", event.JobStarted{JobID: "j3", Started: begun}),
			}},
		)

		for job, want := range map[string]struct {
			subject string
			source  charge.Source
		}{
			"j1": {"user:ana", charge.SourceAudit},
			"j2": {"user:bo", charge.SourceAudit},
			"j3": {"user:lab", charge.SourcePrinterDefault},
		} {
			got, err := store.Job(context.Background(), job)
			if err != nil || got.Ended != nil || got.Subject != want.subject || got.Attribution != want.source {
				t.Errorf("%s on the bed reads %q, %s, %v; want %q, %s", job, got.Subject, got.Attribution, err, want.subject, want.source)
			}
		}
	})
}

func TestAPrintNoPrinterMeasuredIsEnteredFromTheSlicersFigures(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		bare := func(map[string]json.RawMessage) {}
		devices := &fleet{devices: map[string]deviceapi.Device{"u1": printer("u1", bare), "u2": printer("u2", bare)}}

		sent := func(device, source string) json.RawMessage {
			return envelope(event.TypeDeviceTransferStarted, device, event.TransferStarted{
				TransferID: "t-" + device, Storage: "local", Source: source, Destination: "usb/part.bgcode",
			})
		}

		ran := func(device, job, outcome string, progress float64) []json.RawMessage {
			return []json.RawMessage{
				envelope(event.TypeDeviceJobStarted, device, event.JobStarted{JobID: job, Path: "/usb/part.bgcode", Started: begun}),
				envelope(event.TypeDeviceJobSettled, device, event.JobSettled{
					JobID: job, Path: "/usb/part.bgcode", Started: begun, Ended: begun.Add(time.Hour),
					Outcome: outcome, Progress: progress,
				}),
			}
		}

		events := []json.RawMessage{
			sent("u1", ".pcl-incoming/1/part.bgcode"),
			// A file the storage no longer holds leaves its print unmeasured.
			sent("u2", ".pcl-incoming/2/gone.bgcode"),
		}
		events = append(events, ran("u1", "j1", event.JobFinished, 100)...)
		events = append(events, ran("u1", "j2", event.JobCancelled, 40)...)
		events = append(events, ran("u2", "j3", event.JobFinished, 100)...)

		store, _ := run(t, db, devices, charge.PolicyChargeUser, nil, busapi.Window{Events: events})

		whole, _ := store.Job(context.Background(), "j1")
		if len(whole.Lines) != 1 || whole.Lines[0].Tool != "0" || whole.Lines[0].Material != "PETG" ||
			whole.Lines[0].MM != 1000 || whole.Lines[0].Grams != 3.1 || whole.Lines[0].Source != usage.SourceEstimate {
			t.Errorf("the finished print reads %+v", whole.Lines)
		}

		// The same file printed again and cancelled at 40 percent.
		part, _ := store.Job(context.Background(), "j2")
		if len(part.Lines) != 1 || math.Abs(part.Lines[0].MM-400) > 1e-9 || math.Abs(part.Lines[0].Grams-1.24) > 1e-9 {
			t.Errorf("the cancelled print reads %+v", part.Lines)
		}

		if none, _ := store.Job(context.Background(), "j3"); len(none.Lines) != 0 {
			t.Errorf("the print of a file nobody could read reads %+v", none.Lines)
		}
	})
}

// counted is the spool extension: what it counted for each print, and how
// many times it was asked.
type counted struct {
	uses  map[string][]spools.Use
	late  map[string]bool
	asked map[string]int
}

func (c *counted) Counts() bool { return true }

func (c *counted) Usage(_ context.Context, print spools.Print) ([]spools.Use, bool) {
	jobID := print.JobID

	c.asked[jobID]++

	// A print it is still counting answers nothing the first time.
	if c.late[jobID] && c.asked[jobID] == 1 {
		return nil, true
	}

	return c.uses[jobID], true
}

func TestAPrintTheSpoolExtensionCountedIsEnteredFromItsFigures(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		store := ledger.New(db, func() time.Time { return begun.Add(24 * time.Hour) })

		byID, err := store.AddRule(ctx, pricing.Rule{MaterialUUID: "f-1", Brand: "Polymaker", Name: "PETG", MicrosPerGram: 15_730}, "", spools.Source)
		if err != nil {
			t.Fatal(err)
		}

		byType, err := store.AddRule(ctx, pricing.Rule{Type: "PLA", MicrosPerGram: 20_000}, "")
		if err != nil {
			t.Fatal(err)
		}

		devices := &fleet{devices: map[string]deviceapi.Device{
			"p1": printer("p1", func(s map[string]json.RawMessage) {
				for _, id := range []string{"0", "1"} {
					tool(s, id, connectorapi.MaterialAbbreviation, "PLA")
					tool(s, id, connectorapi.OdometerE, 0.0)
					tool(s, id, connectorapi.OdometerID, 1)
				}
			}),
		}}

		extension := &counted{
			uses: map[string][]spools.Use{"j1": {{
				Tool: "0", SpoolID: "s-1", Name: "PETG", Brand: "Polymaker", Material: "PETG",
				ColorRGBA: "#F8FAF8", Grams: 10, MaterialUUID: "f-1",
				Source: spools.Source, Measure: usage.SourceSpoolSync,
			}}},
			late:  map[string]bool{"j1": true},
			asked: map[string]int{},
		}

		runCtx, cancel := context.WithCancel(ctx)
		windows := []busapi.Window{
			{Events: []json.RawMessage{envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: "j1", Started: begun})}},
			{Telemetry: []json.RawMessage{
				sample("p1", "0", connectorapi.OdometerE, 3000.0), sample("p1", "1", connectorapi.OdometerE, 500.0),
			}},
			{Events: []json.RawMessage{envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
				JobID: "j1", Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
			})}},
		}

		follower := follow.NewWithSpools(devices,
			func(_ context.Context, _ busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
				defer cancel()

				for _, w := range windows {
					if windowErr := onWindow(w); windowErr != nil {
						t.Errorf("a window was refused: %v", windowErr)
					}
				}

				return nil
			},
			store, func() follow.Settings { return follow.Settings{Currency: "USD", Policy: charge.PolicyChargeUser} },
			nil, nil, extension, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		follower.SetPause(func(context.Context) {})
		follower.Run(runCtx)

		job, err := store.Job(ctx, "j1")
		if err != nil || len(job.Lines) != 2 {
			t.Fatalf("the print reads %+v, %v", job.Lines, err)
		}

		// The tool the extension counted: its weight, its spool and its
		// filament, priced by the filament's id, with this module's own
		// length beside it.
		spool := job.Lines[0]
		if spool.Tool != "0" || spool.Source != usage.SourceSpoolSync || spool.Grams != 10 || spool.MM != 3000 ||
			spool.Brand != "Polymaker" || spool.Name != "PETG" || spool.Color != "#F8FAF8" || spool.Material != "PETG" ||
			spool.SpoolID != "s-1" || spool.SpoolSource != spools.Source || spool.MaterialUUID != "f-1" ||
			spool.RuleID != byID.ID || spool.CostMicros != 157_300 {
			t.Errorf("the spool's line reads %+v", spool)
		}

		// The tool it counted nothing for keeps what this module measured.
		own := job.Lines[1]
		if own.Tool != "1" || own.Source != usage.SourceOdometer || own.MM != 500 || own.SpoolID != "" ||
			own.RuleID != byType.ID {
			t.Errorf("the other line reads %+v", own)
		}

		if extension.asked["j1"] != 2 {
			t.Errorf("the extension was asked %d times, want twice for a print it was still counting", extension.asked["j1"])
		}
	})
}

// naming is an extension that keeps spools and counts nothing: it says
// which spool was on each tool, and nothing of what a print took.
type naming struct {
	uses  []spools.Use
	asked int
}

func (n *naming) Usage(context.Context, spools.Print) ([]spools.Use, bool) {
	n.asked++

	return n.uses, true
}

func TestASpoolExtensionThatOnlyNamesTheFilamentLeavesTheWeightToThisModule(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		store := ledger.New(db, func() time.Time { return begun.Add(24 * time.Hour) })

		devices := &fleet{devices: map[string]deviceapi.Device{
			"p1": printer("p1", func(s map[string]json.RawMessage) {
				for _, id := range []string{"0", "1", "2"} {
					tool(s, id, connectorapi.MaterialAbbreviation, "PLA")
					tool(s, id, connectorapi.OdometerE, 0.0)
					tool(s, id, connectorapi.OdometerID, 1)
				}
			}),
		}}

		// The first counted tool 0. The second names tools 0, 1 and one the
		// print never fed, and is heard only for tool 1.
		first := &counted{
			uses: map[string][]spools.Use{"j1": {{
				Tool: "0", SpoolID: "s-1", Brand: "Polymaker", Material: "PETG", Grams: 10,
				Source: spools.Source, Measure: usage.SourceSpoolSync,
			}}},
			asked: map[string]int{},
		}
		second := &naming{uses: []spools.Use{
			{Tool: "0", SpoolID: "9", Brand: "Other", Source: "other"},
			{Tool: "1", SpoolID: "7", Brand: "Prusament", Name: "Galaxy Black", ColorRGBA: "#101010", MaterialUUID: "m-7", Source: "other"},
			{Tool: "5", SpoolID: "8", Brand: "Nobody", Source: "other"},
		}}

		runCtx, cancel := context.WithCancel(ctx)
		windows := []busapi.Window{
			{Events: []json.RawMessage{envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: "j1", Started: begun})}},
			{Telemetry: []json.RawMessage{
				sample("p1", "0", connectorapi.OdometerE, 3000.0), sample("p1", "1", connectorapi.OdometerE, 500.0),
				sample("p1", "2", connectorapi.OdometerE, 250.0),
			}},
			{Events: []json.RawMessage{envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
				JobID: "j1", Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
			})}},
		}

		follower := follow.NewWithSpools(devices,
			func(_ context.Context, _ busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
				defer cancel()

				for _, w := range windows {
					if windowErr := onWindow(w); windowErr != nil {
						t.Errorf("a window was refused: %v", windowErr)
					}
				}

				return nil
			},
			store, func() follow.Settings { return follow.Settings{Currency: "USD", Policy: charge.PolicyChargeUser} },
			nil, nil, first, nil, slog.New(slog.NewTextHandler(io.Discard, nil))).AlsoSpools(nil, second)
		follower.SetPause(func(context.Context) {})
		follower.Run(runCtx)

		job, err := store.Job(ctx, "j1")
		if err != nil || len(job.Lines) != 3 {
			t.Fatalf("the print reads %+v, %v", job.Lines, err)
		}

		// What the first said of tool 0 stands.
		if l := job.Lines[0]; l.Tool != "0" || l.Brand != "Polymaker" || l.SpoolSource != spools.Source || l.Grams != 10 {
			t.Errorf("the counted line reads %+v", l)
		}

		// Tool 1 keeps this module's weight and type, and takes the name.
		named := job.Lines[1]
		if named.Tool != "1" || named.Source != usage.SourceOdometer || named.MM != 500 || named.Grams != usage.Grams(500, "PLA") ||
			named.Material != "PLA" || named.Brand != "Prusament" || named.Name != "Galaxy Black" || named.Color != "#101010" ||
			named.SpoolID != "7" || named.SpoolSource != "other" || named.MaterialUUID != "m-7" {
			t.Errorf("the named line reads %+v", named)
		}

		// Tool 2 was spoken for by nobody.
		if l := job.Lines[2]; l.Tool != "2" || l.Brand != "" || l.SpoolSource != "" || l.Source != usage.SourceOdometer {
			t.Errorf("the plain line reads %+v", l)
		}

		// It counts nothing, so its answer is not asked for twice.
		if second.asked != 1 {
			t.Errorf("the naming extension was asked %d times, want once", second.asked)
		}
	})
}

func TestWorkForLaterIsDoneAfterItsWaitAndNeverPilesUp(t *testing.T) {
	t.Parallel()

	follower := follow.New(&fleet{}, nil, nil, nil, nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	var held []func(context.Context)

	waits := []time.Duration{}
	follower.SetLater(func(_ context.Context, wait time.Duration, work func(context.Context)) {
		waits = append(waits, wait)
		held = append(held, work)
	})

	done := 0
	for range 300 {
		follower.After(context.Background(), time.Minute, func(context.Context) { done++ })
	}

	if len(held) != 256 {
		t.Fatalf("%d pieces of work wait, want 256 and the rest dropped", len(held))
	}

	for _, work := range held {
		work(context.Background())
	}

	if done != 256 || waits[0] != time.Minute {
		t.Errorf("%d pieces were done after %v", done, waits[0])
	}

	// What was done no longer counts as waiting.
	held = nil
	follower.After(context.Background(), time.Second, func(context.Context) { done++ })

	if len(held) != 1 {
		t.Error("nothing more is taken after the waiting work was done")
	}
}

// plugs is the power extension: what it measured for each print, and how
// many times it was asked.
type plugs struct {
	readings map[string]energy.Reading
	gone     bool
	asked    []string
}

func (p *plugs) Of(_ context.Context, deviceID, jobID string, _ time.Time) (energy.Reading, bool, bool) {
	p.asked = append(p.asked, deviceID+"/"+jobID)

	if p.gone {
		return energy.Reading{}, false, false
	}

	reading, found := p.readings[jobID]

	return reading, found, true
}

func TestAPrintsElectricityComesFromThePowerExtension(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		store := ledger.New(db, func() time.Time { return begun.Add(24 * time.Hour) })

		// j0 ended before this run, with no electricity kept.
		if _, err := store.SettleJob(ctx, ledger.Settlement{
			Start: ledger.Start{JobID: "j0", DeviceID: "p1", Started: begun.Add(-3 * time.Hour)},
			Ended: begun.Add(-2 * time.Hour), Outcome: event.JobFinished,
			Attribution: charge.SourceNone, ChargeTo: charge.TargetUser, Review: charge.ReviewNone,
		}); err != nil {
			t.Fatal(err)
		}

		devices := &fleet{devices: map[string]deviceapi.Device{"p1": printer("p1", func(map[string]json.RawMessage) {})}}
		price := 0.05
		power := &plugs{readings: map[string]energy.Reading{
			"j0": {JobID: "j0", Wh: 30, MeteredS: 100},
			"j2": {JobID: "j2", Wh: 75, MeteredS: 200, Cost: &price, Currency: "USD"},
			// j3 is on a printer whose plug has no meter.
			"j3": {JobID: "j3", Wh: 0, MeteredS: 0},
		}}

		settled := func(id string, offset time.Duration) []json.RawMessage {
			return []json.RawMessage{
				envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: id, Started: begun.Add(offset)}),
				envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
					JobID: id, Started: begun.Add(offset), Ended: begun.Add(offset + time.Hour), Outcome: event.JobFinished, Progress: 100,
				}),
			}
		}

		runCtx, cancel := context.WithCancel(ctx)
		windows := []busapi.Window{
			{Events: settled("j1", 0)},
			// The extension announces j1 by itself, a print the ledger does
			// not hold, and one it did not measure.
			{Events: []json.RawMessage{
				envelope(energy.EventType, "p1", map[string]any{"job_id": "j1", "energy_wh": 120.5, "metered_sec": 3590, "cost": 0.0181, "currency": "USD"}),
				envelope(energy.EventType, "p1", map[string]any{"job_id": "elsewhere", "energy_wh": 9, "metered_sec": 10}),
				envelope(energy.EventType, "p1", map[string]any{"job_id": "j1x", "energy_wh": 0, "metered_sec": 0}),
			}},
			{Events: settled("j2", 2*time.Hour)},
			{Events: settled("j3", 4*time.Hour)},
			{Events: settled("j4", 6*time.Hour)},
		}

		follower := follow.New(devices,
			func(_ context.Context, _ busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
				defer cancel()

				for _, w := range windows {
					if windowErr := onWindow(w); windowErr != nil {
						t.Errorf("a window was refused: %v", windowErr)
					}
				}

				return nil
			},
			store, func() follow.Settings { return follow.Settings{Currency: "USD", Policy: charge.PolicyChargeUser} },
			nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil))).WithPower(power)

		follower.SetClock(func() time.Time { return begun.Add(24 * time.Hour) })

		// What is left for later is held, and done here once the stream has
		// been read, as far as it goes.
		var held []func(context.Context)

		follower.SetLater(func(_ context.Context, _ time.Duration, work func(context.Context)) { held = append(held, work) })
		follower.Run(runCtx)

		for len(held) > 0 {
			work := held[0]
			held = held[1:]
			work(ctx)
		}

		wh := func(id string) (float64, bool) {
			t.Helper()

			job, err := store.Job(ctx, id)
			if err != nil {
				t.Fatal(err)
			}

			if job.Energy == nil {
				return 0, false
			}

			return job.Energy.Wh, true
		}

		// From the event, and so never asked for.
		if got, ok := wh("j1"); !ok || got != 120.5 {
			t.Errorf("j1 reads %v, %v", got, ok)
		}

		// Asked for after its print ended, and found.
		if got, ok := wh("j2"); !ok || got != 75 {
			t.Errorf("j2 reads %v, %v", got, ok)
		}

		// Looked back for at the start.
		if got, ok := wh("j0"); !ok || got != 30 {
			t.Errorf("j0 reads %v, %v", got, ok)
		}

		// Not measured, and not known to the extension: no electricity.
		for _, id := range []string{"j3", "j4"} {
			if got, ok := wh(id); ok {
				t.Errorf("%s reads %v, and it has no electricity", id, got)
			}
		}

		count := func(what string) int {
			n := 0

			for _, a := range power.asked {
				if a == what {
					n++
				}
			}

			return n
		}

		// The look back is done here after the stream was read, so it asks
		// once for every print that had no electricity by then. After it: j1
		// never, j0 and j2 no more, j3 once more, which is told it was not
		// measured, and j4, which the extension does not know, twice more.
		if count("p1/j1") != 0 || count("p1/j0") != 1 || count("p1/j2") != 1 || count("p1/j3") != 2 || count("p1/j4") != 3 {
			t.Errorf("the extension was asked for %v", power.asked)
		}
	})
}

func TestAServerWithoutThePowerExtensionIsAskedOnce(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		store := ledger.New(db, func() time.Time { return begun.Add(24 * time.Hour) })
		devices := &fleet{devices: map[string]deviceapi.Device{"p1": printer("p1", func(map[string]json.RawMessage) {})}}
		power := &plugs{gone: true}

		runCtx, cancel := context.WithCancel(ctx)
		follower := follow.New(devices,
			func(_ context.Context, _ busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
				defer cancel()

				return onWindow(busapi.Window{Events: []json.RawMessage{
					envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: "j1", Started: begun}),
					envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
						JobID: "j1", Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
					}),
				}})
			},
			store, func() follow.Settings { return follow.Settings{Currency: "USD", Policy: charge.PolicyChargeUser} },
			nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil))).WithPower(power)

		var held []func(context.Context)

		follower.SetLater(func(_ context.Context, _ time.Duration, work func(context.Context)) { held = append(held, work) })
		follower.Run(runCtx)

		for len(held) > 0 {
			work := held[0]
			held = held[1:]
			work(ctx)
		}

		if job, err := store.Job(ctx, "j1"); err != nil || job.Energy != nil || job.Ended == nil {
			t.Fatalf("the print reads %+v, %v", job, err)
		}

		if len(power.asked) != 1 {
			t.Errorf("an extension that is not there was asked %d times, want once and not again", len(power.asked))
		}
	})
}

// lined is the queue extension: who queued each print it holds, by the
// print's id or its command, and what it was asked.
type lined struct {
	byJob     map[string]string
	byCommand map[string]string
	asked     []string
}

func (l *lined) QueuedBy(_ context.Context, deviceID, jobID, commandID string) (string, bool, bool) {
	l.asked = append(l.asked, deviceID+"/"+jobID+"/"+commandID)

	if who, ok := l.byJob[jobID]; ok {
		return who, who != "", true
	}

	who, ok := l.byCommand[commandID]

	return who, ok && who != "", true
}

func TestAPrintTheQueueStartedBelongsToWhoeverQueuedIt(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		store := ledger.New(db, func() time.Time { return begun.Add(24 * time.Hour) })

		devices := &fleet{devices: map[string]deviceapi.Device{}}
		for _, id := range []string{"p1", "p2", "p3", "p4", "p5"} {
			devices.devices[id] = printer(id, func(map[string]json.RawMessage) {})
		}

		// p4 has a default owner, who a queued print is not given to.
		if err := store.SetPrinterDefault(ctx, "p4", "user:lab", "user:admin"); err != nil {
			t.Fatal(err)
		}

		// The queue claimed print j3 for cy, as a queue that calls this
		// module would.
		if err := store.PutClaim(ctx, ledger.ClaimJob, "j3", "user:cy", "sink:simple-queue"); err != nil {
			t.Fatal(err)
		}

		queued := &lined{
			// The queue knows a print by its command when it starts, and by
			// its id by the time it ends.
			byCommand: map[string]string{"c1": "user:ana", "c3": "user:zed", "c4": "user:dee"},
			byJob:     map[string]string{"j1": "user:ana", "j3": "user:zed", "j4": "user:dee", "j2": "user:eve"},
		}

		by := func(kind, id, command string) json.RawMessage {
			return envelope(event.TypeDeviceCommandAuthorized, "x", event.CommandAuthorized{CommandID: command, AuthType: kind, AuthID: id})
		}
		started := func(device, job, command string) json.RawMessage {
			return envelope(event.TypeDeviceJobStarted, device, event.JobStarted{JobID: job, CommandID: command, Started: begun})
		}
		settled := func(device, job string) json.RawMessage {
			return envelope(event.TypeDeviceJobSettled, device, event.JobSettled{
				JobID: job, Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
			})
		}

		// What the ledger says of each print while it is on the bed.
		open := map[string]ledger.Job{}

		runCtx, cancel := context.WithCancel(ctx)
		windows := []busapi.Window{
			{Events: []json.RawMessage{
				// j1: the queue started it for ana.
				by("sink", "simple-queue", "c1"), started("p1", "j1", "c1"),
				// j2: bo started it by hand, and the queue is not asked.
				by("user", "bo", "c2"), started("p2", "j2", "c2"),
				// j3: the queue started it, and claimed it for cy too.
				by("sink", "simple-queue", "c3"), started("p3", "j3", "c3"),
				// j4: the queue started it, on a printer with a default owner.
				by("sink", "simple-queue", "c4"), started("p4", "j4", "c4"),
				// j5: started at the printer's screen. The queue holds nothing for it.
				started("p5", "j5", ""),
			}},
			{Events: []json.RawMessage{settled("p1", "j1"), settled("p2", "j2"), settled("p3", "j3"), settled("p4", "j4"), settled("p5", "j5")}},
		}

		follower := follow.New(devices,
			func(_ context.Context, _ busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
				defer cancel()

				for i, w := range windows {
					if windowErr := onWindow(w); windowErr != nil {
						t.Errorf("a window was refused: %v", windowErr)
					}

					if i == 0 {
						for _, id := range []string{"j1", "j2", "j3", "j4", "j5"} {
							open[id], _ = store.Job(ctx, id)
						}
					}
				}

				return nil
			},
			store, func() follow.Settings { return follow.Settings{Currency: "USD", Policy: charge.PolicyChargeUser} },
			nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil))).WithQueue(queued)

		var again []func(context.Context)

		follower.SetLater(func(_ context.Context, _ time.Duration, work func(context.Context)) { again = append(again, work) })
		follower.Run(runCtx)

		// A print the queue could not name at once is asked for once more.
		// By then it has ended here, and its end stands.
		for _, work := range again {
			work(ctx)
		}

		// On the bed already, the card says whose it is.
		if j := open["j1"]; j.Subject != "user:ana" || j.Attribution != charge.SourceExtension || j.NamedBy != "print-queue" {
			t.Errorf("on the bed, j1 reads %q, %s, %q", j.Subject, j.Attribution, j.NamedBy)
		}

		for id, want := range map[string]struct {
			subject string
			source  charge.Source
			namedBy string
		}{
			"j1": {"user:ana", charge.SourceExtension, "print-queue"},
			"j2": {"user:bo", charge.SourceAudit, ""},
			// The claim was made for this print on purpose, and wins.
			"j3": {"user:cy", charge.SourceExtension, "sink:simple-queue"},
			// Who queued it comes before the printer's default owner.
			"j4": {"user:dee", charge.SourceExtension, "print-queue"},
			"j5": {"", charge.SourceNone, ""},
		} {
			job, err := store.Job(ctx, id)
			if err != nil {
				t.Fatal(err)
			}

			if job.Subject != want.subject || job.Attribution != want.source || job.NamedBy != want.namedBy {
				t.Errorf("%s reads %q, %s, named by %q, want %q, %s, %q",
					id, job.Subject, job.Attribution, job.NamedBy, want.subject, want.source, want.namedBy)
			}
		}

		// Only j5, which the queue does not hold, was left to be asked again.
		if len(again) != 1 {
			t.Errorf("%d prints were left to be asked for again, want one", len(again))
		}

		// A print a person started is never asked of the queue.
		for _, asked := range queued.asked {
			if strings.HasPrefix(asked, "p2/") {
				t.Errorf("the queue was asked for a print a person started: %v", queued.asked)
			}
		}

		// Whoever the queue named is listed among the people from then on.
		people, err := store.People(ctx)
		if err != nil {
			t.Fatal(err)
		}

		seen := map[string]bool{}
		for _, p := range people {
			seen[p.Subject] = true
		}

		if !seen["user:ana"] || !seen["user:dee"] || seen["user:zed"] {
			t.Errorf("the people read %v", seen)
		}
	})
}

// slow is an extension that learns which spool a print used a while after
// it ended: what it answers each time it is asked.
type slow struct {
	turns []turn
	asked int
}

type turn struct {
	uses  []spools.Use
	final bool
	gone  bool
}

func (s *slow) Named(context.Context, spools.Print) ([]spools.Use, bool, bool) {
	at := min(s.asked, len(s.turns)-1)
	s.asked++

	return s.turns[at].uses, s.turns[at].final, !s.turns[at].gone
}

func TestTheSpoolOfAPrintIsNamedOnceTheExtensionKnowsIt(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		store := ledger.New(db, func() time.Time { return begun.Add(24 * time.Hour) })

		byType, err := store.AddRule(ctx, pricing.Rule{Type: "PLA", MicrosPerGram: 20_000}, "")
		if err != nil {
			t.Fatal(err)
		}

		byBrand, err := store.AddRule(ctx, pricing.Rule{Brand: "Prusament", Type: "PLA", MicrosPerGram: 30_000}, "")
		if err != nil {
			t.Fatal(err)
		}

		devices := &fleet{devices: map[string]deviceapi.Device{
			"p1": printer("p1", func(s map[string]json.RawMessage) {
				for _, id := range []string{"0", "1"} {
					tool(s, id, connectorapi.MaterialAbbreviation, "PLA")
					tool(s, id, connectorapi.OdometerE, 0.0)
					tool(s, id, connectorapi.OdometerID, 1)
				}
			}),
		}}

		// Nothing the first time, one spool the second, and the other the
		// third, which is the last there is to say.
		hub := &slow{turns: []turn{
			{},
			{uses: []spools.Use{{SpoolID: "7", Brand: "Prusament", Name: "Galaxy Black", ColorRGBA: "#101014", Material: "PLA", LengthMM: 2990, Source: "filament-hub"}}},
			{final: true, uses: []spools.Use{
				{SpoolID: "7", Brand: "Prusament", Name: "Galaxy Black", ColorRGBA: "#101014", Material: "PLA", LengthMM: 2990, Source: "filament-hub"},
				{SpoolID: "9", Brand: "Polymaker", Name: "PolyLite", Material: "PLA", LengthMM: 505, Source: "filament-hub"},
			}},
		}}

		runCtx, cancel := context.WithCancel(ctx)
		follower := follow.New(devices,
			func(_ context.Context, _ busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
				defer cancel()

				for _, w := range []busapi.Window{
					{Events: []json.RawMessage{envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: "j1", Started: begun})}},
					{Telemetry: []json.RawMessage{
						sample("p1", "0", connectorapi.OdometerE, 3000.0), sample("p1", "1", connectorapi.OdometerE, 500.0),
					}},
					{Events: []json.RawMessage{envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
						JobID: "j1", Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
					})}},
				} {
					if windowErr := onWindow(w); windowErr != nil {
						t.Errorf("a window was refused: %v", windowErr)
					}
				}

				return nil
			},
			store, func() follow.Settings { return follow.Settings{Currency: "USD", Policy: charge.PolicyChargeUser} },
			nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil))).AlsoLate(nil, hub)

		var (
			held  []func(context.Context)
			waits []time.Duration
		)

		follower.SetLater(func(_ context.Context, wait time.Duration, work func(context.Context)) {
			waits, held = append(waits, wait), append(held, work)
		})
		follower.Run(runCtx)

		lines := func() []ledger.PricedLine {
			t.Helper()

			job, jobErr := store.Job(ctx, "j1")
			if jobErr != nil || len(job.Lines) != 2 {
				t.Fatalf("the print reads %+v, %v", job.Lines, jobErr)
			}

			return job.Lines
		}

		// Entered at once from what this module measured, priced by type.
		if l := lines(); l[0].SpoolID != "" || l[0].RuleID != byType.ID || l[1].RuleID != byType.ID || len(held) != 1 {
			t.Fatalf("at its end the print reads %+v, with %d pieces of work waiting", l, len(held))
		}

		step := func() {
			t.Helper()

			work := held[0]
			held = held[1:]
			work(ctx)
		}

		// Asked, and it knows nothing yet: asked again later.
		step()

		if l := lines(); l[0].SpoolID != "" || len(held) != 1 {
			t.Fatalf("after the first answer the print reads %+v, %d waiting", l, len(held))
		}

		// One spool is known: the line of its length takes its name, and
		// the price for that maker's filament.
		step()

		l := lines()
		if l[0].SpoolID != "7" || l[0].Brand != "Prusament" || l[0].Name != "Galaxy Black" || l[0].Color != "#101014" ||
			l[0].SpoolSource != "filament-hub" || l[0].Source != usage.SourceOdometer || l[0].Grams != usage.Grams(3000, "PLA") ||
			l[0].RuleID != byBrand.ID || l[0].CostMicros != pricing.Cost(usage.Grams(3000, "PLA"), 30_000) {
			t.Errorf("the named line reads %+v", l[0])
		}

		if l[1].SpoolID != "" || len(held) != 1 {
			t.Fatalf("the other line reads %+v, %d waiting", l[1], len(held))
		}

		// The rest is known, and there is no more to wait for.
		step()

		if l = lines(); l[1].SpoolID != "9" || l[1].Brand != "Polymaker" || l[1].RuleID != byType.ID || l[0].SpoolID != "7" || len(held) != 0 {
			t.Errorf("at the last the print reads %+v, %d waiting", l, len(held))
		}

		if hub.asked != 3 || len(waits) != 3 || waits[0] >= waits[2] {
			t.Errorf("the extension was asked %d times, after %v", hub.asked, waits)
		}

		// Who named the filament, and what it did to the cost, is on record.
		changes, err := store.Adjustments(ctx, "j1")
		if err != nil || len(changes) != 3 {
			t.Fatalf("the changes read %+v, %v", changes, err)
		}
	})
}

func TestAPrintIsNotAskedForAgainOnceEveryLineIsNamedOrTheExtensionIsGone(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		store := ledger.New(db, func() time.Time { return begun.Add(24 * time.Hour) })
		devices := &fleet{devices: map[string]deviceapi.Device{"p1": printer("p1", func(map[string]json.RawMessage) {})}}
		hub := &slow{turns: []turn{{gone: true}}}

		runCtx, cancel := context.WithCancel(ctx)
		follower := follow.New(devices,
			func(_ context.Context, _ busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
				defer cancel()

				return onWindow(busapi.Window{Events: []json.RawMessage{
					envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: "j1", Started: begun}),
					envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
						JobID: "j1", Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
						FilamentUsedMM: 1200, FilamentUsedKnown: true,
					}),
				}})
			},
			store, func() follow.Settings { return follow.Settings{Currency: "USD", Policy: charge.PolicyChargeUser} },
			nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil))).AlsoLate(hub)

		var held []func(context.Context)

		follower.SetLater(func(_ context.Context, _ time.Duration, work func(context.Context)) { held = append(held, work) })
		follower.Run(runCtx)

		for len(held) > 0 {
			work := held[0]
			held = held[1:]
			work(ctx)
		}

		if hub.asked > 1 {
			t.Errorf("an extension that is not there was asked %d times", hub.asked)
		}
	})
}

// flaky is a device door whose every second listing fails. The follower
// lists once before it subscribes and once more for the first window, so
// the stream opens each time and its first window then fails.
type flaky struct {
	fleet

	listed int
	// spared is how many listings are answered whatever their turn.
	spared int
}

func (f *flaky) List(ctx context.Context, p deviceapi.ListParams) (deviceapi.Page, error) {
	if f.spared > 0 {
		f.spared--

		return f.fleet.List(ctx, p)
	}

	f.listed++
	if f.listed%2 == 0 {
		return deviceapi.Page{}, errors.New("the host is busy")
	}

	return f.fleet.List(ctx, p)
}

// TestTheWaitGrowsWhileEveryWindowFails: a stream that opens and whose
// windows cannot be applied used to be subscribed to again every second for
// as long as it failed, with the printers listed twice each time.
func TestTheWaitGrowsWhileEveryWindowFails(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		store := ledger.New(db, func() time.Time { return begun })
		ctx, cancel := context.WithCancel(context.Background())

		defer cancel()

		var asked []busapi.SubscribeParams

		// The first seven subscriptions fail on their window. The eighth
		// applies one, and the ninth fails again.
		subscribe := func(_ context.Context, p busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
			asked = append(asked, p)

			return onWindow(busapi.Window{})
		}

		devices := &flaky{fleet: fleet{devices: map[string]deviceapi.Device{}}}

		f := follow.New(devices, subscribe, store,
			func() follow.Settings { return follow.Settings{Currency: "USD"} },
			nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

		var waits []time.Duration

		f.SetWait(func(_ context.Context, d time.Duration) {
			waits = append(waits, d)

			switch len(waits) {
			case 7:
				// The host recovers for one subscription: both its listings
				// are answered.
				devices.spared = 2
			case 9:
				cancel()
			}
		})

		f.Run(ctx)

		want := []time.Duration{
			time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
			30 * time.Second, 30 * time.Second,
			// A window was applied, so the wait starts over.
			time.Second, 2 * time.Second,
		}

		if !slices.Equal(waits, want) {
			t.Errorf("the waits were %v, want %v", waits, want)
		}

		// The host is asked for a window of two seconds, not its own fifth
		// of one.
		if len(asked) == 0 || asked[0].IntervalMS != 2000 {
			t.Errorf("the stream was asked for with %+v", asked)
		}
	})
}

// TestAnUnchangedCursorIsNotWrittenAgain: a window that holds only telemetry
// carries the cursor of the one before it, five times a second on the host's
// own window.
func TestAnUnchangedCursorIsNotWrittenAgain(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		store := ledger.New(db, func() time.Time { return begun })
		ctx, cancel := context.WithCancel(context.Background())

		const cursorKey = "stream.cursor"

		kept := func() string {
			value, err := store.Value(context.Background(), cursorKey)
			if err != nil {
				t.Fatal(err)
			}

			return value
		}

		subscribe := func(_ context.Context, _ busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
			defer cancel()

			if err := onWindow(busapi.Window{Cursor: "c1"}); err != nil || kept() != "c1" {
				t.Errorf("the first cursor is kept as %q, %v", kept(), err)
			}

			// Whatever is in the store now shows whether it is written again.
			if err := store.SetValue(context.Background(), cursorKey, "untouched"); err != nil {
				t.Fatal(err)
			}

			if err := onWindow(busapi.Window{Cursor: "c1"}); err != nil || kept() != "untouched" {
				t.Errorf("the same cursor was written again: the store holds %q, %v", kept(), err)
			}

			if err := onWindow(busapi.Window{Cursor: "c2"}); err != nil || kept() != "c2" {
				t.Errorf("a new cursor is kept as %q, %v", kept(), err)
			}

			return nil
		}

		follow.New(&fleet{devices: map[string]deviceapi.Device{}}, subscribe, store,
			func() follow.Settings { return follow.Settings{Currency: "USD"} },
			nil, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil))).Run(ctx)
	})
}

// TestAFilamentKeptInSeveralExtensionsIsPricedByTheOneThatNamedIt: a farm
// trying three extensions that keep spools has the same filament in each,
// under the same id and with a price of its own in each. A print's line is
// named by the first that answers and priced by that one's price, and what
// a later one says changes nothing.
func TestAFilamentKeptInSeveralExtensionsIsPricedByTheOneThatNamedIt(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		store := ledger.New(db, func() time.Time { return begun.Add(24 * time.Hour) })

		price := map[string]ledger.Rule{}

		for source, micros := range map[string]int64{"": 20_000, spools.Source: 31_000, "materials": 32_000, "filament-hub": 33_000} {
			rule := pricing.Rule{MaterialUUID: "same", MicrosPerGram: micros}
			if source == "" {
				rule = pricing.Rule{Type: "PLA", MicrosPerGram: micros}
			}

			kept, err := store.AddRule(ctx, rule, "", source)
			if err != nil {
				t.Fatal(err)
			}

			price[source] = kept
		}

		// A price for the same id in another extension sits beside the
		// others and replaces none of them.
		if book, err := store.Book(ctx); err != nil || len(book) != 4 {
			t.Fatalf("the book holds %d rules, %v", len(book), err)
		}

		devices := &fleet{devices: map[string]deviceapi.Device{
			"p1": printer("p1", func(s map[string]json.RawMessage) {
				tool(s, "0", connectorapi.MaterialAbbreviation, "PLA")
				tool(s, "0", connectorapi.OdometerE, 0.0)
				tool(s, "0", connectorapi.OdometerID, 1)
			}),
		}}

		use := func(source string, grams float64) spools.Use {
			return spools.Use{
				Tool: "0", SpoolID: "s-" + source, Brand: "Prusament", Name: "Galaxy Black", Material: "PLA",
				MaterialUUID: "same", Grams: grams, LengthMM: 3000, Source: source, Measure: usage.SourceSpoolSync,
			}
		}

		// printed runs one print of 3000 mm past a follower built by with,
		// does the work it left for later, and answers its one line.
		printed := func(jobID string, first follow.Spools, with func(*follow.Follower) *follow.Follower) ledger.PricedLine {
			t.Helper()

			runCtx, cancel := context.WithCancel(ctx)
			subscribe := func(_ context.Context, _ busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
				defer cancel()

				for _, w := range []busapi.Window{
					{Events: []json.RawMessage{envelope(event.TypeDeviceJobStarted, "p1", event.JobStarted{JobID: jobID, Started: begun})}},
					{Telemetry: []json.RawMessage{sample("p1", "0", connectorapi.OdometerE, 3000.0)}},
					{Events: []json.RawMessage{envelope(event.TypeDeviceJobSettled, "p1", event.JobSettled{
						JobID: jobID, Started: begun, Ended: begun.Add(time.Hour), Outcome: event.JobFinished, Progress: 100,
					})}},
				} {
					if windowErr := onWindow(w); windowErr != nil {
						t.Errorf("a window was refused: %v", windowErr)
					}
				}

				return nil
			}

			follower := with(follow.NewWithSpools(devices, subscribe, store,
				func() follow.Settings { return follow.Settings{Currency: "USD", Policy: charge.PolicyChargeUser} },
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

			job, err := store.Job(ctx, jobID)
			if err != nil || len(job.Lines) != 1 {
				t.Fatalf("print %s reads %+v, %v", jobID, job.Lines, err)
			}

			return job.Lines[0]
		}

		sync := func() *counted {
			return &counted{uses: map[string][]spools.Use{
				"all": {use(spools.Source, 10)}, "two": {}, "one": {},
			}, asked: map[string]int{}}
		}
		materials := &naming{uses: []spools.Use{use("materials", 0)}}
		hub := func() *slow { return &slow{turns: []turn{{final: true, uses: []spools.Use{use("filament-hub", 0)}}}} }
		own := usage.Grams(3000, "PLA")

		// All three know the filament: the first to be asked names it.
		all := printed("all", sync(), func(f *follow.Follower) *follow.Follower { return f.AlsoSpools(materials).AlsoLate(hub()) })
		if all.SpoolSource != spools.Source || all.FilamentSource != spools.Source || all.Grams != 10 ||
			all.RuleID != price[spools.Source].ID || all.CostMicros != pricing.Cost(10, 31_000) {
			t.Errorf("with all three the line reads %+v", all)
		}

		// The first has nothing to say of this print: the second names it,
		// at this module's own weight and the second's price.
		two := printed("two", sync(), func(f *follow.Follower) *follow.Follower { return f.AlsoSpools(materials).AlsoLate(hub()) })
		if two.SpoolSource != "materials" || two.FilamentSource != "materials" || two.Grams != own ||
			two.RuleID != price["materials"].ID || two.CostMicros != pricing.Cost(own, 32_000) {
			t.Errorf("with the first silent the line reads %+v", two)
		}

		// Only the one that answers later knows it: the line is entered at
		// the price of its type, and takes that extension's price once named.
		one := printed("one", sync(), func(f *follow.Follower) *follow.Follower { return f.AlsoLate(hub()) })
		if one.SpoolSource != "filament-hub" || one.FilamentSource != "filament-hub" || one.MaterialUUID != "same" ||
			one.Grams != own || one.RuleID != price["filament-hub"].ID || one.CostMicros != pricing.Cost(own, 33_000) {
			t.Errorf("with only the last the line reads %+v", one)
		}

		// A new price for the filament in one extension replaces that
		// extension's and leaves the other two in force.
		if _, err := store.AddRule(ctx, pricing.Rule{MaterialUUID: "same", MicrosPerGram: 35_000}, "", "materials"); err != nil {
			t.Fatal(err)
		}

		book, err := store.Book(ctx)
		if err != nil || len(book) != 4 {
			t.Fatalf("after a new price the book holds %d rules, %v", len(book), err)
		}

		for _, r := range book {
			if r.Source == "materials" && r.MicrosPerGram != 35_000 {
				t.Errorf("the replaced price reads %+v", r)
			}
		}
	})
}
