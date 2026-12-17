-- Migration:  response_time_rollup
-- Created at: 2026-12-19 00:00:00
-- ==== UP ====

PRAGMA foreign_keys = ON;

BEGIN;
  -- Server-side handler latency, averaged per path per day. hits.response_time
  -- has been recorded by the middleware since the first migration but was
  -- never rolled up, so it vanished with the raw hits at RetentionDays. Kept
  -- separate from avg_time_on_page: that is the browser-measured dwell time
  -- from goal.js, this is time.Since(startAt) in the handler.
  ALTER TABLE daily_paths ADD COLUMN avg_response_time int not null default 0;
COMMIT;

-- ==== DOWN ====

PRAGMA foreign_keys = OFF;

BEGIN;
  ALTER TABLE daily_paths DROP COLUMN avg_response_time;
COMMIT;
