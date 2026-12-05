package routes_test

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/deviceapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/dbtest"
	"github.com/hanzov69/pcl-usage-accounting/internal/follow"
	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
	"github.com/hanzov69/pcl-usage-accounting/internal/routes"
	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

// shows is the host's listing of printers: for each caller the printers the
// server shows them, and under no name the printers the module follows.
type shows struct {
	to    map[string][]string
	asked atomic.Int64
}

func (s *shows) List(_ context.Context, p deviceapi.ListParams) (deviceapi.Page, error) {
	s.asked.Add(1)

	ids, known := s.to[p.Principal]
	if !known {
		return deviceapi.Page{}, errors.New("the host does not answer for " + p.Principal)
	}

	// One printer a page, so the reading of pages is tried as well.
	page := deviceapi.Page{Total: len(ids), Offset: p.Offset}
	if p.Offset < len(ids) {
		page.Items = []deviceapi.Device{{ID: ids[p.Offset]}}
	}

	return page, nil
}

// TestEveryReadIsNarrowedToThePrintersTheServerShowsTheCaller: the host lets
// a person who operates the module call every route, and says nothing of
// which printers the answer may be about. A person who operates it and is
// shown one printer used to be answered the whole fleet's prints.
func TestEveryReadIsNarrowedToThePrintersTheServerShowsTheCaller(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		_, store := served(t, db, nil)
		ctx := context.Background()

		// Two prints on a printer the server no longer has: one of ana's and
		// one of bo's.
		for id, subject := range map[string]string{"g": "user:ana", "h": "user:bo"} {
			if _, err := store.SettleJob(ctx, ledger.Settlement{
				Start: ledger.Start{JobID: id, DeviceID: "p0", DeviceName: "Gone", Started: day.Add(5 * time.Hour)},
				Ended: day.Add(6 * time.Hour), Outcome: "finished", Subject: subject,
				Attribution: charge.SourceAudit, ChargeTo: charge.TargetUser, Review: charge.ReviewNone,
			}); err != nil {
				t.Fatal(err)
			}
		}

		host := &shows{to: map[string][]string{
			"":           {"p1", "p2"},
			"user:admin": {"p1", "p2"},
			"user:lee":   {"p1"},
			"user:ana":   {"p2"},
			"user:bo":    {},
			queue:        {"p1", "p2"},
		}}

		h := routes.New(store,
			fleet{{ID: "p1", Name: "Left"}, {ID: "p2", Name: "Right"}}, nil,
			func() follow.Settings { return follow.Settings{Currency: "EUR"} }, nil, gate{},
			slog.New(slog.NewTextHandler(io.Discard, nil))).WithFleet(host)
		h.PrincipalFrom(principal)

		type view struct{ jobs, summary, export, printers string }

		read := func(who string) view {
			var page struct {
				Jobs []struct {
					ID string `json:"job_id"`
				} `json:"jobs"`
			}

			as(t, h, who, "/jobs?open=true", &page)

			var summary struct {
				Rows []struct {
					Key string `json:"key"`
				} `json:"rows"`
			}

			as(t, h, who, "/summary?by=printer", &summary)

			rows, err := csv.NewReader(as(t, h, who, "/export", nil).Body).ReadAll()
			if err != nil {
				t.Fatal(err)
			}

			var printers struct {
				Printers []struct {
					ID string `json:"id"`
				} `json:"printers"`
			}

			as(t, h, who, "/printers", &printers)

			var v [4][]string
			for _, j := range page.Jobs {
				v[0] = append(v[0], j.ID)
			}

			for _, row := range summary.Rows {
				v[1] = append(v[1], row.Key)
			}

			seen := map[string]bool{}
			for _, row := range rows[1:] {
				if !seen[row[0]] {
					seen[row[0]] = true
					v[2] = append(v[2], row[0])
				}
			}

			for _, p := range printers.Printers {
				v[3] = append(v[3], p.ID)
			}

			for i := range v {
				sort.Strings(v[i])
			}

			return view{strings.Join(v[0], " "), strings.Join(v[1], " "), strings.Join(v[2], " "), strings.Join(v[3], " ")}
		}

		for who, want := range map[string]view{
			// An administrator who is shown every printer reads the whole
			// ledger, the prints of the printer that is gone included.
			"user:admin": {"a b c g h", "p0 p1 p2", "a b g h", "p1 p2"},
			// lee operates the module and is shown one printer: that
			// printer's prints, and nothing of the other or of the one gone.
			"user:lee": {"a c", "p1", "a", "p1"},
			// ana sees her own prints. The server no longer shows her the
			// printer print a was made on. The one on the printer that is
			// gone is still hers to see.
			"user:ana": {"g", "p0", "g", ""},
			// bo is shown no printer at all.
			"user:bo": {"h", "p0", "h", ""},
			// An extension is answered what is attributed to it, which is
			// nothing here.
			queue: {"", "", "", ""},
		} {
			if got := read(who); got != want {
				t.Errorf("%s reads %+v, want %+v", who, got, want)
			}
		}

		// One print, by its id: on a printer lee is not shown it is no print.
		for who, ids := range map[string]map[string]int{
			"user:admin": {"a": 200, "b": 200, "g": 200},
			"user:lee":   {"a": 200, "b": 404, "g": 404, "h": 404},
			"user:ana":   {"a": 404, "g": 200, "h": 404},
		} {
			for id, status := range ids {
				if rec := as(t, h, who, "/jobs/"+id, nil); rec.Code != status {
					t.Errorf("%s reading print %s is answered %d, want %d", who, id, rec.Code, status)
				}
			}
		}

		// What is left to do is counted over the printers lee is shown: the
		// print to review and to assign is on the other one.
		var status struct {
			SeesAll    bool `json:"sees_all"`
			Pending    int  `json:"pending_review"`
			Unassigned int  `json:"unassigned_prints"`
		}

		as(t, h, "user:lee", "/status", &status)

		if !status.SeesAll || status.Pending != 0 || status.Unassigned != 0 {
			t.Errorf("lee's status reads %+v", status)
		}

		as(t, h, operator, "/status", &status)

		if status.Pending != 1 || status.Unassigned != 1 {
			t.Errorf("the administrator's status reads %+v", status)
		}

		// Nor may lee change what lee is not shown.
		refused(t, callAs(t, h, "user:lee", http.MethodPatch, "/jobs/b", `{"subject":"user:lee"}`, nil),
			http.StatusNotFound, "JOB_NOT_FOUND")
		refused(t, callAs(t, h, "user:lee", http.MethodPut, "/jobs/b/lines/1/material", `{"brand":"x"}`, nil),
			http.StatusNotFound, "JOB_NOT_FOUND")
		refused(t, callAs(t, h, "user:lee", http.MethodPut, "/printers/p2/owner", `{"subject":"user:lee"}`, nil),
			http.StatusNotFound, "PRINTER_NOT_FOUND")

		if job, _ := store.Job(ctx, "b"); job.Subject != "" {
			t.Errorf("print b was reassigned to %q", job.Subject)
		}

		if rec := callAs(t, h, "user:lee", http.MethodPatch, "/jobs/a", `{"subject":"user:lee"}`, nil); rec.Code != http.StatusOK {
			t.Errorf("lee's change to a print on a printer lee is shown answered %d: %s", rec.Code, rec.Body)
		}

		// A caller the host cannot answer for is shown nothing and told so.
		for _, path := range []string{"/jobs", "/summary", "/export", "/printers"} {
			refused(t, as(t, h, "user:new", path, nil), http.StatusServiceUnavailable, "ACCESS_UNKNOWN")
		}

		// The host's answer is used for a while, so a page that asks several
		// routes at once asks the host once.
		before := host.asked.Load()

		for range 5 {
			as(t, h, "user:lee", "/jobs", nil)
		}

		if after := host.asked.Load(); after != before {
			t.Errorf("five more reads asked the host %d more times", after-before)
		}
	})
}

// TestWhatAPrintCostIsNotChangedByAnOperator: a line that has a price keeps
// it. An operator may name the filament of a line no rule has priced, which
// prices it once, and may price the unpriced lines of the printers they are
// shown. Changing a line that already has a price is an administrator's,
// and what the line cost before and after is kept with the print.
func TestWhatAPrintCostIsNotChangedByAnOperator(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		_, store := served(t, db, nil)
		ctx := context.Background()

		// A print on the printer lee is not shown, with a line nothing prices.
		if _, err := store.SettleJob(ctx, ledger.Settlement{
			Start: ledger.Start{JobID: "k", DeviceID: "p2", DeviceName: "Right", Started: day.Add(5 * time.Hour)},
			Ended: day.Add(6 * time.Hour), Outcome: "finished", Subject: "user:kim",
			Attribution: charge.SourceAudit, ChargeTo: charge.TargetUser, Review: charge.ReviewNone,
			Lines: []ledger.PricedLine{{Line: usage.Line{Tool: "0", Material: "PETG", Grams: 50, Source: usage.SourceOdometer}}},
		}); err != nil {
			t.Fatal(err)
		}

		for _, person := range []string{"user:ana", "user:kim", "user:lee", "user:zed"} {
			if err := store.SeePerson(ctx, person, ""); err != nil {
				t.Fatal(err)
			}
		}

		host := &shows{to: map[string][]string{
			"": {"p1", "p2"}, "user:admin": {"p1", "p2"}, "user:lee": {"p1"},
		}}

		h := routes.New(store,
			fleet{{ID: "p1", Name: "Left"}, {ID: "p2", Name: "Right"}}, nil,
			func() follow.Settings { return follow.Settings{Currency: "EUR"} }, nil, gate{},
			slog.New(slog.NewTextHandler(io.Discard, nil))).WithFleet(host)
		h.PrincipalFrom(principal)

		type line struct {
			ID     int64  `json:"id"`
			Tool   string `json:"tool"`
			Cost   int64  `json:"cost_micros"`
			Priced bool   `json:"priced"`
		}

		lines := func(id string) map[string]line {
			var detail struct {
				Job struct {
					Lines []line `json:"lines"`
				} `json:"job"`
			}

			as(t, h, operator, "/jobs/"+id, &detail)

			out := map[string]line{}
			for _, l := range detail.Job.Lines {
				out[l.Tool] = l
			}

			return out
		}

		set := func(who, job string, id int64, brand string) *httptest.ResponseRecorder {
			return callAs(t, h, who, http.MethodPut, "/jobs/"+job+"/lines/"+strconv.FormatInt(id, 10)+"/material",
				`{"brand":"`+brand+`"}`, nil)
		}

		// A dear filament is in the book.
		if _, err := store.AddRule(ctx, pricing.Rule{Brand: "Tungsten", MicrosPerGram: 929_000}, operator); err != nil {
			t.Fatal(err)
		}

		before := lines("a")

		// The line that has a price is not lee's to change, whatever to.
		refused(t, set("user:lee", "a", before["0"].ID, "Tungsten"), http.StatusForbidden, "PRICED_LINE")

		if after := lines("a"); after["0"].Cost != before["0"].Cost {
			t.Fatalf("a refused change moved the cost from %d to %d", before["0"].Cost, after["0"].Cost)
		}

		// The line nothing priced is: it is priced once, and is then final.
		if rec := set("user:lee", "a", before["1"].ID, "Tungsten"); rec.Code != http.StatusOK {
			t.Fatalf("naming an unpriced line answered %d: %s", rec.Code, rec.Body)
		}

		refused(t, set("user:lee", "a", before["1"].ID, "Other"), http.StatusForbidden, "PRICED_LINE")

		// An administrator corrects it, and both costs are kept.
		if rec := set(operator, "a", before["1"].ID, ""); rec.Code != http.StatusOK {
			t.Fatalf("the administrator's correction answered %d: %s", rec.Code, rec.Body)
		}

		history, err := store.Adjustments(ctx, "a")
		if err != nil {
			t.Fatal(err)
		}

		var costs []string

		for _, change := range history {
			if change.Field == "cost" {
				costs = append(costs, change.By+": "+change.Old+" -> "+change.New)
			}
		}

		sort.Strings(costs)

		want := []string{"user:admin: 8.8255 EUR -> no price", "user:lee: no price -> 8.8255 EUR"}
		if strings.Join(costs, "; ") != strings.Join(want, "; ") {
			t.Errorf("the costs recorded read %q, want %q", costs, want)
		}

		// lee prices what is unpriced: only on the printer lee is shown.
		if _, err = store.AddRule(ctx, pricing.Rule{Type: "PETG", MicrosPerGram: 30_000}, operator); err != nil {
			t.Fatal(err)
		}

		var applied struct {
			Priced int `json:"priced"`
		}

		callAs(t, h, "user:lee", http.MethodPost, "/prices/apply", "", &applied)

		if applied.Priced != 1 || !lines("a")["1"].Priced || lines("k")["0"].Priced {
			t.Errorf("lee priced %d lines; a is priced: %v, k on the other printer is priced: %v",
				applied.Priced, lines("a")["1"].Priced, lines("k")["0"].Priced)
		}

		// lee is told the people of that printer and not everybody.
		told := func(who string) string {
			var people struct {
				People []struct {
					Subject string `json:"subject"`
				} `json:"people"`
			}

			as(t, h, who, "/people", &people)

			var out []string
			for _, p := range people.People {
				out = append(out, strings.TrimPrefix(p.Subject, "user:"))
			}

			sort.Strings(out)

			return strings.Join(out, " ")
		}

		if got := told("user:lee"); got != "ana lee" {
			t.Errorf("lee is told of %q", got)
		}

		if got := told(operator); got != "admin ana kim lee zed" {
			t.Errorf("the administrator is told of %q", got)
		}
	})
}
