package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

// Overhead is the key of the farm's overhead in a summary by person.
const Overhead = "#overhead"

// MaxPage is the most prints one page of a listing answers.
const MaxPage = 500

// Filter narrows a report. A zero field narrows nothing. From and To bound
// when the print ended, From included and To not.
type Filter struct {
	From, To time.Time
	// Subject narrows to one person's prints, and Unassigned to nobody's.
	Subject  *string
	DeviceID string
	Review   charge.Review
	ChargeTo charge.Target
	Limit    int
	Offset   int
	OpenToo  bool
	// OpenOnly narrows to the prints still on the bed.
	OpenOnly   bool
	OnlyFailed bool
	// Nothing matches no print at all. It is for a caller nobody vouches
	// for, who is answered an empty report and not a refusal.
	Nothing bool
	// Seen narrows to the printers the caller may see. Nil narrows nothing.
	Seen *Seen
	// Energy says when the cost of electricity counts in a summary.
	Energy EnergyRule
}

// Seen is the printers a caller's reports are drawn from: the ones the
// server shows that caller.
type Seen struct {
	// Devices is the printers the server lists for the caller.
	Devices []string
	// Gone matches as well a print on a printer the server no longer has,
	// which is one not among Fleet. Nobody can be shown such a printer, so
	// the server cannot answer for it.
	Gone bool
	// Fleet is every printer the server has now.
	Fleet []string
}

// Has says the caller may see a print made on the printer.
func (s *Seen) Has(deviceID string) bool {
	if s == nil {
		return true
	}

	for _, id := range s.Devices {
		if id == deviceID {
			return true
		}
	}

	if !s.Gone {
		return false
	}

	for _, id := range s.Fleet {
		if id == deviceID {
			return false
		}
	}

	return true
}

// condition writes s as a condition on column, numbering its placeholders
// after the n already used, and answers the values for them.
func (s *Seen) condition(column string, n int) (string, []any) {
	if s == nil {
		return "1 = 1", nil
	}

	var args []any

	list := func(ids []string) string {
		marks := make([]string, 0, len(ids))

		for _, id := range ids {
			args = append(args, id)
			marks = append(marks, "$"+strconv.Itoa(n+len(args)))
		}

		return strings.Join(marks, ", ")
	}

	shown := "1 = 0"
	if len(s.Devices) > 0 {
		shown = column + " IN (" + list(s.Devices) + ")"
	}

	if !s.Gone {
		return shown, args
	}

	if len(s.Fleet) == 0 {
		return "1 = 1", nil
	}

	return "(" + shown + " OR " + column + " NOT IN (" + list(s.Fleet) + "))", args
}

// where writes the filter as conditions on jobs j, numbering placeholders
// from $1.
func (f Filter) where() (string, []any) {
	clause, args := "WHERE 1 = 1", []any{}

	if f.Nothing {
		clause = "WHERE 1 = 0"
	}

	add := func(condition string, value any) {
		args = append(args, value)
		clause += fmt.Sprintf(" AND "+condition, len(args))
	}

	switch {
	case f.OpenOnly:
		clause += " AND j.ended_at IS NULL"
	case !f.OpenToo:
		clause += " AND j.ended_at IS NOT NULL"
	}

	if !f.From.IsZero() {
		add("COALESCE(j.ended_at, j.started_at) >= $%d", at(f.From))
	}

	if !f.To.IsZero() {
		add("COALESCE(j.ended_at, j.started_at) < $%d", at(f.To))
	}

	if f.Subject != nil {
		add("j.subject = $%d", *f.Subject)
	}

	if f.DeviceID != "" {
		add("j.device_id = $%d", f.DeviceID)
	}

	if f.Review != "" {
		add("j.review = $%d", string(f.Review))
	}

	if f.ChargeTo != "" {
		add("j.charge_to = $%d", string(f.ChargeTo))
	}

	if f.OnlyFailed {
		clause += " AND j.outcome <> 'finished' AND j.outcome <> ''"
	}

	if f.Seen != nil {
		condition, values := f.Seen.condition("j.device_id", len(args))
		clause += " AND " + condition
		args = append(args, values...)
	}

	return clause, args
}

// Job is one print as a report shows it.
type Job struct {
	Start

	Ended         *time.Time
	Outcome       string
	Progress      float64
	TimePrintingS *int64
	Subject       string
	Attribution   charge.Source
	// NamedBy is which extension named the person, for a print another
	// extension named one for, else empty.
	NamedBy   string
	ChargeTo  charge.Target
	Review    charge.Review
	GroupID   int64
	GroupName string
	Lines     []PricedLine
	// Energy is the electricity the print used, nil where no extension
	// measured it.
	Energy *Energy
}

// Jobs answers one page of prints, newest first, with what each consumed,
// and how many prints the filter matches in all.
func (s *Store) Jobs(ctx context.Context, f Filter) ([]Job, int, error) {
	where, args := f.where()

	var total int
	//nolint:gosec // where is built from fixed conditions; every value is a placeholder.
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jobs j `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count the prints: %w", err)
	}

	jobs, err := s.Page(ctx, f)
	if err != nil {
		return nil, 0, err
	}

	return jobs, total, nil
}

// Page answers one page of prints as Jobs does, without counting how many
// the filter matches in all. It is for a caller that reads page after page,
// or one that only wants the page.
func (s *Store) Page(ctx context.Context, f Filter) ([]Job, error) {
	where, args := f.where()

	limit := f.Limit
	if limit <= 0 || limit > MaxPage {
		limit = MaxPage
	}

	//nolint:gosec // as above.
	rows, err := s.db.QueryContext(ctx, `
		SELECT j.job_id, j.device_id, j.device_name, j.device_job_id, j.path, j.display_name, j.command_id,
			j.started_at, j.ended_at, j.outcome, j.progress, j.time_printing_s,
			j.subject, j.attribution, j.named_by, j.charge_to, j.review, j.group_id, j.group_name
		FROM jobs j `+where+fmt.Sprintf(`
		ORDER BY COALESCE(j.ended_at, j.started_at) DESC, j.job_id DESC LIMIT %d OFFSET %d`, limit, max(f.Offset, 0)),
		args...)
	if err != nil {
		return nil, fmt.Errorf("read the prints: %w", err)
	}

	jobs, err := scanJobs(rows)
	if err != nil {
		return nil, err
	}

	if err = s.fillLines(ctx, jobs); err != nil {
		return nil, err
	}

	if err = s.fillEnergy(ctx, jobs); err != nil {
		return nil, err
	}

	return jobs, nil
}

// Outstanding is what is left for an administrator to do.
type Outstanding struct {
	// PendingReview is how many settled prints wait for a review, and
	// Unassigned how many are charged to a person and attributed to nobody.
	PendingReview, Unassigned int
	// UnpricedGrams is the weight no rule has priced.
	UnpricedGrams float64
}

// Outstanding counts what is left to do on the printers seen names, and over
// the whole ledger for nil. Each count reads an index that holds only the
// rows it counts, so none of them grows with the history. The conditions are
// written out and not passed as values: that is what lets both engines pick
// those indexes.
func (s *Store) Outstanding(ctx context.Context, seen *Seen) (Outstanding, error) {
	var out Outstanding

	on, args := seen.condition("device_id", 0)

	//nolint:gosec // on is built from fixed conditions; every value is a placeholder.
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM jobs WHERE review = 'pending' AND ended_at IS NOT NULL AND `+on, args...).
		Scan(&out.PendingReview)
	if err != nil {
		return Outstanding{}, fmt.Errorf("count the prints to review: %w", err)
	}

	//nolint:gosec // as above.
	err = s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM jobs WHERE subject = '' AND charge_to = 'user' AND ended_at IS NOT NULL AND `+on, args...).
		Scan(&out.Unassigned)
	if err != nil {
		return Outstanding{}, fmt.Errorf("count the prints attributed to nobody: %w", err)
	}

	//nolint:gosec // as above.
	err = s.db.QueryRowContext(ctx,
		`SELECT COALESCE(SUM(grams), 0) FROM usage_lines WHERE micros_per_gram IS NULL`+seen.ofLines(), args...).
		Scan(&out.UnpricedGrams)
	if err != nil {
		return Outstanding{}, fmt.Errorf("weigh the unpriced lines: %w", err)
	}

	return out, nil
}

// ofLines narrows a query on usage_lines to the lines of prints s matches.
// Its placeholders are numbered from $1.
func (s *Seen) ofLines() string {
	if s == nil {
		return ""
	}

	on, _ := s.condition("device_id", 0)

	return " AND job_id IN (SELECT job_id FROM jobs WHERE " + on + ")"
}

// SubjectsOn answers everybody a print on the printers seen names is
// attributed to.
func (s *Store) SubjectsOn(ctx context.Context, seen *Seen) (map[string]bool, error) {
	on, args := seen.condition("device_id", 0)

	//nolint:gosec // on is built from fixed conditions; every value is a placeholder.
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT subject FROM jobs WHERE subject <> '' AND `+on, args...)
	if err != nil {
		return nil, fmt.Errorf("read the people of those printers: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := map[string]bool{}

	for rows.Next() {
		var subject string
		if err = rows.Scan(&subject); err != nil {
			return nil, fmt.Errorf("read the people of those printers: %w", err)
		}

		out[subject] = true
	}

	return out, rows.Err()
}

// DevicesOf answers the printers one person's prints were made on.
func (s *Store) DevicesOf(ctx context.Context, subject string) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT device_id FROM jobs WHERE subject = $1`, subject)
	if err != nil {
		return nil, fmt.Errorf("read the printers of %s: %w", subject, err)
	}

	defer func() { _ = rows.Close() }()

	out := map[string]bool{}

	for rows.Next() {
		var device string
		if err = rows.Scan(&device); err != nil {
			return nil, fmt.Errorf("read the printers of %s: %w", subject, err)
		}

		out[device] = true
	}

	return out, rows.Err()
}

// Job answers one print, and ErrNoJob for one the ledger does not hold.
func (s *Store) Job(ctx context.Context, jobID string) (Job, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT j.job_id, j.device_id, j.device_name, j.device_job_id, j.path, j.display_name, j.command_id,
			j.started_at, j.ended_at, j.outcome, j.progress, j.time_printing_s,
			j.subject, j.attribution, j.named_by, j.charge_to, j.review, j.group_id, j.group_name
		FROM jobs j WHERE j.job_id = $1`, jobID)
	if err != nil {
		return Job{}, fmt.Errorf("read print %s: %w", jobID, err)
	}

	jobs, err := scanJobs(rows)
	if err != nil {
		return Job{}, err
	}

	if len(jobs) == 0 {
		return Job{}, ErrNoJob
	}

	if err = s.fillLines(ctx, jobs); err != nil {
		return Job{}, err
	}

	if err = s.fillEnergy(ctx, jobs); err != nil {
		return Job{}, err
	}

	return jobs[0], nil
}

func scanJobs(rows *sql.Rows) ([]Job, error) {
	defer func() { _ = rows.Close() }()

	var out []Job

	for rows.Next() {
		var (
			j           Job
			started     string
			ended       sql.NullString
			printing    sql.NullInt64
			attribution string
			to, review  string
		)

		if err := rows.Scan(&j.JobID, &j.DeviceID, &j.DeviceName, &j.DeviceJobID, &j.Path, &j.DisplayName,
			&j.CommandID, &started, &ended, &j.Outcome, &j.Progress, &printing,
			&j.Subject, &attribution, &j.NamedBy, &to, &review, &j.GroupID, &j.GroupName); err != nil {
			return nil, fmt.Errorf("read the prints: %w", err)
		}

		j.Started = parse(started)
		j.Attribution, j.ChargeTo, j.Review = charge.Source(attribution), charge.Target(to), charge.Review(review)

		if ended.Valid {
			when := parse(ended.String)
			j.Ended = &when
		}

		if printing.Valid {
			j.TimePrintingS = &printing.Int64
		}

		out = append(out, j)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the prints: %w", err)
	}

	return out, nil
}

// fillLines reads the usage lines of the prints given, in one query.
func (s *Store) fillLines(ctx context.Context, jobs []Job) error {
	if len(jobs) == 0 {
		return nil
	}

	index := make(map[string]int, len(jobs))
	args := make([]any, len(jobs))

	for i, j := range jobs {
		index[j.JobID], args[i] = i, j.JobID
	}

	//nolint:gosec // the placeholders are only $n.
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, job_id, tool, material_type, material_uuid, brand, name, color, spool_id, spool_source,
			filament_source,
			mm, grams, source, rule_id, micros_per_gram, cost_micros, currency,
			COALESCE((SELECT r.note FROM price_rules r WHERE r.id = usage_lines.rule_id), '')
		FROM usage_lines WHERE job_id IN (`+placeholders(1, len(args))+`) ORDER BY job_id, tool, id`, args...)
	if err != nil {
		return fmt.Errorf("read what the prints consumed: %w", err)
	}

	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			jobID, source     string
			l                 PricedLine
			rule, price, cost sql.NullInt64
		)

		if err = rows.Scan(&l.ID, &jobID, &l.Tool, &l.Material, &l.MaterialUUID, &l.Brand, &l.Name, &l.Color,
			&l.SpoolID, &l.SpoolSource, &l.FilamentSource, &l.MM, &l.Grams, &source,
			&rule, &price, &cost, &l.Currency, &l.Note); err != nil {
			return fmt.Errorf("read what the prints consumed: %w", err)
		}

		l.Source = usage.Source(source)
		l.Priced, l.RuleID, l.MicrosPerGram, l.CostMicros = price.Valid, rule.Int64, price.Int64, cost.Int64

		i := index[jobID]
		jobs[i].Lines = append(jobs[i].Lines, l)
	}

	return rows.Err()
}

// Adjustment is one change a person made to a print.
type Adjustment struct {
	At                        time.Time
	By, Field, Old, New, Note string
}

// Adjustments answers the changes made to one print, oldest first.
func (s *Store) Adjustments(ctx context.Context, jobID string) ([]Adjustment, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT changed_at, actor, field, old_value, new_value, note
		FROM adjustments WHERE job_id = $1 ORDER BY id`, jobID)
	if err != nil {
		return nil, fmt.Errorf("read the changes to print %s: %w", jobID, err)
	}

	defer func() { _ = rows.Close() }()

	var out []Adjustment

	for rows.Next() {
		var (
			a    Adjustment
			when string
		)

		if err = rows.Scan(&when, &a.By, &a.Field, &a.Old, &a.New, &a.Note); err != nil {
			return nil, fmt.Errorf("read the changes to print %s: %w", jobID, err)
		}

		a.At = parse(when)
		out = append(out, a)
	}

	return out, rows.Err()
}

// Dimension is what a summary is grouped by.
type Dimension string

const (
	// ByPerson groups by who pays: each person, nobody, and the overhead.
	ByPerson Dimension = "person"
	// ByGroup groups by the group the person was in when the print ended:
	// each group, no group, and the overhead.
	ByGroup Dimension = "group"
	// ByPrinter groups by the printer.
	ByPrinter Dimension = "printer"
	// ByMaterial groups by the material type consumed.
	ByMaterial Dimension = "material"
)

// Valid says the dimension is one of the four.
func (d Dimension) Valid() bool {
	return d == ByPerson || d == ByGroup || d == ByPrinter || d == ByMaterial
}

// Row is one group of a summary.
type Row struct {
	// Key is the person's subject, the printer's id or the material type.
	// It is empty for prints attributed to nobody and Overhead for the
	// farm's overhead.
	Key string
	// Label is the printer's name in a summary by printer, else empty.
	Label string
	// Prints is how many prints the group holds, and Failed how many of
	// them did not finish.
	Prints, Failed int
	// Grams is what they consumed. UnpricedGrams is the part of it no rule
	// priced, which CostMicros therefore leaves out.
	Grams, UnpricedGrams float64
	CostMicros           int64
	// UnknownUsage is how many prints have no usage line at all.
	UnknownUsage int
	// EnergyWh is the electricity the prints used, as far as it was
	// measured, and Metered how many of them were. EnergyCostMicros is the
	// part of its cost that counts, which CostMicros leaves out. A summary
	// by material has none of the three: a print's electricity is not
	// divided among its materials.
	EnergyWh         float64
	EnergyCostMicros int64
	Metered          int
}

// Summary answers the filter's settled prints grouped by one dimension,
// costliest first.
//
// A summary by material counts a print once per material it consumed, and
// leaves out the prints whose usage is unknown, which have no material.
func (s *Store) Summary(ctx context.Context, by Dimension, f Filter) ([]Row, error) {
	f.OpenToo = false
	where, args := f.where()

	key, label, join := "", "''", "LEFT JOIN"

	switch by {
	case ByPerson:
		key = `CASE WHEN j.charge_to = 'overhead' THEN '` + Overhead + `' ELSE j.subject END`
	case ByGroup:
		// A group's name is another extension's text. One that begins with #
		// is counted without it, so no group can be read as the overhead.
		key = `CASE WHEN j.charge_to = 'overhead' THEN '` + Overhead + `' ELSE LTRIM(j.group_name, '#') END`
	case ByPrinter:
		key, label = "j.device_id", "MAX(j.device_name)"
	case ByMaterial:
		key, join = "UPPER(l.material_type)", "JOIN"
	default:
		return nil, fmt.Errorf("ledger: %q is not a dimension", by)
	}

	//nolint:gosec // key, label and join are the literals above; every value is a placeholder.
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+key+` AS k, `+label+`,
			COUNT(DISTINCT j.job_id),
			COUNT(DISTINCT CASE WHEN j.outcome <> 'finished' THEN j.job_id END),
			COALESCE(SUM(l.grams), 0),
			COALESCE(SUM(CASE WHEN l.micros_per_gram IS NULL THEN l.grams ELSE 0 END), 0),
			COALESCE(SUM(l.cost_micros), 0),
			COUNT(DISTINCT CASE WHEN l.id IS NULL THEN j.job_id END)
		FROM jobs j `+join+` usage_lines l ON l.job_id = j.job_id `+where+`
		GROUP BY k ORDER BY 7 DESC, 5 DESC, 1`, args...)
	if err != nil {
		return nil, fmt.Errorf("summarize by %s: %w", by, err)
	}

	defer func() { _ = rows.Close() }()

	var out []Row

	for rows.Next() {
		var r Row
		if err = rows.Scan(&r.Key, &r.Label, &r.Prints, &r.Failed, &r.Grams, &r.UnpricedGrams,
			&r.CostMicros, &r.UnknownUsage); err != nil {
			return nil, fmt.Errorf("summarize by %s: %w", by, err)
		}

		out = append(out, r)
	}

	if err = rows.Err(); err != nil || by == ByMaterial {
		return out, err
	}

	// Asked apart from the lines: a print with three lines has its
	// electricity once.
	if err = rows.Close(); err != nil {
		return nil, fmt.Errorf("summarize by %s: %w", by, err)
	}

	if err = s.energyOf(ctx, key, where, args, f.Energy, out); err != nil {
		return nil, err
	}

	return out, nil
}
