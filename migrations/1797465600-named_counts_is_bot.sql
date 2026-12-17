-- Migration:  named_counts_is_bot
-- Created at: 2026-12-17 00:00:00
-- ==== UP ====

PRAGMA foreign_keys = ON;

BEGIN;
  -- named_counts had no is_bot column, so the dashboard could not exclude bot
  -- traffic from breakdowns without querying the raw hits — and raw hits expire
  -- after RetentionDays. SQLite cannot alter a primary key, so rebuild.
  CREATE TABLE named_counts_new (
    type text not null,
    name text not null,
    num int not null,
    date int not null,
    is_bot boolean not null default 0 check (is_bot in (0,1)),
    PRIMARY KEY (type, name, date, is_bot)
  );
  -- Existing rows predate bot-split counts: keep them as human traffic (the
  -- summarizer rewrites the last 7 days on boot, which re-splits them).
  INSERT INTO named_counts_new (type, name, num, date, is_bot)
    SELECT type, name, num, date, 0 FROM named_counts;
  DROP TABLE named_counts;
  ALTER TABLE named_counts_new RENAME TO named_counts;
  CREATE INDEX index_named_counts_date ON named_counts(date);
COMMIT;

-- ==== DOWN ====

PRAGMA foreign_keys = OFF;

BEGIN;
  CREATE TABLE named_counts_old (
    type text not null,
    name text not null,
    num int not null,
    date int not null,
    PRIMARY KEY (type, name, date)
  );
  INSERT INTO named_counts_old (type, name, num, date)
    SELECT type, name, sum(num), date FROM named_counts GROUP BY type, name, date;
  DROP TABLE named_counts;
  ALTER TABLE named_counts_old RENAME TO named_counts;
  CREATE INDEX index_named_counts_date ON named_counts(date);
COMMIT;
