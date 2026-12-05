-- Indexes for the reports and for what the status counts.

-- Every report bounds and orders prints by when they ended, or by when they
-- began for one still on the bed. Without an index on that expression each
-- report read every print the ledger holds.
CREATE INDEX jobs_when ON jobs ((COALESCE(ended_at, started_at)), job_id);

-- The same for one person's prints, which is all a person who does not
-- operate the module is shown.
CREATE INDEX jobs_subject_when ON jobs (subject, (COALESCE(ended_at, started_at)), job_id);

-- What is left for an administrator to do: the prints waiting for a review,
-- and the ones charged to a person and attributed to nobody. Each index holds
-- only the prints it counts, so counting them does not read the history.
CREATE INDEX jobs_review_pending ON jobs (review, ended_at) WHERE review = 'pending';
CREATE INDEX jobs_unassigned ON jobs (subject, charge_to, ended_at)
    WHERE subject = '' AND charge_to = 'user';

-- The lines no rule has priced, with their type and weight, so their total
-- and their types are read from the index alone.
DROP INDEX usage_lines_unpriced;
CREATE INDEX usage_lines_unpriced ON usage_lines (material_type, grams) WHERE micros_per_gram IS NULL;
