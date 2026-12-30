package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/hanzov69/pcl-usage-accounting/internal/charge"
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

// MaxClaims is how many claims of one caller may wait for their prints at
// once. A queue holds a few for each printer. The bound is what keeps a
// program that may make claims from filling the database with them, and it
// is each caller's own, so one cannot use up another's.
const MaxClaims = 1000

// ClaimedWithin is how long after a print ended another extension may still
// say who it was for.
const ClaimedWithin = 24 * time.Hour

// Claimable says another extension may still say who a settled print was
// for: the print ended within ClaimedWithin, the audit trail named no person
// for it, and no administrator assigned it. A program's word does not
// overwrite a person's, and does not rewrite a ledger already closed.
func (s *Store) Claimable(j Job) bool {
	if j.Ended == nil || s.now().Sub(*j.Ended) > ClaimedWithin {
		return false
	}

	return claimable(j.Attribution, j.Subject)
}

// claimable says a print attributed this way is one a program may still
// name the person of: not one an operator chose, nor a person the audit
// trail named.
func claimable(attribution charge.Source, subject string) bool {
	return attribution != charge.SourceManual &&
		(attribution != charge.SourceAudit || !charge.IsPerson(subject))
}

// ErrTooManyClaims reports that MaxClaims claims already wait.
var ErrTooManyClaims = errors.New("ledger: too many claims are waiting for their prints")

// PutClaim records who a caller says a print belongs to, replacing that
// caller's earlier claim under the same key, and prunes claims whose print
// never came. It answers ErrTooManyClaims for a new claim when MaxClaims of
// the caller's already wait. A claim that replaces one is always taken.
func (s *Store) PutClaim(ctx context.Context, kind ClaimKind, key, subject, by string) error {
	now := s.now()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("record the claim on %s %s: %w", kind, key, err)
	}

	defer func() { _ = tx.Rollback() }()

	if _, err = tx.ExecContext(ctx, `DELETE FROM claims WHERE created_at < $1`, at(now.Add(-claimsKept))); err != nil {
		return fmt.Errorf("prune old claims: %w", err)
	}

	var waiting, held int

	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(SUM(CASE WHEN kind = $1 AND key = $2 THEN 1 ELSE 0 END), 0)
		FROM claims WHERE claimed_by = $3`,
		string(kind), key, by).Scan(&waiting, &held)
	if err != nil {
		return fmt.Errorf("count the claims: %w", err)
	}

	if held == 0 && waiting >= MaxClaims {
		return ErrTooManyClaims
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO claims (kind, key, subject, claimed_by, created_at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (kind, key, claimed_by) DO UPDATE SET
			subject = excluded.subject, created_at = excluded.created_at`,
		string(kind), key, subject, by, at(now))
	if err != nil {
		return fmt.Errorf("record the claim on %s %s: %w", kind, key, err)
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("record the claim on %s %s: %w", kind, key, err)
	}

	return nil
}

// ReadClaim answers who a print was claimed for by the caller that started
// it, and empty when it made no claim. startedBy is who the audit trail says
// started the print. Nobody else's claim is read, and a print the audit
// trail names nobody for can be claimed by nobody.
//
// The most exact claim wins: on the print itself, then on the command that
// started it, then on its printer. A claim on the printer counts only when
// it was made before the print ended and not long before it began, so a
// claim whose print never started is not given to a later one. The claim
// answered is used up.
//
// The claim stays until used is called, which is once the print is entered:
// a print whose entering failed is entered again with its claim.
func (s *Store) ReadClaim(ctx context.Context, jobID, commandID, deviceID, startedBy string, started, ended time.Time,
) (subject string, used func(context.Context) error, err error) {
	if startedBy == "" {
		return "", func(context.Context) error { return nil }, nil
	}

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
			`SELECT subject, created_at FROM claims WHERE kind = $1 AND key = $2 AND claimed_by = $3`,
			string(k.kind), k.key, startedBy).
			Scan(&subject, &created)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}

		if err != nil {
			return "", nil, fmt.Errorf("read the claim on %s %s: %w", k.kind, k.key, err)
		}

		if k.kind == ClaimDevice {
			when := parse(created)
			if when.After(ended) || when.Before(started.Add(-deviceClaimLead)) {
				continue
			}
		}

		used := func(ctx context.Context) error {
			if _, err := s.db.ExecContext(ctx,
				`DELETE FROM claims WHERE kind = $1 AND key = $2 AND claimed_by = $3`,
				string(k.kind), k.key, startedBy); err != nil {
				return fmt.Errorf("use the claim on %s %s: %w", k.kind, k.key, err)
			}

			return nil
		}

		return subject, used, nil
	}

	return "", func(context.Context) error { return nil }, nil
}

// TakeClaim reads a print's claim as ReadClaim does and uses it up at once.
func (s *Store) TakeClaim(ctx context.Context, jobID, commandID, deviceID, startedBy string, started, ended time.Time,
) (string, error) {
	subject, used, err := s.ReadClaim(ctx, jobID, commandID, deviceID, startedBy, started, ended)
	if err != nil {
		return "", err
	}

	return subject, used(ctx)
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
