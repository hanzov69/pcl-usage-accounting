-- The electricity a print used, as an extension that reads the printer's
-- power plug measured it. It is copied here when the print ends, so the
-- ledger reads the same after that extension is gone. A print no plug
-- measured has no row.
--
-- The cost is that extension's own, in the currency it names, and is absent
-- where it has no price for electricity. Whether it counts towards what a
-- print cost is decided when a report is read, from the operator's settings.
CREATE TABLE job_energy (
    job_id      TEXT NOT NULL PRIMARY KEY REFERENCES jobs (job_id) ON DELETE CASCADE,
    energy_wh   DOUBLE PRECISION NOT NULL CHECK (energy_wh >= 0),
    metered_s   BIGINT NOT NULL DEFAULT 0,
    cost_micros BIGINT NULL CHECK (cost_micros IS NULL OR cost_micros >= 0),
    currency    TEXT NOT NULL DEFAULT '',
    source      TEXT NOT NULL DEFAULT '',
    read_at     TEXT NOT NULL
);
