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
	// GeoIPDB is the path to a MaxMind-format (MMDB) country database, e.g.
	// DB-IP Country Lite or GeoLite2-Country. Empty disables geo lookup.
	// The country is resolved from the client IP at record time, so it
	// survives HashIPs.
	GeoIPDB string
}

var DefaultConfig = Configuration{
	HitBufferSize:       10000,
	PersistInterval:     time.Second * 2,
	DBPath:              "goal-01-09-2024.sqlite3",
	GoalIDKey:           "hitID",
	StripSensitiveQuery: true,
}

// Instance is a self-contained collector: its own config, database pool,
// hit queues, and background goroutines. Multiple Instances can run in one
// process — one per tenant/site — which is what the hosted version does.
// The zero value is ready to use; call Start, then Record/Update through the
// instance, and Stop when done.
type Instance struct {
	Config Configuration

	pool           *slite.DBPool
	hitQueue       chan Hit
	updateHitQueue chan Hit
	started        bool
	ctx            context.Context
	ctxCancel      context.CancelFunc
	wg             sync.WaitGroup
	trustProxy     bool
	geo            *geoDB

	// flushWake is a 1-slot signal the flusher polls in addition to the
	// persist ticker: sendHit pokes it when the queue crosses the batch
	// threshold, so a burst is written immediately instead of piling up for
	// a full interval.
	flushWake chan struct{}

	// persistMu serializes flushes. The poll goroutine is the usual caller,
	// but tests (and the hosted store) may flush directly; two concurrent
	// drains would interleave transactions.
	persistMu sync.Mutex
}

// ErrNotStarted is returned by Record/Update when the instance has not been
// Start()ed.
var ErrNotStarted = fmt.Errorf("goal not started. Use Start function")

var hourDuration = time.Second * 60 * 60
var dayDuration = hourDuration * 24

// mergeDefaults fills in the fields that cannot be left at zero. A zero
// PersistInterval panics time.NewTicker, a zero HitBufferSize leaves an
// unbuffered queue so every send blocks the request handler, and an empty
// DBPath or GoalIDKey silently misconfigures storage and the hit-id context
// key. Booleans are deliberately not merged: false is a valid choice.
func mergeDefaults(c Configuration) Configuration {
	if c.HitBufferSize == 0 {
		c.HitBufferSize = DefaultConfig.HitBufferSize
	}
	if c.PersistInterval == 0 {
		c.PersistInterval = DefaultConfig.PersistInterval
	}
	if c.DBPath == "" {
		c.DBPath = DefaultConfig.DBPath
	}
	if c.GoalIDKey == "" {
		c.GoalIDKey = DefaultConfig.GoalIDKey
	}
	return c
}

// Start boots the instance: opens the database, runs migrations, and starts
// the background flusher and daily summarizer. Idempotent per instance.
// Fields left at zero take their DefaultConfig value (see mergeDefaults).
func (i *Instance) Start(config ...Configuration) error {
	if i.started {
		return nil
	}
	i.ctx, i.ctxCancel = context.WithCancel(context.Background())
	i.Config = DefaultConfig
	if len(config) > 0 {
		i.Config = mergeDefaults(config[0])
	}
	i.hitQueue = make(chan Hit, i.Config.HitBufferSize)
	i.updateHitQueue = make(chan Hit, i.Config.HitBufferSize)
	i.flushWake = make(chan struct{}, 1)
	i.trustProxy = i.Config.TrustProxy
	if i.Config.GeoIPDB != "" {
		geo, err := openGeoDB(i.Config.GeoIPDB)
		if err != nil {
			return err
		}
		i.geo = geo
	}
	var err error
	i.pool, err = slite.NewDBPool(i.Config.DBPath, 5)
	if err != nil {
		return fmt.Errorf("goal: open database %q: %w", i.Config.DBPath, err)
	}
	// WAL mode: one fsync per commit instead of two, and readers never block
	// on the writer. journal_mode is persistent per database file; synchronous
	// is per-connection, so set it on the writer (the only conn that writes).
	err = i.pool.WithWriter(func(c *slite.Conn) error {
		if _, err := c.Exec("PRAGMA journal_mode = WAL"); err != nil {
			return err
		}
		_, err := c.Exec("PRAGMA synchronous = NORMAL")
		return err
	})
	if err != nil {
		return fmt.Errorf("goal: configure database: %w", err)
	}
	i.migrate()
	i.wg.Add(2)
	go i.poll(i.ctx)
	go i.summarizeJob(i.ctx)
	i.started = true
	return nil
}

// Stop cancels the background context, which unblocks poll and summarizeJob.
// It then waits for both goroutines to finish so a final flush completes
// before Stop returns, and closes the connection pool. Safe to call once;
// calling Stop without Start is a no-op.
func (i *Instance) Stop() {
	if !i.started {
		return
	}
	i.ctxCancel()
	i.wg.Wait() // wait for poll + summarizeJob to finish (final flush)
	if i.pool != nil {
		i.pool.Close()
		i.pool = nil
	}
	if i.geo != nil {
		_ = i.geo.Close()
		i.geo = nil
	}
	i.hitQueue = nil
	i.updateHitQueue = nil
	i.flushWake = nil
	i.started = false
}

// DefaultInstance returns the package-level instance that the legacy
// Start/Stop/Record/Update/SummarizeTables functions operate on, so embedded
// apps that use the single-collector API can also pass it explicitly (e.g.
// to GoalMiddlewareConfig.Instance).
func DefaultInstance() *Instance { return defaultInst }

// defaultInst backs the package-level API, preserving the original
// single-collector usage: goal.Start(...), goal.Record(...), etc.
var defaultInst = &Instance{}

// Start is the package-level wrapper over DefaultInstance. See
// Instance.Start.
func Start(config ...Configuration) error { return defaultInst.Start(config...) }

// Stop is the package-level wrapper over DefaultInstance. See Instance.Stop.
func Stop() { defaultInst.Stop() }

// Record is the package-level wrapper over DefaultInstance. See
// Instance.Record.
func Record(req *http.Request, extra RecordExtra) (error, string) {
	return defaultInst.Record(req, extra)
}

// Update is the package-level wrapper over DefaultInstance. See
// Instance.Update.
func Update(extra RecordExtra) error { return defaultInst.Update(extra) }

// SummarizeTables is the package-level wrapper over DefaultInstance. See
// Instance.SummarizeTables.
func SummarizeTables(date time.Time) { defaultInst.SummarizeTables(date) }

func (i *Instance) migrate() {
	// sliteimigrate.NewDB adapts the pool to imigrate's Executor interface
	// (Exec + GetVersions); migrations run on the pool's writer conn.
	// migrationsDir embeds migrations/*.sql. Pass it directly with
	// Dirname="migrations" so imigrate reads from the embed root + "/migrations".
	// (Using fs.Sub + "." produces "./<file>" paths that embed.FS rejects.)
	migrator := imigrate.NewIMigrator(sliteimigrate.NewDB(i.pool), migrationsDir)
	migrator.Logger = imigrate.DiscardLogger
	if err := migrator.Up(-1, 0); err != nil {
		log.Println("goal: migration error:", err)
	}
}

func (i *Instance) poll(pctx context.Context) {
	defer i.wg.Done()
	ticker := time.NewTicker(i.Config.PersistInterval)
	defer ticker.Stop()
	for {
		select {
		case <-pctx.Done():
			i.persistHits() // final flush of anything still buffered
			return
		case <-ticker.C:
			i.persistHits()
		case <-i.flushWake:
			i.persistHits()
		}
	}
}

func (i *Instance) persistHits() {
	i.persistMu.Lock()
	defer i.persistMu.Unlock()
	// One transaction per flush: every queued insert and update commits in a
	// single fsync regardless of batch size. BulkInserter still chunks at the
	// bind limit, but all chunks share the transaction.
	if len(i.hitQueue)+len(i.updateHitQueue) == 0 {
		return
	}
	err := i.pool.Tx(func(c *slite.Conn) error {
		if err := i.insertHits(c); err != nil {
			return err
		}
		return i.updateHits(c)
	})
	if err != nil {
		log.Println("goal: flush error:", err)
	}
}

func (i *Instance) insertHits(c *slite.Conn) error {
	size := len(i.hitQueue)
	if size < 1 {
		return nil
	}

	bulk := slite.NewBulkInserter(
		`INSERT INTO hits (id, path, query, visitor_id, session_id, ip, referer, user_agent, browser, os, country, title, response_time, time_on_page, width, height, device_pixel_ratio, is_bot, created_at)`,
		`ON CONFLICT(id) DO UPDATE set
			path=excluded.path,
			query=excluded.query,
			visitor_id=coalesce(nullif(excluded.visitor_id, ''), visitor_id),
			session_id=coalesce(nullif(excluded.session_id, ''), session_id),
			ip=coalesce(nullif(excluded.ip, ''), ip),
			referer=coalesce(nullif(excluded.referer, ''), referer),
			user_agent=coalesce(nullif(excluded.user_agent, ''), user_agent),
			browser=coalesce(nullif(excluded.browser, ''), browser),
			os=coalesce(nullif(excluded.os, ''), os),
			country=coalesce(nullif(excluded.country, ''), country),
			title=coalesce(nullif(excluded.title, ''), title),
			response_time=excluded.response_time,
			time_on_page=max(time_on_page, excluded.time_on_page),
			width=coalesce(nullif(excluded.width, 0), width),
			height=coalesce(nullif(excluded.height, 0), height),
			device_pixel_ratio=coalesce(nullif(excluded.device_pixel_ratio, 0), device_pixel_ratio),
			is_bot=max(is_bot, excluded.is_bot)
			`,
		c)
	// The hit's CreatedAt is stamped here, at flush time, not at record time:
	// the flush is the moment the row becomes visible, so a rollup sees the
	// same timestamp the dashboard does.
	nowMs := time.Now().UnixMilli()
	for j := 0; j < size; j++ {
		hit := <-i.hitQueue
		bulk.Add(
			hit.ID,
			hit.Path,
			hit.Query,
			hit.VisitorID,
			hit.SessionID,
			hit.IP,
			hit.Referer,
			hit.UserAgent,
			hit.Browser,
			hit.OS,
			hit.Country,
			hit.Title,
			hit.ResponseTime,
			hit.TimeOnPage,
			hit.Width,
			hit.Height,
			hit.DevicePixelRatio,
			hit.IsBot,
			nowMs,
		)
	}
	return bulk.Done()
}

func (i *Instance) updateHits(c *slite.Conn) error {
	size := len(i.updateHitQueue)
	if size < 1 {
		return nil
	}

	// Collapse duplicate updates for the same hit: the browser can fire
	// multiple beacons (title, then time_on_page), so several queued updates
	// usually target one row.
	compressedHits := make(map[string]Hit)
	for j := 0; j < size; j++ {
		hit := <-i.updateHitQueue
		compressedHits[hit.ID] = hit
	}
	bulk := slite.NewBulkInserter(
		`INSERT INTO hits (id, path, query, title, time_on_page, width, height, device_pixel_ratio, session_id, country, is_bot)`,
		`ON CONFLICT(id) DO UPDATE set
			path=coalesce(nullif(excluded.path, ''), path),
			query=coalesce(nullif(excluded.query, ''), query),
			title=coalesce(nullif(excluded.title, ''), title),
			time_on_page=max(time_on_page, excluded.time_on_page),
			width=coalesce(nullif(excluded.width, 0), width),
			height=coalesce(nullif(excluded.height, 0), height),
			device_pixel_ratio=coalesce(nullif(excluded.device_pixel_ratio, 0), device_pixel_ratio),
			session_id=coalesce(nullif(excluded.session_id, ''), session_id),
			country=coalesce(nullif(excluded.country, ''), country),
			is_bot=max(is_bot, excluded.is_bot)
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
			hit.SessionID,
			hit.Country,
			hit.IsBot,
		)
	}
	return bulk.Done()
}

type RecordExtra struct {
	HitID            string
	VisitorID        string
	SessionID        string
	Title            string
	ResponseTime     int64 // ms
	TimeOnPage       int64 // ms
	Width            int
	Height           int
	DevicePixelRatio int
	Path             string
	Query            string
	// IsBot, when set, marks the hit as a bot. Only ever ORs: a later
	// client-side signal can promote a hit to bot, never demote one.
	IsBot bool
}

// Record records a server-side hit (middleware path). The hit is queued and
// flushed in batches by the background flusher. Returns the hit ID on
// success, or ErrNotStarted when the instance isn't running.
func (i *Instance) Record(req *http.Request, extra RecordExtra) (error, string) {
	if req == nil {
		return ErrNotStarted, ""
	}
	r := req.Clone(context.Background())
	if !i.started {
		return ErrNotStarted, ""
	}
	if extra.DevicePixelRatio == 0 {
		extra.DevicePixelRatio = 1
	}
	if extra.HitID == "" {
		extra.HitID = GenHitID()
	}
	clientIP := i.clientIP(r)
	hit := Hit{
		ID:               extra.HitID,
		Path:             truncate(strings.Clone(r.URL.EscapedPath()), maxPathLen),
		Query:            i.cleanQuery(r.URL.RawQuery),
		IP:               i.ipFor(r),
		Referer:          i.cleanReferer(r.Header.Get("Referer")),
		UserAgent:        strings.Clone(r.UserAgent()),
		Browser:          parseBrowser(r),
		OS:               parseOS(r),
		Country:          i.countryFor(r),
		Title:            extra.Title,
		VisitorID:        extra.VisitorID,
		SessionID:        truncate(extra.SessionID, maxIDLen),
		ResponseTime:     extra.ResponseTime,
		TimeOnPage:       extra.TimeOnPage,
		Width:            extra.Width,
		Height:           extra.Height,
		DevicePixelRatio: extra.DevicePixelRatio,
		IsBot:            isbot.Is(botResult(r, clientIP)),
		CreatedAt:        time.Now().UnixMilli(),
	}
	i.sendHit(i.hitQueue, hit)
	return nil, hit.ID
}

// Update merges browser-side supplementary data (title, time_on_page,
// viewport) into a previously recorded hit. No-op when HitID is empty.
func (i *Instance) Update(extra RecordExtra) error {
	if !i.started {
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
		Query:            i.cleanQuery(extra.Query),
		SessionID:        truncate(extra.SessionID, maxIDLen),
		IsBot:            extra.IsBot,
	}
	i.sendHit(i.updateHitQueue, hit)
	return nil
}

// sendHit enqueues a hit, blocking until the flusher has room. Backpressure
// applies to the request handler rather than silently losing analytics data;
// HitBufferSize bounds how much memory a burst can consume.
func (i *Instance) sendHit(ch chan Hit, hit Hit) {
	ch <- hit
	// Batch-or-timeout: when the queue is half full, wake the flusher now
	// instead of waiting up to a full persist interval. The ticker still
	// covers the low-traffic case (the "timeout"); this is the "min" that
	// keeps a burst from blocking handlers.
	if i.flushWake != nil && len(i.hitQueue)+len(i.updateHitQueue) >= i.Config.HitBufferSize/2 {
		select {
		case i.flushWake <- struct{}{}:
		default: // a wake is already pending; the flusher will drain everything
		}
	}
}

func (i *Instance) summarizeJob(sctx context.Context) {
	defer i.wg.Done()
	now := time.Now().UTC()
	tomorrow := now.AddDate(0, 0, 1).Truncate(dayDuration)
	// Backfill the last 7 days (idempotent) so days the server was down still
	// get summarized, then enforce retention on the raw hits.
	for j := 1; j <= 7; j++ {
		i.SummarizeTables(tomorrow.Add(-time.Duration(j) * dayDuration))
	}
	i.purgeRawHits()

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
			i.SummarizeTables(t.UTC().Truncate(dayDuration))
		case <-midnight.C:
			// Finalize yesterday, purge old raw hits, then settle into a
			// steady 24h cadence (the 10-minute ticker keeps today current).
			midnight.Reset(dayDuration)
			i.SummarizeTables(time.Now().UTC().AddDate(0, 0, -1).Truncate(dayDuration))
			i.purgeRawHits()
		case <-sctx.Done():
			return
		}
	}
}

// purgeRawHits deletes raw hits older than Config.RetentionDays (no-op when
// 0). Summary tables are untouched — they stay small and drive the dashboard.
func (i *Instance) purgeRawHits() {
	if i.Config.RetentionDays <= 0 {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -i.Config.RetentionDays).UnixMilli()
	n, err := i.pool.Exec("DELETE FROM hits WHERE created_at < ?", cutoff)
	if err != nil {
		log.Println("Could not purge old hits", err)
		return
	}
	if rows, _ := n.RowsAffected(); rows > 0 {
		log.Printf("purged %d raw hits older than %d days", rows, i.Config.RetentionDays)
	}
}

// SummarizeTables rolls up a day's raw hits into hits_summary and
// named_counts. Idempotent: clears the day's rows first. Runs automatically
// on a schedule (see summarizeJob); exported so operators can trigger it.
func (i *Instance) SummarizeTables(date time.Time) {
	if err := summarizeTables(i.pool, date); err != nil {
		log.Println("Could not summarize tables:", err)
	}
}
