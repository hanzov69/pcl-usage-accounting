-- A note a person writes on a price, to say which filament it is where the
-- names do not: Jet Black and Galaxy Black of one maker and product. It
-- matches nothing and prices nothing.
ALTER TABLE price_rules ADD COLUMN note TEXT NOT NULL DEFAULT '';
