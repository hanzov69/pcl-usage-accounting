// Package partner asks another extension a question through the host.
//
// Every extension this module asks is optional. It may not be installed, it
// may be stopped, and the operator may not have approved the call. None of
// that is a failure of this module: the question answers "not there", the
// reason is handed to whoever wants to log it, and a print is entered from
// what this module knows by itself.
package partner

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"
)

// MaxBody is the largest answer read from another extension. A larger one is
// not an answer this module asked for, and is dropped unread.
const MaxBody = 4 << 20

// Caller makes a call to another module, as routesapi.Client does.
type Caller interface {
	Call(ctx context.Context, params routesapi.CallParams) (routesapi.Response, error)
}

// Client asks one extension, as this module itself.
type Client struct {
	caller Caller
	module string
	// what names the extension in a reason, such as "the spool extension".
	what string
	warn func(ctx context.Context, route, why string)
}

// New returns a client for the extension with that namespace. what names it
// in the reasons given to warn, which is told of every question that went
// unanswered and may be nil.
func New(caller Caller, module, what string, warn func(ctx context.Context, route, why string)) *Client {
	if warn == nil {
		warn = func(context.Context, string, string) {}
	}

	return &Client{caller: caller, module: module, what: what, warn: warn}
}

// Module is the namespace of the extension asked.
func (c *Client) Module() string { return c.module }

// Get reads one route of the extension into v. It answers false when the
// extension is not installed, not running or not approved, when it answered
// anything but 200, and when its answer is too large or is not the JSON v
// takes.
func (c *Client) Get(ctx context.Context, path, query string, v any) bool {
	answered, err := c.caller.Call(ctx, routesapi.CallParams{
		Module: c.module, Method: http.MethodGet, Path: path, Query: query,
	})
	if err != nil {
		c.warn(ctx, path, err.Error())

		return false
	}

	if answered.Status != http.StatusOK {
		c.warn(ctx, path, c.what+" answered HTTP "+strconv.Itoa(answered.Status))

		return false
	}

	if len(answered.Body) > MaxBody {
		c.warn(ctx, path, c.what+" answered more than this module reads")

		return false
	}

	if err = json.Unmarshal(answered.Body, v); err != nil {
		c.warn(ctx, path, c.what+"'s answer is not JSON")

		return false
	}

	return true
}

// Text is a name or an id another extension gave, made fit to keep and to
// show: without control characters, trimmed, and cut to limit characters.
func Text(s string, limit int) string {
	s = strings.TrimSpace(strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return -1
		}

		return c
	}, s))

	if runes := []rune(s); len(runes) > limit {
		return strings.TrimSpace(string(runes[:limit]))
	}

	return s
}
