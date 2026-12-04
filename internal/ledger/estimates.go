package ledger

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// estimatesKept is how long a file's figures wait for its print.
const estimatesKept = 30 * 24 * time.Hour

// FileEstimate is what the slicer said one G-code tool would consume.
type FileEstimate struct {
	// Index is the tool's number in the G-code, from zero.
	Index    int
	Material string
	MM       float64
	Grams    float64
}

// filePath is a printer path as the estimates are kept under: without the
// slash a job's path begins with and a transfer's destination does not.
func filePath(path string) string { return strings.TrimPrefix(path, "/") }

// PutEstimates keeps the slicer's figures for the file at a path on a
// printer, replacing those of an earlier file sent there, and prunes the
// ones too old to belong to a print.
func (s *Store) PutEstimates(ctx context.Context, deviceID, path string, estimates []FileEstimate) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("keep the estimates of %s: %w", path, err)
	}

	defer func() { _ = tx.Rollback() }()

	now := s.now()

	if _, err = tx.ExecContext(ctx,
		`DELETE FROM estimates WHERE device_id = $1 AND path = $2`, deviceID, filePath(path)); err != nil {
		return fmt.Errorf("keep the estimates of %s: %w", path, err)
	}

	for _, e := range estimates {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO estimates (device_id, path, tool_index, material, mm, grams, seen_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			deviceID, filePath(path), e.Index, e.Material, e.MM, e.Grams, at(now))
		if err != nil {
			return fmt.Errorf("keep the estimates of %s: %w", path, err)
		}
	}

	if _, err = tx.ExecContext(ctx, `DELETE FROM estimates WHERE seen_at < $1`, at(now.Add(-estimatesKept))); err != nil {
		return fmt.Errorf("prune old estimates: %w", err)
	}

	return tx.Commit()
}

// Estimates answers the slicer's figures kept for the file at a path on a
// printer, by tool, and none when the host never sent that file there.
func (s *Store) Estimates(ctx context.Context, deviceID, path string) ([]FileEstimate, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT tool_index, material, mm, grams FROM estimates
		WHERE device_id = $1 AND path = $2 ORDER BY tool_index`, deviceID, filePath(path))
	if err != nil {
		return nil, fmt.Errorf("read the estimates of %s: %w", path, err)
	}

	defer func() { _ = rows.Close() }()

	var out []FileEstimate

	for rows.Next() {
		var e FileEstimate
		if err = rows.Scan(&e.Index, &e.Material, &e.MM, &e.Grams); err != nil {
			return nil, fmt.Errorf("read the estimates of %s: %w", path, err)
		}

		out = append(out, e)
	}

	return out, rows.Err()
}
