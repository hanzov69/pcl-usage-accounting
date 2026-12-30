// Package routes is the module's HTTP surface: the reports, the prints, the
// price book and the printers' default owners.
//
// Every path is relative to the mount. For a person the host decides who may
// call: it takes view_resource on the module's instance before a GET and
// operate_resource before anything else, so an operator chooses who reads
// the reports and who may change the price book by granting those two.
//
// Another extension is not a person. The host lets it call any route once an
// operator approved the call, with no permission asked and as itself, a
// principal such as sink:queue. So this package decides what such a caller
// may do: it may read, narrowed as any caller who does not operate the
// module, and it may PUT /claims for a print it started. Every other change
// is refused in one place, where the routes are registered.
//
// Neither decides which printers an answer is about. Every read is drawn
// from the printers the host lists for the caller (seen.go).
package routes

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/accessapi"
	"github.com/prusa3d/prusa-connect/sdk/fault"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/follow"
	"github.com/hanzov69/pcl-usage-accounting/internal/groups"
	"github.com/hanzov69/pcl-usage-accounting/internal/ledger"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
	"github.com/hanzov69/pcl-usage-accounting/internal/spools"
)

// maxBody is the largest request body a route reads.
const maxBody = 64 << 10

// gramsPerKilogram turns a price per gram into the price per kilogram people
// write.
const gramsPerKilogram = 1000

// Directory lists the people of the server. It answers nobody on a server
// that signs people in through an identity provider.
type Directory interface {
	People(ctx context.Context) ([]accessapi.Person, error)
}

// Access asks the host whether a person may take an action, as
// accessapi.Client does.
type Access interface {
	Check(ctx context.Context, params accessapi.CheckParams) (accessapi.Decision, error)
}

// The question that tells an administrator of the ledger from a person who
// may only read it: whether they may operate the instances of this kind,
// which is what every write of this module takes.
const (
	actionOperate = "operate_resource"
	objectKind    = "resource_kind"
	kindSink      = "sink"
)

// Filaments lists the filaments an extension that keeps spools holds, as
// spools.Client does. It answers false where that extension is not
// installed. Source is how a price rule names the extension.
type Filaments interface {
	Filaments(ctx context.Context) ([]spools.Filament, bool)
	Source() string
}

// Printers is the follower's view of the fleet.
type Printers interface {
	Printers() []follow.Printer
}

// Routes serves the module's surface on one ledger.
type Routes struct {
	store     *ledger.Store
	printers  Printers
	directory Directory
	settings  func() follow.Settings
	groups    groups.Lookup
	access    Access
	fleet     Fleet
	sights    sights
	// filaments are the extensions that keep spools, the most trusted first.
	filaments []Filaments
	who       func(*http.Request) string
	log       *slog.Logger
	mux       *http.ServeMux

	mu sync.Mutex
	// noted is when each caller was last written to the list of people.
	noted map[string]time.Time
	// listed is when the server's directory was last read into that list.
	listed time.Time
}

// A page asks several routes at once and may ask often. Neither the caller
// nor the server's directory is written to the list of people for each
// request: once in this long is enough for a list of names.
const (
	noteEvery = 10 * time.Minute
	listEvery = time.Minute
)

// due says whether what was last done at `last` is to be done again, and
// answers the time to note when it was.
func due(last time.Time, every time.Duration) (time.Time, bool) {
	now := time.Now()

	return now, last.IsZero() || now.Sub(last) >= every
}

// claimRoute is the one change a caller that is not a person may make, and
// only for a print it started.
const claimRoute = "PUT /claims"

// noOne stands for a caller the host named nobody for. It is the subject of
// no print, so such a caller is shown nothing.
const noOne = "#no-one"

// New returns the routes on a ledger. directory, groupOf and access may be
// nil. Without access every caller the host names sees the whole ledger,
// which is for a test: the process always has one.
func New(store *ledger.Store, printers Printers, directory Directory, settings func() follow.Settings,
	groupOf groups.Lookup, access Access, log *slog.Logger,
) *Routes {
	if groupOf == nil {
		groupOf = groups.None
	}

	rt := &Routes{
		store: store, printers: printers, directory: directory, settings: settings, groups: groupOf,
		access: access, who: routesapi.PrincipalOf, log: log, noted: map[string]time.Time{},
	}

	mux := http.NewServeMux()

	// Every route is registered here and nowhere else. One that is not a
	// GET changes the ledger, and is served only to a person who operates
	// the module, so a route added later cannot forget to ask. The one
	// exception is named: a claim, which is another extension's to make.
	handle := func(pattern string, handler http.HandlerFunc) {
		if !strings.HasPrefix(pattern, http.MethodGet+" ") && pattern != claimRoute {
			handler = rt.operatorOnly(handler)
		}

		mux.HandleFunc(pattern, handler)
	}

	handle("GET /status", rt.status)
	handle("GET /summary", rt.summary)
	handle("GET /jobs", rt.jobs)
	handle("GET /jobs/{id}", rt.job)
	handle("PATCH /jobs/{id}", rt.adjust)
	handle("PUT /jobs/{id}/lines/{line}/material", rt.setMaterial)
	handle(claimRoute, rt.claim)
	handle("POST /groups/refresh", rt.refreshGroups)
	handle("GET /export", rt.export)
	handle("GET /filaments", rt.listFilaments)
	handle("GET /prices", rt.prices)
	handle("POST /prices", rt.addPrice)
	handle("PATCH /prices/{id}", rt.notePrice)
	handle("DELETE /prices/{id}", rt.retirePrice)
	handle("POST /prices/apply", rt.applyPrices)
	handle("GET /printers", rt.listPrinters)
	handle("PUT /printers/{id}/owner", rt.setOwner)
	handle("GET /people", rt.people)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		refuse(w, r, RouteNotFound.
			New("this module serves no route at "+r.URL.Path).
			With(fault.StringParam("path", r.URL.Path)))
	})

	rt.mux = mux

	return rt
}

// PrincipalFrom replaces how the caller is read off a request. The host puts
// the person it authorized in the request's context, which only the host can
// do, so a test names its caller this way.
func (rt *Routes) PrincipalFrom(who func(*http.Request) string) { rt.who = who }

// WithFleet gives the routes the host's listing of printers. Every read is
// then narrowed to the printers the host lists for the caller.
func (rt *Routes) WithFleet(fleet Fleet) *Routes {
	rt.fleet = fleet

	return rt
}

// WithFilaments gives the routes the filaments of the extensions that keep
// spools, the most trusted first. A price can then be written for one by
// picking it. Every extension that answers is listed, each filament with
// the extension that keeps it.
func (rt *Routes) WithFilaments(filaments ...Filaments) *Routes {
	for _, f := range filaments {
		if f != nil {
			rt.filaments = append(rt.filaments, f)
		}
	}

	return rt
}

// ServeHTTP notes who is calling, so a person who opens the page is in the
// list of people even on a server whose directory lists nobody.
func (rt *Routes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if who := rt.who(r); strings.HasPrefix(who, "user:") {
		rt.mu.Lock()
		now, again := due(rt.noted[who], noteEvery)

		if again {
			// Noted before the write, so the requests a page sends together
			// do not each write the same person.
			rt.noted[who] = now
		}
		rt.mu.Unlock()

		if again {
			if err := rt.store.SeePerson(r.Context(), who, ""); err != nil {
				rt.log.WarnContext(r.Context(), "the caller could not be recorded", "error", err)

				// Forgotten again, so the next request tries once more.
				rt.mu.Lock()
				if rt.noted[who].Equal(now) {
					delete(rt.noted, who)
				}
				rt.mu.Unlock()
			}
		}
	}

	rt.mux.ServeHTTP(w, r)
}

// operatorOnly serves a route that changes the ledger only to a person who
// operates the module.
//
// The host asks operate_resource of a person before a change reaches this
// process, and asks nothing of another extension. So an extension, or any
// caller that is not a person, is refused here, and a person is asked for
// once more: the answer costs one question and holds whatever the host did.
func (rt *Routes) operatorOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Only the kind of caller is asked here, not the shape of its name:
		// the host named it.
		if !strings.HasPrefix(rt.who(r), personPrefix) {
			refuse(w, r, PeopleOnly.New("this change is a person's to make, and the caller is not one"))

			return
		}

		if _, restricted := rt.own(r); restricted {
			refuse(w, r, OperatorOnly.New("this change is for a person who operates the module"))

			return
		}

		next(w, r)
	}
}

// own answers the one person whose prints the caller may see, and false for
// a caller who sees the whole ledger.
//
// Everybody the host lets call a read sees their own prints and costs. The
// whole ledger, with everybody's, is for a person who may also operate this
// module: the one who keeps the price book and reassigns prints. When the
// host cannot say, the caller is shown their own only, which leaks nothing.
//
// A caller the host named nobody for did not come through the host. It is
// answered noOne, whose prints are none.
func (rt *Routes) own(r *http.Request) (string, bool) {
	who := rt.who(r)
	if who == "" {
		return noOne, true
	}

	// The whole ledger is a person's to see. Another extension reads as a
	// caller who does not operate the module, whatever an operator granted
	// its principal.
	if !strings.HasPrefix(who, personPrefix) {
		return who, true
	}

	if rt.access == nil {
		return "", false
	}

	decision, err := rt.access.Check(r.Context(), accessapi.CheckParams{
		Subject: who, Action: actionOperate, ObjectType: objectKind, ObjectID: kindSink,
	})
	if err != nil {
		rt.log.DebugContext(r.Context(), "the host could not say what the caller may do", "error", err)
	}

	if err == nil && decision.Allowed {
		return "", false
	}

	return who, true
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	_ = json.NewEncoder(w).Encode(body)
}

func (rt *Routes) fail(w http.ResponseWriter, r *http.Request, err error) {
	rt.log.ErrorContext(r.Context(), "a request failed", "path", r.URL.Path, "error", err)
	refuse(w, r, Internal.New(err.Error()))
}

func invalid(w http.ResponseWriter, r *http.Request, field, why string) {
	refuse(w, r, InvalidRequest.New(field+": "+why).With(fault.StringParam("field", field)))
}

// scoped reads the query every report takes, narrowed to the caller's own
// prints when that is all they may see.
func (rt *Routes) scoped(w http.ResponseWriter, r *http.Request) (ledger.Filter, bool) {
	f, ok := filter(w, r)
	if !ok {
		return f, false
	}

	who, restricted := rt.own(r)
	if restricted {
		f.Subject, f.Nothing = &who, who == noOne
	}

	seen, err := rt.seen(r, restricted)
	if err != nil {
		rt.unseen(w, r, err)

		return f, false
	}

	f.Seen = seen
	f.Energy = rt.settings().EnergyRule()

	return f, true
}

// filter reads the query every report takes.
func filter(w http.ResponseWriter, r *http.Request) (ledger.Filter, bool) {
	q := r.URL.Query()

	var f ledger.Filter

	for name, into := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if text := q.Get(name); text != "" {
			when, err := time.Parse(time.RFC3339, text)
			if err != nil {
				invalid(w, r, name, "write an RFC 3339 time such as 2026-12-01T00:00:00Z")

				return f, false
			}

			*into = when
		}
	}

	if q.Has("subject") {
		subject := q.Get("subject")
		f.Subject = &subject
	}

	f.DeviceID = q.Get("device_id")
	f.Review = charge.Review(q.Get("review"))
	f.ChargeTo = charge.Target(q.Get("charge_to"))
	f.OnlyFailed = q.Get("failed") == "true"
	f.OpenToo = q.Get("open") == "true"
	f.OpenOnly = q.Get("open") == "only"

	for name, into := range map[string]*int{"limit": &f.Limit, "offset": &f.Offset} {
		if text := q.Get(name); text != "" {
			n, err := strconv.Atoi(text)
			if err != nil || n < 0 {
				invalid(w, r, name, "write a whole number, zero or more")

				return f, false
			}

			*into = n
		}
	}

	return f, true
}

type lineBody struct {
	ID          int64  `json:"id"`
	Tool        string `json:"tool"`
	Material    string `json:"material"`
	Brand       string `json:"brand,omitempty"`
	Name        string `json:"name,omitempty"`
	Color       string `json:"color,omitempty"`
	SpoolID     string `json:"spool_id,omitempty"`
	SpoolSource string `json:"spool_source,omitempty"`
	// FilamentSource is the extension that keeps the filament MaterialUUID
	// names, which decides the price where two extensions hold it.
	FilamentSource string  `json:"filament_source,omitempty"`
	MaterialUUID   string  `json:"material_uuid,omitempty"`
	MM             float64 `json:"mm"`
	Grams          float64 `json:"grams"`
	Source         string  `json:"source"`
	Priced         bool    `json:"priced"`
	RuleID         int64   `json:"rule_id,omitempty"`
	MicrosPerGram  int64   `json:"micros_per_gram,omitempty"`
	CostMicros     int64   `json:"cost_micros"`
	Currency       string  `json:"currency,omitempty"`
	// Note is the note of the price that priced the line.
	Note string `json:"note,omitempty"`
}

type jobBody struct {
	JobID         string     `json:"job_id"`
	DeviceID      string     `json:"device_id"`
	DeviceName    string     `json:"device_name"`
	DisplayName   string     `json:"display_name"`
	Path          string     `json:"path,omitempty"`
	Started       time.Time  `json:"started"`
	Ended         *time.Time `json:"ended,omitempty"`
	Outcome       string     `json:"outcome"`
	Progress      float64    `json:"progress"`
	TimePrintingS *int64     `json:"time_printing_s,omitempty"`
	Subject       string     `json:"subject"`
	GroupName     string     `json:"group_name,omitempty"`
	Attribution   string     `json:"attribution"`
	// NamedBy is which extension named the person, where one did.
	NamedBy    string     `json:"named_by,omitempty"`
	ChargeTo   string     `json:"charge_to"`
	Review     string     `json:"review"`
	Grams      float64    `json:"grams"`
	CostMicros int64      `json:"cost_micros"`
	Unpriced   bool       `json:"unpriced"`
	Lines      []lineBody `json:"lines"`
	// Energy is the electricity the print used, absent where no extension
	// measured it. TotalMicros is CostMicros and the electricity's cost
	// where that counts.
	Energy      *energyBody `json:"energy,omitempty"`
	TotalMicros int64       `json:"total_cost_micros"`
}

// energyBody is the electricity of one print.
type energyBody struct {
	Wh       float64 `json:"wh"`
	MeteredS int64   `json:"metered_s"`
	// CostMicros is the measuring extension's own figure, in Currency, and
	// absent where it has no price. Counted says it is part of what the
	// print cost: the operator's count_electricity decides.
	CostMicros *int64 `json:"cost_micros,omitempty"`
	Currency   string `json:"currency,omitempty"`
	Counted    bool   `json:"counted"`
	Source     string `json:"source"`
}

func jobOf(j ledger.Job, rule ledger.EnergyRule) jobBody {
	out := jobBody{
		JobID: j.JobID, DeviceID: j.DeviceID, DeviceName: j.DeviceName, DisplayName: j.DisplayName, Path: j.Path,
		Started: j.Started, Ended: j.Ended, Outcome: j.Outcome, Progress: j.Progress, TimePrintingS: j.TimePrintingS,
		Subject: j.Subject, GroupName: j.GroupName, Attribution: string(j.Attribution), ChargeTo: string(j.ChargeTo), Review: string(j.Review),
		Lines: make([]lineBody, 0, len(j.Lines)),
	}

	if j.Attribution == charge.SourceExtension {
		out.NamedBy = j.NamedBy
	}

	for _, l := range j.Lines {
		out.Grams += l.Grams
		out.CostMicros += l.CostMicros
		out.Unpriced = out.Unpriced || !l.Priced
		out.Lines = append(out.Lines, lineBody{
			ID: l.ID, Brand: l.Brand, Name: l.Name, Color: l.Color, SpoolID: l.SpoolID, SpoolSource: l.SpoolSource,
			FilamentSource: l.FilamentSource,
			Tool:           l.Tool, Material: l.Material, MaterialUUID: l.MaterialUUID, MM: l.MM, Grams: l.Grams,
			Source: string(l.Source), Priced: l.Priced, RuleID: l.RuleID, MicrosPerGram: l.MicrosPerGram,
			CostMicros: l.CostMicros, Currency: l.Currency, Note: l.Note,
		})
	}

	out.TotalMicros = out.CostMicros

	if e := j.Energy; e != nil {
		out.Energy = &energyBody{Wh: e.Wh, MeteredS: e.MeteredS, Currency: e.Currency, Counted: rule.Counts(*e), Source: e.Source}

		if e.Priced {
			out.Energy.CostMicros = &e.CostMicros
		}

		if out.Energy.Counted {
			out.TotalMicros += e.CostMicros
		}
	}

	return out
}

// status answers what the module is running on, and what an administrator
// still has to set up.
func (rt *Routes) status(w http.ResponseWriter, r *http.Request) {
	settings := rt.settings()

	book, err := rt.store.Book(r.Context())
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	// A person who sees only their own prints is told nothing of what is
	// left for an administrator to do.
	if _, restricted := rt.own(r); restricted {
		answer(w, http.StatusOK, map[string]any{
			"currency": settings.Currency, "failed_policy": string(settings.Policy),
			"principal": rt.who(r), "sees_all": false, "administrator": false, "price_rules": len(book),
			"unpriced_grams": 0, "pending_review": 0, "unassigned_prints": 0, "unpriced_types": []string{},
		})

		return
	}

	// Counted over the printers the caller may see, by queries of their own,
	// each on an index that holds only what it counts. The page asks for the status every time it opens.
	seen, err := rt.seen(r, false)
	if err != nil {
		rt.unseen(w, r, err)

		return
	}

	left, err := rt.store.Outstanding(r.Context(), seen)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	// The material types with a line no rule priced: the type prices to
	// write so that nothing goes uncosted.
	missing, err := rt.store.UnpricedTypes(r.Context(), seen)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	if missing == nil {
		missing = []string{}
	}

	answer(w, http.StatusOK, map[string]any{
		"unpriced_types":    missing,
		"currency":          settings.Currency,
		"failed_policy":     string(settings.Policy),
		"principal":         rt.who(r),
		"sees_all":          true,
		"administrator":     rt.administrator(r),
		"price_rules":       len(book),
		"unpriced_grams":    left.UnpricedGrams,
		"pending_review":    left.PendingReview,
		"unassigned_prints": left.Unassigned,
	})
}

func (rt *Routes) summary(w http.ResponseWriter, r *http.Request) {
	f, ok := rt.scoped(w, r)
	if !ok {
		return
	}

	by := ledger.Dimension(r.URL.Query().Get("by"))
	if by == "" {
		by = ledger.ByPerson
	}

	if !by.Valid() {
		invalid(w, r, "by", "write person, group, printer or material")

		return
	}

	rows, err := rt.store.Summary(r.Context(), by, f)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	type rowBody struct {
		Key           string  `json:"key"`
		Label         string  `json:"label,omitempty"`
		Prints        int     `json:"prints"`
		Failed        int     `json:"failed"`
		Grams         float64 `json:"grams"`
		UnpricedGrams float64 `json:"unpriced_grams"`
		CostMicros    int64   `json:"cost_micros"`
		UnknownUsage  int     `json:"unknown_usage"`
		// The electricity of the group's prints: how many were measured,
		// what they used, and the part of its cost that counts.
		// TotalMicros is CostMicros and that.
		Metered          int     `json:"metered_prints"`
		EnergyWh         float64 `json:"energy_wh"`
		EnergyCostMicros int64   `json:"energy_cost_micros"`
		TotalMicros      int64   `json:"total_cost_micros"`
	}

	out := make([]rowBody, 0, len(rows))
	for _, row := range rows {
		out = append(out, rowBody{
			Key: row.Key, Label: row.Label, Prints: row.Prints, Failed: row.Failed, Grams: row.Grams,
			UnpricedGrams: row.UnpricedGrams, CostMicros: row.CostMicros, UnknownUsage: row.UnknownUsage,
			Metered: row.Metered, EnergyWh: row.EnergyWh, EnergyCostMicros: row.EnergyCostMicros,
			TotalMicros: row.CostMicros + row.EnergyCostMicros,
		})
	}

	answer(w, http.StatusOK, map[string]any{"by": string(by), "currency": rt.settings().Currency, "rows": out})
}

func (rt *Routes) jobs(w http.ResponseWriter, r *http.Request) {
	f, ok := rt.scoped(w, r)
	if !ok {
		return
	}

	if f.Limit == 0 {
		f.Limit = 100
	}

	var (
		jobs  []ledger.Job
		total int
		err   error
	)

	// The prints on the bed are few and are asked for often, by the line on
	// every printer's card. They are read without counting anything: the
	// total is how many were answered.
	if f.OpenOnly {
		jobs, err = rt.store.Page(r.Context(), f)
		total = len(jobs)
	} else {
		jobs, total, err = rt.store.Jobs(r.Context(), f)
	}

	if err != nil {
		rt.fail(w, r, err)

		return
	}

	out := make([]jobBody, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, jobOf(j, f.Energy))
	}

	answer(w, http.StatusOK, map[string]any{"total": total, "jobs": out})
}

func (rt *Routes) job(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	j, err := rt.store.Job(r.Context(), id)
	if errors.Is(err, ledger.ErrNoJob) {
		refuse(w, r, JobNotFound.New("no print "+id).With(fault.StringParam("job_id", id)))

		return
	}

	if err != nil {
		rt.fail(w, r, err)

		return
	}

	// Somebody else's print reads as no print, so its id tells nothing. So
	// does one on a printer the caller may not see.
	who, restricted := rt.own(r)
	if restricted && (who == noOne || j.Subject != who) {
		refuse(w, r, JobNotFound.New("no print "+id).With(fault.StringParam("job_id", id)))

		return
	}

	seen, err := rt.seen(r, restricted)
	if err != nil {
		rt.unseen(w, r, err)

		return
	}

	if !seen.Has(j.DeviceID) {
		refuse(w, r, JobNotFound.New("no print "+id).With(fault.StringParam("job_id", id)))

		return
	}

	history, err := rt.store.Adjustments(r.Context(), id)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	type changeBody struct {
		At    time.Time `json:"at"`
		By    string    `json:"by"`
		Field string    `json:"field"`
		Old   string    `json:"old"`
		New   string    `json:"new"`
		Note  string    `json:"note,omitempty"`
	}

	changes := make([]changeBody, 0, len(history))
	for _, h := range history {
		c := changeBody{At: h.At, By: h.By, Field: h.Field, Old: h.Old, New: h.New, Note: h.Note}

		// A person who sees only their own prints is told that the print
		// changed and when, and not who else it was with, who changed it or
		// what they wrote: /people names nobody else to them either.
		if restricted {
			c.Note = ""
			c.By = ownName(c.By, who)

			if h.Field == "subject" {
				c.Old, c.New = ownName(c.Old, who), ownName(c.New, who)
			}
		}

		changes = append(changes, c)
	}

	answer(w, http.StatusOK, map[string]any{"job": jobOf(j, rt.settings().EnergyRule()), "adjustments": changes})
}

// ownName answers a name only where it is the caller's own.
func ownName(name, who string) string {
	if name == who {
		return name
	}

	return ""
}

// shown says the caller may see the print a change names, and answers the
// refusal when not. A print on a printer the caller may not see reads as no
// print, as it does to a read.
func (rt *Routes) shown(w http.ResponseWriter, r *http.Request, id string) bool {
	if rt.fleet == nil {
		return true
	}

	seen, err := rt.seen(r, false)
	if err != nil {
		rt.unseen(w, r, err)

		return false
	}

	j, err := rt.store.Job(r.Context(), id)
	if err != nil && !errors.Is(err, ledger.ErrNoJob) {
		rt.fail(w, r, err)

		return false
	}

	if err != nil || !seen.Has(j.DeviceID) {
		refuse(w, r, JobNotFound.New("no print "+id).With(fault.StringParam("job_id", id)))

		return false
	}

	return true
}

// read decodes a JSON body into v, refusing one that is too large, is not
// JSON or carries a field v does not have.
func read(w http.ResponseWriter, r *http.Request, v any) bool {
	decoder := json.NewDecoder(io.LimitReader(r.Body, maxBody))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(v); err != nil {
		invalid(w, r, "body", "send a JSON object with the fields openapi.json names")

		return false
	}

	return true
}

func (rt *Routes) adjust(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Subject  *string `json:"subject"`
		ChargeTo *string `json:"charge_to"`
		Resolve  bool    `json:"resolve"`
		Note     string  `json:"note"`
	}

	if !read(w, r, &body) {
		return
	}

	if !isText(body.Note, maxNote) {
		invalid(w, r, "note", "write at most 500 characters, with no line break or other control character")

		return
	}

	// Nobody, or a person as the host names one. Anything else would be
	// counted in a report under a name that is no person's, such as the
	// overhead's own key.
	if body.Subject != nil {
		subject := strings.TrimSpace(*body.Subject)
		if subject != "" && !isPerson(subject) {
			invalid(w, r, "subject", "write the person's subject, such as user:ana, or nothing for nobody")

			return
		}

		body.Subject = &subject
	}

	change := ledger.Change{Subject: body.Subject, Resolve: body.Resolve, Note: body.Note}

	// A print reassigned to another person takes that person's group.
	if body.Subject != nil {
		group := rt.groups(r.Context(), *body.Subject)
		change.GroupID, change.GroupName = group.ID, group.Name
	}

	if body.ChargeTo != nil {
		target := charge.Target(*body.ChargeTo)
		if target != charge.TargetUser && target != charge.TargetOverhead {
			invalid(w, r, "charge_to", "write user or overhead")

			return
		}

		change.ChargeTo = &target
	}

	id := r.PathValue("id")
	if !rt.shown(w, r, id) {
		return
	}

	changed, err := rt.store.Adjust(r.Context(), id, rt.who(r), change)

	switch {
	case errors.Is(err, ledger.ErrNoJob):
		refuse(w, r, JobNotFound.New("no print "+id).With(fault.StringParam("job_id", id)))
	case errors.Is(err, ledger.ErrNotSettled):
		refuse(w, r, JobNotSettled.New("print "+id+" is still on the bed").With(fault.StringParam("job_id", id)))
	case err != nil:
		rt.fail(w, r, err)
	default:
		if body.Subject != nil {
			_ = rt.store.SeePerson(r.Context(), *body.Subject, "")
		}

		answer(w, http.StatusOK, map[string]any{"changed": changed})
	}
}

// claim takes a caller's word for who a print it started belongs to. A
// queue starts prints as itself, so the audit trail names the queue: this is
// how the person who queued the file is charged instead.
//
// A claim is tied to its caller. It counts only for a print the server's
// audit trail says that caller started, so an extension can say who its own
// prints are for and nobody else's. A caller the host named nobody for is
// refused. A claim on a print known to be somebody else's is refused at
// once. One on a print the ledger does not hold yet waits, and is read when
// the print ends only if the caller turns out to have started it.
//
// The print is named by its job id, by the command that started it, or by
// its printer, which claims the caller's next print there. A print that
// ended within the last day is reassigned at once, unless the audit trail
// named a person for it or an administrator already assigned it. An older
// one is left as it is: the ledger of last month is not a program's to
// rewrite.
//
// This is the one change the host lets another extension make with nothing
// asked, so everything it stores is held to a shape and to a number: the
// person is a subject the host could have given, the print's name is an id,
// and only so many claims of one caller wait at once. The person is listed
// among the people when the claim is used on a print, and not before.
func (rt *Routes) claim(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Subject   string `json:"subject"`
		JobID     string `json:"job_id"`
		CommandID string `json:"command_id"`
		DeviceID  string `json:"device_id"`
	}

	if !read(w, r, &body) {
		return
	}

	subject := strings.TrimSpace(body.Subject)
	if !isPerson(subject) {
		invalid(w, r, "subject", "write the person's subject, such as user:ana")

		return
	}

	kind, key, field, named := ledger.ClaimKind(""), "", "", 0

	for _, by := range []struct {
		kind  ledger.ClaimKind
		field string
		value string
	}{
		{ledger.ClaimJob, "job_id", body.JobID},
		{ledger.ClaimCommand, "command_id", body.CommandID},
		{ledger.ClaimDevice, "device_id", body.DeviceID},
	} {
		if by.value != "" {
			kind, key, field = by.kind, by.value, by.field
			named++
		}
	}

	if named != 1 {
		invalid(w, r, "job_id", "name the print by exactly one of job_id, command_id and device_id")

		return
	}

	if !isKey(key) {
		invalid(w, r, field, "write an id of letters, digits and . _ : -, 128 characters at most")

		return
	}

	ctx, by := r.Context(), rt.who(r)
	if by == "" {
		refuse(w, r, CallerUnknown.New("a claim is taken only from a caller the server names"))

		return
	}

	jobID, settled, starter, known, err := rt.startedBy(ctx, kind, key)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	// Refused whether the print is on the bed or ended: who started it does
	// not change.
	if known && starter != by {
		refuse(w, r, NotYourPrint.New("the audit trail does not say the caller started that print"))

		return
	}

	if !settled {
		err = rt.store.PutClaim(ctx, kind, key, subject, by)

		switch {
		case errors.Is(err, ledger.ErrTooManyClaims):
			refuse(w, r, TooManyClaims.New("as many claims as the module keeps are waiting for their prints"))
		case err != nil:
			rt.fail(w, r, err)
		default:
			answer(w, http.StatusOK, map[string]any{"applied": false, "pending": true})
		}

		return
	}

	job, err := rt.store.Job(ctx, jobID)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	// A person the audit trail named, or one an administrator chose, is not
	// overwritten by a program's word. Nor is a print that ended more than a
	// day ago.
	if !rt.store.Claimable(job) {
		answer(w, http.StatusOK, map[string]any{"applied": false, "pending": false, "job_id": jobID})

		return
	}

	group := rt.groups(ctx, subject)

	_, err = rt.store.Adjust(ctx, jobID, by, ledger.Change{
		Subject: &subject, As: charge.SourceExtension, Note: "claimed by another extension",
		GroupID: group.ID, GroupName: group.Name, Claim: true,
	})

	// An operator assigned the print between the look above and the change.
	if errors.Is(err, ledger.ErrNotClaimable) {
		answer(w, http.StatusOK, map[string]any{"applied": false, "pending": false, "job_id": jobID})

		return
	}

	if err != nil {
		rt.fail(w, r, err)

		return
	}

	// The claim is used, so the person is one the ledger now names.
	if err = rt.store.SeePerson(ctx, subject, ""); err != nil {
		rt.log.WarnContext(ctx, "the person a print was claimed for could not be listed", "error", err)
	}

	answer(w, http.StatusOK, map[string]any{"applied": true, "pending": false, "job_id": jobID})
}

// startedBy answers what the ledger knows of the print a claim names: its
// id and whether it has ended, and who the audit trail says started it.
// known is false while the ledger cannot say who started it, which is a
// print or a command it has not seen yet, and any claim on a printer, which
// is for a print still to come. A print the ledger holds with nobody named
// for its start is known to be nobody's: it was started at the printer, or
// the module was not let read the audit trail.
func (rt *Routes) startedBy(ctx context.Context, kind ledger.ClaimKind, key string,
) (jobID string, settled bool, starter string, known bool, err error) {
	switch kind {
	case ledger.ClaimJob:
		job, jobErr := rt.store.Job(ctx, key)
		if errors.Is(jobErr, ledger.ErrNoJob) {
			return "", false, "", false, nil
		}

		if jobErr != nil {
			return "", false, "", false, jobErr
		}

		starter, err = rt.store.AuthorizedBy(ctx, job.CommandID)

		// A print on the bed whose command nobody is named for yet may be
		// one whose authorization the module has not read. Its claim waits,
		// and counts when the print ends only if the caller started it.
		known = job.Ended != nil || starter != "" || job.CommandID == ""

		return key, job.Ended != nil, starter, known, err
	case ledger.ClaimCommand:
		if starter, err = rt.store.AuthorizedBy(ctx, key); err != nil {
			return "", false, "", false, err
		}

		jobID, settled, err = rt.store.SettledJobByCommand(ctx, key)

		// A command nobody is named for may be one whose authorization the
		// module has not read yet. One with a print is known all the same.
		return jobID, settled, starter, starter != "" || settled, err
	case ledger.ClaimDevice:
	}

	return "", false, "", false, nil
}

func (rt *Routes) setMaterial(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MaterialUUID string `json:"material_uuid"`
		Brand        string `json:"brand"`
		Name         string `json:"name"`
		Color        string `json:"color"`
		// FilamentSource names where a filament given by id is kept.
		FilamentSource string `json:"filament_source"`
	}

	if !read(w, r, &body) {
		return
	}

	if !named(w, r, &body.Color, map[string]*string{
		"material_uuid": &body.MaterialUUID, "brand": &body.Brand, "name": &body.Name,
		"filament_source": &body.FilamentSource,
	}) {
		return
	}

	id, text := r.PathValue("id"), r.PathValue("line")

	line, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		refuse(w, r, LineNotFound.New("no line "+text).With(fault.StringParam("line_id", text)))

		return
	}

	if !rt.shown(w, r, id) {
		return
	}

	said := ledger.Filament{MaterialUUID: body.MaterialUUID, Brand: body.Brand, Name: body.Name, Color: body.Color}
	if said.MaterialUUID != "" {
		said.Source = body.FilamentSource
	}

	err = rt.store.SetLineMaterial(r.Context(), id, line, said, rt.who(r), rt.settings().Currency, rt.administrator(r))

	switch {
	case errors.Is(err, ledger.ErrPriced):
		refuse(w, r, PricedLine.New("line "+text+" of print "+id+" already has a price"))
	case errors.Is(err, ledger.ErrNoJob):
		refuse(w, r, JobNotFound.New("no print "+id).With(fault.StringParam("job_id", id)))
	case errors.Is(err, ledger.ErrNotSettled):
		refuse(w, r, JobNotSettled.New("print "+id+" is still on the bed").With(fault.StringParam("job_id", id)))
	case errors.Is(err, ledger.ErrNoLine):
		refuse(w, r, LineNotFound.New("print "+id+" has no line "+text).With(fault.StringParam("line_id", text)))
	case err != nil:
		rt.fail(w, r, err)
	default:
		j, jobErr := rt.store.Job(r.Context(), id)
		if jobErr != nil {
			rt.fail(w, r, jobErr)

			return
		}

		answer(w, http.StatusOK, jobOf(j, rt.settings().EnergyRule()))
	}
}

// refreshGroups gives every settled print that has no group the group its
// person is in now. A print that has one keeps it.
func (rt *Routes) refreshGroups(w http.ResponseWriter, r *http.Request) {
	seen, err := rt.seen(r, false)
	if err != nil {
		rt.unseen(w, r, err)

		return
	}

	stamped, err := rt.store.StampGroups(r.Context(), seen, func(ctx context.Context, subject string) (int64, string) {
		group := rt.groups(ctx, subject)

		return group.ID, group.Name
	})
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	answer(w, http.StatusOK, map[string]any{"stamped": stamped})
}

type ruleBody struct {
	ID           int64  `json:"id"`
	MaterialUUID string `json:"material_uuid,omitempty"`
	Brand        string `json:"brand,omitempty"`
	Name         string `json:"name,omitempty"`
	Color        string `json:"color,omitempty"`
	Type         string `json:"type,omitempty"`
	// FilamentSource says where the filament a rule names by id is kept.
	FilamentSource string     `json:"filament_source,omitempty"`
	Note           string     `json:"note,omitempty"`
	MicrosPerGram  int64      `json:"micros_per_gram"`
	MicrosPerKg    int64      `json:"micros_per_kg"`
	CreatedAt      time.Time  `json:"created_at"`
	CreatedBy      string     `json:"created_by,omitempty"`
	RetiredAt      *time.Time `json:"retired_at,omitempty"`
}

func ruleOf(r ledger.Rule) ruleBody {
	return ruleBody{
		ID: r.ID, MaterialUUID: r.MaterialUUID, Brand: r.Brand, Name: r.Name, Color: r.Color, Type: r.Type,
		FilamentSource: r.FilamentSource, Note: r.Note,
		MicrosPerGram: r.MicrosPerGram, MicrosPerKg: r.MicrosPerGram * gramsPerKilogram,
		CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy, RetiredAt: r.RetiredAt,
	}
}

// maxFilaments is the most filaments the picker is answered, across every
// extension asked.
const maxFilaments = 5000

// listFilaments answers the filaments every extension that keeps spools has
// stock of, each with the extension it is kept in, so a price is written by
// picking one and not by typing its name again. Without such an extension
// it answers none, and prices are written by name.
func (rt *Routes) listFilaments(w http.ResponseWriter, r *http.Request) {
	type filamentBody struct {
		UUID  string `json:"uuid"`
		Brand string `json:"brand"`
		Name  string `json:"name"`
		Type  string `json:"type"`
		Color string `json:"color"`
		// Source is the extension that keeps it. The same filament kept in
		// two extensions is listed once for each.
		Source string `json:"source"`
		// SpoolID is set where the extension lists spools and not
		// filaments: the id is then that of one spool.
		SpoolID string `json:"spool_id,omitempty"`
	}

	out := []filamentBody{}
	sources := []string{}

	// The stock is for whoever writes the prices. A person who sees only
	// their own prints is answered none of it.
	_, restricted := rt.own(r)

	if !restricted {
		for _, kept := range rt.filaments {
			held, there := kept.Filaments(r.Context())
			if !there {
				continue
			}

			sources = append(sources, kept.Source())

			for _, f := range held {
				if len(out) == maxFilaments {
					break
				}

				out = append(out, filamentBody{
					UUID: f.UUID, Brand: f.Brand, Name: f.Name, Type: f.Type, Color: f.ColorRGBA,
					Source: kept.Source(), SpoolID: f.SpoolID,
				})
			}
		}
	}

	// source is the first of sources, for a page written when one
	// extension was asked.
	source := ""
	if len(sources) > 0 {
		source = sources[0]
	}

	answer(w, http.StatusOK, map[string]any{
		"available": len(sources) > 0, "source": source, "sources": sources, "filaments": out,
	})
}

func (rt *Routes) prices(w http.ResponseWriter, r *http.Request) {
	// The prices in force are what a person's own prints were costed by.
	// Who wrote each, and the prices of the past, are the administrator's.
	_, restricted := rt.own(r)

	rules, err := rt.store.Rules(r.Context(), r.URL.Query().Get("retired") == "true" && !restricted)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	out := make([]ruleBody, 0, len(rules))

	for _, rule := range rules {
		body := ruleOf(rule)
		if restricted {
			body.CreatedBy = ""
		}

		out = append(out, body)
	}

	answer(w, http.StatusOK, map[string]any{"currency": rt.settings().Currency, "rules": out})
}

func (rt *Routes) addPrice(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MaterialUUID string `json:"material_uuid"`
		Brand        string `json:"brand"`
		Name         string `json:"name"`
		Color        string `json:"color"`
		Type         string `json:"type"`
		// FilamentSource names where a filament given by id is kept.
		FilamentSource string `json:"filament_source"`
		// Note tells this filament from another of the same names.
		Note        string `json:"note"`
		MicrosPerKg *int64 `json:"micros_per_kg"`
	}

	if !read(w, r, &body) {
		return
	}

	// A price is kept per gram in whole micros, so one below a thousand
	// micros a kilogram would be kept as nothing. It is refused and not
	// rounded to free. Zero itself is a price: the filament is free. The
	// ceiling keeps the cost of the heaviest line a number that still adds.
	if body.MicrosPerKg == nil || *body.MicrosPerKg < 0 || *body.MicrosPerKg > pricing.MaxMicrosPerKg ||
		(*body.MicrosPerKg > 0 && *body.MicrosPerKg < pricing.MinMicrosPerKg) {
		invalid(w, r, "micros_per_kg",
			"write the price of one kilogram in millionths of the currency unit: zero, or from 1000 to 1000000000000")

		return
	}

	if !named(w, r, &body.Color, map[string]*string{
		"material_uuid": &body.MaterialUUID, "brand": &body.Brand, "name": &body.Name,
		"type": &body.Type, "filament_source": &body.FilamentSource,
	}) {
		return
	}

	note, ok := priceNote(w, r, body.Note)
	if !ok {
		return
	}

	rule, err := rt.store.AddRule(r.Context(), pricing.Rule{
		MaterialUUID: body.MaterialUUID, Brand: body.Brand, Name: body.Name, Color: body.Color,
		Type:          strings.ToUpper(body.Type),
		MicrosPerGram: *body.MicrosPerKg / gramsPerKilogram,
	}, rt.who(r), body.FilamentSource)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	if note != "" {
		if err = rt.store.SetRuleNote(r.Context(), rule.ID, note); err != nil {
			rt.fail(w, r, err)

			return
		}

		rule.Note = note
	}

	answer(w, http.StatusCreated, ruleOf(rule))
}

// priceNote reads the note of a price: one line of text, a hundred
// characters at most.
func priceNote(w http.ResponseWriter, r *http.Request, text string) (string, bool) {
	note := strings.TrimSpace(text)
	if !isText(note, maxPriceNote) {
		invalid(w, r, "note", "write at most 100 characters, with no line break or other control character")

		return "", false
	}

	return note, true
}

// notePrice writes the note of a price, in force or retired. It changes no
// price and no print's cost: the note only says which filament the price is
// for, on the price and on the prints it priced.
func (rt *Routes) notePrice(w http.ResponseWriter, r *http.Request) {
	text := r.PathValue("id")

	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		refuse(w, r, RuleNotFound.New("no rule "+text).With(fault.StringParam("rule_id", text)))

		return
	}

	var body struct {
		Note string `json:"note"`
	}

	if !read(w, r, &body) {
		return
	}

	note, ok := priceNote(w, r, body.Note)
	if !ok {
		return
	}

	err = rt.store.SetRuleNote(r.Context(), id, note)

	switch {
	case errors.Is(err, ledger.ErrNoRule):
		refuse(w, r, RuleNotFound.New("no rule "+text).With(fault.StringParam("rule_id", text)))
	case err != nil:
		rt.fail(w, r, err)
	default:
		answer(w, http.StatusOK, map[string]any{"note": note})
	}
}

func (rt *Routes) retirePrice(w http.ResponseWriter, r *http.Request) {
	text := r.PathValue("id")

	id, err := strconv.ParseInt(text, 10, 64)
	if err == nil {
		err = rt.store.RetireRule(r.Context(), id)
	}

	if err != nil && !errors.Is(err, ledger.ErrNoRule) {
		var syntax *strconv.NumError
		if !errors.As(err, &syntax) {
			rt.fail(w, r, err)

			return
		}
	}

	if err != nil {
		refuse(w, r, RuleNotFound.New("no rule "+text+" in force").With(fault.StringParam("rule_id", text)))

		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (rt *Routes) applyPrices(w http.ResponseWriter, r *http.Request) {
	seen, err := rt.seen(r, false)
	if err != nil {
		rt.unseen(w, r, err)

		return
	}

	priced, err := rt.store.PriceUnpriced(r.Context(), rt.settings().Currency, seen)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	answer(w, http.StatusOK, map[string]any{"priced": priced})
}

func (rt *Routes) listPrinters(w http.ResponseWriter, r *http.Request) {
	owners, err := rt.store.PrinterDefaults(r.Context())
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	type printerBody struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		Model        string `json:"model,omitempty"`
		Connected    bool   `json:"connected"`
		DefaultOwner string `json:"default_owner"`
	}

	fleet := rt.printers.Printers()
	out := make([]printerBody, 0, len(fleet))

	// Who a printer's prints default to is the administrator's to see, and
	// so is the fleet. A person who sees only their own prints is answered
	// the printers those were made on.
	var mine map[string]bool

	who, restricted := rt.own(r)
	if restricted {
		owners = nil

		if mine, err = rt.store.DevicesOf(r.Context(), who); err != nil {
			rt.fail(w, r, err)

			return
		}
	}

	// Nobody is told of a printer the server does not show them.
	seen, err := rt.seen(r, false)
	if err != nil {
		rt.unseen(w, r, err)

		return
	}

	for _, p := range fleet {
		if (restricted && !mine[p.ID]) || !seen.Has(p.ID) {
			continue
		}

		out = append(out, printerBody{
			ID: p.ID, Name: p.Name, Model: p.Model, Connected: p.Connected, DefaultOwner: owners[p.ID],
		})
	}

	answer(w, http.StatusOK, map[string]any{"printers": out})
}

func (rt *Routes) setOwner(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Subject string `json:"subject"`
	}

	if !read(w, r, &body) {
		return
	}

	subject := strings.TrimSpace(body.Subject)
	if subject != "" && !isPerson(subject) {
		invalid(w, r, "subject", "write the person's subject, such as user:ana, or nothing for no default owner")

		return
	}

	// Only a printer the module follows has an owner. Any other id would be
	// a row nothing ever reads. One the caller may not see reads the same.
	id := r.PathValue("id")

	seen, err := rt.seen(r, false)
	if err != nil {
		rt.unseen(w, r, err)

		return
	}

	if !seen.Has(id) ||
		!slices.ContainsFunc(rt.printers.Printers(), func(p follow.Printer) bool { return p.ID == id }) {
		refuse(w, r, PrinterNotFound.New("no printer "+id).With(fault.StringParam("device_id", id)))

		return
	}

	if err := rt.store.SetPrinterDefault(r.Context(), id, subject, rt.who(r)); err != nil {
		rt.fail(w, r, err)

		return
	}

	_ = rt.store.SeePerson(r.Context(), subject, "")

	answer(w, http.StatusOK, map[string]any{"default_owner": subject})
}

// people answers everybody the module knows: the server's directory when it
// lists anybody, and everybody seen in the audit trail or on the page.
func (rt *Routes) people(w http.ResponseWriter, r *http.Request) {
	_, restricted := rt.own(r)

	again := false

	if rt.directory != nil && !restricted {
		rt.mu.Lock()

		var now time.Time
		if now, again = due(rt.listed, listEvery); again {
			// Noted before the read, so requests that arrive together do
			// not each ask the server.
			rt.listed = now
		}
		rt.mu.Unlock()
	}

	if again {
		// A server that signs people in through an identity provider, or one
		// that did not grant list_people, refuses or lists nobody. The people
		// the module has seen itself are still answered.
		listed, err := rt.directory.People(r.Context())
		if err != nil {
			rt.log.DebugContext(r.Context(), "the server's directory listed nobody", "error", err)
		}

		for _, p := range listed {
			if err = rt.store.SeePerson(r.Context(), p.Subject, p.Name); err != nil {
				rt.fail(w, r, err)

				return
			}
		}
	}

	seen, err := rt.store.People(r.Context())
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	type personBody struct {
		Subject string `json:"subject"`
		Name    string `json:"name"`
	}

	// A person who operates the module and is no administrator is told the
	// people of the printers the server shows them: whoever a print there
	// is attributed to and whoever its prints default to. Nobody is told of
	// a person only for having opened the page.
	var known map[string]bool

	if !restricted && !rt.administrator(r) {
		if known, err = rt.peopleOf(r); err != nil {
			rt.unseen(w, r, err)

			return
		}
	}

	out := make([]personBody, 0, len(seen))

	for _, p := range seen {
		// A person who sees only their own prints is told only of themselves.
		if (restricted || (known != nil && !known[p.Subject])) && p.Subject != rt.who(r) {
			continue
		}

		out = append(out, personBody{Subject: p.Subject, Name: p.Name})
	}

	answer(w, http.StatusOK, map[string]any{"people": out})
}

// peopleOf answers the people of the printers the caller is shown.
func (rt *Routes) peopleOf(r *http.Request) (map[string]bool, error) {
	seen, err := rt.seen(r, false)
	if err != nil {
		return nil, err
	}

	known, err := rt.store.SubjectsOn(r.Context(), seen)
	if err != nil {
		return nil, err
	}

	owners, err := rt.store.PrinterDefaults(r.Context())
	if err != nil {
		return nil, err
	}

	for device, owner := range owners {
		if seen.Has(device) {
			known[owner] = true
		}
	}

	return known, nil
}

// The export is answered a page of prints at a time. The host holds a whole
// answer in memory and turns one over a mebibyte into a failure with no
// body, so a ledger of any size is read as pages that each fit.
const (
	// exportPage is how many prints one page of the export holds, when the
	// caller names no fewer.
	exportPage = ledger.MaxPage
	// exportBytes is the most one page may weigh. It leaves room under the
	// host's bound for the answer's headers.
	exportBytes = routesapi.MaxModuleBody - 64<<10
)

// export answers the filter's prints as CSV, one row per usage line and one
// for a print whose usage is unknown, for a spreadsheet or a finance system.
//
// offset and limit page by print, newest first. The heading row is written
// on the first page only, so the pages put end to end are one file. A page
// with no rows after the first says the export is whole. Nothing is counted:
// a caller reads on until a page comes back empty.
func (rt *Routes) export(w http.ResponseWriter, r *http.Request) {
	f, ok := rt.scoped(w, r)
	if !ok {
		return
	}

	if f.Limit == 0 || f.Limit > exportPage {
		f.Limit = exportPage
	}

	// The export is of settled prints, as it always was.
	f.OpenToo, f.OpenOnly = false, false

	jobs, err := rt.store.Page(r.Context(), f)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	var page bytes.Buffer

	out := csv.NewWriter(&page)

	if f.Offset == 0 {
		_ = out.Write([]string{
			"job_id", "ended", "printer", "file", "outcome", "person", "attribution", "charge_to", "review",
			"tool", "material", "source", "mm", "grams", "price_per_kg", "cost", "currency", "brand", "product", "group", "color", "spool", "note",
			"energy_wh", "energy_cost", "energy_currency", "named_by", "filament_source",
		})
	}

	for _, j := range jobs {
		writeJob(out, j, f.Energy)
	}

	out.Flush()

	// Said as a refusal the caller can act on, and not left to the host to
	// turn into a failure that says nothing.
	if page.Len() > exportBytes {
		refuse(w, r, PageTooLarge.
			New("these "+strconv.Itoa(len(jobs))+" prints do not fit one answer").
			With(fault.IntParam("limit", int64(f.Limit))))

		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="filament-usage.csv"`)

	_, _ = w.Write(page.Bytes())
}

// writeJob writes one print's rows. Every cell that carries another party's
// words is made safe for a spreadsheet. The times and the numbers are this
// module's own writing and are left as they are, so a negative number stays
// a number.
//
// A print's electricity is written on its first row only, so a column adds
// up to what the prints used. Its cost is written where it counts. The last
// two columns say which extension named the person, and which keeps the
// filament the line's price is linked to.
func writeJob(out *csv.Writer, j ledger.Job, rule ledger.EnergyRule) {
	ended := ""
	if j.Ended != nil {
		ended = j.Ended.UTC().Format(time.RFC3339)
	}

	safe := spreadsheetSafe

	head := []string{
		safe(j.JobID), ended, safe(j.DeviceName), safe(j.DisplayName), safe(j.Outcome), safe(j.Subject),
		safe(string(j.Attribution)), safe(string(j.ChargeTo)), safe(string(j.Review)),
	}

	// Which extension named the person, only where one did.
	namedBy := ""
	if j.Attribution == charge.SourceExtension {
		namedBy = safe(j.NamedBy)
	}

	power := []string{"", "", ""}

	if e := j.Energy; e != nil {
		power[0] = strconv.FormatFloat(e.Wh, 'f', 3, 64)

		if rule.Counts(*e) {
			power[1], power[2] = money(e.CostMicros), safe(e.Currency)
		}
	}

	if len(j.Lines) == 0 {
		_ = out.Write(append(append(head, "", "", "", "", "", "", "", "", "", "", safe(j.GroupName), "", "", ""), append(power, namedBy, "")...))

		return
	}

	for i, l := range j.Lines {
		if i > 0 {
			power = []string{"", "", ""}
		}

		price, cost := "", ""
		if l.Priced {
			price = money(l.MicrosPerGram * gramsPerKilogram)
			cost = money(l.CostMicros)
		}

		_ = out.Write(append(head[:len(head):len(head)],
			safe(l.Tool), safe(l.Material), safe(string(l.Source)),
			strconv.FormatFloat(l.MM, 'f', 1, 64), strconv.FormatFloat(l.Grams, 'f', 2, 64),
			price, cost, safe(l.Currency), safe(l.Brand), safe(l.Name), safe(j.GroupName), safe(l.Color), safe(l.SpoolID), safe(l.Note),
			power[0], power[1], power[2], namedBy, safe(l.FilamentSource)))
	}
}

// money writes micros as a decimal number of the currency unit, to four
// places, without a float in between.
func money(micros int64) string {
	sign := ""
	if micros < 0 {
		sign, micros = "-", -micros
	}

	const perTenThousandth = pricing.MicrosPerUnit / 10_000

	rounded := (micros + perTenThousandth/2) / perTenThousandth

	return sign + strconv.FormatInt(rounded/10_000, 10) + "." + pad(rounded%10_000)
}

func pad(n int64) string {
	text := strconv.FormatInt(n, 10)

	return strings.Repeat("0", 4-len(text)) + text
}
