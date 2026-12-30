// Package ledger is the module's database: the prints, what each consumed
// and cost, the price book, and the changes people made afterwards.
//
// Every statement is written once for both engines. Times are RFC 3339 text
// in UTC on both, and placeholders are $n, which SQLite and Postgres both
// read.
package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
	"github.com/hanzov69/pcl-usage-accounting/internal/pricing"
	"github.com/hanzov69/pcl-usage-accounting/internal/usage"
)

// textTime keeps every fraction digit, so the text orders as time.
const textTime = "2006-01-02T15:04:05.000000000Z07:00"

// commandsKept is how long an authorization is kept to be joined to a print.
const commandsKept = 30 * 24 * time.Hour

// ErrNoJob reports a print the ledger does not hold.
var ErrNoJob = errors.New("ledger: no such print")

// ErrNotSettled reports a change asked of a print still on the bed.
var ErrNotSettled = errors.New("ledger: the print has not ended")

// ErrPriced reports a change to the filament of a line that already has a
// price, asked by a caller who may not change what a print cost.
var ErrPriced = errors.New("ledger: the line already has a price")

// ErrNoLine reports a usage line the print does not have.
var ErrNoLine = errors.New("ledger: the print has no such line")

// ErrNoRule reports a price rule the book does not hold, or one already
// retired.
var ErrNoRule = errors.New("ledger: no such price rule")

// Store is the ledger on one database handle.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// New returns the ledger on db. now is the clock, time.Now outside a test.
func New(db *sql.DB, now func() time.Time) *Store {
	return &Store{db: db, now: now}
}

func at(when time.Time) string { return when.UTC().Format(textTime) }

func parse(text string) time.Time {
	when, _ := time.Parse(textTime, text)

	return when
}

// Start is a print as it began.
type Start struct {
	JobID, DeviceID, DeviceName, DeviceJobID string
	Path, DisplayName, CommandID             string
	Started                                  time.Time
}

// OpenJob records a print that began. A print already held is left as it
// is, so a frame read twice changes nothing.
func (s *Store) OpenJob(ctx context.Context, j Start) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO jobs (job_id, device_id, device_name, device_job_id, path, display_name, command_id, started_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (job_id) DO NOTHING`,
		j.JobID, j.DeviceID, j.DeviceName, j.DeviceJobID, j.Path, j.DisplayName, j.CommandID, at(j.Started))
	if err != nil {
		return fmt.Errorf("open print %s: %w", j.JobID, err)
	}

	return nil
}

// Settlement is a print as it ended, with what it consumed and cost and who
// it belongs to.
type Settlement struct {
	Start

	Ended         time.Time
	Outcome       string
	Progress      float64
	TimePrintingS *int64
	Subject       string
	Attribution   charge.Source
	// NamedBy is which extension named Subject, for an Attribution of
	// charge.SourceExtension, else empty.
	NamedBy  string
	ChargeTo charge.Target
	Review   charge.Review
	// GroupID and GroupName are the group the person was in when the print
	// ended, zero and empty for none.
	GroupID   int64
	GroupName string
	Lines     []PricedLine
}

// PricedLine is one usage line with the price it was given. RuleID is zero
// and Priced false for a line no rule matched.
type PricedLine struct {
	usage.Line

	// ID is the line's id in the ledger, zero for one not stored yet.
	ID int64
	// Brand, Name and Color are the maker, the product line and the color
	// of the filament, as the spool extension names them or as a person
	// said. A printer reports none of them.
	Brand, Name, Color string
	// SpoolID is the spool the line was taken from, and SpoolSource the
	// extension that said so, both empty for a line this module measured.
	SpoolID, SpoolSource string
	// FilamentSource is the extension that keeps the filament MaterialUUID
	// names, which decides the price of a filament two extensions hold.
	// Left empty on a line to store, it is SpoolSource.
	FilamentSource string

	// Note is the note of the rule that priced the line, as it reads now.
	Note string

	Priced        bool
	RuleID        int64
	MicrosPerGram int64
	CostMicros    int64
	Currency      string
}

// SettleJob records how a print ended, in one transaction, and clears the
// meters of its printer. It answers false for a print that was already
// settled, which is left as it is: a frame read twice must not double a
// charge or undo a person's later change.
func (s *Store) SettleJob(ctx context.Context, j Settlement) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("settle print %s: %w", j.JobID, err)
	}

	defer func() { _ = tx.Rollback() }()

	var ended sql.NullString

	err = tx.QueryRowContext(ctx, `SELECT ended_at FROM jobs WHERE job_id = $1`, j.JobID).Scan(&ended)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		// The start was never seen: the module was installed, or lost its
		// place in the stream, while the print ran.
		_, err = tx.ExecContext(ctx, `
			INSERT INTO jobs (job_id, device_id, device_name, device_job_id, path, display_name, command_id, started_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			j.JobID, j.DeviceID, j.DeviceName, j.DeviceJobID, j.Path, j.DisplayName, j.CommandID, at(j.Started))
	case err == nil && ended.Valid:
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("settle print %s: %w", j.JobID, err)
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE jobs SET ended_at = $2, outcome = $3, progress = $4, time_printing_s = $5,
			subject = $6, attribution = $7, charge_to = $8, review = $9, group_id = $10, group_name = $11,
			named_by = $12
		WHERE job_id = $1`,
		j.JobID, at(j.Ended), j.Outcome, j.Progress, j.TimePrintingS,
		j.Subject, string(j.Attribution), string(j.ChargeTo), string(j.Review), j.GroupID, j.GroupName, j.NamedBy)
	if err != nil {
		return false, fmt.Errorf("settle print %s: %w", j.JobID, err)
	}

	for _, l := range j.Lines {
		var rule, price, cost any
		if l.Priced {
			rule, price, cost = l.RuleID, l.MicrosPerGram, l.CostMicros
		}

		held := l.FilamentSource
		if held == "" && l.MaterialUUID != "" {
			held = l.SpoolSource
		}

		_, err = tx.ExecContext(ctx, `
			INSERT INTO usage_lines (job_id, tool, material_type, material_uuid, mm, grams, source,
				rule_id, micros_per_gram, cost_micros, currency, brand, name, color, spool_id, spool_source,
				filament_source)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
			j.JobID, l.Tool, l.Material, l.MaterialUUID, l.MM, l.Grams, string(l.Source),
			rule, price, cost, l.Currency, l.Brand, l.Name, l.Color, l.SpoolID, l.SpoolSource, held)
		if err != nil {
			return false, fmt.Errorf("record what print %s consumed: %w", j.JobID, err)
		}
	}

	if _, err = tx.ExecContext(ctx, `DELETE FROM meters WHERE device_id = $1`, j.DeviceID); err != nil {
		return false, fmt.Errorf("clear the meters of %s: %w", j.DeviceID, err)
	}

	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("settle print %s: %w", j.JobID, err)
	}

	return true, nil
}

// SetOpenOwner records who a print on the bed belongs to, as far as is known
// while it runs, so a report can show it before the print ends. The print's
// end decides it for good. A print that has ended is left as it is.
func (s *Store) SetOpenOwner(ctx context.Context, jobID, subject string, source charge.Source) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET subject = $2, attribution = $3 WHERE job_id = $1 AND ended_at IS NULL`,
		jobID, subject, string(source))
	if err != nil {
		return fmt.Errorf("record who print %s belongs to: %w", jobID, err)
	}

	return nil
}

// SetOpenOwnerNamed records, for a print on the bed, the person another
// extension named and which extension that was. A print that has ended is
// left as it is, and so is one the audit trail already named a person for.
func (s *Store) SetOpenOwnerNamed(ctx context.Context, jobID, subject, namedBy string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE jobs SET subject = $2, attribution = 'extension', named_by = $3
		WHERE job_id = $1 AND ended_at IS NULL AND NOT (attribution = 'audit' AND subject LIKE 'user:%')`,
		jobID, subject, namedBy)
	if err != nil {
		return fmt.Errorf("record who print %s was queued by: %w", jobID, err)
	}

	return nil
}

// SetOpenOwnerByCommand does the same for the print on the bed that a
// command started, for an authorization read after the print began. A
// program the authorization names does not take the print from the person
// an extension already named for it: that program is the extension.
func (s *Store) SetOpenOwnerByCommand(ctx context.Context, commandID, subject string) error {
	if commandID == "" {
		return nil
	}

	_, err := s.db.ExecContext(ctx,
		`UPDATE jobs SET subject = $2, attribution = 'audit', named_by = ''
		WHERE command_id = $1 AND ended_at IS NULL
			AND NOT (attribution = 'extension' AND subject LIKE 'user:%' AND $2 NOT LIKE 'user:%')`,
		commandID, subject)
	if err != nil {
		return fmt.Errorf("record who started the print of command %s: %w", commandID, err)
	}

	return nil
}

// NamedAtStart answers the person an extension named for a print while it
// ran, where the one that named them is by, and nobody otherwise.
func (s *Store) NamedAtStart(ctx context.Context, jobID, by string) (string, error) {
	var subject string

	err := s.db.QueryRowContext(ctx, `
		SELECT subject FROM jobs WHERE job_id = $1 AND attribution = $2 AND named_by = $3`,
		jobID, string(charge.SourceExtension), by).Scan(&subject)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read who was named for print %s: %w", jobID, err)
	}

	return subject, nil
}

// OpenJobOn answers the print on a printer's bed, and false when the ledger
// holds none. The newest one is answered when a settle frame was missed and
// two are open.
func (s *Store) OpenJobOn(ctx context.Context, deviceID string) (Start, bool, error) {
	var (
		j       Start
		started string
	)

	err := s.db.QueryRowContext(ctx, `
		SELECT job_id, device_id, device_name, device_job_id, path, display_name, command_id, started_at
		FROM jobs WHERE device_id = $1 AND ended_at IS NULL ORDER BY started_at DESC LIMIT 1`, deviceID).
		Scan(&j.JobID, &j.DeviceID, &j.DeviceName, &j.DeviceJobID, &j.Path, &j.DisplayName, &j.CommandID, &started)
	if errors.Is(err, sql.ErrNoRows) {
		return Start{}, false, nil
	}

	if err != nil {
		return Start{}, false, fmt.Errorf("read the print on %s: %w", deviceID, err)
	}

	j.Started = parse(started)

	return j, true, nil
}

// Meter is what one tool has fed during the print on its printer.
type Meter struct {
	DeviceID, Tool, JobID string
	usage.Meter
}

// PutMeter stores one tool's meter, replacing the one held for that tool.
func (s *Store) PutMeter(ctx context.Context, m Meter) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO meters (device_id, tool, job_id, last_e, last_id, mm) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (device_id, tool) DO UPDATE SET
			job_id = excluded.job_id, last_e = excluded.last_e, last_id = excluded.last_id, mm = excluded.mm`,
		m.DeviceID, m.Tool, m.JobID, m.Last.E, m.Last.ID, m.MM)
	if err != nil {
		return fmt.Errorf("store the meter of %s tool %s: %w", m.DeviceID, m.Tool, err)
	}

	return nil
}

// Meters answers the meters of one printer, by tool.
func (s *Store) Meters(ctx context.Context, deviceID string) (map[string]Meter, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT tool, job_id, last_e, last_id, mm FROM meters WHERE device_id = $1`, deviceID)
	if err != nil {
		return nil, fmt.Errorf("read the meters of %s: %w", deviceID, err)
	}

	defer func() { _ = rows.Close() }()

	out := map[string]Meter{}

	for rows.Next() {
		var (
			m  = Meter{DeviceID: deviceID}
			e  sql.NullFloat64
			id sql.NullInt64
		)

		if err = rows.Scan(&m.Tool, &m.JobID, &e, &id, &m.MM); err != nil {
			return nil, fmt.Errorf("read the meters of %s: %w", deviceID, err)
		}

		if e.Valid {
			m.Last.E = &e.Float64
		}

		if id.Valid {
			m.Last.ID = &id.Int64
		}

		out[m.Tool] = m
	}

	return out, rows.Err()
}

// ClearMeters drops the meters of one printer.
func (s *Store) ClearMeters(ctx context.Context, deviceID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM meters WHERE device_id = $1`, deviceID); err != nil {
		return fmt.Errorf("clear the meters of %s: %w", deviceID, err)
	}

	return nil
}

// Authorized records who authorized a command, and prunes the ones too old
// to be joined to a print.
func (s *Store) Authorized(ctx context.Context, commandID, subject string) error {
	now := s.now()

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO commands (command_id, subject, seen_at) VALUES ($1, $2, $3)
		ON CONFLICT (command_id) DO UPDATE SET subject = excluded.subject`,
		commandID, subject, at(now))
	if err != nil {
		return fmt.Errorf("record who authorized %s: %w", commandID, err)
	}

	if _, err = s.db.ExecContext(ctx, `DELETE FROM commands WHERE seen_at < $1`, at(now.Add(-commandsKept))); err != nil {
		return fmt.Errorf("prune old authorizations: %w", err)
	}

	return nil
}

// AuthorizedBy answers who authorized a command, and empty when the audit
// trail named nobody for it.
func (s *Store) AuthorizedBy(ctx context.Context, commandID string) (string, error) {
	if commandID == "" {
		return "", nil
	}

	var subject string

	err := s.db.QueryRowContext(ctx, `SELECT subject FROM commands WHERE command_id = $1`, commandID).Scan(&subject)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read who authorized %s: %w", commandID, err)
	}

	return subject, nil
}

// Rule is one line of the price book as stored.
type Rule struct {
	pricing.Rule

	// FilamentSource says where the filament a rule names by id is kept,
	// such as spool-sync, and is empty for a rule written by hand.
	FilamentSource string

	// Note is what a person wrote to tell this filament from another of
	// the same names. It matches nothing and prices nothing.
	Note string

	CreatedAt time.Time
	CreatedBy string
	RetiredAt *time.Time
}

// Rules answers the price book: the rules in force, and the retired ones too
// when retired is true, newest first.
func (s *Store) Rules(ctx context.Context, retired bool) ([]Rule, error) {
	query := `SELECT id, material_uuid, brand, name, color, type, filament_source, note, micros_per_gram,
			created_at, created_by, retired_at
		FROM price_rules`
	if !retired {
		query += ` WHERE retired_at IS NULL`
	}

	rows, err := s.db.QueryContext(ctx, query+` ORDER BY id DESC`)
	if err != nil {
		return nil, fmt.Errorf("read the price book: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Rule

	for rows.Next() {
		var (
			r        Rule
			created  string
			retiredT sql.NullString
		)

		if err = rows.Scan(&r.ID, &r.MaterialUUID, &r.Brand, &r.Name, &r.Color, &r.Type, &r.FilamentSource, &r.Note,
			&r.MicrosPerGram, &created, &r.CreatedBy, &retiredT); err != nil {
			return nil, fmt.Errorf("read the price book: %w", err)
		}

		r.CreatedAt = parse(created)

		if retiredT.Valid {
			when := parse(retiredT.String)
			r.RetiredAt = &when
		}

		out = append(out, r)
	}

	return out, rows.Err()
}

// Book answers the rules in force, in the form pricing.Resolve reads.
func (s *Store) Book(ctx context.Context) ([]pricing.Rule, error) {
	rules, err := s.Rules(ctx, false)
	if err != nil {
		return nil, err
	}

	out := make([]pricing.Rule, len(rules))
	for i, r := range rules {
		out[i] = r.Rule
		out[i].Source = r.FilamentSource
	}

	return out, nil
}

// AddRule writes a rule into the price book, and retires the rule in force
// it replaces: the one for the same filament id when the rule names one, else
// the one that matches on exactly the same names. A new price for PLA
// replaces the old one and does not sit beside it. filamentSource says where
// a filament named by id is kept, and is empty for a rule written by hand.
func (s *Store) AddRule(ctx context.Context, r pricing.Rule, by string, filamentSource ...string) (Rule, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Rule{}, fmt.Errorf("add a price rule: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	now := s.now()

	// The note of the rule this one replaces is kept: a new price for a
	// filament is still for that filament.
	var kept sql.NullString

	// The same id kept in another extension is another filament, with a
	// price of its own. A rule that says no extension prices the id
	// wherever it is kept, so it replaces every rule for the id.
	source := ""
	if len(filamentSource) > 0 {
		source = filamentSource[0]
	}

	if r.MaterialUUID != "" {
		err = tx.QueryRowContext(ctx, `
			SELECT MAX(note) FROM price_rules
			WHERE retired_at IS NULL AND LOWER(material_uuid) = LOWER($1) AND LOWER(filament_source) = LOWER($2)`,
			r.MaterialUUID, source).Scan(&kept)
	} else {
		err = tx.QueryRowContext(ctx, `
			SELECT MAX(note) FROM price_rules
			WHERE retired_at IS NULL AND material_uuid = '' AND LOWER(brand) = LOWER($1)
				AND LOWER(name) = LOWER($2) AND LOWER(color) = LOWER($3) AND LOWER(type) = LOWER($4)`,
			r.Brand, r.Name, r.Color, r.Type).Scan(&kept)
	}

	if err != nil {
		return Rule{}, fmt.Errorf("read the rule this one replaces: %w", err)
	}

	if r.MaterialUUID != "" {
		_, err = tx.ExecContext(ctx, `
			UPDATE price_rules SET retired_at = $2
			WHERE retired_at IS NULL AND LOWER(material_uuid) = LOWER($1)
				AND ($3 = '' OR LOWER(filament_source) = LOWER($3))`,
			r.MaterialUUID, at(now), source)
	} else {
		_, err = tx.ExecContext(ctx, `
			UPDATE price_rules SET retired_at = $5
			WHERE retired_at IS NULL AND material_uuid = '' AND LOWER(brand) = LOWER($1)
				AND LOWER(name) = LOWER($2) AND LOWER(color) = LOWER($3) AND LOWER(type) = LOWER($4)`,
			r.Brand, r.Name, r.Color, r.Type, at(now))
	}

	if err != nil {
		return Rule{}, fmt.Errorf("retire the rule this one replaces: %w", err)
	}

	r.Source = source
	out := Rule{Rule: r, FilamentSource: source, Note: kept.String, CreatedAt: now, CreatedBy: by}

	err = tx.QueryRowContext(ctx, `
		INSERT INTO price_rules (material_uuid, brand, name, color, type, filament_source, micros_per_gram,
			created_at, created_by, note)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
		r.MaterialUUID, r.Brand, r.Name, r.Color, r.Type, out.FilamentSource, r.MicrosPerGram, at(now), by, out.Note).
		Scan(&out.ID)
	if err != nil {
		return Rule{}, fmt.Errorf("add a price rule: %w", err)
	}

	if err = tx.Commit(); err != nil {
		return Rule{}, fmt.Errorf("add a price rule: %w", err)
	}

	return out, nil
}

// SetRuleNote writes the note of a price rule, in force or retired, so the
// prints it priced read it too. It changes no price. It answers ErrNoRule
// for a rule the book never held.
func (s *Store) SetRuleNote(ctx context.Context, id int64, note string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE price_rules SET note = $2 WHERE id = $1`, id, note)
	if err != nil {
		return fmt.Errorf("write the note of rule %d: %w", id, err)
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoRule
	}

	return nil
}

// RetireRule takes a rule out of force. Lines it already priced keep their
// price.
func (s *Store) RetireRule(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE price_rules SET retired_at = $2 WHERE id = $1 AND retired_at IS NULL`, id, at(s.now()))
	if err != nil {
		return fmt.Errorf("retire price rule %d: %w", id, err)
	}

	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoRule
	}

	return nil
}

// PriceUnpriced gives every line no rule had priced, on the printers seen
// names, the price the book holds for it now, in the currency named, and
// answers how many it priced. A line that has a price is never touched. It
// is what an operator runs after writing the first prices, since prints
// made before then were recorded without one.
func (s *Store) PriceUnpriced(ctx context.Context, currency string, seen *Seen) (int, error) {
	book, err := s.Book(ctx)
	if err != nil {
		return 0, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("price the unpriced lines: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	type unpriced struct {
		id                                             int64
		materialType, uuid, brand, name, color, source string
		grams                                          float64
	}

	_, seenArgs := seen.condition("device_id", 0)

	//nolint:gosec // the condition is built from fixed text; every value is a placeholder.
	rows, err := tx.QueryContext(ctx,
		`SELECT id, material_type, material_uuid, brand, name, color, filament_source, grams FROM usage_lines
		WHERE micros_per_gram IS NULL`+seen.ofLines(), seenArgs...)
	if err != nil {
		return 0, fmt.Errorf("read the unpriced lines: %w", err)
	}

	var lines []unpriced

	for rows.Next() {
		var l unpriced
		if err = rows.Scan(&l.id, &l.materialType, &l.uuid, &l.brand, &l.name, &l.color, &l.source, &l.grams); err != nil {
			_ = rows.Close()

			return 0, fmt.Errorf("read the unpriced lines: %w", err)
		}

		lines = append(lines, l)
	}

	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, fmt.Errorf("read the unpriced lines: %w", err)
	}

	priced := 0

	for _, l := range lines {
		rule, ok := pricing.Resolve(book, pricing.Material{
			MaterialUUID: l.uuid, Source: l.source, Type: l.materialType, Brand: l.brand, Name: l.name, Color: l.color,
		})
		if !ok {
			continue
		}

		_, err = tx.ExecContext(ctx, `
			UPDATE usage_lines SET rule_id = $2, micros_per_gram = $3, cost_micros = $4, currency = $5
			WHERE id = $1 AND micros_per_gram IS NULL`,
			l.id, rule.ID, rule.MicrosPerGram, pricing.Cost(l.grams, rule.MicrosPerGram), currency)
		if err != nil {
			return 0, fmt.Errorf("price line %d: %w", l.id, err)
		}

		priced++
	}

	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("price the unpriced lines: %w", err)
	}

	return priced, nil
}

// PrinterDefault answers the default owner of a printer, empty for none.
func (s *Store) PrinterDefault(ctx context.Context, deviceID string) (string, error) {
	var subject string

	err := s.db.QueryRowContext(ctx,
		`SELECT subject FROM printer_defaults WHERE device_id = $1`, deviceID).Scan(&subject)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read the default owner of %s: %w", deviceID, err)
	}

	return subject, nil
}

// PrinterDefaults answers every printer's default owner, by printer.
func (s *Store) PrinterDefaults(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT device_id, subject FROM printer_defaults`)
	if err != nil {
		return nil, fmt.Errorf("read the default owners: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := map[string]string{}

	for rows.Next() {
		var device, subject string
		if err = rows.Scan(&device, &subject); err != nil {
			return nil, fmt.Errorf("read the default owners: %w", err)
		}

		out[device] = subject
	}

	return out, rows.Err()
}

// SetPrinterDefault sets the default owner of a printer, and clears it for
// an empty subject.
func (s *Store) SetPrinterDefault(ctx context.Context, deviceID, subject, by string) error {
	var err error

	if subject == "" {
		_, err = s.db.ExecContext(ctx, `DELETE FROM printer_defaults WHERE device_id = $1`, deviceID)
	} else {
		_, err = s.db.ExecContext(ctx, `
			INSERT INTO printer_defaults (device_id, subject, updated_at, updated_by) VALUES ($1, $2, $3, $4)
			ON CONFLICT (device_id) DO UPDATE SET
				subject = excluded.subject, updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
			deviceID, subject, at(s.now()), by)
	}

	if err != nil {
		return fmt.Errorf("set the default owner of %s: %w", deviceID, err)
	}

	return nil
}

// Change is what a person asks to change on a settled print. A nil field is
// left as it is.
type Change struct {
	// Subject reassigns the print. An empty subject makes it nobody's.
	Subject *string
	// ChargeTo moves its cost between the person and the farm's overhead.
	ChargeTo *charge.Target
	// Resolve marks a pending review as looked at.
	Resolve bool
	Note    string
	// As is how a reassigned print is then attributed. Empty is manual, a
	// person's own change.
	As charge.Source
	// GroupID and GroupName are the group of the person the print is
	// reassigned to, which the print takes with them.
	GroupID   int64
	GroupName string
	// Claim makes the change only while no person stands on the print by
	// the audit trail's word or an operator's. It is looked at in the same
	// transaction as the change, so an operator's assignment made a moment
	// before is not written over. ErrNotClaimable answers one that is.
	Claim bool
}

// ErrNotClaimable reports that a print's person was named by the audit trail
// or chosen by an operator, and is not a program's to change.
var ErrNotClaimable = errors.New("ledger: the print's person is not a program's to change")

// Adjust applies a change to a settled print and records each field it
// changed, with who changed it. It answers how many fields changed.
func (s *Store) Adjust(ctx context.Context, jobID, by string, c Change) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("adjust print %s: %w", jobID, err)
	}

	defer func() { _ = tx.Rollback() }()

	var (
		ended                             sql.NullString
		subject, attribution, to, reviewS string
	)

	err = tx.QueryRowContext(ctx,
		`SELECT ended_at, subject, attribution, charge_to, review FROM jobs WHERE job_id = $1`, jobID).
		Scan(&ended, &subject, &attribution, &to, &reviewS)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNoJob
	}

	if err != nil {
		return 0, fmt.Errorf("adjust print %s: %w", jobID, err)
	}

	if !ended.Valid {
		return 0, ErrNotSettled
	}

	if c.Claim && !claimable(charge.Source(attribution), subject) {
		return 0, ErrNotClaimable
	}

	type edit struct{ field, column, old, next string }

	var edits []edit

	if c.Subject != nil && *c.Subject != subject {
		as := c.As
		if as == "" {
			as = charge.SourceManual
		}

		edits = append(edits,
			edit{"subject", "subject", subject, *c.Subject},
			edit{"", "attribution", attribution, string(as)},
			edit{"", "group_name", "", c.GroupName})

		// Who named the person follows the person: the extension that
		// claimed the print, and nobody once a person says whose it is.
		namedBy := ""
		if as == charge.SourceExtension {
			namedBy = by
		}

		// The id is a number and the edits above are text, so it is written
		// on its own.
		if _, err = tx.ExecContext(ctx, `UPDATE jobs SET group_id = $2, named_by = $3 WHERE job_id = $1`,
			jobID, c.GroupID, namedBy); err != nil {
			return 0, fmt.Errorf("adjust print %s: %w", jobID, err)
		}
	}

	if c.ChargeTo != nil && string(*c.ChargeTo) != to {
		edits = append(edits, edit{"charge_to", "charge_to", to, string(*c.ChargeTo)})
	}

	if c.Resolve && reviewS == string(charge.ReviewPending) {
		edits = append(edits, edit{"review", "review", reviewS, string(charge.ReviewResolved)})
	}

	changed := 0
	now := at(s.now())

	for _, e := range edits {
		// The column is one of the literals above, never a caller's text.
		//nolint:gosec // see the comment.
		if _, err = tx.ExecContext(ctx, `UPDATE jobs SET `+e.column+` = $2 WHERE job_id = $1`, jobID, e.next); err != nil {
			return 0, fmt.Errorf("adjust print %s: %w", jobID, err)
		}

		if e.field == "" {
			continue
		}

		_, err = tx.ExecContext(ctx, `
			INSERT INTO adjustments (job_id, changed_at, actor, field, old_value, new_value, note)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, jobID, now, by, e.field, e.old, e.next, c.Note)
		if err != nil {
			return 0, fmt.Errorf("record the change to print %s: %w", jobID, err)
		}

		changed++
	}

	if err = tx.Commit(); err != nil {
		return 0, fmt.Errorf("adjust print %s: %w", jobID, err)
	}

	return changed, nil
}

// Person is somebody the module has seen.
type Person struct {
	Subject, Name string
	LastSeen      time.Time
}

// SeePerson records that a person exists, and their name when one is given.
// A name already held is kept when none is given.
func (s *Store) SeePerson(ctx context.Context, subject, name string) error {
	if subject == "" {
		return nil
	}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO people (subject, name, last_seen) VALUES ($1, $2, $3)
		ON CONFLICT (subject) DO UPDATE SET
			name = CASE WHEN excluded.name = '' THEN people.name ELSE excluded.name END,
			last_seen = excluded.last_seen`,
		subject, name, at(s.now()))
	if err != nil {
		return fmt.Errorf("record %s: %w", subject, err)
	}

	return nil
}

// People answers everybody the module has seen, by name and then subject.
func (s *Store) People(ctx context.Context) ([]Person, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT subject, name, last_seen FROM people ORDER BY LOWER(name), subject`)
	if err != nil {
		return nil, fmt.Errorf("read the people: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Person

	for rows.Next() {
		var (
			p    Person
			seen string
		)

		if err = rows.Scan(&p.Subject, &p.Name, &seen); err != nil {
			return nil, fmt.Errorf("read the people: %w", err)
		}

		p.LastSeen = parse(seen)
		out = append(out, p)
	}

	return out, rows.Err()
}

// Value answers a value the module kept for itself, empty when it kept none.
func (s *Store) Value(ctx context.Context, key string) (string, error) {
	var value string

	err := s.db.QueryRowContext(ctx, `SELECT value FROM kv WHERE key = $1`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	if err != nil {
		return "", fmt.Errorf("read %s: %w", key, err)
	}

	return value, nil
}

// SetValue keeps a value for the module.
func (s *Store) SetValue(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO kv (key, value) VALUES ($1, $2)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	if err != nil {
		return fmt.Errorf("keep %s: %w", key, err)
	}

	return nil
}

// placeholders writes $from, $from+1 … for n values.
func placeholders(from, n int) string {
	var b strings.Builder

	for i := range n {
		if i > 0 {
			b.WriteString(", ")
		}

		fmt.Fprintf(&b, "$%d", from+i)
	}

	return b.String()
}

// Filament is what a person says the filament of a line was: a maker, a
// product line and a color, and the filament's id where it has one. The zero
// value puts the line back to what the printer reported.
type Filament struct {
	MaterialUUID, Brand, Name, Color string
	// Source is the extension that keeps the filament MaterialUUID names,
	// and empty where it is named by its names alone.
	Source string
}

// SetLineMaterial records which filament one line of a settled print
// consumed and prices the line again by the rule that now matches it, in
// the currency named. The line keeps no price when no rule matches. The
// change is recorded with who made it.
//
// A print keeps the price it was given when it ended, except here: saying
// what the filament was is a correction to the print, and its cost follows.
// So a line that already has a price is changed only with reprice, which is
// an administrator's to give: without it the change is ErrPriced. A line no
// rule has priced may be named by anybody who may change the ledger, and is
// then priced once. Both what the filament was and what the line cost,
// before and after, are recorded with who made the change.
func (s *Store) SetLineMaterial(ctx context.Context, jobID string, lineID int64, f Filament, by, currency string,
	reprice bool,
) error {
	book, err := s.Book(ctx)
	if err != nil {
		return err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set the filament of print %s: %w", jobID, err)
	}

	defer func() { _ = tx.Rollback() }()

	var ended sql.NullString

	err = tx.QueryRowContext(ctx, `SELECT ended_at FROM jobs WHERE job_id = $1`, jobID).Scan(&ended)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoJob
	}

	if err != nil {
		return fmt.Errorf("set the filament of print %s: %w", jobID, err)
	}

	if !ended.Valid {
		return ErrNotSettled
	}

	var (
		materialType string
		old          Filament
		grams        float64
		oldPrice     sql.NullInt64
		oldCost      sql.NullInt64
		oldCurrency  sql.NullString
	)

	err = tx.QueryRowContext(ctx, `
		SELECT material_type, material_uuid, brand, name, color, filament_source, grams,
			micros_per_gram, cost_micros, currency
		FROM usage_lines WHERE id = $1 AND job_id = $2`,
		lineID, jobID).Scan(&materialType, &old.MaterialUUID, &old.Brand, &old.Name, &old.Color, &old.Source, &grams,
		&oldPrice, &oldCost, &oldCurrency)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoLine
	}

	if err != nil {
		return fmt.Errorf("set the filament of print %s: %w", jobID, err)
	}

	if oldPrice.Valid && !reprice {
		return ErrPriced
	}

	var rule, price, cost any

	was, now := "no price", "no price"
	if oldPrice.Valid {
		was = money(oldCost.Int64) + " " + oldCurrency.String
	}

	if found, ok := pricing.Resolve(book, pricing.Material{
		MaterialUUID: f.MaterialUUID, Source: f.Source, Type: materialType, Brand: f.Brand, Name: f.Name, Color: f.Color,
	}); ok {
		rule, price, cost = found.ID, found.MicrosPerGram, pricing.Cost(grams, found.MicrosPerGram)
		now = money(pricing.Cost(grams, found.MicrosPerGram)) + " " + currency
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE usage_lines SET material_uuid = $2, brand = $3, name = $4, color = $5,
			rule_id = $6, micros_per_gram = $7, cost_micros = $8, currency = $9, filament_source = $10
		WHERE id = $1`, lineID, f.MaterialUUID, f.Brand, f.Name, f.Color, rule, price, cost, currency, f.Source)
	if err != nil {
		return fmt.Errorf("set the filament of print %s: %w", jobID, err)
	}

	if old != f {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO adjustments (job_id, changed_at, actor, field, old_value, new_value, note)
			VALUES ($1, $2, $3, 'material', $4, $5, '')`,
			jobID, at(s.now()), by, product(old), product(f))
		if err != nil {
			return fmt.Errorf("record the change to print %s: %w", jobID, err)
		}
	}

	// What the line cost before and after, so a cost that was changed can
	// always be read back and put right.
	if was != now {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO adjustments (job_id, changed_at, actor, field, old_value, new_value, note)
			VALUES ($1, $2, $3, 'cost', $4, $5, '')`,
			jobID, at(s.now()), by, was, now)
		if err != nil {
			return fmt.Errorf("record the change to print %s: %w", jobID, err)
		}
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("set the filament of print %s: %w", jobID, err)
	}

	return nil
}

// Named is the filament another extension says a line consumed, with the
// spool it was taken from and which extension said so.
type Named struct {
	Filament

	// Material is the material type, used only for a line that has none.
	Material string
	SpoolID  string
	// Source is the extension that said so, as a line names it.
	Source string
}

// NameLine records the filament another extension says one line of a
// settled print consumed, and prices the line again by the rule that now
// matches it, in the currency named. It answers false and changes nothing
// for a line that already names a filament or a spool: what a person said,
// or an extension asked earlier, stands. The weight is never changed.
//
// It is for an extension that only knows which spool a print used a while
// after the print ended. The line was priced by its material type in the
// meantime, so its cost follows the filament here as it would have at the
// print's end, and both changes are recorded under the extension's name.
func (s *Store) NameLine(ctx context.Context, jobID string, lineID int64, n Named, currency string) (bool, error) {
	book, err := s.Book(ctx)
	if err != nil {
		return false, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("name the filament of print %s: %w", jobID, err)
	}

	defer func() { _ = tx.Rollback() }()

	var (
		materialType string
		old          Named
		grams        float64
		oldPrice     sql.NullInt64
		oldCost      sql.NullInt64
		oldCurrency  sql.NullString
	)

	err = tx.QueryRowContext(ctx, `
		SELECT l.material_type, l.material_uuid, l.brand, l.name, l.color, l.spool_id, l.spool_source,
			l.grams, l.micros_per_gram, l.cost_micros, l.currency
		FROM usage_lines l JOIN jobs j ON j.job_id = l.job_id
		WHERE l.id = $1 AND l.job_id = $2 AND j.ended_at IS NOT NULL`,
		lineID, jobID).Scan(&materialType, &old.MaterialUUID, &old.Brand, &old.Name, &old.Color,
		&old.SpoolID, &old.Source, &grams, &oldPrice, &oldCost, &oldCurrency)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("name the filament of print %s: %w", jobID, err)
	}

	if old.MaterialUUID != "" || old.Brand != "" || old.Name != "" || old.SpoolID != "" || old.Source != "" {
		return false, nil
	}

	if materialType == "" {
		materialType = n.Material
	}

	var rule, price, cost any

	was, now := "no price", "no price"
	if oldPrice.Valid {
		was = money(oldCost.Int64) + " " + oldCurrency.String
	}

	// A rule for the line's type matches the named filament as it matched
	// the unnamed one, so a line that had a price has one after.
	if found, ok := pricing.Resolve(book, pricing.Material{
		MaterialUUID: n.MaterialUUID, Source: n.Source, Type: materialType, Brand: n.Brand, Name: n.Name, Color: n.Color,
	}); ok {
		rule, price, cost = found.ID, found.MicrosPerGram, pricing.Cost(grams, found.MicrosPerGram)
		now = money(pricing.Cost(grams, found.MicrosPerGram)) + " " + currency
	}

	held := ""
	if n.MaterialUUID != "" {
		held = n.Source
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE usage_lines SET material_type = $2, material_uuid = $3, brand = $4, name = $5, color = $6,
			spool_id = $7, spool_source = $8, rule_id = $9, micros_per_gram = $10, cost_micros = $11, currency = $12,
			filament_source = $13
		WHERE id = $1`,
		lineID, materialType, n.MaterialUUID, n.Brand, n.Name, n.Color, n.SpoolID, n.Source, rule, price, cost, currency,
		held)
	if err != nil {
		return false, fmt.Errorf("name the filament of print %s: %w", jobID, err)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO adjustments (job_id, changed_at, actor, field, old_value, new_value, note)
		VALUES ($1, $2, $3, 'material', $4, $5, '')`,
		jobID, at(s.now()), n.Source, product(old.Filament), product(n.Filament))
	if err != nil {
		return false, fmt.Errorf("record the change to print %s: %w", jobID, err)
	}

	if was != now {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO adjustments (job_id, changed_at, actor, field, old_value, new_value, note)
			VALUES ($1, $2, $3, 'cost', $4, $5, '')`,
			jobID, at(s.now()), n.Source, was, now)
		if err != nil {
			return false, fmt.Errorf("record the change to print %s: %w", jobID, err)
		}
	}

	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("name the filament of print %s: %w", jobID, err)
	}

	return true, nil
}

// UnpricedTypes answers the material types of the lines no rule has priced
// on the printers seen names, in upper case, so an administrator can be told which type prices to write.
func (s *Store) UnpricedTypes(ctx context.Context, seen *Seen) ([]string, error) {
	_, args := seen.condition("device_id", 0)

	//nolint:gosec // the condition is built from fixed text; every value is a placeholder.
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT UPPER(material_type) FROM usage_lines WHERE micros_per_gram IS NULL`+seen.ofLines()+`
		ORDER BY 1`, args...)
	if err != nil {
		return nil, fmt.Errorf("read the unpriced material types: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []string

	for rows.Next() {
		var materialType string
		if err = rows.Scan(&materialType); err != nil {
			return nil, fmt.Errorf("read the unpriced material types: %w", err)
		}

		out = append(out, materialType)
	}

	return out, rows.Err()
}

// money writes micros as a decimal number of the currency unit, to four
// places.
func money(micros int64) string {
	sign := ""
	if micros < 0 {
		sign, micros = "-", -micros
	}

	const perTenThousandth = pricing.MicrosPerUnit / 10_000

	rounded := (micros + perTenThousandth/2) / perTenThousandth

	return fmt.Sprintf("%s%d.%04d", sign, rounded/10_000, rounded%10_000)
}

// product writes a filament as one name: its maker, product line and color.
func product(f Filament) string {
	return strings.Join(strings.Fields(f.Brand+" "+f.Name+" "+f.Color), " ")
}

// StampGroups gives every settled print that has no group, on the printers
// seen names, the group its person is in now, as the lookup answers it, and answers how many prints it
// stamped. A print that already has a group keeps it: the group a print was
// made under is history. It is what an operator runs after installing the
// groups extension, or after putting people in groups for the first time.
func (s *Store) StampGroups(ctx context.Context, seen *Seen,
	groupOf func(ctx context.Context, subject string) (int64, string),
) (int, error) {
	on, seenArgs := seen.condition("device_id", 0)

	//nolint:gosec // on is built from fixed conditions; every value is a placeholder.
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT subject FROM jobs
		WHERE group_id = 0 AND subject <> '' AND ended_at IS NOT NULL AND `+on, seenArgs...)
	if err != nil {
		return 0, fmt.Errorf("read the people whose prints have no group: %w", err)
	}

	var subjects []string

	for rows.Next() {
		var subject string
		if err = rows.Scan(&subject); err != nil {
			_ = rows.Close()

			return 0, fmt.Errorf("read the people whose prints have no group: %w", err)
		}

		subjects = append(subjects, subject)
	}

	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return 0, fmt.Errorf("read the people whose prints have no group: %w", err)
	}

	stamped := 0

	for _, subject := range subjects {
		id, name := groupOf(ctx, subject)
		if id == 0 {
			continue
		}

		only, onlyArgs := seen.condition("device_id", 3)

		//nolint:gosec // as above.
		res, execErr := s.db.ExecContext(ctx, `
			UPDATE jobs SET group_id = $2, group_name = $3
			WHERE subject = $1 AND group_id = 0 AND ended_at IS NOT NULL AND `+only,
			append([]any{subject, id, name}, onlyArgs...)...)
		if execErr != nil {
			return 0, fmt.Errorf("stamp the prints of %s: %w", subject, execErr)
		}

		n, _ := res.RowsAffected()
		stamped += int(n)
	}

	return stamped, nil
}
