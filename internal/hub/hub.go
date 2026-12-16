// Package hub asks the Filament hub extension which Spoolman spool a print
// was taken from.
//
// Filament hub books what each print used onto its spool in Spoolman. It
// knows the spool a while after the print ends, once it has matched the tag
// and sent the booking, so this module does not wait for it: a print is
// entered from what this module measured, and its lines are named from the
// hub's bookings a little later. Where the hub is not installed, every
// question answers "not there" and the lines stay as they were entered.
package hub

import (
	"context"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hanzov69/pcl-usage-accounting/internal/partner"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
)

// Module is the namespace of the extension asked.
const Module = "com.github.aux.alfo.filament-hub"

// Source is how a line names this extension as where its spool is kept.
const Source = "filament-hub"

// The bounds of what is read: how many of the newest bookings are looked
// through for a print's, which is the most the extension answers at once,
// and how long the list of spools is used before it is read again.
const (
	bookingLimit = 500
	// maxSpools is the most spools kept of what the extension lists.
	maxSpools  = 5000
	spoolsKept = time.Minute
	maxText    = 120
)

// The states of a booking that is done with: its spool is known, or it
// never will be without a person.
const (
	stateSent      = "sent"
	stateShadow    = "shadow"
	stateUnmatched = "unmatched"
)

// booking is the part of a booking that says which spool a print used.
type booking struct {
	JobID    string  `json:"job_id"`
	Device   string  `json:"device"`
	Tool     string  `json:"tool"`
	LengthMM float64 `json:"length_mm"`
	State    string  `json:"state"`
	SpoolID  int64   `json:"spool_id"`
}

// spool is a spool as the extension lists Spoolman's.
type spool struct {
	ID       int64  `json:"id"`
	Material string `json:"material"`
	Colour   string `json:"colour"`
	Vendor   string `json:"vendor"`
	Filament string `json:"filament"`
}

// Client asks the extension through the host, as this module itself.
type Client struct {
	asks *partner.Client
	now  func() time.Time

	mu     sync.Mutex
	held   map[int64]spool
	readAt time.Time
}

// New returns a client. warn is told of a question that went unanswered,
// which includes the extension simply not being installed, and may be nil.
func New(caller partner.Caller, warn func(ctx context.Context, route, why string)) *Client {
	return &Client{asks: partner.New(caller, Module, "the filament hub", warn), now: time.Now}
}

// SetClock replaces the clock the kept list of spools is aged by, for a test
// that should not wait.
func (c *Client) SetClock(now func() time.Time) { c.now = now }

// Named answers the spools a print was taken from, as far as the extension
// has matched them: one use for each booking that knows its spool, with the
// tool where the extension says it and the length it booked, and no weight.
//
// final says there is nothing more to wait for: every booking of the print
// is done with. It is false while the extension holds no booking for the
// print yet, or still has one to match. asked is false when it could not be
// asked at all.
func (c *Client) Named(ctx context.Context, print spools.Print) (uses []spools.Use, final, asked bool) {
	if print.JobID == "" {
		return nil, true, false
	}

	var body struct {
		Bookings []booking `json:"bookings"`
	}

	query := url.Values{"limit": {strconv.Itoa(bookingLimit)}}
	if !c.asks.Get(ctx, "/bookings", query.Encode(), &body) {
		return nil, true, false
	}

	// No more is read than was asked for.
	if len(body.Bookings) > bookingLimit {
		body.Bookings = body.Bookings[:bookingLimit]
	}

	var (
		of      []booking
		waiting bool
	)

	for _, b := range body.Bookings {
		if b.JobID != print.JobID || (print.DeviceID != "" && b.Device != "" && b.Device != print.DeviceID) {
			continue
		}

		switch {
		case b.SpoolID > 0:
			of = append(of, b)
		case b.State != stateSent && b.State != stateShadow && b.State != stateUnmatched:
			waiting = true
		}
	}

	if len(of) == 0 {
		// None with a spool. With none at all the extension may not have
		// counted the print yet.
		return nil, len(body.Bookings) > 0 && !waiting && c.holds(body.Bookings, print.JobID), true
	}

	// Without the list of spools a line would be named by a number alone
	// and never be asked about again, so the print is asked for later.
	spoolOf, read := c.spools(ctx)
	if !read {
		return nil, false, true
	}

	for _, b := range of {
		// The extension passes no id of the filament a spool is of, so the
		// spool's own id is what a price is linked to.
		id := strconv.FormatInt(b.SpoolID, 10)
		u := spools.Use{Tool: text(b.Tool), SpoolID: id, MaterialUUID: id, Source: Source, LengthMM: b.LengthMM}

		if s, known := spoolOf[b.SpoolID]; known {
			u.Brand, u.Name, u.Material = text(s.Vendor), text(s.Filament), text(s.Material)
			u.ColorRGBA = color(s.Colour)
		}

		uses = append(uses, u)
	}

	return uses, !waiting, true
}

// Source is how a line and a price rule name this extension.
func (c *Client) Source() string { return Source }

// Filaments answers the spools the extension lists from Spoolman, each as a
// filament a price can be linked to by the spool's id: the extension passes
// no id of the filament itself. It answers false where the extension is not
// installed or cannot reach Spoolman.
func (c *Client) Filaments(ctx context.Context) ([]spools.Filament, bool) {
	held, read := c.spools(ctx)
	if !read {
		return nil, false
	}

	ids := make([]int64, 0, len(held))
	for id := range held {
		if id > 0 {
			ids = append(ids, id)
		}
	}

	slices.Sort(ids)

	out := make([]spools.Filament, 0, len(ids))

	for _, id := range ids {
		s, spoolID := held[id], strconv.FormatInt(id, 10)
		out = append(out, spools.Filament{
			UUID: spoolID, SpoolID: spoolID, Brand: text(s.Vendor), Name: text(s.Filament), Type: text(s.Material),
			ColorRGBA: color(s.Colour),
		})
	}

	return out, true
}

// holds says the bookings include one of the print.
func (c *Client) holds(bookings []booking, jobID string) bool {
	for _, b := range bookings {
		if b.JobID == jobID {
			return true
		}
	}

	return false
}

// spools answers every spool the extension lists, by Spoolman's id. A list
// that was read is kept for a minute. One that could not be read is no
// spools, and a use then carries its spool's id and nothing more.
func (c *Client) spools(ctx context.Context) (map[int64]spool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.held != nil && c.now().Sub(c.readAt) < spoolsKept {
		return c.held, true
	}

	var body struct {
		Spools []spool `json:"spools"`
	}

	if !c.asks.Get(ctx, "/spools", "", &body) {
		return nil, false
	}

	if len(body.Spools) > maxSpools {
		body.Spools = body.Spools[:maxSpools]
	}

	out := make(map[int64]spool, len(body.Spools))
	for _, s := range body.Spools {
		if s.ID > 0 {
			out[s.ID] = s
		}
	}

	c.held, c.readAt = out, c.now()

	return out, true
}

// color is Spoolman's color, six or eight hexadecimal digits with or without
// a #, as this module keeps one. Anything else is no color.
func color(hex string) string {
	hex = strings.TrimSpace(hex)
	if hex == "" {
		return ""
	}

	if !strings.HasPrefix(hex, "#") {
		hex = "#" + hex
	}

	if !pricing.ValidColor(hex) {
		return ""
	}

	return hex
}

// text is a name another extension gave, cut to what a line keeps.
func text(s string) string { return partner.Text(s, maxText) }
