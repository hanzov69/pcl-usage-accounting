package routes_test

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/accessapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/dbtest"
	"github.com/hanzov69/pcl-usage-accounting/internal/follow"
	"github.com/hanzov69/pcl-usage-accounting/internal/groups"
	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
	"github.com/hanzov69/pcl-usage-accounting/internal/routes"
	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

var day = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

type fleet []follow.Printer

func (f fleet) Printers() []follow.Printer { return f }

type directory struct {
	people []accessapi.Person
	err    error
}

func (d directory) People(context.Context) ([]accessapi.Person, error) { return d.people, d.err }

// principal reads who a test says is calling. The host puts the caller in
// the request's context, which only the host can do.
func principal(r *http.Request) string { return r.Header.Get("Test-Principal") }

// operator is who call asks as: a person, and with no gate one who operates
// the module.
const operator = "user:admin"

// served is the routes on a fresh ledger holding two settled prints and one
// on the bed.
func served(t *testing.T, db *sql.DB, people routes.Directory) (http.Handler, *ledger.Store) {
	t.Helper()

	ctx := context.Background()
	store := ledger.New(db, func() time.Time { return day.Add(24 * time.Hour) })

	rule, err := store.AddRule(ctx, pricing.Rule{Type: "PLA", MicrosPerGram: 25_000}, "user:admin")
	if err != nil {
		t.Fatal(err)
	}

	settle := func(j ledger.Settlement) {
		if _, err = store.SettleJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}

	settle(ledger.Settlement{
		Start: ledger.Start{JobID: "a", DeviceID: "p1", DeviceName: "Left", DisplayName: "bracket.bgcode", Started: day},
		Ended: day.Add(time.Hour), Outcome: "finished", Progress: 100,
		Subject: "user:ana", Attribution: charge.SourceAudit, ChargeTo: charge.TargetUser, Review: charge.ReviewNone,
		Lines: []ledger.PricedLine{
			{Line: usage.Line{Tool: "0", Material: "PLA", MM: 33_500, Grams: 100, Source: usage.SourceOdometer},
				Priced: true, RuleID: rule.ID, MicrosPerGram: 25_000, CostMicros: 2_500_000, Currency: "EUR"},
			{Line: usage.Line{Tool: "1", Material: "PETG", MM: 3_000, Grams: 9.5, Source: usage.SourceOdometer}},
		},
	})
	settle(ledger.Settlement{
		Start: ledger.Start{JobID: "b", DeviceID: "p2", DeviceName: "Right", DisplayName: "vase.bgcode", CommandID: "cmd-b", Started: day.Add(2 * time.Hour)},
		Ended: day.Add(3 * time.Hour), Outcome: "failed", Progress: 30,
		Attribution: charge.SourceNone, ChargeTo: charge.TargetUser, Review: charge.ReviewPending,
	})

	if err = store.OpenJob(ctx, ledger.Start{JobID: "c", DeviceID: "p1", CommandID: "cmd-c", Started: day.Add(4 * time.Hour)}); err != nil {
		t.Fatal(err)
	}

	// The audit trail says the queue started b and c. Nobody is named for a.
	for _, command := range []string{"cmd-b", "cmd-c"} {
		if err = store.Authorized(ctx, command, "sink:queue"); err != nil {
			t.Fatal(err)
		}
	}

	handler := routes.New(store,
		fleet{{ID: "p1", Name: "Left", Connected: true}, {ID: "p2", Name: "Right"}},
		people,
		func() follow.Settings { return follow.Settings{Currency: "EUR", Policy: charge.PolicyReview} },
		// bo is in the Shop, and nobody else is in a group.
		func(_ context.Context, subject string) groups.Group {
			if subject == "user:bo" {
				return groups.Group{ID: 2, Name: "Shop"}
			}

			return groups.Group{}
		},
		nil,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	handler.PrincipalFrom(principal)

	return handler, store
}

// call makes a request as the operator.
func call(t *testing.T, h http.Handler, method, target, body string, into any) *httptest.ResponseRecorder {
	t.Helper()

	return callAs(t, h, operator, method, target, body, into)
}

// callAs makes the call the host would make for one caller: a person, or
// another extension under its own principal.
func callAs(t *testing.T, h http.Handler, who, method, target, body string, into any) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.Header.Set("Test-Principal", who)
	h.ServeHTTP(recorder, request)

	if into != nil {
		if err := json.Unmarshal(recorder.Body.Bytes(), into); err != nil {
			t.Fatalf("%s %s answered %d and not JSON: %v\n%s", method, target, recorder.Code, err, recorder.Body)
		}
	}

	return recorder
}

// refused checks a refusal by its code, which is what a client branches on.
func refused(t *testing.T, recorder *httptest.ResponseRecorder, status int, reason string) {
	t.Helper()

	var problem struct {
		Code string `json:"code"`
	}

	_ = json.Unmarshal(recorder.Body.Bytes(), &problem)

	if recorder.Code != status || !strings.HasSuffix(problem.Code, reason) ||
		!strings.HasPrefix(problem.Code, routes.Namespace) {
		t.Errorf("answered %d with code %q, want %d and %s", recorder.Code, problem.Code, status, reason)
	}
}

func TestStatusAndSummary(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, _ := served(t, db, nil)

		var status struct {
			Currency      string  `json:"currency"`
			FailedPolicy  string  `json:"failed_policy"`
			PriceRules    int     `json:"price_rules"`
			UnpricedGrams float64 `json:"unpriced_grams"`
			PendingReview int     `json:"pending_review"`
			Unassigned    int     `json:"unassigned_prints"`
		}

		call(t, h, http.MethodGet, "/status", "", &status)

		if status.Currency != "EUR" || status.FailedPolicy != "review" || status.PriceRules != 1 ||
			status.UnpricedGrams != 9.5 || status.PendingReview != 1 || status.Unassigned != 1 {
			t.Errorf("the status reads %+v", status)
		}

		var summary struct {
			By   string `json:"by"`
			Rows []struct {
				Key        string  `json:"key"`
				Prints     int     `json:"prints"`
				Grams      float64 `json:"grams"`
				CostMicros int64   `json:"cost_micros"`
			} `json:"rows"`
		}

		call(t, h, http.MethodGet, "/summary", "", &summary)

		if summary.By != "person" || len(summary.Rows) != 2 || summary.Rows[0].Key != "user:ana" ||
			summary.Rows[0].Grams != 109.5 || summary.Rows[0].CostMicros != 2_500_000 || summary.Rows[1].Key != "" {
			t.Errorf("the summary reads %+v", summary)
		}

		call(t, h, http.MethodGet, "/summary?by=printer&from=2026-12-01T10:30:00Z", "", &summary)

		if len(summary.Rows) != 1 || summary.Rows[0].Key != "p2" {
			t.Errorf("the summary by printer from 10:30 reads %+v", summary)
		}

		refused(t, call(t, h, http.MethodGet, "/summary?by=colour", "", nil), http.StatusBadRequest, "INVALID_REQUEST")
		refused(t, call(t, h, http.MethodGet, "/summary?from=yesterday", "", nil), http.StatusBadRequest, "INVALID_REQUEST")
		refused(t, call(t, h, http.MethodGet, "/nothing", "", nil), http.StatusNotFound, "ROUTE_NOT_FOUND")
	})
}

func TestJobsAreListedReadAndAdjusted(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, _ := served(t, db, nil)

		var page struct {
			Total int `json:"total"`
			Jobs  []struct {
				JobID      string  `json:"job_id"`
				Grams      float64 `json:"grams"`
				CostMicros int64   `json:"cost_micros"`
				Unpriced   bool    `json:"unpriced"`
			} `json:"jobs"`
		}

		call(t, h, http.MethodGet, "/jobs", "", &page)

		if page.Total != 2 || len(page.Jobs) != 2 || page.Jobs[0].JobID != "b" || page.Jobs[1].Grams != 109.5 ||
			page.Jobs[1].CostMicros != 2_500_000 || !page.Jobs[1].Unpriced {
			t.Errorf("the listing reads %+v", page)
		}

		call(t, h, http.MethodGet, "/jobs?open=true&limit=1", "", &page)

		if page.Total != 3 || len(page.Jobs) != 1 || page.Jobs[0].JobID != "c" {
			t.Errorf("the listing with the print on the bed reads %+v", page)
		}

		call(t, h, http.MethodGet, "/jobs?subject=", "", &page)

		if page.Total != 1 || page.Jobs[0].JobID != "b" {
			t.Errorf("nobody's prints read %+v", page)
		}

		var changed struct {
			Changed int `json:"changed"`
		}

		recorder := call(t, h, http.MethodPatch, "/jobs/b",
			`{"subject":"user:bo","charge_to":"overhead","resolve":true,"note":"nozzle clog"}`, &changed)
		if recorder.Code != http.StatusOK || changed.Changed != 3 {
			t.Fatalf("the change answered %d, %+v", recorder.Code, changed)
		}

		var detail struct {
			Job struct {
				Subject     string `json:"subject"`
				Attribution string `json:"attribution"`
				ChargeTo    string `json:"charge_to"`
				Review      string `json:"review"`
			} `json:"job"`
			Adjustments []struct {
				Field string `json:"field"`
				New   string `json:"new"`
				Note  string `json:"note"`
			} `json:"adjustments"`
		}

		call(t, h, http.MethodGet, "/jobs/b", "", &detail)

		if detail.Job.Subject != "user:bo" || detail.Job.Attribution != "manual" || detail.Job.ChargeTo != "overhead" ||
			detail.Job.Review != "resolved" || len(detail.Adjustments) != 3 || detail.Adjustments[0].Note != "nozzle clog" {
			t.Errorf("the changed print reads %+v", detail)
		}

		refused(t, call(t, h, http.MethodGet, "/jobs/zzz", "", nil), http.StatusNotFound, "JOB_NOT_FOUND")
		refused(t, call(t, h, http.MethodPatch, "/jobs/zzz", `{"resolve":true}`, nil), http.StatusNotFound, "JOB_NOT_FOUND")
		refused(t, call(t, h, http.MethodPatch, "/jobs/c", `{"subject":"user:bo"}`, nil), http.StatusConflict, "JOB_NOT_SETTLED")
		refused(t, call(t, h, http.MethodPatch, "/jobs/b", `{"charge_to":"nobody"}`, nil), http.StatusBadRequest, "INVALID_REQUEST")
		refused(t, call(t, h, http.MethodPatch, "/jobs/b", `{"owner":"user:bo"}`, nil), http.StatusBadRequest, "INVALID_REQUEST")
	})
}

func TestThePriceBookIsWrittenPerKilogram(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, _ := served(t, db, nil)

		var rule struct {
			ID            int64  `json:"id"`
			Type          string `json:"type"`
			MicrosPerGram int64  `json:"micros_per_gram"`
			MicrosPerKg   int64  `json:"micros_per_kg"`
		}

		// 32.00 per kilogram.
		recorder := call(t, h, http.MethodPost, "/prices", `{"type":" petg ","micros_per_kg":32000000}`, &rule)
		if recorder.Code != http.StatusCreated || rule.Type != "PETG" || rule.MicrosPerGram != 32_000 || rule.MicrosPerKg != 32_000_000 {
			t.Fatalf("the new rule answered %d, %+v", recorder.Code, rule)
		}

		var applied struct {
			Priced int `json:"priced"`
		}

		call(t, h, http.MethodPost, "/prices/apply", "", &applied)

		if applied.Priced != 1 {
			t.Errorf("%d lines were priced, want the one PETG line", applied.Priced)
		}

		var book struct {
			Currency string `json:"currency"`
			Rules    []struct {
				ID int64 `json:"id"`
			} `json:"rules"`
		}

		call(t, h, http.MethodGet, "/prices", "", &book)

		if book.Currency != "EUR" || len(book.Rules) != 2 || book.Rules[0].ID != rule.ID {
			t.Errorf("the book reads %+v", book)
		}

		if recorder = call(t, h, http.MethodDelete, "/prices/"+jsonNumber(rule.ID), "", nil); recorder.Code != http.StatusNoContent {
			t.Errorf("retiring the rule answered %d", recorder.Code)
		}

		refused(t, call(t, h, http.MethodDelete, "/prices/"+jsonNumber(rule.ID), "", nil), http.StatusNotFound, "RULE_NOT_FOUND")
		refused(t, call(t, h, http.MethodDelete, "/prices/abc", "", nil), http.StatusNotFound, "RULE_NOT_FOUND")
		refused(t, call(t, h, http.MethodPost, "/prices", `{"type":"PLA"}`, nil), http.StatusBadRequest, "INVALID_REQUEST")
		refused(t, call(t, h, http.MethodPost, "/prices", `{"type":"PLA","micros_per_kg":-1}`, nil), http.StatusBadRequest, "INVALID_REQUEST")
	})
}

func jsonNumber(n int64) string {
	b, _ := json.Marshal(n)

	return string(b)
}

func TestPrintersAndPeople(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := served(t, db, directory{people: []accessapi.Person{{Subject: "user:ana", Name: "Ana Ng", Kind: "user"}}})

		var owner struct {
			DefaultOwner string `json:"default_owner"`
		}

		call(t, h, http.MethodPut, "/printers/p2/owner", `{"subject":"user:lab"}`, &owner)

		var printers struct {
			Printers []struct {
				ID           string `json:"id"`
				DefaultOwner string `json:"default_owner"`
			} `json:"printers"`
		}

		call(t, h, http.MethodGet, "/printers", "", &printers)

		if owner.DefaultOwner != "user:lab" || len(printers.Printers) != 2 || printers.Printers[1].DefaultOwner != "user:lab" ||
			printers.Printers[0].DefaultOwner != "" {
			t.Errorf("the printers read %+v", printers)
		}

		var people struct {
			People []struct {
				Subject string `json:"subject"`
				Name    string `json:"name"`
			} `json:"people"`
		}

		call(t, h, http.MethodGet, "/people", "", &people)

		// The caller and the default owner, whom the module only knows by
		// subject, and the directory's person with their name.
		if len(people.People) != 3 || people.People[0].Subject != operator || people.People[1].Subject != "user:lab" ||
			people.People[2].Name != "Ana Ng" {
			t.Errorf("the people read %+v", people)
		}

		// A server that lists nobody still answers the people seen.
		quiet := routes.New(store, fleet{}, directory{err: errors.New("the server lists nobody")},
			func() follow.Settings { return follow.Settings{} }, nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
		quiet.PrincipalFrom(principal)

		call(t, quiet, http.MethodGet, "/people", "", &people)

		if len(people.People) != 3 {
			t.Errorf("without a directory the people read %+v", people)
		}
	})
}

func TestTheExportIsOneRowPerLine(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, _ := served(t, db, nil)

		recorder := call(t, h, http.MethodGet, "/export", "", nil)

		rows, err := csv.NewReader(recorder.Body).ReadAll()
		if err != nil || len(rows) != 4 {
			t.Fatalf("the export has %d rows, %v", len(rows), err)
		}

		if !strings.HasPrefix(recorder.Header().Get("Content-Type"), "text/csv") {
			t.Errorf("the export is %s", recorder.Header().Get("Content-Type"))
		}

		// The failed print with unknown usage, then the two lines of the other.
		if rows[1][0] != "b" || rows[1][9] != "" || rows[1][4] != "failed" {
			t.Errorf("the row of the print with unknown usage reads %v", rows[1])
		}

		pla := rows[2]
		if pla[0] != "a" || pla[2] != "Left" || pla[5] != "user:ana" || pla[10] != "PLA" || pla[13] != "100.00" ||
			pla[14] != "25.0000" || pla[15] != "2.5000" || pla[16] != "EUR" {
			t.Errorf("the PLA row reads %v", pla)
		}

		if petg := rows[3]; petg[10] != "PETG" || petg[14] != "" || petg[15] != "" {
			t.Errorf("the unpriced row reads %v", petg)
		}
	})
}

func TestAnExtensionClaimsOnlyThePrintsItStarted(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := served(t, db, nil)
		ctx := context.Background()

		const other = "sink:other"

		var claimed struct {
			Applied bool   `json:"applied"`
			Pending bool   `json:"pending"`
			JobID   string `json:"job_id"`
		}

		put := func(who, body string) *httptest.ResponseRecorder {
			return callAs(t, h, who, http.MethodPut, "/claims", body, nil)
		}

		// A caller the host named nobody for is refused.
		refused(t, put("", `{"subject":"user:bo","job_id":"b"}`), http.StatusForbidden, "CALLER_UNKNOWN")

		// The queue started b and c. Nobody else may say who they are for:
		// not another extension, and not a person, who has the page for it.
		for _, who := range []string{other, operator, "user:bo"} {
			for _, body := range []string{
				`{"subject":"user:bo","job_id":"b"}`,
				`{"subject":"user:bo","job_id":"c"}`,
				`{"subject":"user:bo","command_id":"cmd-b"}`,
				`{"subject":"user:bo","command_id":"cmd-c"}`,
			} {
				refused(t, put(who, body), http.StatusForbidden, "NOT_YOUR_PRINT")
			}
		}

		// Nobody is named for the start of a, so nobody may claim it, the
		// queue included.
		refused(t, put(queue, `{"subject":"user:bo","job_id":"a"}`), http.StatusForbidden, "NOT_YOUR_PRINT")

		if job, _ := store.Job(ctx, "b"); job.Subject != "" {
			t.Fatalf("a refused claim reassigned print b to %q", job.Subject)
		}

		// The other extension's claims on what is still to come wait, and
		// are never read for a print the queue started.
		for _, body := range []string{
			`{"subject":"user:eve","job_id":"x"}`,
			`{"subject":"user:eve","command_id":"cmd-9"}`,
			`{"subject":"user:eve","device_id":"p1"}`,
			`{"subject":"user:eve","device_id":"p2"}`,
		} {
			callAs(t, h, other, http.MethodPut, "/claims", body, &claimed)

			if claimed.Applied || !claimed.Pending {
				t.Errorf("%s answered %+v", body, claimed)
			}
		}

		// The queue's claim on the print it started, which ended attributed
		// to nobody, is used at once.
		callAs(t, h, queue, http.MethodPut, "/claims", `{"subject":"user:bo","job_id":"b"}`, &claimed)

		if !claimed.Applied || claimed.Pending || claimed.JobID != "b" {
			t.Fatalf("the claim on a settled print answered %+v", claimed)
		}

		job, _ := store.Job(ctx, "b")
		if job.Subject != "user:bo" || job.Attribution != charge.SourceExtension {
			t.Errorf("the claimed print reads %s, %s", job.Subject, job.Attribution)
		}

		// Its print on the bed, a command not seen yet and a printer: each waits.
		for _, body := range []string{
			`{"subject":"user:bo","job_id":"c"}`,
			`{"subject":"user:cy","command_id":"cmd-9"}`,
			`{"subject":"user:di","device_id":"p2"}`,
		} {
			callAs(t, h, queue, http.MethodPut, "/claims", body, &claimed)

			if claimed.Applied || !claimed.Pending {
				t.Errorf("%s answered %+v", body, claimed)
			}
		}

		at := day.Add(25 * time.Hour)

		// Each print is given the claim of whoever started it, and no other.
		for _, c := range []struct{ job, command, device, by, want string }{
			{"n", "", "p1", "", ""},
			{"n", "", "p1", "user:ana", ""},
			{"c", "", "p1", queue, "user:bo"},
			{"x", "cmd-9", "p9", queue, "user:cy"},
			{"x", "cmd-9", "p9", other, "user:eve"},
			{"y", "", "p2", queue, "user:di"},
			{"z", "", "p2", queue, ""},
			{"z", "", "p2", other, "user:eve"},
		} {
			got, err := store.TakeClaim(ctx, c.job, c.command, c.device, c.by, at.Add(-time.Hour), at)
			if err != nil || got != c.want {
				t.Errorf("the claim for %s started by %q is %q, %v; want %q", c.job, c.by, got, err, c.want)
			}
		}

		refused(t, put(queue, `{"subject":"sink:queue","job_id":"b"}`), http.StatusBadRequest, "INVALID_REQUEST")
		refused(t, put(queue, `{"subject":"user:bo"}`), http.StatusBadRequest, "INVALID_REQUEST")
		refused(t, put(queue, `{"subject":"user:bo","job_id":"b","device_id":"p1"}`), http.StatusBadRequest, "INVALID_REQUEST")
	})
}

func TestAPrintsFilamentIsNamedThroughTheRoute(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := served(t, db, nil)

		if _, err := store.AddRule(context.Background(), pricing.Rule{Type: "PETG", Brand: "Polymaker", Color: "White", MicrosPerGram: 15_730}, ""); err != nil {
			t.Fatal(err)
		}

		job, _ := store.Job(context.Background(), "a")
		petg := jsonNumber(job.Lines[1].ID)

		var named struct {
			CostMicros int64 `json:"cost_micros"`
			Unpriced   bool  `json:"unpriced"`
			Lines      []struct {
				ID     int64  `json:"id"`
				Brand  string `json:"brand"`
				Color  string `json:"color"`
				Priced bool   `json:"priced"`
			} `json:"lines"`
		}

		rec := call(t, h, http.MethodPut, "/jobs/a/lines/"+petg+"/material", `{"brand":" Polymaker ","color":"White"}`, &named)
		if rec.Code != http.StatusOK || named.Unpriced || named.Lines[1].Brand != "Polymaker" || named.Lines[1].Color != "White" || !named.Lines[1].Priced ||
			named.CostMicros != 2_500_000+pricing.Cost(9.5, 15_730) {
			t.Fatalf("naming the filament answered %d, %+v", rec.Code, named)
		}

		refused(t, call(t, h, http.MethodPut, "/jobs/a/lines/9999/material", `{"brand":"x"}`, nil), http.StatusNotFound, "LINE_NOT_FOUND")
		refused(t, call(t, h, http.MethodPut, "/jobs/a/lines/abc/material", `{"brand":"x"}`, nil), http.StatusNotFound, "LINE_NOT_FOUND")
		refused(t, call(t, h, http.MethodPut, "/jobs/zzz/lines/"+petg+"/material", `{"brand":"x"}`, nil), http.StatusNotFound, "JOB_NOT_FOUND")
		refused(t, call(t, h, http.MethodPut, "/jobs/c/lines/"+petg+"/material", `{"brand":"x"}`, nil), http.StatusConflict, "JOB_NOT_SETTLED")
	})
}

func TestPrintsAreCountedUnderGroups(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, _ := served(t, db, nil)

		type summary struct {
			Rows []struct {
				Key    string `json:"key"`
				Prints int    `json:"prints"`
			} `json:"rows"`
		}

		var by summary

		// Nothing is under a group yet: both prints were entered without one.
		call(t, h, http.MethodGet, "/summary?by=group", "", &by)

		if len(by.Rows) != 1 || by.Rows[0].Key != "" || by.Rows[0].Prints != 2 {
			t.Fatalf("before any group the summary reads %+v", by.Rows)
		}

		// The print reassigned to bo takes bo's group with it.
		call(t, h, http.MethodPatch, "/jobs/b", `{"subject":"user:bo"}`, nil)

		var detail struct {
			Job struct {
				GroupName string `json:"group_name"`
			} `json:"job"`
		}

		call(t, h, http.MethodGet, "/jobs/b", "", &detail)

		if detail.Job.GroupName != "Shop" {
			t.Errorf("the reassigned print is under %q", detail.Job.GroupName)
		}

		// ana has no group, so a refresh stamps nothing of hers.
		var refreshed struct {
			Stamped int `json:"stamped"`
		}

		call(t, h, http.MethodPost, "/groups/refresh", "", &refreshed)

		if refreshed.Stamped != 0 {
			t.Errorf("the refresh stamped %d prints", refreshed.Stamped)
		}

		by = summary{}
		call(t, h, http.MethodGet, "/summary?by=group", "", &by)

		rows := map[string]int{}
		for _, row := range by.Rows {
			rows[row.Key] = row.Prints
		}

		if len(rows) != 2 || rows["Shop"] != 1 || rows[""] != 1 {
			t.Errorf("the summary by group reads %+v", by.Rows)
		}
	})
}

// gate is the host's answer to what a person may do: admin operates this
// kind of module and may configure it, lee operates it, and nobody else
// does either.
type gate struct{}

func (gate) Check(_ context.Context, p accessapi.CheckParams) (accessapi.Decision, error) {
	if p.ObjectType != "resource_kind" || p.ObjectID != "sink" {
		return accessapi.Decision{}, errors.New("an unexpected question")
	}

	switch p.Action {
	case "operate_resource":
		// lee operates the module and is no administrator of the server.
		return accessapi.Decision{Allowed: p.Subject == "user:admin" || p.Subject == "user:lee"}, nil
	case "configure_resource":
		return accessapi.Decision{Allowed: p.Subject == "user:admin"}, nil
	}

	return accessapi.Decision{}, errors.New("an unexpected question")
}

// as makes the call the host would make for one person.
func as(t *testing.T, h http.Handler, who, target string, into any) *httptest.ResponseRecorder {
	t.Helper()

	return callAs(t, h, who, http.MethodGet, target, "", into)
}

func TestAPersonSeesTheirOwnPrintsAndAnAdministratorSeesAll(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		_, store := served(t, db, nil)
		h := routes.New(store, fleet{{ID: "p1", Name: "Left"}}, nil,
			func() follow.Settings { return follow.Settings{Currency: "EUR"} }, nil, gate{},
			slog.New(slog.NewTextHandler(io.Discard, nil)))
		h.PrincipalFrom(principal)

		if err := store.SetPrinterDefault(context.Background(), "p1", "user:lab", "user:admin"); err != nil {
			t.Fatal(err)
		}

		type listing struct {
			Total int `json:"total"`
			Jobs  []struct {
				JobID string `json:"job_id"`
			} `json:"jobs"`
		}

		var all, hers, his listing

		as(t, h, "user:admin", "/jobs", &all)
		as(t, h, "user:ana", "/jobs", &hers)
		// A person cannot widen their view by asking for somebody else.
		as(t, h, "user:bo", "/jobs?subject=user:ana", &his)

		if all.Total != 2 || hers.Total != 1 || hers.Jobs[0].JobID != "a" || his.Total != 0 {
			t.Fatalf("admin sees %d, ana %d, bo %d", all.Total, hers.Total, his.Total)
		}

		var summary struct {
			Rows []struct {
				Key string `json:"key"`
			} `json:"rows"`
		}

		as(t, h, "user:ana", "/summary", &summary)

		if len(summary.Rows) != 1 || summary.Rows[0].Key != "user:ana" {
			t.Errorf("ana's summary reads %+v", summary.Rows)
		}

		if rec := as(t, h, "user:ana", "/jobs/a", nil); rec.Code != http.StatusOK {
			t.Errorf("ana reading her own print answered %d", rec.Code)
		}

		refused(t, as(t, h, "user:bo", "/jobs/a", nil), http.StatusNotFound, "JOB_NOT_FOUND")

		var status struct {
			SeesAll    bool `json:"sees_all"`
			Unassigned int  `json:"unassigned_prints"`
		}

		as(t, h, "user:ana", "/status", &status)

		if status.SeesAll || status.Unassigned != 0 {
			t.Errorf("ana's status reads %+v", status)
		}

		as(t, h, "user:admin", "/status", &status)

		if !status.SeesAll || status.Unassigned != 1 {
			t.Errorf("the administrator's status reads %+v", status)
		}

		var people struct {
			People []struct {
				Subject string `json:"subject"`
			} `json:"people"`
		}

		as(t, h, "user:ana", "/people", &people)

		if len(people.People) != 1 || people.People[0].Subject != "user:ana" {
			t.Errorf("ana is told of %+v", people.People)
		}

		var printers struct {
			Printers []struct {
				DefaultOwner string `json:"default_owner"`
			} `json:"printers"`
		}

		as(t, h, "user:ana", "/printers", &printers)

		if len(printers.Printers) != 1 || printers.Printers[0].DefaultOwner != "" {
			t.Errorf("ana is told the printers' owners: %+v", printers.Printers)
		}

		rows, err := csv.NewReader(as(t, h, "user:ana", "/export", nil).Body).ReadAll()
		if err != nil || len(rows) != 3 {
			t.Errorf("ana's export has %d rows, %v; want the heading and her two lines", len(rows), err)
		}
	})
}

// held is the spool extension's filaments.
type held struct{ there bool }

func (h held) Source() string { return spools.Source }

func (h held) Filaments(context.Context) ([]spools.Filament, bool) {
	if !h.there {
		return nil, false
	}

	return []spools.Filament{{UUID: "f-1", Brand: "Polymaker", Name: "PETG", Type: "PETG", ColorRGBA: "#F8FAF8"}}, true
}

// shelf is another extension that keeps spools.
type shelf struct{}

func (shelf) Source() string { return "shelf" }

func (shelf) Filaments(context.Context) ([]spools.Filament, bool) {
	return []spools.Filament{{UUID: "f-9", Brand: "Prusament", Name: "PLA", Type: "PLA"}}, true
}

func TestAPriceIsWrittenForAFilamentTheSpoolExtensionHolds(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		plain, store := served(t, db, nil)

		var listing struct {
			Available bool   `json:"available"`
			Source    string `json:"source"`
			Filaments []struct {
				UUID  string `json:"uuid"`
				Color string `json:"color"`
			} `json:"filaments"`
		}

		// Without the spool extension there is nothing to pick from.
		call(t, plain, http.MethodGet, "/filaments", "", &listing)

		if listing.Available || len(listing.Filaments) != 0 {
			t.Fatalf("without the extension the filaments read %+v", listing)
		}

		h := routes.New(store, fleet{}, nil, func() follow.Settings { return follow.Settings{Currency: "EUR"} }, nil, nil,
			slog.New(slog.NewTextHandler(io.Discard, nil))).WithFilaments(held{there: true})
		h.PrincipalFrom(principal)

		call(t, h, http.MethodGet, "/filaments", "", &listing)

		if !listing.Available || listing.Source != "spool-sync" || len(listing.Filaments) != 1 || listing.Filaments[0].Color != "#F8FAF8" {
			t.Fatalf("the filaments read %+v", listing)
		}

		// Where the first extension is not there, the next one that keeps
		// spools is listed, under its own name.
		next := routes.New(store, fleet{}, nil, func() follow.Settings { return follow.Settings{Currency: "EUR"} }, nil, nil,
			slog.New(slog.NewTextHandler(io.Discard, nil))).WithFilaments(held{}, nil, shelf{})
		next.PrincipalFrom(principal)

		call(t, next, http.MethodGet, "/filaments", "", &listing)

		if !listing.Available || listing.Source != "shelf" || len(listing.Filaments) != 1 || listing.Filaments[0].UUID != "f-9" {
			t.Fatalf("the next extension's filaments read %+v", listing)
		}

		var rule struct {
			MaterialUUID   string `json:"material_uuid"`
			Color          string `json:"color"`
			FilamentSource string `json:"filament_source"`
			MicrosPerGram  int64  `json:"micros_per_gram"`
		}

		rec := call(t, h, http.MethodPost, "/prices",
			`{"material_uuid":"f-1","brand":"Polymaker","name":"PETG","color":"#F8FAF8","type":"petg","filament_source":"spool-sync","micros_per_kg":15730000}`, &rule)
		if rec.Code != http.StatusCreated || rule.MaterialUUID != "f-1" || rule.Color != "#F8FAF8" ||
			rule.FilamentSource != "spool-sync" || rule.MicrosPerGram != 15_730 {
			t.Fatalf("the rule answered %d, %+v", rec.Code, rule)
		}

		// The PETG line of print a has no price: its type is what to write one for.
		var status struct {
			UnpricedTypes []string `json:"unpriced_types"`
		}

		call(t, h, http.MethodGet, "/status", "", &status)

		if len(status.UnpricedTypes) != 1 || status.UnpricedTypes[0] != "PETG" {
			t.Errorf("the unpriced types read %v", status.UnpricedTypes)
		}
	})
}

// stocked is an extension that keeps spools, under the name given.
type stocked struct {
	source string
	holds  []spools.Filament
}

func (s stocked) Source() string { return s.source }

func (s stocked) Filaments(context.Context) ([]spools.Filament, bool) { return s.holds, true }

// TestEveryExtensionThatKeepsSpoolsIsListedAndPricedOnItsOwn: three are
// installed and each holds the same filament under the same id. All three
// are offered, each price is kept beside the others, and a line is priced
// by the price of the extension its filament is said to be kept in.
func TestEveryExtensionThatKeepsSpoolsIsListedAndPricedOnItsOwn(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		_, store := served(t, db, nil)

		same := spools.Filament{UUID: "same", Brand: "Prusament", Name: "Galaxy Black", Type: "PLA", ColorRGBA: "#101014"}
		spool := same
		spool.UUID, spool.SpoolID = "7", "7"

		h := routes.New(store, fleet{}, nil, func() follow.Settings { return follow.Settings{Currency: "EUR"} }, nil, nil,
			slog.New(slog.NewTextHandler(io.Discard, nil))).WithFilaments(
			stocked{source: "spool-sync", holds: []spools.Filament{same}},
			held{}, // one that is not installed is passed over
			stocked{source: "materials", holds: []spools.Filament{same}},
			stocked{source: "filament-hub", holds: []spools.Filament{same, spool}},
		)
		h.PrincipalFrom(principal)

		var listing struct {
			Available bool     `json:"available"`
			Source    string   `json:"source"`
			Sources   []string `json:"sources"`
			Filaments []struct {
				UUID    string `json:"uuid"`
				Source  string `json:"source"`
				SpoolID string `json:"spool_id"`
			} `json:"filaments"`
		}

		call(t, h, http.MethodGet, "/filaments", "", &listing)

		if !listing.Available || listing.Source != "spool-sync" ||
			!slices.Equal(listing.Sources, []string{"spool-sync", "materials", "filament-hub"}) || len(listing.Filaments) != 4 {
			t.Fatalf("the filaments read %+v", listing)
		}

		for i, want := range []string{"spool-sync", "materials", "filament-hub", "filament-hub"} {
			if listing.Filaments[i].Source != want {
				t.Errorf("filament %d is kept in %q, want %q", i, listing.Filaments[i].Source, want)
			}
		}

		if listing.Filaments[3].SpoolID != "7" || listing.Filaments[0].SpoolID != "" {
			t.Errorf("the spools read %+v", listing.Filaments)
		}

		// One price for the filament in each, and no price retires another.
		ids := map[string]int64{}

		for source, micros := range map[string]string{"spool-sync": "31000000", "materials": "32000000", "filament-hub": "33000000"} {
			var rule struct {
				ID             int64  `json:"id"`
				FilamentSource string `json:"filament_source"`
			}

			rec := call(t, h, http.MethodPost, "/prices",
				`{"material_uuid":"same","brand":"Prusament","name":"Galaxy Black","type":"PLA","filament_source":"`+source+
					`","micros_per_kg":`+micros+`}`, &rule)
			if rec.Code != http.StatusCreated || rule.FilamentSource != source {
				t.Fatalf("the price for %s answered %d, %+v", source, rec.Code, rule)
			}

			ids[source] = rule.ID
		}

		var book struct {
			Rules []struct {
				MaterialUUID   string `json:"material_uuid"`
				FilamentSource string `json:"filament_source"`
			} `json:"rules"`
		}

		call(t, h, http.MethodGet, "/prices", "", &book)

		kept := map[string]bool{}

		for _, r := range book.Rules {
			if r.MaterialUUID == "same" {
				kept[r.FilamentSource] = true
			}
		}

		if len(kept) != 3 {
			t.Fatalf("the prices in force for the filament are kept in %v", kept)
		}

		// A person says which filament a line was, picking the price of
		// one extension: the line takes that price, and says where.
		var job struct {
			Jobs []struct {
				JobID string `json:"job_id"`
				Lines []struct {
					ID             int64  `json:"id"`
					Material       string `json:"material"`
					RuleID         int64  `json:"rule_id"`
					FilamentSource string `json:"filament_source"`
				} `json:"lines"`
			} `json:"jobs"`
		}

		call(t, h, http.MethodGet, "/jobs", "", &job)

		jobID, lineID := "", int64(0)

		for _, j := range job.Jobs {
			for _, l := range j.Lines {
				if l.Material == "PLA" && lineID == 0 {
					jobID, lineID = j.JobID, l.ID
				}
			}
		}

		if lineID == 0 {
			t.Fatal("no PLA line to name")
		}

		for _, source := range []string{"materials", "filament-hub", "spool-sync"} {
			rec := call(t, h, http.MethodPut, "/jobs/"+jobID+"/lines/"+strconv.FormatInt(lineID, 10)+"/material",
				`{"material_uuid":"same","brand":"Prusament","name":"Galaxy Black","filament_source":"`+source+`"}`, nil)
			if rec.Code >= http.StatusBadRequest {
				t.Fatalf("naming the line for %s answered %d: %s", source, rec.Code, rec.Body)
			}

			call(t, h, http.MethodGet, "/jobs", "", &job)

			for _, j := range job.Jobs {
				for _, l := range j.Lines {
					if l.ID == lineID && (l.RuleID != ids[source] || l.FilamentSource != source) {
						t.Errorf("named for %s the line reads %+v, want rule %d", source, l, ids[source])
					}
				}
			}
		}
	})
}

// TestAPriceCarriesANoteThatTellsOneFilamentFromAnother: two filaments of one
// maker and product read the same by their names. The note is shown on the
// rule and on the lines it priced, stays when the price changes, and changes
// no cost.
func TestAPriceCarriesANoteThatTellsOneFilamentFromAnother(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, _ := served(t, db, nil)

		type rule struct {
			ID   int64  `json:"id"`
			Note string `json:"note"`
			Type string `json:"type"`
		}

		var added rule

		call(t, h, http.MethodPost, "/prices", `{"type":"PETG","micros_per_kg":30000000,"note":" Galaxy Black "}`, &added)

		if added.Note != "Galaxy Black" {
			t.Fatalf("the rule was added with the note %q", added.Note)
		}

		// The line of print a that nothing priced is priced by it, and reads its note.
		call(t, h, http.MethodPost, "/prices/apply", "", nil)

		noteOf := func() (string, int64) {
			var detail struct {
				Job struct {
					Lines []struct {
						Tool string `json:"tool"`
						Note string `json:"note"`
						Cost int64  `json:"cost_micros"`
					} `json:"lines"`
				} `json:"job"`
			}

			call(t, h, http.MethodGet, "/jobs/a", "", &detail)

			for _, l := range detail.Job.Lines {
				if l.Tool == "1" {
					return l.Note, l.Cost
				}
			}

			return "", 0
		}

		note, cost := noteOf()
		if note != "Galaxy Black" || cost == 0 {
			t.Fatalf("the line reads the note %q and costs %d", note, cost)
		}

		// The note is rewritten without a new rule, and the cost stays.
		if rec := call(t, h, http.MethodPatch, "/prices/"+strconv.FormatInt(added.ID, 10), `{"note":"Jet Black"}`, nil); rec.Code != http.StatusOK {
			t.Fatalf("writing the note answered %d: %s", rec.Code, rec.Body)
		}

		if again, same := noteOf(); again != "Jet Black" || same != cost {
			t.Errorf("after the note changed the line reads %q and costs %d, was %d", again, same, cost)
		}

		// A new price for the same filament keeps the note.
		var replaced rule

		call(t, h, http.MethodPost, "/prices", `{"type":"PETG","micros_per_kg":40000000}`, &replaced)

		if replaced.ID == added.ID || replaced.Note != "Jet Black" {
			t.Errorf("the rule that replaced it reads %+v", replaced)
		}

		// The export carries it in the column named for it, before the
		// electricity of a print.
		rows, err := csv.NewReader(call(t, h, http.MethodGet, "/export", "", nil).Body).ReadAll()
		if err != nil {
			t.Fatal(err)
		}

		found := false
		column := slices.Index(rows[0], "note")

		for _, row := range rows[1:] {
			found = found || (column >= 0 && row[column] == "Jet Black")
		}

		if tail := rows[0][column+1:]; column < 0 || !found || !slices.Equal(tail, []string{"energy_wh", "energy_cost", "energy_currency", "named_by", "filament_source"}) {
			t.Errorf("the export's note is in column %d, found %v, and after it come %v", column, found, rows[0][column+1:])
		}

		refused(t, call(t, h, http.MethodPatch, "/prices/9999", `{"note":"x"}`, nil), http.StatusNotFound, "RULE_NOT_FOUND")
		refused(t, call(t, h, http.MethodPatch, "/prices/"+strconv.FormatInt(added.ID, 10),
			`{"note":"`+strings.Repeat("n", 101)+`"}`, nil), http.StatusBadRequest, "INVALID_REQUEST")
		refused(t, call(t, h, http.MethodPost, "/prices", `{"type":"PLA","micros_per_kg":30000000,"note":"a\nb"}`, nil),
			http.StatusBadRequest, "INVALID_REQUEST")
	})
}

// TestAPrintsElectricityIsShownAndCounted: print a was measured and priced in
// the ledger's currency, print b under another label, and both count.
func TestAPrintsElectricityIsShownAndCounted(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := served(t, db, nil)
		ctx := context.Background()

		for _, e := range []ledger.Energy{
			{JobID: "a", Wh: 412.5, MeteredS: 3590, Priced: true, CostMicros: 61_900, Currency: "eur", Source: "power-control"},
			{JobID: "b", Wh: 80, MeteredS: 900, Priced: true, CostMicros: 12_000, Currency: "USD", Source: "power-control"},
		} {
			if kept, err := store.PutEnergy(ctx, e); err != nil || !kept {
				t.Fatalf("PutEnergy(%s) = %v, %v", e.JobID, kept, err)
			}
		}

		type energy struct {
			Wh         float64 `json:"wh"`
			MeteredS   int64   `json:"metered_s"`
			CostMicros *int64  `json:"cost_micros"`
			Currency   string  `json:"currency"`
			Counted    bool    `json:"counted"`
			Source     string  `json:"source"`
		}

		var listing struct {
			Jobs []struct {
				JobID       string  `json:"job_id"`
				CostMicros  int64   `json:"cost_micros"`
				TotalMicros int64   `json:"total_cost_micros"`
				Energy      *energy `json:"energy"`
			} `json:"jobs"`
		}

		call(t, h, http.MethodGet, "/jobs", "", &listing)

		for _, j := range listing.Jobs {
			switch j.JobID {
			case "a":
				if j.Energy == nil || j.Energy.Wh != 412.5 || !j.Energy.Counted || j.Energy.CostMicros == nil ||
					j.Energy.Source != "power-control" || j.CostMicros != 2_500_000 || j.TotalMicros != 2_561_900 {
					t.Errorf("print a reads %+v, energy %+v", j, j.Energy)
				}
			case "b":
				// Counted too, and the label says it was priced elsewhere.
				if j.Energy == nil || !j.Energy.Counted || j.Energy.Currency != "USD" || j.TotalMicros != j.CostMicros+12_000 {
					t.Errorf("print b reads %+v, energy %+v", j, j.Energy)
				}
			default:
				if j.Energy != nil || j.TotalMicros != j.CostMicros {
					t.Errorf("print %s reads %+v", j.JobID, j)
				}
			}
		}

		if len(listing.Jobs) < 2 {
			t.Fatalf("%d prints were listed", len(listing.Jobs))
		}

		var one struct {
			Job struct {
				Energy *energy `json:"energy"`
			} `json:"job"`
		}

		call(t, h, http.MethodGet, "/jobs/a", "", &one)

		if one.Job.Energy == nil || !one.Job.Energy.Counted {
			t.Errorf("print a alone reads %+v", one.Job.Energy)
		}

		var summary struct {
			Rows []struct {
				Key              string  `json:"key"`
				CostMicros       int64   `json:"cost_micros"`
				Metered          int     `json:"metered_prints"`
				EnergyWh         float64 `json:"energy_wh"`
				EnergyCostMicros int64   `json:"energy_cost_micros"`
				TotalMicros      int64   `json:"total_cost_micros"`
			} `json:"rows"`
		}

		call(t, h, http.MethodGet, "/summary?by=printer", "", &summary)

		for _, r := range summary.Rows {
			switch r.Key {
			case "p1":
				if r.Metered != 1 || r.EnergyWh != 412.5 || r.EnergyCostMicros != 61_900 || r.TotalMicros != r.CostMicros+61_900 {
					t.Errorf("the left printer reads %+v", r)
				}
			case "p2":
				if r.Metered != 1 || r.EnergyWh != 80 || r.EnergyCostMicros != 12_000 || r.TotalMicros != r.CostMicros+12_000 {
					t.Errorf("the right printer reads %+v", r)
				}
			}
		}

		rows, err := csv.NewReader(call(t, h, http.MethodGet, "/export", "", nil).Body).ReadAll()
		if err != nil {
			t.Fatal(err)
		}

		wh, cost := slices.Index(rows[0], "energy_wh"), slices.Index(rows[0], "energy_cost")
		job := slices.Index(rows[0], "job_id")
		first := map[string]bool{}

		for _, row := range rows[1:] {
			switch {
			case row[job] == "a" && !first["a"]:
				// On the first row of a print, and nowhere else.
				if row[wh] != "412.500" || row[cost] != "0.0619" || row[cost+1] != "eur" {
					t.Errorf("print a's first row reads %v", row[wh:])
				}
			case row[job] == "a":
				if row[wh] != "" || row[cost] != "" {
					t.Errorf("print a's second row reads %v", row[wh:])
				}
			case row[job] == "b":
				if row[wh] != "80.000" || row[cost] != "0.0120" || row[cost+1] != "USD" {
					t.Errorf("print b's row reads %v", row[wh:])
				}
			}

			first[row[job]] = true
		}

		if !first["a"] || !first["b"] {
			t.Errorf("the export holds %v", first)
		}
	})
}
