package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// The bounds of what is kept of a print's electricity. A printer draws a few
// hundred watts, so a print of a month stays far under the first, and no
// currency is written longer than the second.
const (
	MaxEnergyWh       = 10_000_000
	MaxEnergyCurrency = 8
)

// Energy is the electricity one print used, as another extension measured
// it at the printer's plug.
type Energy struct {
	JobID string
	// Wh is the energy in watt-hours, and MeteredS for how many seconds of
	// the print the plug gave a reading.
	Wh       float64
	MeteredS int64
	// CostMicros is what that extension says it cost, in millionths of
	// Currency. Priced is false where it has no price for electricity.
	Priced     bool
	CostMicros int64
	Currency   string
	// Source is the extension that measured it, as a report names it.
	Source string
	ReadAt time.Time
}

// EnergyMode says when the cost of electricity counts towards what a print
// cost.
type EnergyMode string

const (
	// EnergyMatching counts it where the extension that measured it prices
	// in the currency of this module's own prices.
	EnergyMatching EnergyMode = "matching"
	// EnergyAlways counts it whatever currency that extension names: the
	// operator says the two are the same money.
	EnergyAlways EnergyMode = "always"
	// EnergyNever shows the energy and counts no cost.
	EnergyNever EnergyMode = "never"
)

// Valid says the mode is one of the three.
func (m EnergyMode) Valid() bool {
	return m == EnergyMatching || m == EnergyAlways || m == EnergyNever
}

// EnergyRule is the operator's choice of when electricity counts, with the
// currency of this module's prices. The zero value counts where the
// currencies match, and with no currency named that is nowhere.
type EnergyRule struct {
	Mode     EnergyMode
	Currency string
}

// Counts says the electricity's cost counts towards what its print cost.
func (r EnergyRule) Counts(e Energy) bool {
	if !e.Priced {
		return false
	}

	switch r.Mode {
	case EnergyAlways:
		return true
	case EnergyNever:
		return false
	case EnergyMatching:
	}

	return sameCurrency(r.Currency, e.Currency)
}

// sameCurrency compares two currency labels as a person would read them.
func sameCurrency(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)

	return a != "" && strings.EqualFold(a, b)
}

// counted is the SQL condition for a row of job_energy, named e, whose cost
// counts, and the values of its placeholders, numbered from n.
func (r EnergyRule) counted(n int) (string, []any) {
	switch r.Mode {
	case EnergyAlways:
		return "e.cost_micros IS NOT NULL", nil
	case EnergyNever:
		return "1 = 0", nil
	case EnergyMatching:
	}

	currency := strings.ToUpper(strings.TrimSpace(r.Currency))
	if currency == "" {
		return "1 = 0", nil
	}

	return fmt.Sprintf("(e.cost_micros IS NOT NULL AND UPPER(TRIM(e.currency)) = $%d)", n), []any{currency}
}

// EnergyWithin is how long after a print ended its electricity may still be
// entered or changed. The extension that meters says so as the print ends,
// and is asked again for two days after: the ledger of last month is not
// another program's to rewrite.
const EnergyWithin = 72 * time.Hour

// PutEnergy keeps the electricity of a print the ledger holds, over what was
// kept of it before. It answers false for a print the ledger does not hold,
// for one that ended longer ago than EnergyWithin, and for a figure no print
// can have.
func (s *Store) PutEnergy(ctx context.Context, e Energy) (bool, error) {
	if e.JobID == "" || e.Wh < 0 || e.Wh > MaxEnergyWh || e.MeteredS < 0 || e.CostMicros < 0 ||
		len([]rune(e.Currency)) > MaxEnergyCurrency {
		return false, nil
	}

	var held int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM jobs WHERE job_id = $1 AND (ended_at IS NULL OR ended_at >= $2)`,
		e.JobID, at(s.now().Add(-EnergyWithin))).Scan(&held); err != nil {
		return false, fmt.Errorf("look for print %s: %w", e.JobID, err)
	}

	if held == 0 {
		return false, nil
	}

	cost := sql.NullInt64{Int64: e.CostMicros, Valid: e.Priced}

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO job_energy (job_id, energy_wh, metered_s, cost_micros, currency, source, read_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (job_id) DO UPDATE SET
			energy_wh = excluded.energy_wh, metered_s = excluded.metered_s, cost_micros = excluded.cost_micros,
			currency = excluded.currency, source = excluded.source, read_at = excluded.read_at`,
		e.JobID, e.Wh, e.MeteredS, cost, e.Currency, e.Source, at(s.now()))
	if err != nil {
		return false, fmt.Errorf("keep the electricity of print %s: %w", e.JobID, err)
	}

	return true, nil
}

// Unmetered is a settled print the ledger holds no electricity for.
type Unmetered struct {
	JobID    string
	DeviceID string
	Ended    time.Time
}

// WithoutEnergy answers the prints that ended at or after since and have no
// electricity kept, newest first, at most limit of them.
func (s *Store) WithoutEnergy(ctx context.Context, since time.Time, limit int) ([]Unmetered, error) {
	rows, err := s.db.QueryContext(ctx, fmt.Sprintf(`
		SELECT j.job_id, j.device_id, j.ended_at FROM jobs j
		WHERE j.ended_at IS NOT NULL AND j.ended_at >= $1
			AND NOT EXISTS (SELECT 1 FROM job_energy e WHERE e.job_id = j.job_id)
		ORDER BY j.ended_at DESC, j.job_id LIMIT %d`, max(limit, 0)), at(since))
	if err != nil {
		return nil, fmt.Errorf("read the prints without electricity: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Unmetered

	for rows.Next() {
		var (
			u     Unmetered
			ended string
		)

		if err = rows.Scan(&u.JobID, &u.DeviceID, &ended); err != nil {
			return nil, fmt.Errorf("read the prints without electricity: %w", err)
		}

		u.Ended = parse(ended)
		out = append(out, u)
	}

	return out, rows.Err()
}

// fillEnergy reads the electricity of the prints given, in one query.
func (s *Store) fillEnergy(ctx context.Context, jobs []Job) error {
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
		SELECT job_id, energy_wh, metered_s, cost_micros, currency, source, read_at
		FROM job_energy WHERE job_id IN (`+placeholders(1, len(args))+`)`, args...)
	if err != nil {
		return fmt.Errorf("read the electricity of the prints: %w", err)
	}

	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var (
			e    Energy
			cost sql.NullInt64
			read string
		)

		if err = rows.Scan(&e.JobID, &e.Wh, &e.MeteredS, &cost, &e.Currency, &e.Source, &read); err != nil {
			return fmt.Errorf("read the electricity of the prints: %w", err)
		}

		e.Priced, e.CostMicros, e.ReadAt = cost.Valid, cost.Int64, parse(read)
		jobs[index[e.JobID]].Energy = &e
	}

	return rows.Err()
}

// energyOf adds, to the rows of a summary, the electricity of the prints
// each row holds. key is the SQL the summary grouped by, which reads only
// the prints, and where and args narrow as the summary did.
func (s *Store) energyOf(ctx context.Context, key, where string, args []any, rule EnergyRule, rows []Row) error {
	counted, more := rule.counted(len(args) + 1)

	//nolint:gosec // key, where and counted are built from fixed text; every value is a placeholder.
	read, err := s.db.QueryContext(ctx, `
		SELECT `+key+` AS k, COALESCE(SUM(e.energy_wh), 0),
			COALESCE(SUM(CASE WHEN `+counted+` THEN e.cost_micros ELSE 0 END), 0),
			COUNT(e.job_id)
		FROM jobs j JOIN job_energy e ON e.job_id = j.job_id `+where+`
		GROUP BY k`, append(args[:len(args):len(args)], more...)...)
	if err != nil {
		return fmt.Errorf("summarize the electricity: %w", err)
	}

	defer func() { _ = read.Close() }()

	index := make(map[string]int, len(rows))
	for i, r := range rows {
		index[r.Key] = i
	}

	for read.Next() {
		var (
			k       string
			wh      float64
			cost    int64
			metered int
		)

		if err = read.Scan(&k, &wh, &cost, &metered); err != nil {
			return fmt.Errorf("summarize the electricity: %w", err)
		}

		if i, ok := index[k]; ok {
			rows[i].EnergyWh, rows[i].EnergyCostMicros, rows[i].Metered = wh, cost, metered
		}
	}

	return read.Err()
}
