package partner_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/partner"
)

type answer struct {
	response routesapi.Response
	err      error
	asked    routesapi.CallParams
}

func (a *answer) Call(_ context.Context, params routesapi.CallParams) (routesapi.Response, error) {
	a.asked = params

	return a.response, a.err
}

func TestGet(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		response routesapi.Response
		err      error
		want     bool
		why      string
	}{
		{name: "an answer", response: routesapi.Response{Status: http.StatusOK, Body: []byte(`{"n":3}`)}, want: true},
		{name: "not installed", err: errors.New("no such module"), why: "no such module"},
		{name: "refused", response: routesapi.Response{Status: http.StatusForbidden}, why: "the other answered HTTP 403"},
		{name: "not JSON", response: routesapi.Response{Status: http.StatusOK, Body: []byte(`<html>`)}, why: "the other's answer is not JSON"},
		{
			name:     "too large",
			response: routesapi.Response{Status: http.StatusOK, Body: []byte(`"` + strings.Repeat("a", partner.MaxBody) + `"`)},
			why:      "the other answered more than this module reads",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			caller := &answer{response: test.response, err: test.err}
			why := ""
			client := partner.New(caller, "com.example.other", "the other", func(_ context.Context, _, reason string) { why = reason })

			var body struct {
				N int `json:"n"`
			}

			if got := client.Get(context.Background(), "/things", "limit=1", &body); got != test.want {
				t.Fatalf("Get = %v, want %v", got, test.want)
			}

			if why != test.why {
				t.Errorf("reason = %q, want %q", why, test.why)
			}

			if test.want && body.N != 3 {
				t.Errorf("body.N = %d, want 3", body.N)
			}

			asked := caller.asked
			if asked.Module != "com.example.other" || asked.Method != http.MethodGet || asked.Path != "/things" || asked.Query != "limit=1" {
				t.Errorf("asked %+v", asked)
			}
		})
	}
}

func TestGetWithoutWarn(t *testing.T) {
	t.Parallel()

	client := partner.New(&answer{err: errors.New("gone")}, "com.example.other", "the other", nil)

	var body struct{}
	if client.Get(context.Background(), "/things", "", &body) {
		t.Fatal("Get = true for an extension that is gone")
	}
}

// TestTextIsMadeFitToKeep: a name another extension gave carries no control
// characters into the ledger, the export or the page, and is cut to length.
func TestTextIsMadeFitToKeep(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, in string
		limit    int
		want     string
	}{
		{"plain", "Galaxy Black", 120, "Galaxy Black"},
		{"trimmed", "  PLA \t", 120, "PLA"},
		{"control characters", "Pru\x00sa\x1b[31mment\r\n", 120, "Prusa[31mment"},
		{"cut", "abcdefghij", 5, "abcde"},
		{"cut at a space", "abcd efgh", 5, "abcd"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := partner.Text(test.in, test.limit); got != test.want {
				t.Errorf("Text(%q, %d) = %q, want %q", test.in, test.limit, got, test.want)
			}
		})
	}
}
