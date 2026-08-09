-- Migration:  index_cleanup
-- Created at: 2026-08-08 00:00:00
-- ==== UP ====

PRAGMA foreign_keys = ON;

BEGIN;
  -- Drop indexes no query uses: nothing filters on ip/title/response_time/
  -- time_on_page. Each one costs write amplification on the hottest table.
  DROP INDEX index_hits_ip;
  DROP INDEX index_hits_title;
  DROP INDEX index_hits_response_time;
  DROP INDEX index_hits_time_on_page;
  -- QueryStats scans hits_summary and named_counts by date range; their PKs
  -- (path,query,title,is_bot,date / type,name,date) can't serve a date scan,
  -- so the tables grow linearly with time and every dashboard load rescans.
  CREATE INDEX index_hits_summary_date ON hits_summary(date);
  CREATE INDEX index_named_counts_date ON named_counts(date);
COMMIT;

-- ==== DOWN ====

PRAGMA foreign_keys = OFF;

BEGIN;
  DROP INDEX index_named_counts_date;
  DROP INDEX index_hits_summary_date;
  CREATE INDEX index_hits_ip on hits(ip);
  CREATE INDEX index_hits_title on hits(title);
  CREATE INDEX index_hits_response_time on hits(response_time);
  CREATE INDEX index_hits_time_on_page on hits(time_on_page);
COMMIT;
