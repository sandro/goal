package goal

import (
	"strconv"
	"sync"
	"time"

	"github.com/sandro/go-sqlite-lite/slite"
)

// Store is the storage abstraction for hit data. Self-host uses SQLiteStore
// (go-sqlite-lite); the hosted version will implement this against Postgres.
// The interface keeps query/insert semantics identical so migrations and
// business logic are shared across both deployments.
type Store interface {
	// InsertHit persists a single hit. Called from the background flusher.
	InsertHit(hit Hit) error
	// UpdateHit merges browser-side supplementary data (title, time_on_page,
	// viewport) into an existing hit by id. Called from the flusher.
	UpdateHit(hit Hit) error
	// Summarize rolls up raw hits for a given date into daily_paths and
	// daily_breakdowns. Idempotent: clears existing rows for the date first.
	Summarize(date time.Time) error
	// QueryStats retrieves aggregated statistics for a date range, narrowed by
	// opts (a path for drill-down, or bots excluded).
	QueryStats(start, end time.Time, opts QueryOptions) (*Stats, error)
	// QueryTimeseries returns hit counts bucketed by hour or day, narrowed by
	// the same opts.
	QueryTimeseries(start, end time.Time, bucket string, opts QueryOptions) ([]TimeseriesPoint, error)
	// Close releases underlying resources.
	Close() error
}

// QueryOptions narrows a stats or timeseries query.
type QueryOptions struct {
	// Path, when non-empty, restricts results to that path (drill-down).
	Path string
	// ExcludeBots drops bot hits from every count: totals, visitors, time on
	// page, bounce rate, device/path/named breakdowns and the timeseries.
	// BotHits still reports how many bot hits were seen, so a caller can show
	// what it is hiding.
	ExcludeBots bool
	// RawHitsPurgedBefore, when non-zero, is the cutoff the collector deletes
	// raw hits at (RetentionDays). Prev is omitted if its window starts before
	// it: a half-purged previous window reads as a traffic collapse.
	RawHitsPurgedBefore time.Time
}

// Totals are the headline numbers for a window. Kept separate from Stats so
// the previous window can be reported without its breakdowns.
type Totals struct {
	TotalHits       int64
	UniqueVisitors  int64
	Sessions        int64
	AvgTimeOnPage   int64   // ms, 0 if no data
	AvgResponseTime int64   // ms, server handler latency, 0 if no data
	BounceRate      float64 // 0-100, share of sessions with a single page view
}

// Stats holds aggregated analytics for a date range, returned by QueryStats.
// Totals is embedded so its fields sit at the top level of the JSON object.
type Stats struct {
	Totals
	BotHits         int64
	DeviceBreakdown map[string]int64 // Mobile/Tablet/Desktop/Unknown
	// ByPath is a slice of path-level counts, sorted by num desc.
	ByPath []PathCount
	// NamedCounts groups referer/browser/os/viewport counts by type.
	NamedCounts map[string][]NamedCount
	// Prev holds the same totals for the equal-length window immediately
	// before this one, for period-over-period deltas.
	Prev *Totals
}

type PathCount struct {
	Path     string
	Title    string
	Num      int64
	Visitors int64
	Sessions int64
	// AvgTimeOnPage is the mean time-on-page for this path in ms, 0 if none.
	// The db tags are load-bearing: slite matches columns to fields
	// case-insensitively but does not fold snake_case, so an untagged field
	// silently scans as zero.
	AvgTimeOnPage int64 `db:"avg_time_on_page"`
	// AvgResponseTime is the mean server handler latency for this path in ms,
	// 0 if none. Distinct from AvgTimeOnPage, which is the browser's dwell time.
	AvgResponseTime int64 `db:"avg_response_time"`
	// BounceRate is the share of this path's sessions that ended after one
	// page view, 0-100.
	BounceRate float64 `db:"bounce_rate"`
}

type NamedCount struct {
	Type string
	Name string
	Num  int64
}

// TimeseriesPoint is a single bucket in a time-series of hit counts.
type TimeseriesPoint struct {
	Bucket int64 // unix timestamp (seconds) at bucket start
	Hits   int64
}

// TimeseriesResponse is the JSON shape returned by /api/timeseries.
type TimeseriesResponse struct {
	Bucket string // "hour" or "day"
	Points []TimeseriesPoint
}

// SQLiteStore implements Store using slite's DBPool.
type SQLiteStore struct {
	pool *slite.DBPool
}

// NewSQLiteStore creates a Store backed by a SQLite file at dbPath with a
// connection pool of the given size. The caller is responsible for running
// migrations (via Start/migrate) before using the store.
func NewSQLiteStore(dbPath string, poolSize int) (*SQLiteStore, error) {
	pool, err := slite.NewDBPool(dbPath, poolSize)
	if err != nil {
		return nil, err
	}
	return &SQLiteStore{pool: pool}, nil
}

func (s *SQLiteStore) Close() error {
	s.pool.Close()
	return nil
}

func (s *SQLiteStore) InsertHit(hit Hit) error {
	return s.pool.WithWriter(func(c *slite.Conn) error {
		_, err := c.Exec(
			`INSERT INTO hits (id, path, query, visitor_id, ip, referer, user_agent, browser, os, response_time, is_bot, title, time_on_page, width, height, device_pixel_ratio, created_at, session_id, country)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
				path=excluded.path, query=excluded.query, visitor_id=excluded.visitor_id,
				ip=excluded.ip, referer=excluded.referer, user_agent=excluded.user_agent,
				browser=excluded.browser, os=excluded.os, response_time=excluded.response_time,
				is_bot=max(is_bot, excluded.is_bot),
				session_id=coalesce(nullif(excluded.session_id, ''), session_id),
				country=coalesce(nullif(excluded.country, ''), country)`,
			hit.ID, hit.Path, hit.Query, hit.VisitorID, hit.IP, hit.Referer,
			hit.UserAgent, hit.Browser, hit.OS, hit.ResponseTime, hit.IsBot,
			hit.Title, hit.TimeOnPage, hit.Width, hit.Height, hit.DevicePixelRatio,
			hit.CreatedAt, hit.SessionID, hit.Country,
		)
		return err
	})
}

func (s *SQLiteStore) UpdateHit(hit Hit) error {
	return s.pool.WithWriter(func(c *slite.Conn) error {
		_, err := c.Exec(
			`INSERT INTO hits (id, title, time_on_page, width, height, device_pixel_ratio, path, query, session_id, country, is_bot)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
				title=coalesce(excluded.title, title),
				time_on_page=coalesce(excluded.time_on_page, time_on_page),
				width=coalesce(excluded.width, width),
				height=coalesce(excluded.height, height),
				device_pixel_ratio=coalesce(nullif(excluded.device_pixel_ratio, 0), device_pixel_ratio),
				path=coalesce(nullif(excluded.path, ''), path),
				query=coalesce(nullif(excluded.query, ''), query),
				session_id=coalesce(nullif(excluded.session_id, ''), session_id),
				country=coalesce(nullif(excluded.country, ''), country),
				is_bot=max(is_bot, excluded.is_bot)`,
			hit.ID, hit.Title, hit.TimeOnPage, hit.Width, hit.Height,
			hit.DevicePixelRatio, hit.Path, hit.Query, hit.SessionID, hit.Country, hit.IsBot,
		)
		return err
	})
}

func (s *SQLiteStore) Summarize(date time.Time) error {
	return summarizeTables(s.pool, date)
}

// bounceWindowMs is the inactivity gap that ends a session. A visitor hit
// with no gap longer than this continues the previous session.
const bounceWindowMs = 30 * 60 * 1000

// summarizeTables rolls one UTC day of raw hits into daily_paths and
// daily_breakdowns. Shared by SQLiteStore.Summarize and Instance.SummarizeTables:
// the dashboard reads these tables, so both entry points must write them the
// same way.
func summarizeTables(pool *slite.DBPool, date time.Time) error {
	dateUnix := date.Unix()
	dayStartMs := dateUnix * 1000
	dayEndMs := dayStartMs + 86400000

	// One transaction so a dashboard read never sees the day half-written
	// (rows deleted, new rows not yet inserted).
	return pool.Tx(func(c *slite.Conn) error {
		if _, err := c.Exec("DELETE FROM daily_paths WHERE date = ?", dateUnix); err != nil {
			return err
		}
		if _, err := c.Exec("DELETE FROM daily_breakdowns WHERE date = ?", dateUnix); err != nil {
			return err
		}

		// daily_paths: hits per (day, path, bot) with visitors, sessions,
		// bounces and mean time on page.
		// Sessions: a hit continues a session when the same visitor's previous
		// hit is within bounceWindowMs. The session key is the earliest hit id
		// in the run, which makes the rollup deterministic (re-summarizing the
		// same raw hits yields the same session keys). The beacon-provided
		// session_id is not used here because it is client-supplied and a page
		// served without a beacon has none; deriving it from the hit stream
		// keeps both paths consistent.
		//
		// A bounce is a session with a single hit in the day. Titles are the
		// last non-empty one seen that day: the path is the key, its title is
		// a property, so a page stays one row however its <title> changes.
		if _, err := c.Exec(`
			WITH day AS (
				SELECT * FROM hits WHERE created_at >= ? AND created_at < ?
			),
			ordered AS (
				SELECT d.*,
					LAG(created_at) OVER (PARTITION BY visitor_id ORDER BY created_at, id) AS prev_at
				FROM day d
			),
			marked AS (
				SELECT o.*,
					CASE WHEN visitor_id = '' OR prev_at IS NULL
						OR created_at - prev_at > `+itoa(bounceWindowMs)+` THEN 1 ELSE 0 END AS new_sess
				FROM ordered o
			),
			grouped AS (
				SELECT m.*,
					SUM(new_sess) OVER (PARTITION BY visitor_id ORDER BY created_at, id ROWS UNBOUNDED PRECEDING) AS grp
				FROM marked m
			),
			sessioned AS (
				SELECT g.*,
					CASE WHEN visitor_id = '' THEN NULL
						ELSE first_value(id) OVER (PARTITION BY visitor_id, grp ORDER BY created_at, id) END AS sess
				FROM grouped g
			),
			sess_span AS (
				SELECT visitor_id, sess, count(*) AS c, min(created_at) AS t0
				FROM sessioned WHERE sess IS NOT NULL GROUP BY visitor_id, sess
			),
			per_path AS (
				SELECT s.path, s.is_bot,
					count(*) AS num,
					count(DISTINCT CASE WHEN s.visitor_id != '' THEN s.visitor_id END) AS visitors,
					count(DISTINCT s.sess) AS sessions,
					-- A bounce is a session with a single hit: a session that
					-- viewed this page and then another one did not bounce.
					count(DISTINCT CASE WHEN ss.c = 1
						THEN s.visitor_id || char(0) || s.sess END) AS bounces,
					cast(coalesce(avg(CASE WHEN s.time_on_page > 0 THEN s.time_on_page END), 0) AS int) AS avg_time_on_page,
					-- Handler latency, independent of the browser's dwell time:
					-- response_time is stamped by the middleware and is always
					-- > 0 for server-recorded hits, 0 for beacon-only rows.
					cast(coalesce(avg(CASE WHEN s.response_time > 0 THEN s.response_time END), 0) AS int) AS avg_response_time
				FROM sessioned s
				LEFT JOIN sess_span ss ON ss.visitor_id = s.visitor_id AND ss.sess = s.sess
				GROUP BY s.path, s.is_bot
			),
			titles AS (
				SELECT path, is_bot, title,
					row_number() OVER (PARTITION BY path, is_bot ORDER BY created_at DESC) AS rn
				FROM day WHERE title != ''
			)
			INSERT INTO daily_paths (date, path, is_bot, num, visitors, sessions, bounces, avg_time_on_page, avg_response_time, title)
			SELECT ?, p.path, p.is_bot, p.num, p.visitors, p.sessions, p.bounces, p.avg_time_on_page, p.avg_response_time,
				coalesce((SELECT title FROM titles t WHERE t.path = p.path AND t.is_bot = p.is_bot AND t.rn = 1), '')
			FROM per_path p
		`, dayStartMs, dayEndMs, dateUnix); err != nil {
			return err
		}

		// Breakdown dimensions. All are counts of hits per value; the
		// dashboard turns device/viewport/dpr/query into something readable.
		type dim struct {
			name string
			expr string
			// where drops empty values (a '' referer or country is noise).
			where string
			// minCount applies the scaled noise floor (see summarizeMinCount).
			minCount bool
		}
		dims := []dim{
			{"referer", "referer", "referer != ''", true},
			{"browser", "browser", "browser != ''", true},
			{"os", "os", "os != ''", true},
			{"device", "CASE WHEN width IS NULL OR width = 0 THEN 'Unknown' WHEN width < 768 THEN 'Mobile' WHEN width < 1024 THEN 'Tablet' ELSE 'Desktop' END", "", true},
			{"viewport", "width || 'x' || height", "width IS NOT NULL AND height IS NOT NULL", true},
			{"query", "query", "query != ''", false},
			{"dpr", "cast(device_pixel_ratio as text)", "device_pixel_ratio IS NOT NULL", false},
			{"user_agent", "user_agent", "user_agent != ''", true},
			{"country", "country", "country != ''", true},
		}
		// Scale the threshold with the day's traffic so small sites still get
		// breakdowns (see summarizeMinCount).
		var dayTotal struct {
			Num int64 `db:"num"`
		}
		if err := c.Get(&dayTotal,
			`SELECT count(*) as num FROM hits WHERE created_at >= ? AND created_at < ?`,
			dayStartMs, dayEndMs); err != nil {
			return err
		}
		minCount := summarizeMinCount(dayTotal.Num)

		for _, d := range dims {
			where := ""
			if d.where != "" {
				where = " AND " + d.where
			}
			having := ""
			args := []interface{}{dateUnix, dayStartMs, dayEndMs}
			if d.minCount {
				// The noise floor applies to human traffic only: a bot value
				// seen twice is not noise, it is a bot, and the dashboard's
				// include-bots toggle must be able to show it.
				having = " HAVING is_bot = 1 OR count(*) > ?"
				args = append(args, minCount)
			}
			if _, err := c.Exec(`
				INSERT INTO daily_breakdowns (date, dimension, value, is_bot, num)
				SELECT ?, '`+d.name+`', `+d.expr+`, is_bot, count(*)
				FROM hits
				WHERE created_at >= ? AND created_at < ?`+where+`
				GROUP BY `+d.expr+`, is_bot`+having, args...); err != nil {
				return err
			}
		}
		return nil
	})
}

// itoa is strconv.Itoa, kept local so the SQL builders above read cleanly.
func itoa(n int) string { return strconv.Itoa(n) }

// dayBounds widens a [start, end) window to whole UTC days, in unix seconds —
// the unit the rollup tables key on. A window ending exactly at midnight
// includes only the days before it.
func dayBounds(start, end time.Time) (int64, int64) {
	s := start.UTC().Truncate(24 * time.Hour)
	e := end.UTC().Truncate(24 * time.Hour)
	if !e.Equal(end.UTC()) {
		e = e.Add(24 * time.Hour)
	}
	return s.Unix(), e.Unix()
}

func (s *SQLiteStore) QueryStats(start, end time.Time, opts QueryOptions) (*Stats, error) {
	startMs := start.UnixMilli()
	endMs := end.UnixMilli()
	// The rollups are keyed by UTC day, so a range is widened to whole days
	// before reading them: a range starting at 15:00 must still include that
	// day's rollup, and one ending at 10:00 includes the whole final day. The
	// page table therefore covers whole days; the headline totals are live
	// from raw hits and cover the exact window.
	dayStart, dayEnd := dayBounds(start, end)

	// hitFilter narrows raw-hits queries: a single path in drill-down mode,
	// and/or humans only. BotHits is always counted unfiltered so the caller
	// can report what the bot toggle is hiding.
	hitFilter, hitArgs := opts.hitFilter()

	// humanSummary is the same filter for the rollup tables, which are keyed
	// by is_bot instead of filtering a column on hits.
	humanSummary := ""
	if opts.ExcludeBots {
		humanSummary = " AND is_bot = 0"
	}

	var stats Stats

	var err error
	stats.Totals, err = s.totals(startMs, endMs, hitFilter, hitArgs)
	if err != nil {
		return nil, err
	}

	// BotHits: counted with the path filter but without the bot filter.
	botFilter, botArgs := QueryOptions{Path: opts.Path}.hitFilter()
	{
		var b struct {
			Num int64 `db:"num"`
		}
		err = s.pool.Get(&b,
			`SELECT count(*) as num FROM hits WHERE created_at >= ? AND created_at < ? AND is_bot = 1`+botFilter,
			append([]interface{}{startMs, endMs}, botArgs...)...)
		if err != nil {
			return nil, err
		}
		stats.BotHits = b.Num
	}

	// Previous window: the equal-length span immediately before this one.
	// Same filters, so a delta compares like with like. Skipped when raw hits
	// from before this window have been purged (RetentionDays): a partial
	// previous window would show up as a fake collapse in traffic.
	span := end.Sub(start)
	if span > 0 {
		prevStart := start.Add(-span)
		complete := opts.RawHitsPurgedBefore.IsZero() || !prevStart.Before(opts.RawHitsPurgedBefore)
		if complete {
			prev, err := s.totals(prevStart.UnixMilli(), startMs, hitFilter, hitArgs)
			if err != nil {
				return nil, err
			}
			stats.Prev = &prev
		}
	}

	stats.NamedCounts = make(map[string][]NamedCount)
	stats.DeviceBreakdown = make(map[string]int64)

	if opts.Path == "" {
		// Overview: read the rollups. They survive raw-hit retention and
		// aggregate whole days in the range — a range starting mid-day
		// includes that day's whole rollup, which the page table notes.
		err = s.pool.Select(&stats.ByPath,
			`SELECT d.path,
				coalesce((SELECT title FROM daily_paths d2 WHERE d2.path = d.path AND d2.title != ''
					ORDER BY d2.date DESC LIMIT 1), '') as title,
				sum(d.num) as num, sum(d.visitors) as visitors, sum(d.sessions) as sessions,
				cast(sum(d.avg_time_on_page * d.num) / max(sum(d.num), 1) as int) as avg_time_on_page,
				cast(sum(d.avg_response_time * d.num) / max(sum(d.num), 1) as int) as avg_response_time,
				cast(sum(d.bounces) as real) / max(sum(d.sessions), 1) * 100 as bounce_rate
			 FROM daily_paths d
			 WHERE d.date >= ? AND d.date < ?`+humanSummary+`
			 GROUP BY d.path ORDER BY num DESC LIMIT 50`,
			dayStart, dayEnd)
		if err != nil {
			return nil, err
		}

		var named []struct {
			Dimension string `db:"dimension"`
			Value     string `db:"value"`
			Num       int64  `db:"num"`
		}
		err = s.pool.Select(&named,
			`SELECT dimension, value, sum(num) as num FROM daily_breakdowns
			 WHERE date >= ? AND date < ?`+humanSummary+`
			 GROUP BY dimension, value ORDER BY dimension, num DESC`,
			dayStart, dayEnd)
		if err != nil {
			return nil, err
		}
		for _, n := range named {
			if n.Dimension == "device" {
				stats.DeviceBreakdown[n.Value] += n.Num
				continue
			}
			stats.NamedCounts[n.Dimension] = append(stats.NamedCounts[n.Dimension], NamedCount{
				Type: n.Dimension, Name: n.Value, Num: n.Num,
			})
		}
		return &stats, nil
	}

	// Drill-down: compute every breakdown from raw hits filtered by path, so
	// the page view reflects exactly that path (the rollups are per path for
	// daily_paths but breakdowns are site-wide).
	{
		var devices []struct {
			Device string `db:"device"`
			Num    int64  `db:"num"`
		}
		err = s.pool.Select(&devices,
			`SELECT
				CASE
					WHEN width IS NULL OR width = 0 THEN 'Unknown'
					WHEN width < 768 THEN 'Mobile'
					WHEN width < 1024 THEN 'Tablet'
					ELSE 'Desktop'
				END as device,
				count(*) as num
			 FROM hits
			 WHERE created_at >= ? AND created_at < ?`+hitFilter+`
			 GROUP BY device`, append([]interface{}{startMs, endMs}, hitArgs...)...)
		if err != nil {
			return nil, err
		}
		for _, d := range devices {
			stats.DeviceBreakdown[d.Device] = d.Num
		}
	}

	dimCols := []struct {
		dimension string
		expr      string
		where     string
	}{
		{"referer", "referer", "referer != ''"},
		{"browser", "browser", "browser != ''"},
		{"os", "os", "os != ''"},
		{"viewport", "width || 'x' || height", "width IS NOT NULL AND height IS NOT NULL"},
		{"query", "query", "query != ''"},
		{"dpr", "cast(device_pixel_ratio as text)", "device_pixel_ratio IS NOT NULL"},
		{"user_agent", "user_agent", "user_agent != ''"},
		{"country", "country", "country != ''"},
	}
	for _, d := range dimCols {
		var rows []struct {
			Name string `db:"name"`
			Num  int64  `db:"num"`
		}
		err = s.pool.Select(&rows,
			`SELECT `+d.expr+` as name, count(*) as num FROM hits
			 WHERE created_at >= ? AND created_at < ?`+hitFilter+` AND `+d.where+`
			 GROUP BY `+d.expr+` ORDER BY num DESC LIMIT 20`,
			append([]interface{}{startMs, endMs}, hitArgs...)...)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			stats.NamedCounts[d.dimension] = append(stats.NamedCounts[d.dimension], NamedCount{
				Type: d.dimension, Name: r.Name, Num: r.Num,
			})
		}
	}

	return &stats, nil
}

// hitFilter renders the raw-hits WHERE fragment for these options, with the
// matching bind arguments.
func (o QueryOptions) hitFilter() (string, []interface{}) {
	filter := ""
	var args []interface{}
	if o.Path != "" {
		filter += " AND path = ?"
		args = append(args, o.Path)
	}
	if o.ExcludeBots {
		filter += " AND is_bot = 0"
	}
	return filter, args
}

// totals computes the headline numbers for one window: hits, unique visitors,
// sessions, average time on page, and bounce rate.
//
// A session is a run of hits from one visitor with no gap longer than
// bounceWindowMs; a bounce is a session with a single hit. The window clips
// the run, so a session straddling the window edge counts its in-window hits
// only — the same approximation every web analytics tool makes for arbitrary
// ranges.
func (s *SQLiteStore) totals(startMs, endMs int64, filter string, filterArgs []interface{}) (Totals, error) {
	var t Totals
	type countRow struct {
		Num int64 `db:"num"`
	}
	args := append([]interface{}{startMs, endMs}, filterArgs...)

	// One pass over the window for hits, visitors, sessions and bounces.
	var row struct {
		Hits     int64 `db:"hits"`
		Visitors int64 `db:"visitors"`
		Sessions int64 `db:"sessions"`
		Bounces  int64 `db:"bounces"`
	}
	if err := s.pool.Get(&row, `
		WITH ordered AS (
			SELECT id, visitor_id, created_at,
				LAG(created_at) OVER (PARTITION BY visitor_id ORDER BY created_at, id) AS prev_at
			FROM hits
			WHERE created_at >= ? AND created_at < ? AND visitor_id != ''`+filter+`
		),
		marked AS (
			SELECT o.*,
				CASE WHEN prev_at IS NULL OR created_at - prev_at > `+itoa(bounceWindowMs)+` THEN 1 ELSE 0 END AS new_sess
			FROM ordered o
		),
		grouped AS (
			SELECT m.*, SUM(new_sess) OVER (PARTITION BY visitor_id ORDER BY created_at, id ROWS UNBOUNDED PRECEDING) AS grp
			FROM marked m
		),
		per_sess AS (
			SELECT visitor_id, grp, count(*) AS c FROM grouped GROUP BY visitor_id, grp
		)
		SELECT
			(SELECT count(*) FROM hits WHERE created_at >= ? AND created_at < ?`+filter+`) AS hits,
			(SELECT count(DISTINCT visitor_id) FROM hits WHERE created_at >= ? AND created_at < ? AND visitor_id != ''`+filter+`) AS visitors,
			(SELECT count(*) FROM per_sess) AS sessions,
			(SELECT count(*) FROM per_sess WHERE c = 1) AS bounces
	`, append(append(append([]interface{}{startMs, endMs}, filterArgs...), args...), args...)...); err != nil {
		return t, err
	}
	t.TotalHits = row.Hits
	t.UniqueVisitors = row.Visitors
	t.Sessions = row.Sessions
	if row.Sessions > 0 {
		t.BounceRate = float64(row.Bounces) / float64(row.Sessions) * 100
	}

	// Avg time on page (only count hits with time_on_page > 0).
	var avg countRow
	if err := s.pool.Get(&avg,
		`SELECT cast(avg(time_on_page) as int) as num FROM hits
		 WHERE created_at >= ? AND created_at < ? AND time_on_page > 0`+filter, args...); err != nil {
		return t, err
	}
	t.AvgTimeOnPage = avg.Num

	// Avg handler latency (only hits the middleware stamped, i.e. > 0).
	var resp countRow
	if err := s.pool.Get(&resp,
		`SELECT cast(avg(response_time) as int) as num FROM hits
		 WHERE created_at >= ? AND created_at < ? AND response_time > 0`+filter, args...); err != nil {
		return t, err
	}
	t.AvgResponseTime = resp.Num
	return t, nil
}

func (s *SQLiteStore) QueryTimeseries(start, end time.Time, bucket string, opts QueryOptions) ([]TimeseriesPoint, error) {
	startMs := start.UnixMilli()
	endMs := end.UnixMilli()

	var rows []struct {
		Bucket int64 `db:"bucket"`
		Hits   int64 `db:"hits"`
	}
	var err error
	if bucket == "day" {
		// Daily buckets come from the rollup, so the chart survives raw-hit
		// retention like the page table does.
		humanSummary := ""
		if opts.ExcludeBots {
			humanSummary = " AND is_bot = 0"
		}
		pathFilter := ""
		dayStart, dayEnd := dayBounds(start, end)
		args := []interface{}{dayStart, dayEnd}
		if opts.Path != "" {
			pathFilter = " AND path = ?"
			args = append(args, opts.Path)
		}
		err = s.pool.Select(&rows,
			`SELECT date as bucket, sum(num) as hits FROM daily_paths
			 WHERE date >= ? AND date < ?`+humanSummary+pathFilter+`
			 GROUP BY date ORDER BY date`, args...)
	} else {
		filter, filterArgs := opts.hitFilter()
		args := append([]interface{}{startMs, endMs}, filterArgs...)
		err = s.pool.Select(&rows,
			`SELECT (created_at / 3600000) * 3600 as bucket, count(*) as hits
			 FROM hits
			 WHERE created_at >= ? AND created_at < ?`+filter+`
			 GROUP BY bucket ORDER BY bucket`, args...)
	}
	if err != nil {
		return nil, err
	}

	points := make([]TimeseriesPoint, len(rows))
	for i, r := range rows {
		points[i] = TimeseriesPoint{Bucket: r.Bucket, Hits: r.Hits}
	}
	return points, nil
}

// siteAPIKey maps a collector API key to a site identifier. In self-host mode
// there's typically one site; in hosted mode this maps the public key in the
// JS snippet to the internal site/tenant. The lookup is guarded by a mutex
// since keys are added/removed at runtime when sites are provisioned.
type siteRegistry struct {
	mu   sync.RWMutex
	keys map[string]string // api_key → site_id
}

func newSiteRegistry() *siteRegistry {
	return &siteRegistry{keys: make(map[string]string)}
}

func (sr *siteRegistry) Add(apiKey, siteID string) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	sr.keys[apiKey] = siteID
}

func (sr *siteRegistry) Remove(apiKey string) {
	sr.mu.Lock()
	defer sr.mu.Unlock()
	delete(sr.keys, apiKey)
}

// Lookup returns the site_id for a given API key, or "" if not found.
func (sr *siteRegistry) Lookup(apiKey string) string {
	sr.mu.RLock()
	defer sr.mu.RUnlock()
	return sr.keys[apiKey]
}
