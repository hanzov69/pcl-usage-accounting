-- A filament is named the way the spool extension names it: a brand, a
-- product line, a color and a material type, with the id the extension gives
-- it. Until now a price rule and a usage line had a brand and one "name",
-- which people used for the color.

-- The price book: a color beside the name, and where the filament a rule
-- names by id is kept ('spool-sync', or empty for a rule written by hand).
ALTER TABLE price_rules ADD COLUMN color TEXT NOT NULL DEFAULT '';
ALTER TABLE price_rules ADD COLUMN filament_source TEXT NOT NULL DEFAULT '';

-- What was written as the name was the color. It moves there, and the name
-- is left for the product line.
UPDATE price_rules SET color = name, name = '' WHERE name <> '';

-- The usage lines, rebuilt, because SQLite cannot change the check on source:
-- a line may now come from the spool extension's own count ('spool_sync').
-- A line also carries the color, the spool it was taken from, and which
-- extension said so, all copied when the print ends so the line reads the
-- same after the spool, the filament or the extension is gone.
CREATE TABLE usage_lines_new (
    id              INTEGER PRIMARY KEY AUTOINCREMENT,
    job_id          TEXT NOT NULL REFERENCES jobs (job_id) ON DELETE CASCADE,
    tool            TEXT NOT NULL DEFAULT '',
    material_type   TEXT NOT NULL DEFAULT '',
    material_uuid   TEXT NOT NULL DEFAULT '',
    brand           TEXT NOT NULL DEFAULT '',
    name            TEXT NOT NULL DEFAULT '',
    color           TEXT NOT NULL DEFAULT '',
    spool_id        TEXT NOT NULL DEFAULT '',
    spool_source    TEXT NOT NULL DEFAULT '',
    mm              REAL NOT NULL,
    grams           REAL NOT NULL,
    source          TEXT NOT NULL CHECK (source IN ('odometer', 'job_total', 'slicer_estimate', 'spool_sync')),
    rule_id         BIGINT NULL,
    micros_per_gram BIGINT NULL,
    cost_micros     BIGINT NULL,
    currency        TEXT NOT NULL DEFAULT ''
);

INSERT INTO usage_lines_new (id, job_id, tool, material_type, material_uuid, brand, name, color,
    mm, grams, source, rule_id, micros_per_gram, cost_micros, currency)
SELECT id, job_id, tool, material_type, material_uuid, brand, '', name,
    mm, grams, source, rule_id, micros_per_gram, cost_micros, currency
FROM usage_lines;

DROP TABLE usage_lines;
ALTER TABLE usage_lines_new RENAME TO usage_lines;

CREATE INDEX usage_lines_job ON usage_lines (job_id);
CREATE INDEX usage_lines_unpriced ON usage_lines (job_id) WHERE micros_per_gram IS NULL;
