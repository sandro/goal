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
	// QueryStats retrieves aggregated statistics for a date range. If path is
	// non-empty, results are filtered to that path only (per-page drill-down).
	QueryStats(start, end time.Time, path string) (*Stats, error)
	// QueryTimeseries returns hit counts bucketed by hour or day. If path is
	// non-empty, results are filtered to that path only.
	QueryTimeseries(start, end time.Time, bucket, path string) ([]TimeseriesPoint, error)
	// Close releases underlying resources.
	Close() error
}

// Stats holds aggregated analytics for a date range, returned by QueryStats.
type Stats struct {
	TotalHits       int64
	UniqueVisitors  int64
	BotHits         int64
	AvgTimeOnPage   int64            // ms, 0 if no data
	BounceRate      float64          // 0-100
	DeviceBreakdown map[string]int64 // Mobile/Tablet/Desktop/Unknown
	// ByPath is a slice of path-level counts, sorted by num desc.
	ByPath []PathCount
	// NamedCounts groups referer/browser/os/viewport counts by type.
	NamedCounts map[string][]NamedCount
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
	dateUnix := date.Unix()

	if _, err := s.pool.Exec("DELETE FROM hits_summary WHERE date = ?", dateUnix); err != nil {
		return err
	}
	if _, err := s.pool.Exec("DELETE FROM named_counts WHERE date = ?", dateUnix); err != nil {
		return err
	}

	_, err := s.pool.Exec(`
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
	if err := s.pool.Get(&dayTotal,
		`SELECT count(*) as num FROM hits WHERE unixepoch(date(created_at/1000, 'unixepoch')) = ?`,
		dateUnix); err != nil {
		return err
	}
	minCount := summarizeMinCount(dayTotal.Num)
	for _, col := range []string{"referer", "browser", "os"} {
		_, err = s.pool.Exec(`
			INSERT INTO named_counts (type, name, num, date)
			SELECT '`+col+`', `+col+`, count(*) c, unixepoch(date(created_at/1000, 'unixepoch')) the_date
			FROM hits
			WHERE unixepoch(date(created_at/1000, 'unixepoch')) = ?
			AND `+col+` != ''
			GROUP BY `+col+`
			HAVING c > ?
		`, dateUnix, minCount)
		if err != nil {
			return err
		}
	}

	_, err = s.pool.Exec(`
		INSERT INTO named_counts (type, name, num, date)
		SELECT 'WxH', wh, count(*) c, the_date
		FROM (SELECT width || 'x' || height as wh, unixepoch(date(created_at/1000, 'unixepoch')) the_date from hits
			WHERE unixepoch(date(created_at/1000, 'unixepoch')) = ? AND width IS NOT NULL AND height IS NOT NULL
		)
		GROUP BY wh, the_date
		HAVING c > ?
	`, dateUnix, minCount)
	return err
}

func (s *SQLiteStore) QueryStats(start, end time.Time, path string) (*Stats, error) {
	startMs := start.UnixMilli()
	endMs := end.UnixMilli()
	startUnix := start.Unix()
	endUnix := end.Unix()

	// pathFilter is added to raw-hits queries when filtering to a single path.
	pathFilter := ""
	pathArg := []interface{}{}
	if path != "" {
		pathFilter = " AND path = ?"
		pathArg = []interface{}{path}
	}

	var stats Stats

	type countRow struct {
		Num int64 `db:"num"`
	}

	var err error
	{
		var c countRow
		err = s.pool.Get(&c,
			`SELECT count(*) as num FROM hits WHERE created_at >= ? AND created_at < ?`+pathFilter,
			append([]interface{}{startMs, endMs}, pathArg...)...)
		if err != nil {
			return nil, err
		}
		stats.TotalHits = c.Num
		var u countRow
		err = s.pool.Get(&u,
			`SELECT count(DISTINCT visitor_id) as num FROM hits WHERE created_at >= ? AND created_at < ? AND visitor_id != ''`+pathFilter,
			append([]interface{}{startMs, endMs}, pathArg...)...)
		if err != nil {
			return nil, err
		}
		stats.UniqueVisitors = u.Num
		var b countRow
		err = s.pool.Get(&b,
			`SELECT count(*) as num FROM hits WHERE created_at >= ? AND created_at < ? AND is_bot = 1`+pathFilter,
			append([]interface{}{startMs, endMs}, pathArg...)...)
		if err != nil {
			return nil, err
		}
		stats.BotHits = b.Num
	}

	// Avg time on page (only count hits with time_on_page > 0).
	{
		var t countRow
		err = s.pool.Get(&t,
			`SELECT cast(avg(time_on_page) as int) as num FROM hits
			 WHERE created_at >= ? AND created_at < ? AND time_on_page > 0`+pathFilter,
			append([]interface{}{startMs, endMs}, pathArg...)...)
		if err != nil {
			return nil, err
		}
		stats.AvgTimeOnPage = t.Num
	}

	// Bounce rate: visitors with exactly 1 hit / total unique visitors.
	{
		var bounces countRow
		err = s.pool.Get(&bounces,
			`SELECT count(*) as num FROM (
				SELECT visitor_id, count(*) as c FROM hits
				WHERE created_at >= ? AND created_at < ? AND visitor_id != ''`+pathFilter+`
				GROUP BY visitor_id HAVING c = 1
			)`, append([]interface{}{startMs, endMs}, pathArg...)...)
		if err != nil {
			return nil, err
		}
		if stats.UniqueVisitors > 0 {
			stats.BounceRate = float64(bounces.Num) / float64(stats.UniqueVisitors) * 100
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
			 WHERE created_at >= ? AND created_at < ?`+pathFilter+`
			 GROUP BY device`, append([]interface{}{startMs, endMs}, pathArg...)...)
		if err != nil {
			return nil, err
		}
		stats.DeviceBreakdown = make(map[string]int64)
		for _, d := range devices {
			stats.DeviceBreakdown[d.Device] = d.Num
		}
	}

	// Top paths from hits_summary (aggregated, fast). Skipped in drill-down mode.
	if path == "" {
		err = s.pool.Select(&stats.ByPath,
			`SELECT path, title, sum(num) as num FROM hits_summary
			 WHERE date >= ? AND date < ? GROUP BY path, title ORDER BY num DESC LIMIT 50`,
			startUnix, endUnix)
		if err != nil {
			return nil, err
		}
	}

	// Named counts. When not filtering by path, use the pre-aggregated
	// named_counts summary table. In drill-down mode (path != ""), compute
	// breakdowns from raw hits filtered by path.
	stats.NamedCounts = make(map[string][]NamedCount)
	if path == "" {
		var named []struct {
			Type string `db:"type"`
			Name string `db:"name"`
			Num  int64  `db:"num"`
		}
		err = s.pool.Select(&named,
			`SELECT type, name, sum(num) as num FROM named_counts
			 WHERE date >= ? AND date < ? GROUP BY type, name ORDER BY type, num DESC`,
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
				 WHERE created_at >= ? AND created_at < ?`+pathFilter+` AND `+col+` != ''
				 GROUP BY `+col+` ORDER BY num DESC LIMIT 20`,
				append([]interface{}{startMs, endMs}, pathArg...)...)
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
			 WHERE created_at >= ? AND created_at < ?`+pathFilter+` AND width IS NOT NULL AND height IS NOT NULL
			 GROUP BY width || 'x' || height ORDER BY num DESC LIMIT 20`,
			append([]interface{}{startMs, endMs}, pathArg...)...)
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

func (s *SQLiteStore) QueryTimeseries(start, end time.Time, bucket, path string) ([]TimeseriesPoint, error) {
	startMs := start.UnixMilli()
	endMs := end.UnixMilli()

	var divisorMs int64
	if bucket == "hour" {
		divisorMs = 3600000
	} else {
		divisorMs = 86400000
	}
	bucketSecs := divisorMs / 1000

	pathFilter := ""
	args := []interface{}{divisorMs, bucketSecs, startMs, endMs}
	if path != "" {
		pathFilter = " AND path = ?"
		args = append(args, path)
	}

	var rows []struct {
		Bucket int64 `db:"bucket"`
		Hits   int64 `db:"hits"`
	}
	err := s.pool.Select(&rows,
		`SELECT (created_at / ?) * ? as bucket, count(*) as hits
		 FROM hits
		 WHERE created_at >= ? AND created_at < ?`+pathFilter+`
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
