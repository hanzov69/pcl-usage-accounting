package routes_test

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/accessapi"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/dbtest"
	"github.com/hanzov69/pcl-usage-accounting/internal/follow"
	"github.com/hanzov69/pcl-usage-accounting/internal/groups"
	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
	"github.com/hanzov69/pcl-usage-accounting/internal/routes"
	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

// queue is another extension, as the host names one that calls.
const queue = "sink:queue"

// gated is the routes of served behind the host's answer to who operates
// the module: admin does, and nobody else. The spool extension holds one
// filament, and eve is in a group named as the overhead's own key.
func gated(t *testing.T, db *sql.DB) (*routes.Routes, *ledger.Store) {
	t.Helper()

	_, store := served(t, db, nil)

	h := routes.New(store,
		fleet{{ID: "p1", Name: "Left", Connected: true}, {ID: "p2", Name: "Right"}}, nil,
		func() follow.Settings { return follow.Settings{Currency: "EUR"} },
		func(_ context.Context, subject string) groups.Group {
			if subject == "user:eve" {
				return groups.Group{ID: 9, Name: "#overhead"}
			}

			return groups.Group{}
		},
		gate{}, slog.New(slog.NewTextHandler(io.Discard, nil))).WithFilaments(held{there: true})
	h.PrincipalFrom(principal)

	return h, store
}

// changes is every route of openapi.json that is not a GET, with a value
// in each place of its path.
func changes(t *testing.T) [][2]string {
	t.Helper()

	document, err := os.ReadFile("../../openapi.json")
	if err != nil {
		t.Fatal(err)
	}

	var described struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}

	if err = json.Unmarshal(document, &described); err != nil {
		t.Fatal(err)
	}

	var out [][2]string

	for path, operations := range described.Paths {
		for method := range operations {
			if method == "get" {
				continue
			}

			path = strings.NewReplacer("{id}", "a", "{line}", "1").Replace(path)
			out = append(out, [2]string{strings.ToUpper(method), path})
		}
	}

	if len(out) < 7 {
		t.Fatalf("openapi.json describes %d changes, fewer than the module serves", len(out))
	}

	return out
}

// TestOnlyAPersonWhoOperatesChangesTheLedger: the host asks nothing of
// another extension, which may then call any route as itself. Every change
// but a claim is refused to it, to a person who does not operate the module,
// and to a caller the host named nobody for.
func TestOnlyAPersonWhoOperatesChangesTheLedger(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := gated(t, db)
		ctx := context.Background()

		before, err := store.Rules(ctx, true)
		if err != nil {
			t.Fatal(err)
		}

		for _, change := range changes(t) {
			method, path := change[0], change[1]
			if method+" "+path == "PUT /claims" {
				continue
			}

			// A body each route would take, were the caller allowed.
			body := `{"subject":"user:bo","micros_per_kg":1000000,"type":"PLA"}`

			for who, code := range map[string]string{
				queue: "PEOPLE_ONLY", "": "PEOPLE_ONLY", "device:p1": "PEOPLE_ONLY", "user:": "OPERATOR_ONLY",
				"user:ana": "OPERATOR_ONLY",
			} {
				refused(t, callAs(t, h, who, method, path, body, nil), http.StatusForbidden, code)
			}
		}

		// Nothing was written: the book, the print and the printer are as
		// they were.
		after, _ := store.Rules(ctx, true)
		job, _ := store.Job(ctx, "a")
		owner, _ := store.PrinterDefault(ctx, "a")

		if len(after) != len(before) || job.Subject != "user:ana" || owner != "" {
			t.Errorf("a refused change was made: %d rules, print a is %q, the owner is %q", len(after), job.Subject, owner)
		}

		// The operator is served, and so is the queue's claim.
		if rec := callAs(t, h, operator, http.MethodPost, "/prices/apply", "", nil); rec.Code != http.StatusOK {
			t.Errorf("the operator's change answered %d", rec.Code)
		}

		if rec := callAs(t, h, queue, http.MethodPut, "/claims", `{"subject":"user:bo","device_id":"p1"}`, nil); rec.Code != http.StatusOK {
			t.Errorf("the queue's claim answered %d: %s", rec.Code, rec.Body)
		}
	})
}

// TestACallerNobodyVouchesForIsShownNothing: a request with no principal did
// not come through the host. It used to read as an administrator's.
func TestACallerNobodyVouchesForIsShownNothing(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		open, _ := served(t, db, nil)
		behind, _ := gated(t, db)

		for name, h := range map[string]http.Handler{"with no gate": open, "behind the gate": behind} {
			var page struct {
				Total int `json:"total"`
			}

			callAs(t, h, "", http.MethodGet, "/jobs?open=true", "", &page)

			var summary struct {
				Rows []json.RawMessage `json:"rows"`
			}

			callAs(t, h, "", http.MethodGet, "/summary", "", &summary)

			var status struct {
				SeesAll    bool `json:"sees_all"`
				Unassigned int  `json:"unassigned_prints"`
			}

			callAs(t, h, "", http.MethodGet, "/status", "", &status)

			var people struct {
				People []json.RawMessage `json:"people"`
			}

			callAs(t, h, "", http.MethodGet, "/people", "", &people)

			var printers struct {
				Printers []json.RawMessage `json:"printers"`
			}

			callAs(t, h, "", http.MethodGet, "/printers", "", &printers)

			rows, err := csv.NewReader(callAs(t, h, "", http.MethodGet, "/export", "", nil).Body).ReadAll()

			if page.Total != 0 || len(summary.Rows) != 0 || status.SeesAll || status.Unassigned != 0 ||
				len(people.People) != 0 || len(printers.Printers) != 0 || err != nil || len(rows) != 1 {
				t.Errorf("%s a caller with no name is shown %d prints, %d summary rows, status %+v, %d people, %d printers, %d export rows",
					name, page.Total, len(summary.Rows), status, len(people.People), len(printers.Printers), len(rows))
			}

			// Print b is attributed to nobody, which is not the same as being
			// this caller's.
			refused(t, callAs(t, h, "", http.MethodGet, "/jobs/b", "", nil), http.StatusNotFound, "JOB_NOT_FOUND")
		}
	})
}

// TestAClaimIsHeldToAShapeAndANumber: a claim is the one thing another
// extension may write, so it can name only a person the host could have
// named and a print by an id, it lists nobody among the people until it is
// used, and only so many wait at once.
func TestAClaimIsHeldToAShapeAndANumber(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := gated(t, db)
		ctx := context.Background()

		for _, body := range []string{
			`{"subject":"user:","job_id":"b"}`,
			`{"subject":"user:Ana","job_id":"b"}`,
			`{"subject":"user:a b","job_id":"b"}`,
			`{"subject":"user:-ana","job_id":"b"}`,
			`{"subject":"user:` + strings.Repeat("a", 64) + `","job_id":"b"}`,
			`{"subject":"#overhead","job_id":"b"}`,
			`{"subject":"user:an\u0000a","job_id":"b"}`,
			`{"subject":"user:bo","job_id":"` + strings.Repeat("j", 129) + `"}`,
			`{"subject":"user:bo","command_id":"a b"}`,
			`{"subject":"user:bo","device_id":"=cmd|x"}`,
		} {
			refused(t, callAs(t, h, queue, http.MethodPut, "/claims", body, nil), http.StatusBadRequest, "INVALID_REQUEST")
		}

		listed := func(subject string) bool {
			people, err := store.People(ctx)
			if err != nil {
				t.Fatal(err)
			}

			for _, p := range people {
				if p.Subject == subject {
					return true
				}
			}

			return false
		}

		var claimed struct {
			Applied bool `json:"applied"`
			Pending bool `json:"pending"`
		}

		// A claim that waits names nobody the ledger has to know.
		callAs(t, h, queue, http.MethodPut, "/claims", `{"subject":"user:cy","device_id":"p1"}`, &claimed)

		if !claimed.Pending || listed("user:cy") {
			t.Errorf("the waiting claim answered %+v, and user:cy is listed: %v", claimed, listed("user:cy"))
		}

		// One that is used on a print does.
		callAs(t, h, queue, http.MethodPut, "/claims", `{"subject":"user:di","job_id":"b"}`, &claimed)

		if !claimed.Applied || !listed("user:di") {
			t.Errorf("the claim on a settled print answered %+v, and user:di is listed: %v", claimed, listed("user:di"))
		}

		// A print that ended more than a day ago is not a program's to
		// reassign. The ledger's clock reads the day after `day`.
		if _, err := store.SettleJob(ctx, ledger.Settlement{
			Start: ledger.Start{JobID: "old", DeviceID: "p1", CommandID: "cmd-old", Started: day.Add(-3 * time.Hour)},
			Ended: day.Add(-time.Hour), Outcome: "finished",
			Attribution: charge.SourceNone, ChargeTo: charge.TargetUser, Review: charge.ReviewNone,
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.Authorized(ctx, "cmd-old", queue); err != nil {
			t.Fatal(err)
		}

		callAs(t, h, queue, http.MethodPut, "/claims", `{"subject":"user:di","job_id":"old"}`, &claimed)

		if job, _ := store.Job(ctx, "old"); claimed.Applied || claimed.Pending || job.Subject != "" {
			t.Errorf("the claim on a print of 25 hours ago answered %+v and the print is %q", claimed, job.Subject)
		}

		// One claim waits already. The rest of what the module keeps is made,
		// and the next is refused.
		for i := 1; i < ledger.MaxClaims; i++ {
			if err := store.PutClaim(ctx, ledger.ClaimCommand, "cmd-"+strconv.Itoa(i), "user:cy", queue); err != nil {
				t.Fatal(err)
			}
		}

		refused(t, callAs(t, h, queue, http.MethodPut, "/claims", `{"subject":"user:cy","command_id":"one-more"}`, nil),
			http.StatusTooManyRequests, "TOO_MANY_CLAIMS")

		// The number is the caller's own: another extension is not kept out
		// by it.
		callAs(t, h, "sink:other", http.MethodPut, "/claims", `{"subject":"user:cy","command_id":"one-more"}`, &claimed)

		if !claimed.Pending {
			t.Errorf("another caller's claim answered %+v", claimed)
		}

		// A claim that replaces one that waits is still taken.
		callAs(t, h, queue, http.MethodPut, "/claims", `{"subject":"user:bo","device_id":"p1"}`, &claimed)

		if !claimed.Pending {
			t.Errorf("replacing a waiting claim answered %+v", claimed)
		}
	})
}

// TestAPersonWhoDoesNotOperateIsToldOnlyWhatIsTheirs: the fleet, who wrote
// each price, the retired prices and the stock are the administrator's.
func TestAPersonWhoDoesNotOperateIsToldOnlyWhatIsTheirs(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := gated(t, db)
		ctx := context.Background()

		// A second price for PLA retires the first.
		if _, err := store.AddRule(ctx, pricing.Rule{Type: "PLA", MicrosPerGram: 30_000}, operator); err != nil {
			t.Fatal(err)
		}

		type printers struct {
			Printers []struct {
				ID string `json:"id"`
			} `json:"printers"`
		}

		var hers, all printers

		as(t, h, "user:ana", "/printers", &hers)
		as(t, h, operator, "/printers", &all)

		// ana printed on p1 only.
		if len(hers.Printers) != 1 || hers.Printers[0].ID != "p1" || len(all.Printers) != 2 {
			t.Errorf("ana is told of %+v and the administrator of %+v", hers.Printers, all.Printers)
		}

		// Somebody who printed nothing is told of no printer.
		as(t, h, "user:bo", "/printers", &hers)

		if len(hers.Printers) != 0 {
			t.Errorf("bo is told of %+v", hers.Printers)
		}

		type book struct {
			Rules []struct {
				CreatedBy string     `json:"created_by"`
				RetiredAt *time.Time `json:"retired_at"`
			} `json:"rules"`
		}

		var shown, whole book

		as(t, h, "user:ana", "/prices?retired=true", &shown)
		as(t, h, operator, "/prices?retired=true", &whole)

		if len(shown.Rules) != 1 || shown.Rules[0].CreatedBy != "" || shown.Rules[0].RetiredAt != nil {
			t.Errorf("ana is shown the prices %+v", shown.Rules)
		}

		if len(whole.Rules) != 2 || whole.Rules[0].CreatedBy != operator || whole.Rules[1].RetiredAt == nil {
			t.Errorf("the administrator is shown the prices %+v", whole.Rules)
		}

		type stock struct {
			Available bool              `json:"available"`
			Filaments []json.RawMessage `json:"filaments"`
		}

		var none, held stock

		as(t, h, "user:ana", "/filaments", &none)
		as(t, h, operator, "/filaments", &held)

		if none.Available || len(none.Filaments) != 0 || !held.Available || len(held.Filaments) != 1 {
			t.Errorf("ana is shown the stock %+v and the administrator %+v", none, held)
		}

		// The prints on the bed: only the ones the caller may see.
		type listing struct {
			Total int `json:"total"`
			Jobs  []struct {
				JobID string `json:"job_id"`
			} `json:"jobs"`
		}

		var open, mine listing

		as(t, h, operator, "/jobs?open=only", &open)
		as(t, h, "user:ana", "/jobs?open=only", &mine)

		if open.Total != 1 || len(open.Jobs) != 1 || open.Jobs[0].JobID != "c" || mine.Total != 0 || len(mine.Jobs) != 0 {
			t.Errorf("the prints on the bed read %+v for the administrator and %+v for ana", open, mine)
		}
	})
}

// TestWhatAnOperatorWritesIsHeldToAShape: a person is nobody or a subject
// the host could have named, a printer is one the module follows, a color is
// a number or a plain name, and a price is one the module can keep.
func TestWhatAnOperatorWritesIsHeldToAShape(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := gated(t, db)
		ctx := context.Background()

		job, _ := store.Job(ctx, "a")
		material := "/jobs/a/lines/" + jsonNumber(job.Lines[1].ID) + "/material"
		long := strings.Repeat("x", 101)

		for _, c := range []struct{ method, path, body string }{
			{http.MethodPatch, "/jobs/b", `{"subject":"#overhead"}`},
			{http.MethodPatch, "/jobs/b", `{"subject":"sink:queue"}`},
			{http.MethodPatch, "/jobs/b", `{"subject":"user:Bo"}`},
			{http.MethodPatch, "/jobs/b", `{"resolve":true,"note":"a\u0000b"}`},
			{http.MethodPut, "/printers/p1/owner", `{"subject":"#overhead"}`},
			{http.MethodPut, "/printers/p1/owner", `{"subject":"anybody"}`},
			{http.MethodPost, "/prices", `{"type":"PLA","micros_per_kg":999}`},
			{http.MethodPost, "/prices", `{"type":"PLA","micros_per_kg":1}`},
			{http.MethodPost, "/prices", `{"type":"PLA","micros_per_kg":1000000000001}`},
			{http.MethodPost, "/prices", `{"type":"PLA","micros_per_kg":9223372036854775807}`},
			{http.MethodPost, "/prices", `{"type":"PLA","color":"red;background:url(//x)","micros_per_kg":1000}`},
			{http.MethodPost, "/prices", `{"type":"PLA","color":"#12345","micros_per_kg":1000}`},
			{http.MethodPost, "/prices", `{"type":"PLA","color":"=1+1","micros_per_kg":1000}`},
			{http.MethodPost, "/prices", `{"type":"PLA","brand":"` + long + `","micros_per_kg":1000}`},
			{http.MethodPost, "/prices", `{"type":"PLA","name":"a\nb","micros_per_kg":1000}`},
			{http.MethodPost, "/prices", `{"type":"` + long + `","micros_per_kg":1000}`},
			{http.MethodPut, material, `{"brand":"x","color":"javascript:alert(1)"}`},
			{http.MethodPut, material, `{"brand":"x","color":"#GGGGGG"}`},
			{http.MethodPut, material, `{"brand":"` + long + `"}`},
			{http.MethodPut, material, `{"name":"a\tb"}`},
		} {
			rec := call(t, h, c.method, c.path, c.body, nil)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s %s with %s answered %d", c.method, c.path, c.body, rec.Code)
			}
		}

		refused(t, call(t, h, http.MethodPut, "/printers/nowhere/owner", `{"subject":"user:bo"}`, nil),
			http.StatusNotFound, "PRINTER_NOT_FOUND")

		if owners, _ := store.PrinterDefaults(ctx); len(owners) != 0 {
			t.Errorf("a refused owner was kept: %v", owners)
		}

		// What is still taken: nobody, a free filament, the dearest price, a
		// color number with its alpha, and a name.
		for _, c := range []struct {
			method, path, body string
			status             int
		}{
			{http.MethodPatch, "/jobs/a", `{"subject":""}`, http.StatusOK},
			{http.MethodPut, "/printers/p1/owner", `{"subject":" user:bo "}`, http.StatusOK},
			{http.MethodPut, "/printers/p1/owner", `{"subject":""}`, http.StatusOK},
			{http.MethodPost, "/prices", `{"type":"PVA","micros_per_kg":0}`, http.StatusCreated},
			{http.MethodPost, "/prices", `{"type":"PEEK","color":"#A1B2C3D4","micros_per_kg":1000000000000}`, http.StatusCreated},
			{http.MethodPost, "/prices", `{"type":"PETG","color":"Galaxy Black","micros_per_kg":1000}`, http.StatusCreated},
			{http.MethodPut, material, `{"brand":"Polymaker","color":"#f8faf8"}`, http.StatusOK},
		} {
			if rec := call(t, h, c.method, c.path, c.body, nil); rec.Code != c.status {
				t.Errorf("%s %s with %s answered %d: %s", c.method, c.path, c.body, rec.Code, rec.Body)
			}
		}

		// eve's group is named as the overhead's own key. Her print is
		// counted under the name without its #, and not as overhead.
		if rec := call(t, h, http.MethodPatch, "/jobs/b", `{"subject":"user:eve"}`, nil); rec.Code != http.StatusOK {
			t.Fatalf("reassigning the print answered %d", rec.Code)
		}

		var by struct {
			Rows []struct {
				Key    string `json:"key"`
				Prints int    `json:"prints"`
			} `json:"rows"`
		}

		call(t, h, http.MethodGet, "/summary?by=group", "", &by)

		keys := map[string]int{}
		for _, row := range by.Rows {
			keys[row.Key] = row.Prints
		}

		if keys["overhead"] != 1 || keys[ledger.Overhead] != 0 {
			t.Errorf("the summary by group reads %+v", by.Rows)
		}
	})
}

// TestTheExportIsSafeToOpenInASpreadsheet: a file can be named as a formula,
// and a spreadsheet runs one it finds at the start of a cell.
func TestTheExportIsSafeToOpenInASpreadsheet(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := served(t, db, nil)

		formula := `=HYPERLINK("http://x","y")`

		if _, err := store.SettleJob(context.Background(), ledger.Settlement{
			Start: ledger.Start{JobID: "f", DeviceID: "p1", DeviceName: "+printer", DisplayName: formula, Started: day.Add(5 * time.Hour)},
			Ended: day.Add(6 * time.Hour), Outcome: "finished", Subject: "user:ana", GroupName: "@group",
			Attribution: charge.SourceAudit, ChargeTo: charge.TargetUser, Review: charge.ReviewNone,
			Lines: []ledger.PricedLine{{
				Line:  usage.Line{Tool: "-1", Material: "\tPLA", MM: 10, Grams: 1, Source: usage.SourceOdometer},
				Brand: "=brand", Name: "\rname", Color: "-color", SpoolID: "@spool",
				Priced: true, MicrosPerGram: 25_000, CostMicros: -25_000, Currency: "EUR",
			}},
		}); err != nil {
			t.Fatal(err)
		}

		rows, err := csv.NewReader(call(t, h, http.MethodGet, "/export", "", nil).Body).ReadAll()
		if err != nil || len(rows) < 2 {
			t.Fatalf("the export has %d rows, %v", len(rows), err)
		}

		row := rows[1]
		if row[0] != "f" || row[3] != "'"+formula {
			t.Fatalf("the file's cell reads %q", row[3])
		}

		// The printer, the tool, the material, the brand, the product, the
		// group, the color and the spool.
		for _, cell := range []int{2, 9, 10, 17, 18, 19, 20, 21} {
			if !strings.HasPrefix(row[cell], "'") {
				t.Errorf("cell %d (%s) reads %q", cell, rows[0][cell], row[cell])
			}
		}

		// A number the module wrote itself stays a number.
		if row[15] != "-0.0250" {
			t.Errorf("the cost reads %q", row[15])
		}

		for _, r := range rows[1:] {
			for i, cell := range r {
				if i != 15 && cell != "" && strings.ContainsAny(cell[:1], "=+-@\t\r") {
					t.Errorf("cell %d of print %s begins a formula: %q", i, r[0], cell)
				}
			}
		}
	})
}

// TestTheHeaviestLinesAtTheHighestPriceStillAddUp: a price or a weight past
// any real one used to overflow a line's cost, and then every total that
// held the line failed.
func TestTheHeaviestLinesAtTheHighestPriceStillAddUp(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := served(t, db, nil)

		var rule struct {
			ID            int64 `json:"id"`
			MicrosPerGram int64 `json:"micros_per_gram"`
		}

		if rec := call(t, h, http.MethodPost, "/prices",
			`{"type":"PEEK","micros_per_kg":`+strconv.FormatInt(pricing.MaxMicrosPerKg, 10)+`}`, &rule); rec.Code != http.StatusCreated {
			t.Fatalf("the highest price answered %d", rec.Code)
		}

		heaviest := func(tool string) ledger.PricedLine {
			return ledger.PricedLine{
				// Far past the most a line may weigh, as a broken printer
				// might report it.
				Line:   usage.Line{Tool: tool, Material: "PEEK", Grams: usage.Bounded(1e300), Source: usage.SourceOdometer},
				Priced: true, RuleID: rule.ID, MicrosPerGram: rule.MicrosPerGram,
				CostMicros: pricing.Cost(1e300, math.MaxInt64), Currency: "EUR",
			}
		}

		if _, err := store.SettleJob(context.Background(), ledger.Settlement{
			Start: ledger.Start{JobID: "max", DeviceID: "p1", Started: day.Add(5 * time.Hour)},
			Ended: day.Add(6 * time.Hour), Outcome: "finished", Subject: "user:ana",
			Attribution: charge.SourceAudit, ChargeTo: charge.TargetUser, Review: charge.ReviewNone,
			Lines: []ledger.PricedLine{heaviest("0"), heaviest("1")},
		}); err != nil {
			t.Fatal(err)
		}

		var summary struct {
			Rows []struct {
				Key        string `json:"key"`
				CostMicros int64  `json:"cost_micros"`
			} `json:"rows"`
		}

		for _, by := range []string{"person", "group", "printer", "material"} {
			if rec := call(t, h, http.MethodGet, "/summary?by="+by, "", &summary); rec.Code != http.StatusOK ||
				len(summary.Rows) == 0 || summary.Rows[0].CostMicros < 2*pricing.MaxCostMicros {
				t.Errorf("the summary by %s answered %d, %+v", by, rec.Code, summary.Rows)
			}
		}

		for _, path := range []string{"/status", "/jobs", "/jobs/max", "/export"} {
			if rec := call(t, h, http.MethodGet, path, "", nil); rec.Code != http.StatusOK {
				t.Errorf("GET %s answered %d: %s", path, rec.Code, rec.Body)
			}
		}
	})
}

// TestALargeLedgerIsExportedInPagesTheHostWillRelay: the host turns an
// answer over a mebibyte into a failure with no body. 6,000 prints are read
// whole, page after page, through the same adapter the host calls.
func TestALargeLedgerIsExportedInPagesTheHostWillRelay(t *testing.T) {
	const prints = 6000

	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		ctx := context.Background()

		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}

		for i := range prints {
			id := fmt.Sprintf("job-%05d", i)
			began := day.Add(time.Duration(i) * time.Minute).Format("2006-01-02T15:04:05.000000000Z07:00")

			if _, err = tx.ExecContext(ctx, `
				INSERT INTO jobs (job_id, device_id, device_name, display_name, started_at, ended_at, outcome, subject, attribution)
				VALUES ($1, 'p1', 'The printer by the window', $2, $3, $3, 'finished', 'user:ana', 'audit')`,
				id, "a_file_with_a_name_of_ordinary_length_"+id+".bgcode", began); err != nil {
				t.Fatal(err)
			}

			for tool := range 2 {
				if _, err = tx.ExecContext(ctx, `
					INSERT INTO usage_lines (job_id, tool, material_type, mm, grams, source, brand, name, color)
					VALUES ($1, $2, 'PETG', 1000, 3, 'odometer', 'Polymaker', 'PolyLite', '#F8FAF8')`,
					id, strconv.Itoa(tool)); err != nil {
					t.Fatal(err)
				}
			}
		}

		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}

		store := ledger.New(db, time.Now)
		serve := routesapi.Serve(routes.New(store, fleet{}, nil,
			func() follow.Settings { return follow.Settings{Currency: "EUR"} }, nil, nil,
			slog.New(slog.NewTextHandler(io.Discard, nil))))

		page := func(query string) routesapi.Response {
			params, _ := json.Marshal(routesapi.Request{
				Method: http.MethodGet, Path: "/export", Query: query, Principal: operator,
			})

			answered, callErr := serve(ctx, wirerpc.Call{Method: routesapi.MethodServe, Params: params})
			if callErr != nil {
				t.Fatal(callErr)
			}

			response, _ := answered.(routesapi.Response)

			return response
		}

		var (
			whole []byte
			pages int
		)

		// As the page does it: on from where the last page ended, until one
		// comes back with nothing in it.
		for offset := 0; ; offset += ledger.MaxPage {
			response := page("offset=" + strconv.Itoa(offset))
			if response.Status != http.StatusOK {
				t.Fatalf("the page at %d answered %d", offset, response.Status)
			}

			if len(response.Body) > routesapi.MaxModuleBody/2 {
				t.Fatalf("the page at %d is %d bytes", offset, len(response.Body))
			}

			if len(response.Body) == 0 {
				break
			}

			whole = append(whole, response.Body...)
			pages++
		}

		rows, err := csv.NewReader(strings.NewReader(string(whole))).ReadAll()
		if err != nil {
			t.Fatal(err)
		}

		seen := map[string]int{}
		for _, row := range rows[1:] {
			seen[row[0]]++
		}

		if pages != prints/ledger.MaxPage || len(rows) != 1+2*prints || len(seen) != prints ||
			rows[0][0] != "job_id" || rows[1][0] != "job-05999" || rows[len(rows)-1][0] != "job-00000" {
			t.Errorf("%d pages held %d rows of %d prints, from %s to %s",
				pages, len(rows), len(seen), rows[1][0], rows[len(rows)-1][0])
		}

		// A smaller page is honored, and only the first page has the heading.
		small, _ := csv.NewReader(strings.NewReader(string(page("offset=10&limit=5").Body))).ReadAll()
		if len(small) != 10 || small[0][0] != "job-05989" {
			t.Errorf("five prints from the tenth read %d rows, the first of %s", len(small), small[0][0])
		}

		// The status of a ledger this size is still answered.
		params, _ := json.Marshal(routesapi.Request{Method: http.MethodGet, Path: "/status", Principal: operator})
		if answered, _ := serve(ctx, wirerpc.Call{Params: params}); answered.(routesapi.Response).Status != http.StatusOK {
			t.Errorf("the status answered %+v", answered)
		}
	})
}

// TestAPageOfTheExportThatWouldNotFitIsRefusedByName: the host would turn it
// into a failure that says nothing. The caller is told to ask for less.
func TestAPageOfTheExportThatWouldNotFitIsRefusedByName(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := served(t, db, nil)

		for i := range 400 {
			if _, err := store.SettleJob(context.Background(), ledger.Settlement{
				Start: ledger.Start{
					JobID: "long-" + strconv.Itoa(i), DeviceID: "p1", Started: day,
					DisplayName: strings.Repeat("a very long file name ", 150),
				},
				Ended: day.Add(time.Hour), Outcome: "finished",
				Attribution: charge.SourceNone, ChargeTo: charge.TargetUser, Review: charge.ReviewNone,
			}); err != nil {
				t.Fatal(err)
			}
		}

		refused(t, call(t, h, http.MethodGet, "/export", "", nil), http.StatusUnprocessableEntity, "PAGE_TOO_LARGE")

		rec := call(t, h, http.MethodGet, "/export?limit=100", "", nil)
		if rec.Code != http.StatusOK || rec.Body.Len() > routesapi.MaxModuleBody {
			t.Errorf("a page of 100 answered %d with %d bytes", rec.Code, rec.Body.Len())
		}
	})
}

// everybody is a host that says every caller operates the module, another
// extension too, as an operator could grant one.
type everybody struct{}

func (everybody) Check(context.Context, accessapi.CheckParams) (accessapi.Decision, error) {
	return accessapi.Decision{Allowed: true}, nil
}

// TestAnExtensionGrantedTheModuleStillReadsAsOneWhoDoesNotOperateIt: the
// whole ledger is a person's to see, whatever the host says of a program.
func TestAnExtensionGrantedTheModuleStillReadsAsOneWhoDoesNotOperateIt(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		_, store := served(t, db, nil)
		h := routes.New(store, fleet{{ID: "p1", Name: "Left"}, {ID: "p2", Name: "Right"}}, nil,
			func() follow.Settings { return follow.Settings{Currency: "EUR"} }, nil, everybody{},
			slog.New(slog.NewTextHandler(io.Discard, nil)))
		h.PrincipalFrom(principal)

		var listing struct {
			Total int `json:"total"`
		}

		var status struct {
			SeesAll bool `json:"sees_all"`
		}

		as(t, h, queue, "/jobs", &listing)
		as(t, h, queue, "/status", &status)

		if listing.Total != 0 || status.SeesAll {
			t.Errorf("the extension is shown %d prints, sees all: %v", listing.Total, status.SeesAll)
		}

		refused(t, as(t, h, queue, "/jobs/a", nil), http.StatusNotFound, "JOB_NOT_FOUND")

		as(t, h, "user:ana", "/jobs", &listing)

		if listing.Total != 2 {
			t.Errorf("a person the host says operates the module is shown %d prints", listing.Total)
		}
	})
}

// TestAPrintsHistoryNamesNobodyElseToItsOwner: a person who sees only their
// own prints reads that a print changed, and not who it was with before,
// who changed it or what they wrote.
func TestAPrintsHistoryNamesNobodyElseToItsOwner(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		h, store := gated(t, db)
		ctx := context.Background()

		for _, to := range []string{"user:bo", "user:ana"} {
			if _, err := store.Adjust(ctx, "a", operator, ledger.Change{Subject: &to, Note: "bo asked"}); err != nil {
				t.Fatal(err)
			}
		}

		type history struct {
			Adjustments []struct {
				By, Old, New, Note string
			} `json:"adjustments"`
		}

		var hers, whole history

		as(t, h, "user:ana", "/jobs/a", &hers)
		as(t, h, operator, "/jobs/a", &whole)

		if len(hers.Adjustments) != 2 || len(whole.Adjustments) != 2 {
			t.Fatalf("ana reads %d changes and the administrator %d", len(hers.Adjustments), len(whole.Adjustments))
		}

		for _, c := range hers.Adjustments {
			if c.By != "" || c.Note != "" || strings.Contains(c.Old+c.New, "bo") {
				t.Errorf("ana is told %+v", c)
			}
		}

		if hers.Adjustments[0].Old+hers.Adjustments[0].New+hers.Adjustments[1].Old+hers.Adjustments[1].New != "user:anauser:ana" {
			t.Errorf("ana's own name is missing from %+v", hers.Adjustments)
		}

		for _, c := range whole.Adjustments {
			if c.By != operator || c.Note != "bo asked" {
				t.Errorf("the administrator is told %+v", c)
			}
		}
	})
}

// TestAClaimDoesNotWriteOverAPersonChosenAMomentBefore: the look at whether
// a print may be claimed is made again with the change itself.
func TestAClaimDoesNotWriteOverAPersonChosenAMomentBefore(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		_, store := gated(t, db)
		ctx := context.Background()
		chosen, claimed := "user:ana", "user:bo"

		if _, err := store.Adjust(ctx, "b", operator, ledger.Change{Subject: &chosen}); err != nil {
			t.Fatal(err)
		}

		_, err := store.Adjust(ctx, "b", queue, ledger.Change{Subject: &claimed, As: charge.SourceExtension, Claim: true})
		if !errors.Is(err, ledger.ErrNotClaimable) {
			t.Fatalf("the claim answered %v", err)
		}

		if j, _ := store.Job(ctx, "b"); j.Subject != chosen || j.Attribution != charge.SourceManual {
			t.Errorf("the print is now %s's by %s", j.Subject, j.Attribution)
		}
	})
}

// TestAClaimOutlivesAPrintThatCouldNotBeEntered: reading a claim leaves it,
// and it is gone only once the print it named is entered.
func TestAClaimOutlivesAPrintThatCouldNotBeEntered(t *testing.T) {
	dbtest.Each(t, func(t *testing.T, db *sql.DB) {
		_, store := gated(t, db)
		ctx := context.Background()
		at := day.Add(24 * time.Hour)

		if err := store.PutClaim(ctx, ledger.ClaimCommand, "cmd-c", "user:ana", queue); err != nil {
			t.Fatal(err)
		}

		var used func(context.Context) error

		for range 2 {
			who, done, err := store.ReadClaim(ctx, "c", "cmd-c", "p1", queue, at.Add(-time.Hour), at)
			if err != nil || who != "user:ana" {
				t.Fatalf("the claim reads %q, %v", who, err)
			}

			used = done
		}

		if err := used(ctx); err != nil {
			t.Fatal(err)
		}

		if who, _, err := store.ReadClaim(ctx, "c", "cmd-c", "p1", queue, at.Add(-time.Hour), at); err != nil || who != "" {
			t.Errorf("a used claim still reads %q, %v", who, err)
		}
	})
}
