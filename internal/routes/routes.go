// Package routes is the module's HTTP surface: the reports, the prints, the
// price book and the printers' default owners.
//
// Every path is relative to the mount. The host decides who may call: it
// takes view_resource on the module's instance before a GET and
// operate_resource before anything else, so an operator chooses who reads
// the reports and who may change the price book by granting those two.
package routes

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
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

// Filaments lists the filaments the spool extension holds, as spools.Client
// does. It answers false where that extension is not installed.
type Filaments interface {
	Filaments(ctx context.Context) ([]spools.Filament, bool)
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
	filaments Filaments
	who       func(*http.Request) string
	log       *slog.Logger
	mux       *http.ServeMux
}

// New returns the routes on a ledger. directory, groupOf and access may be
// nil. Without access everybody who may call sees the whole ledger.
func New(store *ledger.Store, printers Printers, directory Directory, settings func() follow.Settings,
	groupOf groups.Lookup, access Access, log *slog.Logger,
) *Routes {
	if groupOf == nil {
		groupOf = groups.None
	}

	rt := &Routes{
		store: store, printers: printers, directory: directory, settings: settings, groups: groupOf,
		access: access, who: routesapi.PrincipalOf, log: log,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", rt.status)
	mux.HandleFunc("GET /summary", rt.summary)
	mux.HandleFunc("GET /jobs", rt.jobs)
	mux.HandleFunc("GET /jobs/{id}", rt.job)
	mux.HandleFunc("PATCH /jobs/{id}", rt.adjust)
	mux.HandleFunc("PUT /jobs/{id}/lines/{line}/material", rt.setMaterial)
	mux.HandleFunc("PUT /claims", rt.claim)
	mux.HandleFunc("POST /groups/refresh", rt.refreshGroups)
	mux.HandleFunc("GET /export", rt.export)
	mux.HandleFunc("GET /filaments", rt.listFilaments)
	mux.HandleFunc("GET /prices", rt.prices)
	mux.HandleFunc("POST /prices", rt.addPrice)
	mux.HandleFunc("DELETE /prices/{id}", rt.retirePrice)
	mux.HandleFunc("POST /prices/apply", rt.applyPrices)
	mux.HandleFunc("GET /printers", rt.listPrinters)
	mux.HandleFunc("PUT /printers/{id}/owner", rt.setOwner)
	mux.HandleFunc("GET /people", rt.people)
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

// WithFilaments gives the routes the spool extension's filaments, which a
// price can then be written for by picking one.
func (rt *Routes) WithFilaments(filaments Filaments) *Routes {
	rt.filaments = filaments

	return rt
}

// ServeHTTP notes who is calling, so a person who opens the page is in the
// list of people even on a server whose directory lists nobody.
func (rt *Routes) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if who := rt.who(r); strings.HasPrefix(who, "user:") {
		if err := rt.store.SeePerson(r.Context(), who, ""); err != nil {
			rt.log.WarnContext(r.Context(), "the caller could not be recorded", "error", err)
		}
	}

	rt.mux.ServeHTTP(w, r)
}

// own answers the one person whose prints the caller may see, and false for
// a caller who sees the whole ledger.
//
// Everybody the host lets call a read sees their own prints and costs. The
// whole ledger, with everybody's, is for a person who may also operate this
// module: the one who keeps the price book and reassigns prints. When the
// host cannot say, the caller is shown their own only, which leaks nothing.
func (rt *Routes) own(r *http.Request) (string, bool) {
	who := rt.who(r)
	if rt.access == nil || who == "" {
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

	if who, restricted := rt.own(r); restricted {
		f.Subject = &who
	}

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
	ID            int64   `json:"id"`
	Tool          string  `json:"tool"`
	Material      string  `json:"material"`
	Brand         string  `json:"brand,omitempty"`
	Name          string  `json:"name,omitempty"`
	Color         string  `json:"color,omitempty"`
	SpoolID       string  `json:"spool_id,omitempty"`
	SpoolSource   string  `json:"spool_source,omitempty"`
	MaterialUUID  string  `json:"material_uuid,omitempty"`
	MM            float64 `json:"mm"`
	Grams         float64 `json:"grams"`
	Source        string  `json:"source"`
	Priced        bool    `json:"priced"`
	RuleID        int64   `json:"rule_id,omitempty"`
	MicrosPerGram int64   `json:"micros_per_gram,omitempty"`
	CostMicros    int64   `json:"cost_micros"`
	Currency      string  `json:"currency,omitempty"`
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
	ChargeTo      string     `json:"charge_to"`
	Review        string     `json:"review"`
	Grams         float64    `json:"grams"`
	CostMicros    int64      `json:"cost_micros"`
	Unpriced      bool       `json:"unpriced"`
	Lines         []lineBody `json:"lines"`
}

func jobOf(j ledger.Job) jobBody {
	out := jobBody{
		JobID: j.JobID, DeviceID: j.DeviceID, DeviceName: j.DeviceName, DisplayName: j.DisplayName, Path: j.Path,
		Started: j.Started, Ended: j.Ended, Outcome: j.Outcome, Progress: j.Progress, TimePrintingS: j.TimePrintingS,
		Subject: j.Subject, GroupName: j.GroupName, Attribution: string(j.Attribution), ChargeTo: string(j.ChargeTo), Review: string(j.Review),
		Lines: make([]lineBody, 0, len(j.Lines)),
	}

	for _, l := range j.Lines {
		out.Grams += l.Grams
		out.CostMicros += l.CostMicros
		out.Unpriced = out.Unpriced || !l.Priced
		out.Lines = append(out.Lines, lineBody{
			ID: l.ID, Brand: l.Brand, Name: l.Name, Color: l.Color, SpoolID: l.SpoolID, SpoolSource: l.SpoolSource,
			Tool: l.Tool, Material: l.Material, MaterialUUID: l.MaterialUUID, MM: l.MM, Grams: l.Grams,
			Source: string(l.Source), Priced: l.Priced, RuleID: l.RuleID, MicrosPerGram: l.MicrosPerGram,
			CostMicros: l.CostMicros, Currency: l.Currency,
		})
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
			"principal": rt.who(r), "sees_all": false, "price_rules": len(book),
			"unpriced_grams": 0, "pending_review": 0, "unassigned_prints": 0, "unpriced_types": []string{},
		})

		return
	}

	pending, err := rt.count(r.Context(), ledger.Filter{Review: charge.ReviewPending})
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	nobody := ""

	unassigned, err := rt.count(r.Context(), ledger.Filter{Subject: &nobody, ChargeTo: charge.TargetUser})
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	all, err := rt.store.Summary(r.Context(), ledger.ByMaterial, ledger.Filter{})
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	unpriced := 0.0
	for _, row := range all {
		unpriced += row.UnpricedGrams
	}

	// The material types with a line no rule priced: the type prices to
	// write so that nothing goes uncosted.
	missing, err := rt.store.UnpricedTypes(r.Context())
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
		"price_rules":       len(book),
		"unpriced_grams":    unpriced,
		"pending_review":    pending,
		"unassigned_prints": unassigned,
	})
}

func (rt *Routes) count(ctx context.Context, f ledger.Filter) (int, error) {
	f.Limit = 1
	_, total, err := rt.store.Jobs(ctx, f)

	return total, err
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
	}

	out := make([]rowBody, 0, len(rows))
	for _, row := range rows {
		out = append(out, rowBody{
			Key: row.Key, Label: row.Label, Prints: row.Prints, Failed: row.Failed, Grams: row.Grams,
			UnpricedGrams: row.UnpricedGrams, CostMicros: row.CostMicros, UnknownUsage: row.UnknownUsage,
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

	jobs, total, err := rt.store.Jobs(r.Context(), f)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	out := make([]jobBody, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, jobOf(j))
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

	// Somebody else's print reads as no print, so its id tells nothing.
	if who, restricted := rt.own(r); restricted && j.Subject != who {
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
		changes = append(changes, changeBody{At: h.At, By: h.By, Field: h.Field, Old: h.Old, New: h.New, Note: h.Note})
	}

	answer(w, http.StatusOK, map[string]any{"job": jobOf(j), "adjustments": changes})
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

// claim takes another extension's word for who a print belongs to. A queue
// starts prints as itself, so the audit trail names the queue: this is how
// the person who queued the file is charged instead.
//
// The print is named by its job id, by the command that started it, or by
// its printer, which claims the next print there. A print that has already
// ended is reassigned at once, unless the audit trail named a person for it
// or an administrator already assigned it. Otherwise the claim waits for the
// print to end.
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
	if !charge.IsPerson(subject) {
		invalid(w, r, "subject", "write the person's subject, such as user:ana")

		return
	}

	kind, key, named := ledger.ClaimKind(""), "", 0

	for k, v := range map[ledger.ClaimKind]string{
		ledger.ClaimJob: body.JobID, ledger.ClaimCommand: body.CommandID, ledger.ClaimDevice: body.DeviceID,
	} {
		if v != "" {
			kind, key = k, v
			named++
		}
	}

	if named != 1 {
		invalid(w, r, "job_id", "name the print by exactly one of job_id, command_id and device_id")

		return
	}

	ctx, by := r.Context(), rt.who(r)

	if err := rt.store.SeePerson(ctx, subject, ""); err != nil {
		rt.fail(w, r, err)

		return
	}

	jobID, settled, err := rt.settledFor(ctx, kind, key)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	if !settled {
		if err = rt.store.PutClaim(ctx, kind, key, subject, by); err != nil {
			rt.fail(w, r, err)

			return
		}

		answer(w, http.StatusOK, map[string]any{"applied": false, "pending": true})

		return
	}

	job, err := rt.store.Job(ctx, jobID)
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	// A person the audit trail named, or one an administrator chose, is not
	// overwritten by a program's word.
	if job.Attribution == charge.SourceManual ||
		(job.Attribution == charge.SourceAudit && charge.IsPerson(job.Subject)) {
		answer(w, http.StatusOK, map[string]any{"applied": false, "pending": false, "job_id": jobID})

		return
	}

	group := rt.groups(ctx, subject)

	if _, err = rt.store.Adjust(ctx, jobID, by, ledger.Change{
		Subject: &subject, As: charge.SourceExtension, Note: "claimed by another extension",
		GroupID: group.ID, GroupName: group.Name,
	}); err != nil {
		rt.fail(w, r, err)

		return
	}

	answer(w, http.StatusOK, map[string]any{"applied": true, "pending": false, "job_id": jobID})
}

// settledFor answers the settled print a claim names, and false when the
// print has not ended or the ledger does not hold it. A claim on a printer
// is always for a print still to come.
func (rt *Routes) settledFor(ctx context.Context, kind ledger.ClaimKind, key string) (string, bool, error) {
	switch kind {
	case ledger.ClaimJob:
		job, err := rt.store.Job(ctx, key)
		if errors.Is(err, ledger.ErrNoJob) {
			return "", false, nil
		}

		return key, err == nil && job.Ended != nil, err
	case ledger.ClaimCommand:
		return rt.store.SettledJobByCommand(ctx, key)
	case ledger.ClaimDevice:
	}

	return "", false, nil
}

// setMaterial says which filament one line of a print consumed, by its maker
// and product, and prices the line again. A printer reports only the type.
func (rt *Routes) setMaterial(w http.ResponseWriter, r *http.Request) {
	var body struct {
		MaterialUUID string `json:"material_uuid"`
		Brand        string `json:"brand"`
		Name         string `json:"name"`
		Color        string `json:"color"`
	}

	if !read(w, r, &body) {
		return
	}

	id, text := r.PathValue("id"), r.PathValue("line")

	line, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		refuse(w, r, LineNotFound.New("no line "+text).With(fault.StringParam("line_id", text)))

		return
	}

	err = rt.store.SetLineMaterial(r.Context(), id, line, ledger.Filament{
		MaterialUUID: strings.TrimSpace(body.MaterialUUID), Brand: strings.TrimSpace(body.Brand),
		Name: strings.TrimSpace(body.Name), Color: strings.TrimSpace(body.Color),
	}, rt.who(r), rt.settings().Currency)

	switch {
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

		answer(w, http.StatusOK, jobOf(j))
	}
}

// refreshGroups gives every settled print that has no group the group its
// person is in now. A print that has one keeps it.
func (rt *Routes) refreshGroups(w http.ResponseWriter, r *http.Request) {
	stamped, err := rt.store.StampGroups(r.Context(), func(ctx context.Context, subject string) (int64, string) {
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
	MicrosPerGram  int64      `json:"micros_per_gram"`
	MicrosPerKg    int64      `json:"micros_per_kg"`
	CreatedAt      time.Time  `json:"created_at"`
	CreatedBy      string     `json:"created_by,omitempty"`
	RetiredAt      *time.Time `json:"retired_at,omitempty"`
}

func ruleOf(r ledger.Rule) ruleBody {
	return ruleBody{
		ID: r.ID, MaterialUUID: r.MaterialUUID, Brand: r.Brand, Name: r.Name, Color: r.Color, Type: r.Type,
		FilamentSource: r.FilamentSource,
		MicrosPerGram:  r.MicrosPerGram, MicrosPerKg: r.MicrosPerGram * gramsPerKilogram,
		CreatedAt: r.CreatedAt, CreatedBy: r.CreatedBy, RetiredAt: r.RetiredAt,
	}
}

// listFilaments answers the filaments the spool extension has stock of, so a
// price is written by picking one and not by typing its name again. Without
// that extension it answers none, and prices are written by name.
func (rt *Routes) listFilaments(w http.ResponseWriter, r *http.Request) {
	type filamentBody struct {
		UUID  string `json:"uuid"`
		Brand string `json:"brand"`
		Name  string `json:"name"`
		Type  string `json:"type"`
		Color string `json:"color"`
	}

	out := []filamentBody{}
	available := false

	if rt.filaments != nil {
		var held []spools.Filament

		if held, available = rt.filaments.Filaments(r.Context()); available {
			for _, f := range held {
				out = append(out, filamentBody{UUID: f.UUID, Brand: f.Brand, Name: f.Name, Type: f.Type, Color: f.ColorRGBA})
			}
		}
	}

	source := ""
	if available {
		source = spools.Source
	}

	answer(w, http.StatusOK, map[string]any{"available": available, "source": source, "filaments": out})
}

func (rt *Routes) prices(w http.ResponseWriter, r *http.Request) {
	rules, err := rt.store.Rules(r.Context(), r.URL.Query().Get("retired") == "true")
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	out := make([]ruleBody, 0, len(rules))
	for _, rule := range rules {
		out = append(out, ruleOf(rule))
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
		MicrosPerKg    *int64 `json:"micros_per_kg"`
	}

	if !read(w, r, &body) {
		return
	}

	if body.MicrosPerKg == nil || *body.MicrosPerKg < 0 {
		invalid(w, r, "micros_per_kg", "write the price of one kilogram in millionths of the currency unit, zero or more")

		return
	}

	rule, err := rt.store.AddRule(r.Context(), pricing.Rule{
		MaterialUUID: strings.TrimSpace(body.MaterialUUID), Brand: strings.TrimSpace(body.Brand),
		Name: strings.TrimSpace(body.Name), Color: strings.TrimSpace(body.Color),
		Type:          strings.ToUpper(strings.TrimSpace(body.Type)),
		MicrosPerGram: *body.MicrosPerKg / gramsPerKilogram,
	}, rt.who(r), strings.TrimSpace(body.FilamentSource))
	if err != nil {
		rt.fail(w, r, err)

		return
	}

	answer(w, http.StatusCreated, ruleOf(rule))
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
	priced, err := rt.store.PriceUnpriced(r.Context(), rt.settings().Currency)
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

	// Who a printer's prints default to is the administrator's to see.
	if _, restricted := rt.own(r); restricted {
		owners = nil
	}

	for _, p := range fleet {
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

	if err := rt.store.SetPrinterDefault(r.Context(), r.PathValue("id"), subject, rt.who(r)); err != nil {
		rt.fail(w, r, err)

		return
	}

	_ = rt.store.SeePerson(r.Context(), subject, "")

	answer(w, http.StatusOK, map[string]any{"default_owner": subject})
}

// people answers everybody the module knows: the server's directory when it
// lists anybody, and everybody seen in the audit trail or on the page.
func (rt *Routes) people(w http.ResponseWriter, r *http.Request) {
	who, restricted := rt.own(r)

	if rt.directory != nil && !restricted {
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

	out := make([]personBody, 0, len(seen))

	for _, p := range seen {
		// A person who sees only their own prints is told only of themselves.
		if restricted && p.Subject != who {
			continue
		}

		out = append(out, personBody{Subject: p.Subject, Name: p.Name})
	}

	answer(w, http.StatusOK, map[string]any{"people": out})
}

// export answers the filter's prints as CSV, one row per usage line and one
// for a print whose usage is unknown, for a spreadsheet or a finance system.
func (rt *Routes) export(w http.ResponseWriter, r *http.Request) {
	f, ok := rt.scoped(w, r)
	if !ok {
		return
	}

	f.Limit, f.Offset = ledger.MaxPage, 0

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="filament-usage.csv"`)

	out := csv.NewWriter(w)
	defer out.Flush()

	_ = out.Write([]string{
		"job_id", "ended", "printer", "file", "outcome", "person", "attribution", "charge_to", "review",
		"tool", "material", "source", "mm", "grams", "price_per_kg", "cost", "currency", "brand", "product", "group", "color", "spool",
	})

	for {
		jobs, total, err := rt.store.Jobs(r.Context(), f)
		if err != nil {
			rt.log.ErrorContext(r.Context(), "the export stopped", "error", err)

			return
		}

		for _, j := range jobs {
			writeJob(out, j)
		}

		f.Offset += len(jobs)
		if len(jobs) == 0 || f.Offset >= total {
			return
		}
	}
}

func writeJob(out *csv.Writer, j ledger.Job) {
	ended := ""
	if j.Ended != nil {
		ended = j.Ended.UTC().Format(time.RFC3339)
	}

	head := []string{
		j.JobID, ended, j.DeviceName, j.DisplayName, j.Outcome, j.Subject,
		string(j.Attribution), string(j.ChargeTo), string(j.Review),
	}

	if len(j.Lines) == 0 {
		_ = out.Write(append(head, "", "", "", "", "", "", "", "", "", "", j.GroupName, "", ""))

		return
	}

	for _, l := range j.Lines {
		price, cost := "", ""
		if l.Priced {
			price = money(l.MicrosPerGram * gramsPerKilogram)
			cost = money(l.CostMicros)
		}

		_ = out.Write(append(head[:len(head):len(head)],
			l.Tool, l.Material, string(l.Source),
			strconv.FormatFloat(l.MM, 'f', 1, 64), strconv.FormatFloat(l.Grams, 'f', 2, 64),
			price, cost, l.Currency, l.Brand, l.Name, j.GroupName, l.Color, l.SpoolID))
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
