-- Which extension named the person a print is attributed to, for a print
-- whose attribution is 'extension': the principal of the one that claimed
-- it, or 'print-queue' where the queue's own record of who queued the file
-- was read. Empty for every other print.
ALTER TABLE jobs ADD COLUMN named_by TEXT NOT NULL DEFAULT '';
