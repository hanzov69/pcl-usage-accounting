-- Which extension keeps the filament a line names by id. Two extensions may
-- hold the same filament, each with a price of its own, so the id alone does
-- not say which price is meant. A line an extension named is that
-- extension's. Empty where a line names no filament by id, or a person named
-- it before this was kept.
ALTER TABLE usage_lines ADD COLUMN filament_source TEXT NOT NULL DEFAULT '';

UPDATE usage_lines SET filament_source = spool_source WHERE material_uuid <> '';
