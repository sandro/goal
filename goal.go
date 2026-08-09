package goal

import (
	"context"
	"embed"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sandro/go-sqlite-lite/slite"
	sliteimigrate "github.com/sandro/go-sqlite-lite/slite/imigrate"
	"github.com/sandro/imigrate"
	"zgo.at/isbot"

	_ "embed"
)

//go:embed goal.js
var GoalJS string

//go:embed migrations/*.sql
var migrationsDir embed.FS

type Configuration struct {
	HitBufferSize   int
	PersistInterval time.Duration
	DBPath          string
	GoalIDKey       string
	// TrustProxy trusts X-Forwarded-For / X-Real-IP / True-Client-IP.
	// Only enable behind a reverse proxy you control; otherwise clients can
	// spoof their IP to bypass rate limiting.
	TrustProxy bool
	// HashIPs stores a daily-salted SHA-256 of visitor IPs instead of raw IPs.
	HashIPs bool
	// RetentionDays keeps raw hits for N days (0 = keep forever). Summary
	// tables are kept regardless — they're tiny and drive the dashboard.
	RetentionDays int
	// StripSensitiveQuery removes credential-like params (token, code, key,
	// password, ...) from stored query strings and referers. Default true.
	StripSensitiveQuery bool
}

var DefaultConfig = Configuration{
	HitBufferSize:       10000,
	PersistInterval:     time.Second * 2,
	DBPath:              "goal-01-09-2024.sqlite3",
	GoalIDKey:           "hitID",
	StripSensitiveQuery: true,
}
var Config Configuration
var hitQueue chan Hit
var updateHitQueue chan Hit

// flushWake is a 1-slot signal the flusher polls in addition to the persist
// ticker: sendHit pokes it when the queue crosses the batch threshold, so a
// burst is written immediately instead of piling up for a full interval.
var flushWake chan struct{}

// persistMu serializes flushes. The poll goroutine is the usual caller, but
// tests (and the hosted store) may flush directly; two concurrent drains would
// interleave transactions.
var persistMu sync.Mutex

var started = false
var pool *slite.DBPool
var ErrNotStarted = fmt.Errorf("goal not started. Use Start function")
var ctx context.Context
var ctxCancel context.CancelFunc
var hourDuration = time.Second * 60 * 60
var dayDuration = hourDuration * 24

// wg tracks the background goroutines (poll, summarizeJob) so Stop can wait
// for the final flush to complete before returning.
var wg sync.WaitGroup

func Start(config ...Configuration) error {
	if started {
		return nil
	}
	ctx, ctxCancel = context.WithCancel(context.Background())
	Config = DefaultConfig
	if len(config) > 0 {
		Config = config[0]
	}
	hitQueue = make(chan Hit, Config.HitBufferSize)
	updateHitQueue = make(chan Hit, Config.HitBufferSize)
	flushWake = make(chan struct{}, 1)
	trustProxy = Config.TrustProxy
	var err error
	pool, err = slite.NewDBPool(Config.DBPath, 5)
	if err != nil {
		return fmt.Errorf("goal: open database %q: %w", Config.DBPath, err)
	}
	// WAL mode: one fsync per commit instead of two, and readers never block
	// on the writer. journal_mode is persistent per database file; synchronous
	// is per-connection, so set it on the writer (the only conn that writes).
	err = pool.WithWriter(func(c *slite.Conn) error {
		if _, err := c.Exec("PRAGMA journal_mode = WAL"); err != nil {
			return err
		}
		_, err := c.Exec("PRAGMA synchronous = NORMAL")
		return err
	})
	if err != nil {
		return fmt.Errorf("goal: configure database: %w", err)
	}
	migrate()
	wg.Add(2)
	go poll(ctx)
	go summarizeJob(ctx)
	started = true
	return nil
}

// Stop cancels the background context, which unblocks poll and summarizeJob.
// It then waits for both goroutines to finish so a final flush completes
// before Stop returns, and closes the global connection pool. Safe to call
// once; calling Stop without Start is a no-op.
func Stop() {
	if !started {
		return
	}
	ctxCancel()
	wg.Wait() // wait for poll + summarizeJob to finish (final flush)
	if pool != nil {
		pool.Close()
		pool = nil
	}
	hitQueue = nil
	updateHitQueue = nil
	flushWake = nil
	started = false
}

func migrate() {
	// sliteimigrate.NewDB adapts the pool to imigrate's Executor interface
	// (Exec + GetVersions); migrations run on the pool's writer conn.
	// migrationsDir embeds migrations/*.sql. Pass it directly with
	// Dirname="migrations" so imigrate reads from the embed root + "/migrations".
	// (Using fs.Sub + "." produces "./<file>" paths that embed.FS rejects.)
	migrator := imigrate.NewIMigrator(sliteimigrate.NewDB(pool), migrationsDir)
	migrator.Logger = imigrate.DiscardLogger
	if err := migrator.Up(-1, 0); err != nil {
		log.Println("goal: migration error:", err)
	}
}

func poll(pctx context.Context) {
	defer wg.Done()
	ticker := time.NewTicker(Config.PersistInterval)
	defer ticker.Stop()
	for {
		select {
		case <-pctx.Done():
			persistHits() // final flush of anything still buffered
			return
		case <-ticker.C:
			persistHits()
		case <-flushWake:
			persistHits()
		}
	}
}

func persistHits() {
	persistMu.Lock()
	defer persistMu.Unlock()
	// One transaction per flush: every queued insert and update commits in a
	// single fsync regardless of batch size. BulkInserter still chunks at the
	// bind limit, but all chunks share the transaction.
	if len(hitQueue)+len(updateHitQueue) == 0 {
		return
	}
	err := pool.Tx(func(c *slite.Conn) error {
		if err := insertHits(c); err != nil {
			return err
		}
		return updateHits(c)
	})
	if err != nil {
		log.Println("goal: flush error:", err)
	}
}

func insertHits(c *slite.Conn) error {
	size := len(hitQueue)
	if size < 1 {
		return nil
	}

	bulk := slite.NewBulkInserter(
		`INSERT INTO hits (id, path, query, visitor_id, ip, referer, user_agent, browser, os, response_time, is_bot, created_at)`,
		`ON CONFLICT(id) DO UPDATE set
			path=excluded.path,
			query=excluded.query,
			visitor_id=excluded.visitor_id,
			ip=excluded.ip,
			referer=excluded.referer,
			user_agent=excluded.user_agent,
			browser=excluded.browser,
			os=excluded.os,
			response_time=excluded.response_time,
			is_bot=excluded.is_bot
			`,
		c)
	for i := 0; i < size; i++ {
		hit := <-hitQueue
		bulk.Add(
			hit.ID,
			hit.Path,
			hit.Query,
			hit.VisitorID,
			hit.IP,
			hit.Referer,
			hit.UserAgent,
			hit.Browser,
			hit.OS,
			hit.ResponseTime,
			hit.IsBot,
			time.Now().UnixMilli(),
		)
	}
	return bulk.Done()
}

func updateHits(c *slite.Conn) error {
	size := len(updateHitQueue)
	if size < 1 {
		return nil
	}

	// Collapse duplicate updates for the same hit: the browser can fire
	// multiple beacons (title, then time_on_page), so several queued updates
	// usually target one row.
	compressedHits := make(map[string]Hit)
	for i := 0; i < size; i++ {
		hit := <-updateHitQueue
		compressedHits[hit.ID] = hit
	}
	bulk := slite.NewBulkInserter(
		`INSERT INTO hits (id, path, query, title, time_on_page, width, height, device_pixel_ratio)`,
		`ON CONFLICT(id) DO UPDATE set
			path=coalesce(excluded.path, path),
			query=coalesce(excluded.query, query),
			title=coalesce(excluded.title, title),
			time_on_page=coalesce(excluded.time_on_page, time_on_page),
			width=coalesce(excluded.width, width),
			height=coalesce(excluded.height, height),
			device_pixel_ratio=coalesce(excluded.device_pixel_ratio, device_pixel_ratio)
			`,
		c)
	for _, hit := range compressedHits {
		bulk.Add(
			hit.ID,
			hit.Path,
			hit.Query,
			hit.Title,
			hit.TimeOnPage,
			hit.Width,
			hit.Height,
			hit.DevicePixelRatio,
		)
	}
	return bulk.Done()
}

type RecordExtra struct {
	HitID            string
	VisitorID        string
	Title            string
	ResponseTime     int64 // ms
	TimeOnPage       int64 // ms
	Width            int
	Height           int
	DevicePixelRatio int
	Path             string
	Query            string
}

func copyStr(s string) string {
	ss := make([]byte, len(s))
	copy(ss, s)
	return string(ss)
}

func Record(req *http.Request, extra RecordExtra) (error, string) {
	if req == nil {
		return ErrNotStarted, ""
	}
	r := req.Clone(context.Background())
	if !started {
		return ErrNotStarted, ""
	}
	if extra.DevicePixelRatio == 0 {
		extra.DevicePixelRatio = 1
	}
	if extra.HitID == "" {
		extra.HitID = GenHitID()
	}
	hit := Hit{
		ID:               extra.HitID,
		Path:             truncate(strings.Clone(r.URL.EscapedPath()), maxPathLen),
		Query:            cleanQuery(r.URL.RawQuery),
		IP:               ipFor(r),
		Referer:          cleanReferer(r.Header.Get("Referer")),
		UserAgent:        strings.Clone(r.UserAgent()),
		Browser:          parseBrowser(r),
		OS:               parseOS(r),
		Title:            extra.Title,
		VisitorID:        extra.VisitorID,
		ResponseTime:     extra.ResponseTime,
		TimeOnPage:       extra.TimeOnPage,
		Width:            extra.Width,
		Height:           extra.Height,
		DevicePixelRatio: extra.DevicePixelRatio,
		IsBot:            isbot.Is(isbot.Bot(r)),
		CreatedAt:        time.Now().UnixMilli(),
	}
	sendHit(hitQueue, hit)
	return nil, hit.ID
}

func Update(extra RecordExtra) error {
	if !started {
		return ErrNotStarted
	}
	if extra.HitID == "" {
		return nil
	}
	hit := Hit{
		ID:               extra.HitID,
		Title:            truncate(extra.Title, maxTitleLen),
		TimeOnPage:       extra.TimeOnPage,
		Width:            extra.Width,
		Height:           extra.Height,
		DevicePixelRatio: extra.DevicePixelRatio,
		Path:             truncate(extra.Path, maxPathLen),
		Query:            cleanQuery(extra.Query),
	}
	sendHit(updateHitQueue, hit)
	return nil
}

// sendHit enqueues a hit, blocking until the flusher has room. Backpressure
// applies to the request handler rather than silently losing analytics data;
// HitBufferSize bounds how much memory a burst can consume.
func sendHit(ch chan Hit, hit Hit) {
	ch <- hit
	// Batch-or-timeout: when the queue is half full, wake the flusher now
	// instead of waiting up to a full persist interval. The ticker still
	// covers the low-traffic case (the "timeout"); this is the "min" that
	// keeps a burst from blocking handlers.
	if flushWake != nil && len(hitQueue)+len(updateHitQueue) >= Config.HitBufferSize/2 {
		select {
		case flushWake <- struct{}{}:
		default: // a wake is already pending; the flusher will drain everything
		}
	}
}

func summarizeJob(sctx context.Context) {
	defer wg.Done()
	now := time.Now().UTC()
	tomorrow := now.AddDate(0, 0, 1).Truncate(dayDuration)
	// Backfill the last 7 days (idempotent) so days the server was down still
	// get summarized, then enforce retention on the raw hits.
	for i := 1; i <= 7; i++ {
		SummarizeTables(tomorrow.Add(-time.Duration(i) * dayDuration))
	}
	purgeRawHits()

	// The dashboard reads top pages / breakdowns from the summary tables, so
	// the current (still-accumulating) day would show 0 until the midnight
	// run. Re-summarize today on a short interval: idempotent, cheap at
	// self-host scale, and bounds staleness to 10 minutes.
	todayTicker := time.NewTicker(10 * time.Minute)
	defer todayTicker.Stop()
	midnight := time.NewTicker(tomorrow.Sub(now))
	defer midnight.Stop()
	for {
		select {
		case t := <-todayTicker.C:
			SummarizeTables(t.UTC().Truncate(dayDuration))
		case <-midnight.C:
			// Finalize yesterday, purge old raw hits, then settle into a
			// steady 24h cadence (the 10-minute ticker keeps today current).
			midnight.Reset(dayDuration)
			SummarizeTables(time.Now().UTC().AddDate(0, 0, -1).Truncate(dayDuration))
			purgeRawHits()
		case <-sctx.Done():
			return
		}
	}
}

// purgeRawHits deletes raw hits older than Config.RetentionDays (no-op when
// 0). Summary tables are untouched — they stay small and drive the dashboard.
func purgeRawHits() {
	if Config.RetentionDays <= 0 {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -Config.RetentionDays).UnixMilli()
	n, err := pool.Exec("DELETE FROM hits WHERE created_at < ?", cutoff)
	if err != nil {
		log.Println("Could not purge old hits", err)
		return
	}
	if rows, _ := n.RowsAffected(); rows > 0 {
		log.Printf("purged %d raw hits older than %d days", rows, Config.RetentionDays)
	}
}

func SummarizeTables(date time.Time) {
	dateUnix := date.Unix()

	// Idempotent: clear any existing rows for this date before re-inserting.
	if _, err := pool.Exec("DELETE FROM hits_summary WHERE date = ?", dateUnix); err != nil {
		log.Println("Could not clear hits_summary", err)
	}
	if _, err := pool.Exec("DELETE FROM named_counts WHERE date = ?", dateUnix); err != nil {
		log.Println("Could not clear named_counts", err)
	}

	_, err := pool.Exec(`
		INSERT INTO hits_summary (path, query, title, response_time, time_on_page, is_bot, num, date)
		SELECT path, query, title, cast(avg(response_time) as int), cast(avg(time_on_page) as int), is_bot, count(*) c, unixepoch(date(created_at/1000, 'unixepoch')) the_date
		FROM hits
		WHERE unixepoch(date(created_at/1000, 'unixepoch')) = ?
		GROUP BY path, query, title, is_bot, the_date
`, dateUnix)
	if err != nil {
		log.Println("Could not insert hits_summary", err)
	}

	// Scale the named-count threshold with the day's traffic so small sites
	// still get breakdowns (see summarizeMinCount).
	var dayTotal struct {
		Num int64 `db:"num"`
	}
	if err := pool.Get(&dayTotal,
		`SELECT count(*) as num FROM hits WHERE unixepoch(date(created_at/1000, 'unixepoch')) = ?`,
		dateUnix); err != nil {
		log.Println("Could not count day hits", err)
	}
	minCount := summarizeMinCount(dayTotal.Num)
	cols := []string{"referer", "browser", "os"}
	for _, col := range cols {
		sql := fmt.Sprintf(`
			INSERT INTO named_counts (type, name, num, date)
			SELECT '%s', %s, count(*) c, unixepoch(date(created_at/1000, 'unixepoch')) the_date
			FROM hits
			WHERE unixepoch(date(created_at/1000, 'unixepoch')) = ?
			AND %s != ''
			GROUP BY %s
			HAVING c > %d
	`, col, col, col, col, minCount)
		_, err = pool.Exec(sql, dateUnix)
		if err != nil {
			log.Println("Could not insert named_counts", col, err)
		}
	}
	// WxH: compute width||'x'||height in the inner query so the outer
	// GROUP BY can reference the wh alias. NULL width/height excluded.
	sql := fmt.Sprintf(`
		INSERT INTO named_counts (type, name, num, date)
		SELECT 'WxH', wh, count(*) c, the_date
		FROM (SELECT width || 'x' || height as wh, unixepoch(date(created_at/1000, 'unixepoch')) the_date from hits
			WHERE unixepoch(date(created_at/1000, 'unixepoch')) = ? AND width IS NOT NULL AND height IS NOT NULL
		)
		GROUP BY wh, the_date
		HAVING c > %d
`, minCount)
	_, err = pool.Exec(sql, dateUnix)
	if err != nil {
		log.Println("Could not insert named_counts", "WxH", err)
	}
}
