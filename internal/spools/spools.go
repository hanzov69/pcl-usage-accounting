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
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"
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
)

// Use is what one print took off one spool.
type Use struct {
	// Tool is the tool's id, such as 0, or 1.2 for a slot.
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
	ColorRGBA string  `json:"color_rgba"`
	Grams     float64 `json:"grams"`
	// MaterialUUID is the filament's id, read from the spool. It is empty
	// for a spool deleted since.
	MaterialUUID string `json:"-"`
}

// Filament is one filament the extension holds.
type Filament struct {
	UUID      string `json:"uuid"`
	Brand     string `json:"brand_name"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	ColorRGBA string `json:"color_rgba"`
}

// Caller makes a call to another module, as routesapi.Client does.
type Caller interface {
	Call(ctx context.Context, params routesapi.CallParams) (routesapi.Response, error)
}

// Client asks the spool extension through the host, as this module itself.
type Client struct {
	caller Caller
	warn   func(ctx context.Context, what, why string)
}

// New returns a client. warn is told of a failure that is not simply the
// extension not being installed, and may be nil.
func New(caller Caller, warn func(ctx context.Context, what, why string)) *Client {
	if warn == nil {
		warn = func(context.Context, string, string) {}
	}

	return &Client{caller: caller, warn: warn}
}

// get reads one route of the extension into v. It answers false when the
// extension is not installed, not running or not approved, which is no
// failure, and when it answered something this module cannot read.
func (c *Client) get(ctx context.Context, path, query string, v any) bool {
	answered, err := c.caller.Call(ctx, routesapi.CallParams{
		Module: Module, Method: http.MethodGet, Path: path, Query: query,
	})
	if err != nil {
		// The extension is optional, so its absence is said quietly, once
		// per question, and never stops a print being entered.
		c.warn(ctx, path, err.Error())

		return false
	}

	if answered.Status != http.StatusOK {
		c.warn(ctx, path, "the spool extension answered HTTP "+strconv.Itoa(answered.Status))

		return false
	}

	if err = json.Unmarshal(answered.Body, v); err != nil {
		c.warn(ctx, path, "the spool extension's answer is not JSON")

		return false
	}

	return true
}

// Usage answers what a print took off each spool, tool by tool, each with
// its filament's id. It answers false when the extension could not be asked,
// and no uses when it counted nothing for the print: no spool was on the
// tools, or it has not finished counting yet.
func (c *Client) Usage(ctx context.Context, jobID string) ([]Use, bool) {
	var body struct {
		Spools []Use `json:"spools"`
	}

	if !c.get(ctx, "/jobs/"+url.PathEscape(jobID)+"/usage", "", &body) {
		return nil, false
	}

	uses := make([]Use, 0, len(body.Spools))

	for _, u := range body.Spools {
		if u.Grams > 0 {
			uses = append(uses, u)
		}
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
// holds, by spool id.
func (c *Client) spoolFilaments(ctx context.Context) map[string]string {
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
			break
		}

		for _, s := range body.Spools {
			out[s.ID] = s.MaterialUUID
		}

		if body.Next == nil || len(body.Spools) == 0 {
			break
		}

		offset = *body.Next
	}

	return out
}

// Filaments answers the filaments the extension has stock of, the ones a
// price can be written for, and false when the extension could not be asked.
func (c *Client) Filaments(ctx context.Context) ([]Filament, bool) {
	var out []Filament

	for page, offset := 0, 0; page < maxPages; page++ {
		var body struct {
			Rows []Filament `json:"rows"`
			Next *int       `json:"next"`
		}

		query := url.Values{
			"in_stock": {"true"}, "offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(pageLimit)},
		}
		if !c.get(ctx, "/materials", query.Encode(), &body) {
			return nil, false
		}

		out = append(out, body.Rows...)

		if body.Next == nil || len(body.Rows) == 0 {
			break
		}

		offset = *body.Next
	}

	return out, true
}
