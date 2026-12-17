package goal

import (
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
	// Summarize rolls up raw hits for a given date into hits_summary and
	// named_counts. Idempotent: clears existing rows for the date first.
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
	TotalHits      int64
	UniqueVisitors int64
	AvgTimeOnPage  int64   // ms, 0 if no data
	BounceRate     float64 // 0-100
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
	Path  string
	Title string
	Num   int64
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
			`INSERT INTO hits (id, path, query, visitor_id, ip, referer, user_agent, browser, os, response_time, is_bot, title, time_on_page, width, height, device_pixel_ratio, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
				path=excluded.path, query=excluded.query, visitor_id=excluded.visitor_id,
				ip=excluded.ip, referer=excluded.referer, user_agent=excluded.user_agent,
				browser=excluded.browser, os=excluded.os, response_time=excluded.response_time,
				is_bot=excluded.is_bot`,
			hit.ID, hit.Path, hit.Query, hit.VisitorID, hit.IP, hit.Referer,
			hit.UserAgent, hit.Browser, hit.OS, hit.ResponseTime, hit.IsBot,
			hit.Title, hit.TimeOnPage, hit.Width, hit.Height, hit.DevicePixelRatio,
			hit.CreatedAt,
		)
		return err
	})
}

func (s *SQLiteStore) UpdateHit(hit Hit) error {
	return s.pool.WithWriter(func(c *slite.Conn) error {
		_, err := c.Exec(
			`INSERT INTO hits (id, title, time_on_page, width, height, device_pixel_ratio, path, query)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
				title=coalesce(excluded.title, title),
				time_on_page=coalesce(excluded.time_on_page, time_on_page),
				width=coalesce(excluded.width, width),
				height=coalesce(excluded.height, height),
				device_pixel_ratio=coalesce(excluded.device_pixel_ratio, device_pixel_ratio),
				path=coalesce(excluded.path, path),
				query=coalesce(excluded.query, query)`,
			hit.ID, hit.Title, hit.TimeOnPage, hit.Width, hit.Height,
			hit.DevicePixelRatio, hit.Path, hit.Query,
		)
		return err
	})
}

func (s *SQLiteStore) Summarize(date time.Time) error {
	return summarizeTables(s.pool, date)
}

// summarizeTables rolls one UTC day of raw hits into hits_summary and
// named_counts. Shared by SQLiteStore.Summarize and Instance.SummarizeTables:
// the dashboard reads these tables, so both entry points must write them the
// same way.
func summarizeTables(pool *slite.DBPool, date time.Time) error {
	dateUnix := date.Unix()

	if _, err := pool.Exec("DELETE FROM hits_summary WHERE date = ?", dateUnix); err != nil {
		return err
	}
	if _, err := pool.Exec("DELETE FROM named_counts WHERE date = ?", dateUnix); err != nil {
		return err
	}

	_, err := pool.Exec(`
		INSERT INTO hits_summary (path, query, title, response_time, time_on_page, is_bot, num, date)
		SELECT path, query, title, cast(avg(response_time) as int), cast(avg(time_on_page) as int), is_bot, count(*) c, unixepoch(date(created_at/1000, 'unixepoch')) the_date
		FROM hits
		WHERE unixepoch(date(created_at/1000, 'unixepoch')) = ?
		GROUP BY path, query, title, is_bot, the_date
	`, dateUnix)
	if err != nil {
		return err
	}

	// Scale the named-count threshold with the day's traffic so small sites
	// still get breakdowns (see summarizeMinCount).
	var dayTotal struct {
		Num int64 `db:"num"`
	}
	if err := pool.Get(&dayTotal,
		`SELECT count(*) as num FROM hits WHERE unixepoch(date(created_at/1000, 'unixepoch')) = ?`,
		dateUnix); err != nil {
		return err
	}
	minCount := summarizeMinCount(dayTotal.Num)
	// is_bot is part of the key so the dashboard can exclude bot traffic from
	// the breakdowns without going back to the raw hits (which expire).
	for _, col := range []string{"referer", "browser", "os"} {
		_, err = pool.Exec(`
			INSERT INTO named_counts (type, name, num, date, is_bot)
			SELECT '`+col+`', `+col+`, count(*) c, unixepoch(date(created_at/1000, 'unixepoch')) the_date, is_bot
			FROM hits
			WHERE unixepoch(date(created_at/1000, 'unixepoch')) = ?
			AND `+col+` != ''
			GROUP BY `+col+`, is_bot
			HAVING c > ?
		`, dateUnix, minCount)
		if err != nil {
			return err
		}
	}

	_, err = pool.Exec(`
		INSERT INTO named_counts (type, name, num, date, is_bot)
		SELECT 'WxH', wh, count(*) c, the_date, is_bot
		FROM (SELECT width || 'x' || height as wh, is_bot, unixepoch(date(created_at/1000, 'unixepoch')) the_date from hits
			WHERE unixepoch(date(created_at/1000, 'unixepoch')) = ? AND width IS NOT NULL AND height IS NOT NULL
		)
		GROUP BY wh, the_date, is_bot
		HAVING c > ?
	`, dateUnix, minCount)
	return err
}

func (s *SQLiteStore) QueryStats(start, end time.Time, opts QueryOptions) (*Stats, error) {
	startMs := start.UnixMilli()
	endMs := end.UnixMilli()
	startUnix := start.Unix()
	endUnix := end.Unix()

	// hitFilter narrows raw-hits queries: a single path in drill-down mode,
	// and/or humans only. BotHits is always counted unfiltered so the caller
	// can report what the bot toggle is hiding.
	hitFilter, hitArgs := opts.hitFilter()

	// humanFilter is the same filter for the summary tables, which are keyed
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

	// Device breakdown from viewport width.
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
		stats.DeviceBreakdown = make(map[string]int64)
		for _, d := range devices {
			stats.DeviceBreakdown[d.Device] = d.Num
		}
	}

	// Top paths from hits_summary (aggregated, fast). Skipped in drill-down mode.
	if opts.Path == "" {
		err = s.pool.Select(&stats.ByPath,
			`SELECT path, title, sum(num) as num FROM hits_summary
			 WHERE date >= ? AND date < ?`+humanSummary+`
			 GROUP BY path, title ORDER BY num DESC LIMIT 50`,
			startUnix, endUnix)
		if err != nil {
			return nil, err
		}
	}

	// Named counts. When not filtering by path, use the pre-aggregated
	// named_counts summary table. In drill-down mode (path != ""), compute
	// breakdowns from raw hits filtered by path.
	stats.NamedCounts = make(map[string][]NamedCount)
	if opts.Path == "" {
		var named []struct {
			Type string `db:"type"`
			Name string `db:"name"`
			Num  int64  `db:"num"`
		}
		err = s.pool.Select(&named,
			`SELECT type, name, sum(num) as num FROM named_counts
			 WHERE date >= ? AND date < ?`+humanSummary+`
			 GROUP BY type, name ORDER BY type, num DESC`,
			startUnix, endUnix)
		if err != nil {
			return nil, err
		}
		for _, n := range named {
			stats.NamedCounts[n.Type] = append(stats.NamedCounts[n.Type], NamedCount{
				Type: n.Type, Name: n.Name, Num: n.Num,
			})
		}
	} else {
		for _, col := range []string{"browser", "os", "referer"} {
			var rows []struct {
				Name string `db:"name"`
				Num  int64  `db:"num"`
			}
			err = s.pool.Select(&rows,
				`SELECT `+col+` as name, count(*) as num FROM hits
				 WHERE created_at >= ? AND created_at < ?`+hitFilter+` AND `+col+` != ''
				 GROUP BY `+col+` ORDER BY num DESC LIMIT 20`,
				append([]interface{}{startMs, endMs}, hitArgs...)...)
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				stats.NamedCounts[col] = append(stats.NamedCounts[col], NamedCount{
					Type: col, Name: r.Name, Num: r.Num,
				})
			}
		}
		var wxh []struct {
			Name string `db:"name"`
			Num  int64  `db:"num"`
		}
		err = s.pool.Select(&wxh,
			`SELECT width || 'x' || height as name, count(*) as num FROM hits
			 WHERE created_at >= ? AND created_at < ?`+hitFilter+` AND width IS NOT NULL AND height IS NOT NULL
			 GROUP BY width || 'x' || height ORDER BY num DESC LIMIT 20`,
			append([]interface{}{startMs, endMs}, hitArgs...)...)
		if err != nil {
			return nil, err
		}
		for _, r := range wxh {
			stats.NamedCounts["WxH"] = append(stats.NamedCounts["WxH"], NamedCount{
				Type: "WxH", Name: r.Name, Num: r.Num,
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
// average time on page, and bounce rate (visitors with exactly one hit).
func (s *SQLiteStore) totals(startMs, endMs int64, filter string, filterArgs []interface{}) (Totals, error) {
	var t Totals
	type countRow struct {
		Num int64 `db:"num"`
	}
	args := append([]interface{}{startMs, endMs}, filterArgs...)

	var c countRow
	if err := s.pool.Get(&c,
		`SELECT count(*) as num FROM hits WHERE created_at >= ? AND created_at < ?`+filter, args...); err != nil {
		return t, err
	}
	t.TotalHits = c.Num

	var u countRow
	if err := s.pool.Get(&u,
		`SELECT count(DISTINCT visitor_id) as num FROM hits WHERE created_at >= ? AND created_at < ? AND visitor_id != ''`+filter, args...); err != nil {
		return t, err
	}
	t.UniqueVisitors = u.Num

	// Avg time on page (only count hits with time_on_page > 0).
	var avg countRow
	if err := s.pool.Get(&avg,
		`SELECT cast(avg(time_on_page) as int) as num FROM hits
		 WHERE created_at >= ? AND created_at < ? AND time_on_page > 0`+filter, args...); err != nil {
		return t, err
	}
	t.AvgTimeOnPage = avg.Num

	// Bounce rate: visitors with exactly 1 hit / total unique visitors.
	var bounces countRow
	if err := s.pool.Get(&bounces,
		`SELECT count(*) as num FROM (
			SELECT visitor_id, count(*) as c FROM hits
			WHERE created_at >= ? AND created_at < ? AND visitor_id != ''`+filter+`
			GROUP BY visitor_id HAVING c = 1
		)`, args...); err != nil {
		return t, err
	}
	if t.UniqueVisitors > 0 {
		t.BounceRate = float64(bounces.Num) / float64(t.UniqueVisitors) * 100
	}
	return t, nil
}

func (s *SQLiteStore) QueryTimeseries(start, end time.Time, bucket string, opts QueryOptions) ([]TimeseriesPoint, error) {
	startMs := start.UnixMilli()
	endMs := end.UnixMilli()

	var divisorMs int64
	if bucket == "hour" {
		divisorMs = 3600000
	} else {
		divisorMs = 86400000
	}
	bucketSecs := divisorMs / 1000

	filter, filterArgs := opts.hitFilter()
	args := append([]interface{}{divisorMs, bucketSecs, startMs, endMs}, filterArgs...)

	var rows []struct {
		Bucket int64 `db:"bucket"`
		Hits   int64 `db:"hits"`
	}
	err := s.pool.Select(&rows,
		`SELECT (created_at / ?) * ? as bucket, count(*) as hits
		 FROM hits
		 WHERE created_at >= ? AND created_at < ?`+filter+`
		 GROUP BY bucket ORDER BY bucket`,
		args...)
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
