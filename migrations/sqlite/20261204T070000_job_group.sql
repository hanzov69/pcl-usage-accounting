-- The group a print's person was in when the print ended, copied onto the
-- print so a report by group does not change when people move between
-- groups. group_id is the group's id in the extension that holds groups, 0
-- for none, and group_name its name then. A print reassigned to another
-- person takes that person's group.
ALTER TABLE jobs ADD COLUMN group_id BIGINT NOT NULL DEFAULT 0;
ALTER TABLE jobs ADD COLUMN group_name TEXT NOT NULL DEFAULT '';
