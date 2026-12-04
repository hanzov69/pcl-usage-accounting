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

-- The usage lines: a line may now come from the spool extension's own count
-- ('spool_sync'). A line also carries the color, the spool it was taken
-- from, and which extension said so, all copied when the print ends so the
-- line reads the same after the spool, the filament or the extension is gone.
ALTER TABLE usage_lines ADD COLUMN color TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_lines ADD COLUMN spool_id TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_lines ADD COLUMN spool_source TEXT NOT NULL DEFAULT '';

UPDATE usage_lines SET color = name, name = '' WHERE name <> '';

ALTER TABLE usage_lines DROP CONSTRAINT usage_lines_source_check;
ALTER TABLE usage_lines ADD CONSTRAINT usage_lines_source_check
    CHECK (source IN ('odometer', 'job_total', 'slicer_estimate', 'spool_sync'));
