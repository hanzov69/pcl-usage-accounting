-- What the slicer said a file would consume, per G-code tool, read when the
-- host sent the file to a printer. The file is often a temporary upload that
-- is gone by the time the print ends, so its figures are kept here, by the
-- printer and the path the file landed at. A print whose printer measured
-- nothing is entered from these. Rows older than a month are pruned.
CREATE TABLE estimates (
    device_id  TEXT NOT NULL,
    path       TEXT NOT NULL,
    tool_index BIGINT NOT NULL,
    material   TEXT NOT NULL DEFAULT '',
    mm         DOUBLE PRECISION NOT NULL DEFAULT 0,
    grams      DOUBLE PRECISION NOT NULL DEFAULT 0,
    seen_at    TEXT NOT NULL,
    PRIMARY KEY (device_id, path, tool_index)
);
