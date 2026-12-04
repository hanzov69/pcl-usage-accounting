-- Which filament a usage line consumed, beyond its type. A printer reports
-- the type alone, such as PETG, so the maker and the product are set by a
-- person afterwards, and the line is priced again by the rule they match.
ALTER TABLE usage_lines ADD COLUMN brand TEXT NOT NULL DEFAULT '';
ALTER TABLE usage_lines ADD COLUMN name TEXT NOT NULL DEFAULT '';
