// Package spools asks the spool extension, Spool-Sync, what a print took off
// each spool and which filaments it holds.
//
// This module keeps no spools and no filaments of its own. Where the spool
// extension is installed it is the one that knows which spool was on which
// tool, and this module copies its answer onto a print when the print ends.
// Where it is not, every question here answers "not there" and the print is
// entered from what this module measured itself.
package spools

import (
	"context"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/hanzov69/pcl-usage-accounting/internal/partner"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

// Module is the namespace of the extension asked.
const Module = "com.github.aux.spool-sync.connect-plugin"

// Source is how a line and a price rule name this extension as where their
// spool or filament is kept.
const Source = "spool-sync"

// The bounds of a listing: the extension's own page limit, and how many
// pages are read before giving up on a listing that never ends.
const (
	pageLimit = 100
	maxPages  = 50
	// maxFilaments is the most filaments taken from one extension, whatever
	// it puts on a page, and maxUses the most spools taken for one print.
	maxFilaments = pageLimit * maxPages
	maxUses      = 256
)

// Print is the print a question is about: the host's id of it and the
// printer it ran on.
type Print struct {
	JobID    string
	DeviceID string
}

// Use is what one print took off one spool, or only which spool was on a
// tool while it ran.
type Use struct {
	// Tool is the tool's id, such as 0, or 1.2 for a slot. An extension
	// that cannot say which tool leaves it empty, and the use then counts
	// for a print with one tool.
	Tool string `json:"tool"`
	// SpoolID is the spool, by the extension's id.
	SpoolID string `json:"spool_id"`
	// Name, Brand and Material are the filament's product line, maker and
	// material type. Name is empty for a spool deleted since.
	Name     string `json:"name"`
	Brand    string `json:"brand"`
	Material string `json:"material"`
	// ColorRGBA is the filament's color as #RRGGBB. The extension passes no
	// name for it.
	ColorRGBA string `json:"color_rgba"`
	// Grams is what the extension counted. Zero is an extension that names
	// the filament and counts nothing: the weight is then this module's own.
	Grams float64 `json:"grams"`
	// MaterialUUID is the filament's id, read from the spool. It is empty
	// for a spool deleted since.
	MaterialUUID string `json:"-"`
	// Source is the extension that said so, as a line and a price rule name
	// it, and Measure how a line it counted says where its weight is from.
	Source  string       `json:"-"`
	Measure usage.Source `json:"-"`
	// LengthMM is the length the extension counted, for one that counts a
	// length and cannot say which tool: it tells the lines of a print apart.
	LengthMM float64 `json:"-"`
}

// Filament is one filament the extension holds.
type Filament struct {
	UUID      string `json:"uuid"`
	Brand     string `json:"brand_name"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	ColorRGBA string `json:"color_rgba"`
	// SpoolID is set by an extension that lists spools and no filaments:
	// UUID is then the id of one spool, and this says so to a person.
	SpoolID string `json:"-"`
}

// Caller makes a call to another module, as routesapi.Client does.
type Caller = partner.Caller

// spoolsKept is how long the list of spools is used before it is read
// again. A farm ends many prints in a minute and its spools change far less
// often.
const spoolsKept = time.Minute

// Client asks the spool extension through the host, as this module itself.
type Client struct {
	asks *partner.Client
	now  func() time.Time

	mu sync.Mutex
	// filamentOf is the filament id of every spool, as last read in full, and
	// readAt when that was.
	filamentOf map[string]string
	readAt     time.Time
}

// New returns a client. warn is told of a failure that is not simply the
// extension not being installed, and may be nil.
func New(caller Caller, warn func(ctx context.Context, what, why string)) *Client {
	return &Client{asks: partner.New(caller, Module, "the spool extension", warn), now: time.Now}
}

// Source is how a line and a price rule name this extension.
func (c *Client) Source() string { return Source }

// Counts says this extension counts what a print took by itself, a moment
// after the print ends, so an empty answer is worth asking for once more.
func (c *Client) Counts() bool { return true }

// SetClock replaces the clock the kept list of spools is aged by, for a test
// that should not wait.
func (c *Client) SetClock(now func() time.Time) { c.now = now }

// get reads one route of the extension into v. It answers false when the
// extension is not installed, not running or not approved, which is no
// failure, and when it answered something this module cannot read.
func (c *Client) get(ctx context.Context, path, query string, v any) bool {
	return c.asks.Get(ctx, path, query, v)
}

// Usage answers what a print took off each spool, tool by tool, each with
// its filament's id. It answers false when the extension could not be asked,
// and no uses when it counted nothing for the print: no spool was on the
// tools, or it has not finished counting yet.
func (c *Client) Usage(ctx context.Context, print Print) ([]Use, bool) {
	var body struct {
		Spools []Use `json:"spools"`
	}

	if !c.get(ctx, "/jobs/"+url.PathEscape(print.JobID)+"/usage", "", &body) {
		return nil, false
	}

	uses := make([]Use, 0, len(body.Spools))

	for i, u := range body.Spools {
		// No print takes from more spools than this.
		if i == maxUses {
			break
		}

		// A weight no print can have is read as not counted, and the tool is
		// then entered from what this module measured.
		if u.Grams <= 0 || u.Grams > usage.MaxGrams {
			continue
		}

		u.Tool, u.SpoolID = text(u.Tool), text(u.SpoolID)
		u.Name, u.Brand, u.Material = text(u.Name), text(u.Brand), text(u.Material)

		// A color that is neither a number nor a plain name is dropped: it
		// is shown as a swatch and written into the export.
		if !pricing.ValidColor(u.ColorRGBA) {
			u.ColorRGBA = ""
		}

		u.Source, u.Measure = Source, usage.SourceSpoolSync

		uses = append(uses, u)
	}

	if len(uses) == 0 {
		return nil, true
	}

	// A use names its spool and not the filament's id, which is what a
	// price is kept under. The spools say which filament each is.
	filamentOf := c.spoolFilaments(ctx)
	for i := range uses {
		uses[i].MaterialUUID = filamentOf[uses[i].SpoolID]
	}

	return uses, true
}

// spoolFilaments answers the filament id of every spool the extension
// holds, by spool id. A list read in full is kept for a minute, so the
// prints that end within it do not each read every spool again. One that
// could not be read to its end is used once and not kept.
func (c *Client) spoolFilaments(ctx context.Context) map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.filamentOf != nil && c.now().Sub(c.readAt) < spoolsKept {
		return c.filamentOf
	}

	out, whole := c.readSpools(ctx)
	if whole {
		c.filamentOf, c.readAt = out, c.now()
	}

	return out
}

// readSpools reads every page of the spools, and answers false when a page
// could not be read or the listing did not end.
func (c *Client) readSpools(ctx context.Context) (map[string]string, bool) {
	out := map[string]string{}

	for page, offset := 0, 0; page < maxPages; page++ {
		var body struct {
			Spools []struct {
				ID           string `json:"id"`
				MaterialUUID string `json:"material_uuid"`
			} `json:"spools"`
			Next *int `json:"next"`
		}

		query := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(pageLimit)}}
		if !c.get(ctx, "/spools", query.Encode(), &body) {
			return out, false
		}

		// Held to the page asked for, and to the shape of everything else
		// the extension answers: the id is kept on a print's line.
		for _, s := range body.Spools[:min(len(body.Spools), pageLimit)] {
			if id := text(s.ID); id != "" {
				out[id] = text(s.MaterialUUID)
			}
		}

		if body.Next == nil || len(body.Spools) == 0 {
			return out, true
		}

		offset = *body.Next
	}

	return out, false
}

// Filaments answers the filaments the extension has stock of, the ones a
// price can be written for, and false when the extension could not be asked.
func (c *Client) Filaments(ctx context.Context) ([]Filament, bool) {
	return filaments(ctx, c.asks)
}

// filaments reads the filaments an extension has stock of from its
// GET /materials, which Prusa's Materials serves and Spool-Sync mirrors.
func filaments(ctx context.Context, asks *partner.Client) ([]Filament, bool) {
	var out []Filament

	for page, offset := 0, 0; page < maxPages; page++ {
		var body struct {
			Rows []Filament `json:"rows"`
			Next *int       `json:"next"`
		}

		query := url.Values{
			"in_stock": {"true"}, "offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(pageLimit)},
		}
		if !asks.Get(ctx, "/materials", query.Encode(), &body) {
			return nil, false
		}

		for _, f := range body.Rows {
			if len(out) == maxFilaments {
				return out, true
			}

			if !pricing.ValidColor(f.ColorRGBA) {
				f.ColorRGBA = ""
			}

			f.UUID, f.Brand, f.Name, f.Type = text(f.UUID), text(f.Brand), text(f.Name), text(f.Type)
			if f.UUID == "" {
				continue
			}

			out = append(out, f)
		}

		if body.Next == nil || len(body.Rows) == 0 {
			break
		}

		offset = *body.Next
	}

	return out, true
}
