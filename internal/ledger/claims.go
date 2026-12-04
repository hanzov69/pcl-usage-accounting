package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ClaimKind says what a claim's key names.
type ClaimKind string

const (
	// ClaimJob names a print by the id the host gave it.
	ClaimJob ClaimKind = "job"
	// ClaimCommand names the command that started a print.
	ClaimCommand ClaimKind = "command"
	// ClaimDevice names a printer, and is for the next print on it.
	ClaimDevice ClaimKind = "device"
)

// Valid says the kind is one of the three.
func (k ClaimKind) Valid() bool { return k == ClaimJob || k == ClaimCommand || k == ClaimDevice }

// How long a claim waits for its print, and how long before a print began a
// claim on its printer may have been made and still be for it.
const (
	claimsKept      = 7 * 24 * time.Hour
	deviceClaimLead = 6 * time.Hour
)

// PutClaim records who another extension says a print belongs to, replacing
// an earlier claim under the same key, and prunes claims whose print never
// came.
func (s *Store) PutClaim(ctx context.Context, kind ClaimKind, key, subject, by string) error {
	now := s.now()

	_, err := s.db.ExecContext(ctx, `
		INSERT INTO claims (kind, key, subject, claimed_by, created_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (kind, key) DO UPDATE SET
			subject = excluded.subject, claimed_by = excluded.claimed_by, created_at = excluded.created_at`,
		string(kind), key, subject, by, at(now))
	if err != nil {
		return fmt.Errorf("record the claim on %s %s: %w", kind, key, err)
	}

	if _, err = s.db.ExecContext(ctx, `DELETE FROM claims WHERE created_at < $1`, at(now.Add(-claimsKept))); err != nil {
		return fmt.Errorf("prune old claims: %w", err)
	}

	return nil
}

// TakeClaim answers who another extension claimed a print for, and empty
// when nobody did. The most exact claim wins: on the print itself, then on
// the command that started it, then on its printer. A claim on the printer
// counts only when it was made before the print ended and not long before it
// began, so a claim whose print never started is not given to a later one.
// The claim answered is used up.
func (s *Store) TakeClaim(ctx context.Context, jobID, commandID, deviceID string, started, ended time.Time,
) (string, error) {
	keys := []struct {
		kind ClaimKind
		key  string
	}{{ClaimJob, jobID}, {ClaimCommand, commandID}, {ClaimDevice, deviceID}}

	for _, k := range keys {
		if k.key == "" {
			continue
		}

		var subject, created string

		err := s.db.QueryRowContext(ctx,
			`SELECT subject, created_at FROM claims WHERE kind = $1 AND key = $2`, string(k.kind), k.key).
			Scan(&subject, &created)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}

		if err != nil {
			return "", fmt.Errorf("read the claim on %s %s: %w", k.kind, k.key, err)
		}

		if k.kind == ClaimDevice {
			when := parse(created)
			if when.After(ended) || when.Before(started.Add(-deviceClaimLead)) {
				continue
			}
		}

		if _, err = s.db.ExecContext(ctx,
			`DELETE FROM claims WHERE kind = $1 AND key = $2`, string(k.kind), k.key); err != nil {
			return "", fmt.Errorf("use the claim on %s %s: %w", k.kind, k.key, err)
		}

		return subject, nil
	}

	return "", nil
}

// SettledJobByCommand answers the settled print a command started, and false
// when the ledger holds none.
func (s *Store) SettledJobByCommand(ctx context.Context, commandID string) (string, bool, error) {
	if commandID == "" {
		return "", false, nil
	}

	var jobID string

	err := s.db.QueryRowContext(ctx,
		`SELECT job_id FROM jobs WHERE command_id = $1 AND ended_at IS NOT NULL ORDER BY ended_at DESC LIMIT 1`,
		commandID).Scan(&jobID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("read the print command %s started: %w", commandID, err)
	}

	return jobID, true, nil
}
