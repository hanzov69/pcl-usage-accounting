// Package follow reads the host's event stream and writes the ledger from it:
// a print that began, the filament each tool fed while it ran, who authorized
// it, and how it ended.
package follow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/connectorapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/event"
	"github.com/prusa3d/prusa-connect/sdk/storageapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/energy"
	"github.com/hanzov69/pcl-usage-accounting/internal/groups"
	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
	"github.com/hanzov69/pcl-usage-accounting/internal/queue"
	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

// cursorKey is where the store keeps the place the stream resumes from.
const cursorKey = "stream.cursor"

// userKind is the principal type of a person, as in user:<id>.
const userKind = "user"

// The wait before the follower subscribes again after the stream failed. It
// doubles after each failure up to the ceiling, and starts over once a window
// of the stream has been applied.
const (
	firstRetry = time.Second
	lastRetry  = 30 * time.Second
)

// windowMS is the window the host is asked to gather the stream into. The
// host's own default is a fifth of a second, which is five windows to apply
// every second for as long as any printer reports. Nothing here is drawn
// live, and a print is entered two seconds later at most.
const windowMS = 2000

// Devices is the part of the host's device door the follower reads.
type Devices interface {
	List(ctx context.Context, params deviceapi.ListParams) (deviceapi.Page, error)
	Get(ctx context.Context, params deviceapi.GetParams) (deviceapi.Device, error)
}

// Files describes a file one of the host's storages holds, as
// storageapi.Client does. A file a slicer wrote comes with its figures.
type Files interface {
	Stat(ctx context.Context, params storageapi.StatParams) (storageapi.FileInfo, error)
}

// Spools asks an extension that keeps spools what a print took off each
// spool, or which spool was on each tool, as spools.Client does. It answers
// false when the extension could not be asked.
type Spools interface {
	Usage(ctx context.Context, print spools.Print) ([]spools.Use, bool)
}

// Power asks the extension that meters the printers' plugs what a print
// used, as energy.Client does.
type Power interface {
	Of(ctx context.Context, deviceID, jobID string, ended time.Time) (reading energy.Reading, found, asked bool)
}

// How the electricity of a print is asked for. The power extension enters a
// print a few seconds after it ends and says so in an event, which is the
// usual way its figures arrive. It is asked only for a print whose event did
// not come: a first time after powerWait, and once more after powerAgain for
// a printer whose head was still moving. A start looks back powerSince for
// prints that ended while this module was not running, at most powerLookBack
// of them.
const (
	powerWait     = 20 * time.Second
	powerAgain    = 3 * time.Minute
	powerSince    = 48 * time.Hour
	powerLookBack = 20
)

// Queue asks the extension that queues prints who a print it started was
// queued by, as queue.Client does.
type Queue interface {
	QueuedBy(ctx context.Context, deviceID, jobID, commandID string) (subject string, found, asked bool)
}

// queueAgain is how long after a print starts the queue is asked a second
// time who queued it, where it could not say at once.
const queueAgain = 5 * time.Second

// counting is a spool extension that counts a print by itself a moment after
// the print ends. An empty answer of such a one is asked for once more.
type counting interface {
	Counts() bool
}

// maxLater is how many pieces of work may wait to be done later at once. A
// farm ends far fewer prints than this within the longest wait, and what does
// not fit is dropped: every such piece only adds to a print already entered.
const maxLater = 256

// spoolWait is how long the spool extension is given to finish counting a
// print it has answered nothing for yet, before it is asked once more.
const spoolWait = 2 * time.Second

// meterSaveEvery is how often a printing machine's meters are written to the
// store. A printer reports its odometers about once a second, and a write for
// each is steady load on the database for nothing: the meters are held in
// memory, and a process that restarts reads the last ones written and counts
// on from their readings, so what was fed in between is not lost.
const meterSaveEvery = 30 * time.Second

// Subscribe opens the host's event stream, as busapi.Subscribe does on the
// session.
type Subscribe func(ctx context.Context, params busapi.SubscribeParams, onWindow func(busapi.Window) error) error

// Settings is what the operator configured that a settlement reads.
type Settings struct {
	// Currency is the code every price of the book is in.
	Currency string
	// Policy is what happens to a print that did not finish.
	Policy charge.Policy
	// Electricity is when the cost of a print's electricity counts towards
	// what the print cost. Empty counts it.
	Electricity ledger.EnergyMode
}

// EnergyRule is when the cost of electricity counts, as a report takes it.
func (s Settings) EnergyRule() ledger.EnergyRule {
	mode := s.Electricity
	if mode == "" {
		mode = ledger.EnergyAlways
	}

	return ledger.EnergyRule{Mode: mode, Currency: s.Currency}
}

// Recorded is what the follower tells other modules when a print is entered
// in the ledger: that the print is there, and nothing of it. The host
// delivers an event to everybody who may view the module, whichever printers
// they may see, so the person, the printer and the cost are not in it. A
// listener reads them from GET /jobs/{id}, which answers each caller only
// what that caller may see.
type Recorded struct {
	JobID string `json:"job_id"`
}

// Follower keeps every printer's state tree current from the event stream
// and writes the ledger from what it reads.
type Follower struct {
	devices   Devices
	subscribe Subscribe
	store     *ledger.Store
	settings  func() Settings
	groups    groups.Lookup
	files     Files
	// spools are the extensions that keep spools, the most trusted first.
	// What one says of a tool is not asked of the next.
	spools []Spools
	// power is the extension that meters the printers' plugs, nil for none.
	power Power
	// queue is the extension that queues prints, nil for none.
	queue Queue
	// late are the extensions that say which spool a print used only a
	// while after it ended.
	late []Late
	// pause waits between the two questions put to the spool extension.
	pause func(context.Context)
	// later does work after a wait, off the event stream: what another
	// extension only knows a while after a print ends. waiting counts what
	// has not been done yet.
	later   func(ctx context.Context, wait time.Duration, work func(context.Context))
	waiting atomic.Int64
	// running is the context Run was given, which ends when the follower
	// is stopped. Nil before Run.
	running atomic.Pointer[context.Context]
	// wait waits before the stream is subscribed to again.
	wait   func(context.Context, time.Duration)
	notify func(context.Context, Recorded)
	log    *slog.Logger

	mu       sync.Mutex
	printers map[string]deviceapi.Device
	// meters is each printing machine's meters by tool, read from the store
	// the first time the machine is touched.
	meters map[string]map[string]*ledger.Meter
	// saved is when each machine's meters were last written to the store.
	saved map[string]time.Time
	now   func() time.Time
	// cursor is the place in the stream last written to the store. Only the
	// follower's own goroutine reads and writes it.
	cursor string
}

// New returns a follower that has read nothing yet. groupOf answers the
// group of the person a print is entered for, files reads the slicer's
// figures of a file the host sends to a printer, and notify is called after
// a print is entered in the ledger. Each of the three may be nil.
func New(devices Devices, subscribe Subscribe, store *ledger.Store, settings func() Settings,
	groupOf groups.Lookup, files Files, notify func(context.Context, Recorded), log *slog.Logger,
) *Follower {
	return NewWithSpools(devices, subscribe, store, settings, groupOf, files, nil, notify, log)
}

// NewWithSpools is New with the spool extension, which says what a print
// took off each spool. A print it counted is entered from its figures, and
// any other from what this module measured. spoolsOf may be nil.
func NewWithSpools(devices Devices, subscribe Subscribe, store *ledger.Store, settings func() Settings,
	groupOf groups.Lookup, files Files, spoolsOf Spools, notify func(context.Context, Recorded), log *slog.Logger,
) *Follower {
	if notify == nil {
		notify = func(context.Context, Recorded) {}
	}

	if groupOf == nil {
		groupOf = groups.None
	}

	var asked []Spools
	if spoolsOf != nil {
		asked = append(asked, spoolsOf)
	}

	return &Follower{
		devices: devices, subscribe: subscribe, store: store, settings: settings, groups: groupOf, files: files,
		spools: asked,
		later: func(ctx context.Context, wait time.Duration, work func(context.Context)) {
			go func() {
				select {
				case <-ctx.Done():
				case <-time.After(wait):
					work(ctx)
				}
			}()
		},
		pause: func(ctx context.Context) {
			select {
			case <-ctx.Done():
			case <-time.After(spoolWait):
			}
		},
		wait: func(ctx context.Context, d time.Duration) {
			select {
			case <-ctx.Done():
			case <-time.After(d):
			}
		},
		notify:   notify,
		log:      log,
		printers: map[string]deviceapi.Device{},
		meters:   map[string]map[string]*ledger.Meter{},
		saved:    map[string]time.Time{},
		now:      time.Now,
	}
}

// Printer is a printer as the follower last read it.
type Printer struct {
	ID, Name, Model string
	Connected       bool
}

// Printers answers every printer the follower holds, by name.
func (f *Follower) Printers() []Printer {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := make([]Printer, 0, len(f.printers))
	for _, d := range f.printers {
		out = append(out, Printer{ID: d.ID, Name: d.Name, Model: d.Model, Connected: d.Connected})
	}

	slices.SortFunc(out, func(a, b Printer) int {
		if a.Name != b.Name {
			if a.Name < b.Name {
				return -1
			}

			return 1
		}

		if a.ID < b.ID {
			return -1
		}

		return 1
	})

	return out
}

// Run lists the printers, then applies the event stream until ctx ends. A
// listing that cannot be read or a stream that fails is retried after a
// wait, so the follower ends only with ctx.
//
// The host sends no snapshot when a subscription opens and never replays
// telemetry, so the first window of each subscription lists the printers
// again. The job and audit frames are replayed from the stored cursor, which
// is what lets a print that ended while this process was down still be
// entered.
func (f *Follower) Run(ctx context.Context) {
	params := busapi.SubscribeParams{IntervalMS: windowMS, Types: []string{
		event.TypeDeviceTelemetrySampled, event.TypeDevicePresenceChanged, event.TypeDeviceRecordChanged,
		event.TypeDeviceJobStarted, event.TypeDeviceJobSettled, event.TypeDeviceCommandAuthorized,
		event.TypeDeviceTransferStarted,
		// What the power extension says of a print it entered. A server
		// without that extension never sends one.
		energy.EventType,
	}}

	f.running.Store(&ctx)

	f.lookBackForPower(ctx)

	for wait := firstRetry; ; {
		// read says a window arrived, and applied that one was applied. Only
		// the second starts the wait over: a stream whose every window fails,
		// on a database that refuses a write, is otherwise subscribed to
		// again each second for as long as it fails.
		read, applied := false, false

		cursor, err := f.store.Value(ctx, cursorKey)
		if err == nil {
			f.cursor = cursor
			err = f.reload(ctx)
		}

		if err == nil {
			params.Resume = cursor
			err = f.subscribe(ctx, params, func(w busapi.Window) error {
				w.Resync = w.Resync || !read
				read = true

				if failed := f.window(ctx, w); failed != nil {
					return failed
				}

				applied = true

				return nil
			})
		}

		if applied {
			wait = firstRetry
		}

		if ctx.Err() != nil {
			return
		}

		f.log.WarnContext(ctx, "the printers could not be followed, trying again", "error", err, "wait", wait)
		f.wait(ctx, wait)

		if ctx.Err() != nil {
			return
		}

		wait = min(wait+wait, lastRetry)
	}
}

// SetWait replaces the wait before the stream is subscribed to again, for a
// test that should not sleep.
func (f *Follower) SetWait(wait func(context.Context, time.Duration)) { f.wait = wait }

// reload reads every printer again and brings the meters up to what each
// reports now.
func (f *Follower) reload(ctx context.Context) error {
	listed := map[string]deviceapi.Device{}

	for offset := 0; ; {
		page, err := f.devices.List(ctx, deviceapi.ListParams{Limit: deviceapi.MaxPageLimit, Offset: offset})
		if err != nil {
			return fmt.Errorf("list the printers: %w", err)
		}

		for _, d := range page.Items {
			listed[d.ID] = d
		}

		offset += len(page.Items)
		if len(page.Items) == 0 || offset >= page.Total {
			break
		}
	}

	f.mu.Lock()
	f.printers = listed
	f.mu.Unlock()

	for _, id := range slices.Sorted(maps.Keys(listed)) {
		if err := f.meter(ctx, id); err != nil {
			return err
		}
	}

	return nil
}

// window applies one window of the stream: the telemetry first, so the
// meters hold what each tool fed up to this window, and then the events in
// the order they were published.
func (f *Follower) window(ctx context.Context, w busapi.Window) error {
	if w.Resync {
		if err := f.reload(ctx); err != nil {
			return err
		}
	}

	for _, id := range f.samples(w.Telemetry) {
		if err := f.meter(ctx, id); err != nil {
			return err
		}
	}

	for _, raw := range w.Events {
		if err := f.event(ctx, raw); err != nil {
			return err
		}
	}

	// A window that holds only telemetry carries the cursor of the one
	// before it, which is already stored.
	if w.Cursor != "" && w.Cursor != f.cursor {
		if err := f.store.SetValue(ctx, cursorKey, w.Cursor); err != nil {
			return err
		}

		f.cursor = w.Cursor
	}

	return nil
}

// samples writes the telemetry of one window into the printers' trees, and
// answers the printers whose odometers moved.
func (f *Follower) samples(telemetry []json.RawMessage) []string {
	moved := map[string]bool{}

	f.mu.Lock()
	defer f.mu.Unlock()

	for _, raw := range telemetry {
		var (
			envelope event.Envelope
			reading  struct {
				Path  string          `json:"path"`
				Value json.RawMessage `json:"value"`
			}
		)

		if json.Unmarshal(raw, &envelope) != nil || json.Unmarshal(envelope.Data, &reading) != nil || reading.Path == "" {
			continue
		}

		id, ok := deviceOf(envelope)
		d, held := f.printers[id]

		if !ok || !held {
			continue
		}

		if d.State == nil {
			d.State = map[string]json.RawMessage{}
		}

		if len(reading.Value) == 0 || string(reading.Value) == "null" {
			delete(d.State, reading.Path)
		} else {
			d.State[reading.Path] = reading.Value
		}

		f.printers[id] = d

		if _, member, tool := connectorapi.SplitToolPath(reading.Path); tool &&
			(member == connectorapi.OdometerE || member == connectorapi.OdometerID) {
			moved[id] = true
		}
	}

	return slices.Sorted(maps.Keys(moved))
}

// event applies one durable event.
func (f *Follower) event(ctx context.Context, raw json.RawMessage) error {
	var envelope event.Envelope
	if json.Unmarshal(raw, &envelope) != nil {
		return nil
	}

	switch envelope.Type {
	case energy.EventType:
		if reading, ok := energy.FromEvent(envelope.Data); ok {
			return f.metered(ctx, reading)
		}

		return nil
	case event.TypeDeviceCommandAuthorized:
		var data event.CommandAuthorized
		if json.Unmarshal(envelope.Data, &data) != nil || data.CommandID == "" || data.AuthID == "" {
			return nil
		}

		return f.authorized(ctx, data)
	case event.TypeDeviceTransferStarted:
		var data event.TransferStarted

		id, ok := deviceOf(envelope)
		if !ok || json.Unmarshal(envelope.Data, &data) != nil {
			return nil
		}

		f.estimate(ctx, id, data)

		return nil
	case event.TypeDeviceJobStarted:
		var data event.JobStarted

		id, ok := deviceOf(envelope)
		if !ok || json.Unmarshal(envelope.Data, &data) != nil || data.JobID == "" {
			return nil
		}

		return f.started(ctx, id, data)
	case event.TypeDeviceJobSettled:
		var data event.JobSettled

		id, ok := deviceOf(envelope)
		if !ok || json.Unmarshal(envelope.Data, &data) != nil || data.JobID == "" {
			return nil
		}

		return f.settled(ctx, id, data)
	}

	// Presence or the record changed: read the printer again, which covers
	// its name and the tree it reports after a reconnect.
	id, ok := deviceOf(envelope)
	if !ok {
		return nil
	}

	if _, err := f.refresh(ctx, id); err != nil {
		return err
	}

	return f.meter(ctx, id)
}

// estimate keeps the slicer's figures of a file the host is sending to a
// printer. The file is often a temporary upload that is gone when the print
// ends, so this is the moment to read it. Nothing here stops the stream: a
// file that cannot be read, or one no slicer wrote, leaves its print to be
// entered from what the printer measures.
func (f *Follower) estimate(ctx context.Context, deviceID string, data event.TransferStarted) {
	if f.files == nil || data.Storage == "" || data.Source == "" || data.Destination == "" {
		return
	}

	info, err := f.files.Stat(ctx, storageapi.StatParams{Storage: data.Storage, Path: data.Source})
	if err != nil {
		// Said aloud: without it a print on a printer that measures nothing
		// comes out with unknown usage and nobody can tell why.
		f.log.WarnContext(ctx, "the slicer's figures of a file sent to a printer could not be read",
			"storage", data.Storage, "path", data.Source, "error", err)

		return
	}

	if info.Print == nil {
		f.log.InfoContext(ctx, "a file sent to a printer carries no slicer figures",
			"storage", data.Storage, "path", data.Source)

		return
	}

	var estimates []ledger.FileEstimate

	for _, filament := range info.Print.Filaments {
		if (filament.Used != nil && !*filament.Used) || (filament.FilamentMM <= 0 && filament.FilamentG <= 0) {
			continue
		}

		// A file may say anything. A length or weight below nothing is none.
		filament.FilamentMM, filament.FilamentG = max(filament.FilamentMM, 0), max(filament.FilamentG, 0)

		estimates = append(estimates, ledger.FileEstimate{
			Index: filament.Index, Material: filament.Material, MM: filament.FilamentMM, Grams: filament.FilamentG,
		})
	}

	f.log.InfoContext(ctx, "kept the slicer's figures of a file sent to a printer",
		"device", deviceID, "path", data.Destination, "tools", len(estimates))

	if err = f.store.PutEstimates(ctx, deviceID, data.Destination, estimates); err != nil {
		f.log.WarnContext(ctx, "the slicer's figures were not kept", "path", data.Destination, "error", err)
	}
}

// authorized records who a command was authorized for.
func (f *Follower) authorized(ctx context.Context, data event.CommandAuthorized) error {
	subject := data.AuthID
	if data.AuthType != "" {
		subject = data.AuthType + ":" + data.AuthID
	}

	if err := f.store.Authorized(ctx, data.CommandID, subject); err != nil {
		return err
	}

	// The print this command started may already be on the bed: the two
	// frames arrive in either order.
	if err := f.store.SetOpenOwnerByCommand(ctx, data.CommandID, subject); err != nil {
		return err
	}

	if data.AuthType == userKind {
		return f.store.SeePerson(ctx, subject, "")
	}

	return nil
}

// started opens a print and starts a meter on each tool at the reading it
// shows now.
func (f *Follower) started(ctx context.Context, deviceID string, data event.JobStarted) error {
	d, _ := f.printer(ctx, deviceID)

	if err := f.store.OpenJob(ctx, ledger.Start{
		JobID: data.JobID, DeviceID: deviceID, DeviceName: d.Name, DeviceJobID: data.DeviceJobID,
		Path: data.Path, DisplayName: data.DisplayName, CommandID: data.CommandID, Started: data.Started,
	}); err != nil {
		return err
	}

	if err := f.owner(ctx, deviceID, data); err != nil {
		return err
	}

	held, err := f.metersOf(ctx, deviceID)
	if err != nil {
		return err
	}

	// A meter left by a print whose end was never seen belongs to that
	// print. It is dropped, and this print starts from now.
	for tool, m := range held {
		if m.JobID != data.JobID {
			delete(held, tool)
		}
	}

	if err = f.store.ClearMeters(ctx, deviceID); err != nil {
		return err
	}

	for id, tool := range connectorapi.ReadTools(d.State).Tools {
		if !metered(tool) {
			continue
		}

		m, kept := held[string(id)]
		if !kept {
			m = &ledger.Meter{DeviceID: deviceID, Tool: string(id), JobID: data.JobID, Meter: usage.Start(readingOf(tool))}
			held[string(id)] = m
		}

		if err = f.store.PutMeter(ctx, *m); err != nil {
			return err
		}
	}

	return nil
}

// owner records who a print that just began belongs to, as far as is known
// now: the person the audit trail names for its command, else the printer's
// default owner. A claim another extension made is not used up here. It is
// read when the print ends, which is when the print is entered for good.
func (f *Follower) owner(ctx context.Context, deviceID string, data event.JobStarted) error {
	audit, err := f.store.AuthorizedBy(ctx, data.CommandID)
	if err != nil {
		return err
	}

	fallback, err := f.store.PrinterDefault(ctx, deviceID)
	if err != nil {
		return err
	}

	subject, source := charge.Attribute(audit, "", fallback)

	if err = f.store.SetOpenOwner(ctx, data.JobID, subject, source); err != nil {
		return err
	}

	// A print no person is named for may be one the queue started for
	// somebody. The queue knows the command before it knows the print, so
	// this is the moment it can be asked by either. The print's end asks
	// again and decides.
	if charge.IsPerson(audit) || !queue.MayName(audit) {
		return nil
	}

	if queued, _ := f.queuedBy(ctx, deviceID, data.JobID, data.CommandID); queued != "" {
		return f.store.SetOpenOwnerNamed(ctx, data.JobID, queued, queue.Source)
	}

	// The queue hears of the print's start when this module does, and may
	// not have written it on its entry yet. It is asked once more shortly,
	// off the stream, so the printer's card says whose the print is while
	// it runs. A print that has ended by then is left to its end.
	if f.queue != nil {
		f.After(ctx, queueAgain, func(ctx context.Context) {
			queued, _ := f.queuedBy(ctx, deviceID, data.JobID, data.CommandID)
			if queued == "" {
				return
			}

			if err := f.store.SetOpenOwnerNamed(ctx, data.JobID, queued, queue.Source); err != nil {
				f.log.WarnContext(ctx, "who queued a print could not be kept", "job", data.JobID, "error", err)
			}
		})
	}

	return nil
}

// meter counts what each tool of a printing machine fed since its last
// reading. A machine with no print on its bed is left alone.
func (f *Follower) meter(ctx context.Context, deviceID string) error {
	held, err := f.metersOf(ctx, deviceID)
	if err != nil {
		return err
	}

	jobID := ""
	for _, m := range held {
		jobID = m.JobID
	}

	if jobID == "" {
		open, found, openErr := f.store.OpenJobOn(ctx, deviceID)
		if openErr != nil || !found {
			return openErr
		}

		jobID = open.JobID
	}

	f.mu.Lock()
	tree := connectorapi.ReadTools(f.printers[deviceID].State)
	f.mu.Unlock()

	// A meter that is new, or whose odometer started again, is written at
	// once: the next reading is measured against it. One that only counted
	// on is written when the machine's meters are next due.
	moved, due := false, false

	for id, tool := range tree.Tools {
		if !metered(tool) {
			continue
		}

		reading := readingOf(tool)

		m, kept := held[string(id)]
		if !kept {
			// The tool reported its first odometer in the middle of the
			// print. What it fed before is not known.
			m = &ledger.Meter{DeviceID: deviceID, Tool: string(id), JobID: jobID, Meter: usage.Start(reading)}
			held[string(id)] = m
			moved, due = true, true

			continue
		}

		before := *m
		m.Add(reading)

		if before.MM == m.MM && same(before.Last, m.Last) {
			continue
		}

		moved = true
		if before.MM == m.MM {
			due = true
		}
	}

	if !moved {
		return nil
	}

	f.mu.Lock()
	due = due || f.now().Sub(f.saved[deviceID]) >= meterSaveEvery
	f.mu.Unlock()

	if !due {
		return nil
	}

	return f.saveMeters(ctx, deviceID, held)
}

// saveMeters writes a machine's meters to the store and notes when.
func (f *Follower) saveMeters(ctx context.Context, deviceID string, held map[string]*ledger.Meter) error {
	for _, tool := range slices.Sorted(maps.Keys(held)) {
		if err := f.store.PutMeter(ctx, *held[tool]); err != nil {
			return err
		}
	}

	f.mu.Lock()
	f.saved[deviceID] = f.now()
	f.mu.Unlock()

	return nil
}

// settled enters a print in the ledger: what it consumed, at what price,
// whose it is and who pays.
func (f *Follower) settled(ctx context.Context, deviceID string, data event.JobSettled) error {
	d, _ := f.printer(ctx, deviceID)

	// The telemetry of this window is already in the tree, so this counts
	// what the tools fed up to the end.
	if err := f.meter(ctx, deviceID); err != nil {
		return err
	}

	held, err := f.metersOf(ctx, deviceID)
	if err != nil {
		return err
	}

	finished := data.Outcome == event.JobFinished
	print := usage.Print{
		TotalMM: data.FilamentUsedMM, TotalKnown: data.FilamentUsedKnown,
		Finished: finished, Progress: data.Progress,
	}

	tree := connectorapi.ReadTools(d.State)
	for id, tool := range tree.Tools {
		if tool.HasFeeder() || tool.Disabled {
			continue
		}

		t := usage.Tool{ID: string(id), Active: tree.Active == id}

		if tool.Material != nil {
			t.Material = *tool.Material
		}

		if tool.Reported != nil {
			t.MaterialUUID = tool.Reported.MaterialUUID
			if tool.Reported.Type != "" {
				t.Material = tool.Reported.Type
			}
		}

		if m, ok := held[string(id)]; ok && m.JobID == data.JobID && m.Last.E != nil {
			t.Metered, t.MeteredMM = true, m.MM
		}

		print.Tools = append(print.Tools, t)
	}

	// The slicer's figures for the file, when the host sent it here. They
	// are used only where the printer measured nothing, or to split its one
	// total between the tools.
	kept, err := f.store.Estimates(ctx, deviceID, data.Path)
	if err != nil {
		return err
	}

	for _, e := range kept {
		tool := strconv.Itoa(e.Index)
		if mapped, ok := tree.GCodeToolMap[e.Index]; ok {
			tool = string(mapped)
		}

		print.Estimates = append(print.Estimates, usage.Estimate{Tool: tool, Material: e.Material, MM: e.MM, Grams: e.Grams})
	}

	settings := f.settings()

	book, err := f.store.Book(ctx)
	if err != nil {
		return err
	}

	recorded := Recorded{JobID: data.JobID}

	var lines []ledger.PricedLine

	// Every question to another extension as this print is entered shares
	// one allowance of time. Past it the extension reads as not there, and
	// the print is entered from what this module measured, so one that
	// answers slowly does not hold up the prints of every printer.
	asking, asked := context.WithTimeout(ctx, askWithin)
	defer asked()

	for _, priced := range f.linesOf(asking, spools.Print{JobID: data.JobID, DeviceID: deviceID}, usage.Resolve(print)) {
		rule, ok := pricing.Resolve(book, pricing.Material{
			MaterialUUID: priced.MaterialUUID, Source: priced.SpoolSource, Type: priced.Material,
			Brand: priced.Brand, Name: priced.Name, Color: priced.Color,
		})
		if ok {
			priced.Priced, priced.RuleID, priced.MicrosPerGram = true, rule.ID, rule.MicrosPerGram
			priced.CostMicros, priced.Currency = pricing.Cost(priced.Grams, rule.MicrosPerGram), settings.Currency
		}

		lines = append(lines, priced)
	}

	// The settled frame names no command. The started one did, and the
	// ledger kept it on the print.
	commandID := ""

	if open, found, openErr := f.store.OpenJobOn(ctx, deviceID); openErr != nil {
		return openErr
	} else if found && open.JobID == data.JobID {
		commandID = open.CommandID
	}

	audit, err := f.store.AuthorizedBy(ctx, commandID)
	if err != nil {
		return err
	}

	fallback, err := f.store.PrinterDefault(ctx, deviceID)
	if err != nil {
		return err
	}

	// Only the claim of whoever started the print is read: a queue says who
	// its own prints are for, and nobody else's.
	claimed, claimUsed, err := f.store.ReadClaim(ctx, data.JobID, commandID, deviceID, audit, data.Started, data.Ended)
	if err != nil {
		return err
	}

	// Who named the person, where an extension did: whoever claimed the
	// print, which is whoever started it, or the queue's own record. A
	// claim comes first: it was made for this print on purpose.
	namedBy := ""

	switch {
	case charge.IsPerson(audit):
	case claimed != "":
		namedBy = audit
	case !queue.MayName(audit):
		// Another program started it: the queue has no say in whose it is.
	default:
		var asked bool

		claimed, asked = f.queuedBy(asking, deviceID, data.JobID, commandID)

		// The queue said who at the start and cannot be asked now, while
		// it restarts for one: what it said then stands.
		if !asked && f.queue != nil {
			var keepErr error

			if claimed, keepErr = f.store.NamedAtStart(ctx, data.JobID, queue.Source); keepErr != nil {
				return keepErr
			}
		}

		if claimed != "" {
			namedBy = queue.Source
		}
	}

	subject, source := charge.Attribute(audit, claimed, fallback)
	target, review := charge.Decide(settings.Policy, finished)

	// The group the person is in now is copied onto the print, so a report
	// by group does not change when they move.
	var group groups.Group
	if charge.IsPerson(subject) {
		group = f.groups(asking, subject)
	}

	var printing *int64
	if data.TimePrintingKnown {
		printing = &data.TimePrintingS
	}

	entered, err := f.store.SettleJob(ctx, ledger.Settlement{
		Start: ledger.Start{
			JobID: data.JobID, DeviceID: deviceID, DeviceName: d.Name, DeviceJobID: data.DeviceJobID,
			Path: data.Path, DisplayName: data.DisplayName, Started: data.Started,
		},
		Ended: data.Ended, Outcome: data.Outcome, Progress: data.Progress, TimePrintingS: printing,
		Subject: subject, Attribution: source, NamedBy: namedBy, ChargeTo: target, Review: review,
		GroupID: group.ID, GroupName: group.Name, Lines: lines,
	})

	f.mu.Lock()
	delete(f.meters, deviceID)
	delete(f.saved, deviceID)
	f.mu.Unlock()

	if err != nil {
		return err
	}

	// The claim is used up only now: a print that could not be entered is
	// entered again when its event is read again, and still has its claim.
	if usedErr := claimUsed(ctx); usedErr != nil {
		f.log.WarnContext(ctx, "a used claim could not be removed", "job", data.JobID, "error", usedErr)
	}

	if !entered {
		return nil
	}

	// A person another extension claimed the print for is listed from now
	// on, and not from the moment of the claim: a claim alone names nobody
	// the ledger has to know. The print is entered already, so a failure
	// here is said and does not stop the stream.
	if source == charge.SourceExtension && charge.IsPerson(subject) {
		if seeErr := f.store.SeePerson(ctx, subject, ""); seeErr != nil {
			f.log.WarnContext(ctx, "the person a print was claimed for could not be listed", "error", seeErr)
		}
	}

	f.notify(ctx, recorded)
	f.nameLater(ctx, spools.Print{JobID: data.JobID, DeviceID: deviceID}, lateWaits...)
	f.askPower(ctx, ledger.Unmetered{JobID: data.JobID, DeviceID: deviceID, Ended: data.Ended}, powerWait, powerAgain)

	return nil
}

// metered keeps the electricity the power extension measured for a print. A
// print the ledger does not hold, and one no plug measured, are left alone.
func (f *Follower) metered(ctx context.Context, reading energy.Reading) error {
	kept, ok := reading.Energy()
	if !ok {
		return nil
	}

	_, err := f.store.PutEnergy(ctx, kept)

	return err
}

// askPower asks the power extension for the electricity of a settled print
// once each wait has passed, until it is known. A print whose event arrived
// in the meantime is not asked for, so a server where the events flow makes
// no call at all.
func (f *Follower) askPower(ctx context.Context, print ledger.Unmetered, waits ...time.Duration) {
	if f.power == nil || len(waits) == 0 {
		return
	}

	f.After(ctx, waits[0], func(ctx context.Context) {
		if f.readPower(ctx, print) {
			return
		}

		f.askPower(ctx, print, waits[1:]...)
	})
}

// readPower reads one print's electricity from the power extension, and
// answers true when there is nothing more to ask: the ledger has it, or the
// extension is not there to be asked.
func (f *Follower) readPower(ctx context.Context, print ledger.Unmetered) bool {
	held, err := f.store.Job(ctx, print.JobID)
	if err != nil || held.Energy != nil {
		return true
	}

	reading, found, asked := f.power.Of(ctx, print.DeviceID, print.JobID, print.Ended)
	if !asked {
		return true
	}

	if !found {
		return false
	}

	if err = f.metered(ctx, reading); err != nil {
		f.log.WarnContext(ctx, "the electricity of a print could not be kept", "job", print.JobID, "error", err)
	}

	// A print the plug did not measure has no electricity to wait for.
	return true
}

// lookBackForPower asks the power extension, once and off the stream, for
// the recent prints that have no electricity: the ones that ended while this
// module was not running. It stops at the first question that could not be
// asked, which is a server without that extension.
func (f *Follower) lookBackForPower(ctx context.Context) {
	if f.power == nil {
		return
	}

	f.After(ctx, powerWait, func(ctx context.Context) {
		prints, err := f.store.WithoutEnergy(ctx, f.now().Add(-powerSince), powerLookBack)
		if err != nil {
			f.log.WarnContext(ctx, "the prints without electricity could not be read", "error", err)

			return
		}

		for _, print := range prints {
			reading, found, asked := f.power.Of(ctx, print.DeviceID, print.JobID, print.Ended)
			if !asked {
				return
			}

			if found {
				if err = f.metered(ctx, reading); err != nil {
					f.log.WarnContext(ctx, "the electricity of a print could not be kept", "job", print.JobID, "error", err)
				}
			}
		}
	})
}

// SetPause replaces the wait between the two questions put to the spool
// extension, for a test that should not sleep.
func (f *Follower) SetPause(pause func(context.Context)) { f.pause = pause }

// AlsoSpools adds extensions that keep spools, asked after those already
// there and only about the tools none of them spoke for. A nil one is left
// out. It is called before Run.
func (f *Follower) AlsoSpools(more ...Spools) *Follower {
	for _, s := range more {
		if s != nil {
			f.spools = append(f.spools, s)
		}
	}

	return f
}

// WithPower gives the follower the extension that meters the printers'
// plugs, which is asked for the electricity of a print it did not announce.
// A nil one is no extension. It is called before Run.
func (f *Follower) WithPower(power Power) *Follower {
	f.power = power

	return f
}

// SetClock replaces the clock the follower reads, for a test whose prints
// are of another day.
func (f *Follower) SetClock(now func() time.Time) { f.now = now }

// WithQueue gives the follower the extension that queues prints, which is
// asked who queued a print that no person is named for. A nil one is no
// extension. It is called before Run.
func (f *Follower) WithQueue(queue Queue) *Follower {
	f.queue = queue

	return f
}

// queuedBy asks the queue who a print was queued by, and answers nobody
// where there is no queue, it could not be asked, or it did not start the
// print.
func (f *Follower) queuedBy(ctx context.Context, deviceID, jobID, commandID string) (subject string, asked bool) {
	if f.queue == nil {
		return "", false
	}

	subject, found, asked := f.queue.QueuedBy(ctx, deviceID, jobID, commandID)
	if !found {
		return "", asked
	}

	return subject, asked
}

// SetLater replaces how work is done after a wait, for a test that does it
// at once or when it chooses.
func (f *Follower) SetLater(later func(ctx context.Context, wait time.Duration, work func(context.Context))) {
	f.later = later
}

// askWithin is the longest the other extensions together may take to answer
// as one print is entered.
const askWithin = 45 * time.Second

// laterWithin is the longest one piece of work for later may take, so
// another extension that never answers does not hold its place for ever.
const laterWithin = 2 * time.Minute

// After does work once wait has passed, off the event stream, and drops it
// when too much is waiting already. The work ends when the follower is
// stopped, and a piece still running as the ledger is closed fails without writing half of anything. It is given
// laterWithin to finish.
func (f *Follower) After(ctx context.Context, wait time.Duration, work func(context.Context)) {
	// The context of one event ends with that event. The follower's own
	// ends when it is stopped, which is when the work has to end.
	if running := f.running.Load(); running != nil {
		ctx = *running
	} else {
		ctx = context.WithoutCancel(ctx)
	}

	if f.waiting.Add(1) > maxLater {
		f.waiting.Add(-1)
		f.log.WarnContext(ctx, "too much work is waiting on other extensions, so one piece was dropped")

		return
	}

	f.later(ctx, wait, func(ctx context.Context) {
		defer f.waiting.Add(-1)

		ctx, cancel := context.WithTimeout(ctx, laterWithin)
		defer cancel()

		work(ctx)
	})
}

// linesOf answers the lines a print is entered with. Where an extension
// that keeps spools counted what a tool took off a spool, the line is its:
// the weight, the spool and the filament the spool is of, all copied here so
// the line reads the same after the spool or the extension is gone. Where it
// only says which spool was on the tool, the line keeps the weight this
// module measured and takes the filament's name. A tool none of them spoke
// for keeps the line this module measured, as it is.
func (f *Follower) linesOf(ctx context.Context, print spools.Print, measured []usage.Line) []ledger.PricedLine {
	byTool := map[string]usage.Line{}
	for _, l := range measured {
		byTool[l.Tool] = l
	}

	counted := map[string]bool{}
	lines := make([]ledger.PricedLine, 0, len(measured))

	for _, asked := range f.spools {
		// The tools this extension spoke for. An earlier extension's word
		// on a tool stands, and one extension may say a tool took from two
		// spools, when one ran out during the print: each is a line.
		mine := map[string]bool{}

		for _, u := range f.usesOf(ctx, asked, print) {
			// An extension that cannot say which tool speaks for the one
			// tool of a print that used one.
			if u.Tool == "" && len(measured) == 1 {
				u.Tool = measured[0].Tool
			}

			own, weighed := byTool[u.Tool]

			// One that counts nothing names a tool once: this module has
			// one weight for the tool, and cannot split it between spools.
			if counted[u.Tool] || (u.Grams <= 0 && (!weighed || mine[u.Tool])) {
				continue
			}

			// This module's own reading of the tool goes on its first line.
			if mine[u.Tool] {
				own.MM = 0
			}

			mine[u.Tool] = true

			line := usage.Line{
				Tool: u.Tool, Material: u.Material, MaterialUUID: u.MaterialUUID,
				MM: own.MM, Grams: u.Grams, Source: u.Measure,
			}

			if u.Grams <= 0 {
				line.Grams, line.Source = own.Grams, own.Source

				if line.Material == "" {
					line.Material = own.Material
				}
			}

			lines = append(lines, ledger.PricedLine{
				Line: line, Brand: u.Brand, Name: u.Name, Color: u.ColorRGBA, SpoolID: u.SpoolID, SpoolSource: u.Source,
			})
		}

		for tool := range mine {
			counted[tool] = true
		}
	}

	for _, l := range measured {
		if !counted[l.Tool] {
			lines = append(lines, ledger.PricedLine{Line: l})
		}
	}

	slices.SortStableFunc(lines, func(a, b ledger.PricedLine) int { return strings.Compare(a.Tool, b.Tool) })

	return lines
}

// usesOf asks one extension about a print. One that counts by itself may
// still be counting a print that has only just ended, so its empty answer is
// asked for once more after a moment.
func (f *Follower) usesOf(ctx context.Context, asked Spools, print spools.Print) []spools.Use {
	uses, answered := asked.Usage(ctx, print)
	if !answered || len(uses) > 0 {
		return uses
	}

	if late, ok := asked.(counting); ok && late.Counts() {
		f.pause(ctx)

		uses, _ = asked.Usage(ctx, print)
	}

	return uses
}

// printer answers a printer as last read, reading it from the host when the
// follower does not hold it. A printer the host does not answer for is an
// empty record: the print is still entered, without a name.
func (f *Follower) printer(ctx context.Context, id string) (deviceapi.Device, error) {
	f.mu.Lock()
	d, held := f.printers[id]
	f.mu.Unlock()

	if held {
		return d, nil
	}

	return f.refresh(ctx, id)
}

// refresh reads one printer from the host again.
func (f *Follower) refresh(ctx context.Context, id string) (deviceapi.Device, error) {
	d, err := f.devices.Get(ctx, deviceapi.GetParams{ID: id})
	if errors.Is(err, deviceapi.ErrNoDevice) {
		return deviceapi.Device{ID: id}, nil
	}

	if err != nil {
		return deviceapi.Device{ID: id}, fmt.Errorf("read printer %s: %w", id, err)
	}

	f.mu.Lock()
	f.printers[id] = d
	f.mu.Unlock()

	return d, nil
}

// metersOf answers a printer's meters, reading them from the store the first
// time. Only the follower's own goroutine calls it.
func (f *Follower) metersOf(ctx context.Context, deviceID string) (map[string]*ledger.Meter, error) {
	f.mu.Lock()
	held, ok := f.meters[deviceID]
	f.mu.Unlock()

	if ok {
		return held, nil
	}

	stored, err := f.store.Meters(ctx, deviceID)
	if err != nil {
		return nil, err
	}

	held = make(map[string]*ledger.Meter, len(stored))
	for tool, m := range stored {
		held[tool] = &m
	}

	f.mu.Lock()
	f.meters[deviceID] = held
	f.mu.Unlock()

	return held, nil
}

// metered says a tool is one whose odometer is read: a head with a feeder
// holds no filament of its own, its slots do, and Buddy reports an odometer
// only from the slots.
func metered(tool *connectorapi.Tool) bool {
	return tool != nil && !tool.HasFeeder() && !tool.Disabled && tool.OdometerE != nil
}

func readingOf(tool *connectorapi.Tool) usage.Reading {
	return usage.Reading{E: tool.OdometerE, ID: tool.OdometerID}
}

func same(a, b usage.Reading) bool {
	return equal(a.E, b.E) && equal(a.ID, b.ID)
}

func equal[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}

	return *a == *b
}

// deviceOf reads the device id out of an envelope's subject, device:<id>.
func deviceOf(envelope event.Envelope) (string, bool) {
	origin, err := event.ParseOrigin(envelope.Subject)
	if err != nil || origin.Kind() != event.KindDevice {
		return "", false
	}

	return origin.ID(), true
}
