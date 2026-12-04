-- The ledger: every print the farm made, who it belongs to, what it consumed
-- and what that cost. A time is an RFC 3339 text in UTC with nine fraction
-- digits, so the text orders as time. Money is a whole number of micros,
-- millionths of the currency unit.

-- One print. outcome is empty while it is still on the bed. subject is the
-- person it is attributed to, user:<id>, empty for nobody; attribution says
-- how it came to be. charge_to says whether its cost counts against that
-- person or against the farm's overhead, and review whether an administrator
-- still has to look at it.
CREATE TABLE jobs (
    job_id          TEXT NOT NULL PRIMARY KEY,
    device_id       TEXT NOT NULL,
    device_name     TEXT NOT NULL DEFAULT '',
    device_job_id   TEXT NOT NULL DEFAULT '',
    path            TEXT NOT NULL DEFAULT '',
    display_name    TEXT NOT NULL DEFAULT '',
    command_id      TEXT NOT NULL DEFAULT '',
    started_at      TEXT NOT NULL,
    ended_at        TEXT NULL,
    outcome         TEXT NOT NULL DEFAULT '',
    progress        DOUBLE PRECISION NOT NULL DEFAULT 0,
    time_printing_s BIGINT NULL,
    subject         TEXT NOT NULL DEFAULT '',
    attribution     TEXT NOT NULL DEFAULT 'none'
        CHECK (attribution IN ('audit', 'extension', 'printer_default', 'manual', 'none')),
    charge_to       TEXT NOT NULL DEFAULT 'user' CHECK (charge_to IN ('user', 'overhead')),
    review          TEXT NOT NULL DEFAULT 'none' CHECK (review IN ('none', 'pending', 'resolved'))
);

CREATE INDEX jobs_ended ON jobs (ended_at);
CREATE INDEX jobs_subject ON jobs (subject, ended_at);
CREATE INDEX jobs_device ON jobs (device_id, ended_at);
CREATE INDEX jobs_command ON jobs (command_id);

-- What one tool consumed in one print. source says where the millimetres
-- came from: the tool's odometer, the printer's total for the print, or the
-- slicer's estimate. The price is copied onto the line when the print
-- settles, so a later change to the price book does not rewrite history.
-- micros_per_gram is NULL for a line no rule priced.
CREATE TABLE usage_lines (
    id              BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id          TEXT NOT NULL REFERENCES jobs (job_id) ON DELETE CASCADE,
    tool            TEXT NOT NULL DEFAULT '',
    material_type   TEXT NOT NULL DEFAULT '',
    material_uuid   TEXT NOT NULL DEFAULT '',
    mm              DOUBLE PRECISION NOT NULL,
    grams           DOUBLE PRECISION NOT NULL,
    source          TEXT NOT NULL CHECK (source IN ('odometer', 'job_total', 'slicer_estimate')),
    rule_id         BIGINT NULL,
    micros_per_gram BIGINT NULL,
    cost_micros     BIGINT NULL,
    currency        TEXT NOT NULL DEFAULT ''
);

CREATE INDEX usage_lines_job ON usage_lines (job_id);
CREATE INDEX usage_lines_unpriced ON usage_lines (job_id) WHERE micros_per_gram IS NULL;

-- What each tool of a printing machine has fed since its print began, and the
-- odometer reading the next one is measured against. It is stored so a
-- restart of this module in the middle of a print loses nothing counted.
CREATE TABLE meters (
    device_id TEXT NOT NULL,
    tool      TEXT NOT NULL,
    job_id    TEXT NOT NULL,
    last_e    DOUBLE PRECISION NULL,
    last_id   BIGINT NULL,
    mm        DOUBLE PRECISION NOT NULL DEFAULT 0,
    PRIMARY KEY (device_id, tool)
);

-- Who authorized each command, from the host's audit trail. A print's
-- command_id is looked up here. Rows older than a month are pruned.
CREATE TABLE commands (
    command_id TEXT NOT NULL PRIMARY KEY,
    subject    TEXT NOT NULL,
    seen_at    TEXT NOT NULL
);

CREATE INDEX commands_seen ON commands (seen_at);

-- What another extension said about who a print belongs to. A queue starts
-- prints as itself, so the audit trail names the queue and not the person
-- who queued the file. kind says what key names: a print ('job'), the command
-- that started one ('command'), or a printer ('device'), whose next print the
-- claim is for. A claim is used once, when its print ends.
CREATE TABLE claims (
    kind       TEXT NOT NULL CHECK (kind IN ('job', 'command', 'device')),
    key        TEXT NOT NULL,
    subject    TEXT NOT NULL,
    claimed_by TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    PRIMARY KEY (kind, key)
);

-- The price book. A rule matches a material on every field it sets, and the
-- most specific rule wins. A rule with no field set is the default price. A
-- rule is never changed or deleted: it is retired, and a new one written, so
-- a ledger line can always name the rule that priced it.
CREATE TABLE price_rules (
    id              BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    material_uuid   TEXT NOT NULL DEFAULT '',
    brand           TEXT NOT NULL DEFAULT '',
    name            TEXT NOT NULL DEFAULT '',
    type            TEXT NOT NULL DEFAULT '',
    micros_per_gram BIGINT NOT NULL CHECK (micros_per_gram >= 0),
    created_at      TEXT NOT NULL,
    created_by      TEXT NOT NULL DEFAULT '',
    retired_at      TEXT NULL
);

-- The person a printer's prints belong to when nobody is named for one.
CREATE TABLE printer_defaults (
    device_id  TEXT NOT NULL PRIMARY KEY,
    subject    TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    updated_by TEXT NOT NULL DEFAULT ''
);

-- Every change a person made to a settled print: who it belongs to, who
-- pays, the outcome of a review. The print row holds the current value and
-- this table holds how it got there.
CREATE TABLE adjustments (
    id        BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    job_id    TEXT NOT NULL REFERENCES jobs (job_id) ON DELETE CASCADE,
    changed_at TEXT NOT NULL,
    actor     TEXT NOT NULL,
    field     TEXT NOT NULL,
    old_value TEXT NOT NULL DEFAULT '',
    new_value TEXT NOT NULL DEFAULT '',
    note      TEXT NOT NULL DEFAULT ''
);

CREATE INDEX adjustments_job ON adjustments (job_id);

-- The people this module has seen: named by the host's directory, in the
-- audit trail, or by opening its page. On a server that signs people in
-- through an identity provider the host lists nobody, and this is the list.
CREATE TABLE people (
    subject   TEXT NOT NULL PRIMARY KEY,
    name      TEXT NOT NULL DEFAULT '',
    last_seen TEXT NOT NULL
);

-- Small values the module keeps for itself, such as where the event stream
-- resumes.
CREATE TABLE kv (
    key   TEXT NOT NULL PRIMARY KEY,
    value TEXT NOT NULL
);
