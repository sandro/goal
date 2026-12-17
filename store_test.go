package goal

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/sandro/go-sqlite-lite/slite"
)

// testStore creates a fresh SQLite DB in a temp dir, runs migrations, and
// returns a Store backed by it. The cleanup func stops the collector and
// closes the store. Safe to call repeatedly — each call gets its own DB.
func testStore(t *testing.T) *SQLiteStore {
	t.Helper()
	if defaultInst.started {
		Stop()
	}
	tmpFile := filepath.Join(t.TempDir(), "test.sqlite3")

	// Set up the default instance's pool and run migrations on it.
	var err error
	defaultInst.pool, err = slite.NewDBPool(tmpFile, 5)
	if err != nil {
		t.Fatalf("NewDBPool: %v", err)
	}
	defaultInst.migrate()

	store, err := NewSQLiteStore(tmpFile, 5)
	if err != nil {
		t.Fatalf("NewSQLiteStore: %v", err)
	}
	t.Cleanup(func() {
		Stop()
		store.Close()
		if defaultInst.pool != nil {
			defaultInst.pool.Close()
		}
	})
	return store
}

func TestInsertHit(t *testing.T) {
	store := testStore(t)

	hit := Hit{
		ID:        "hit-1",
		Path:      "/",
		Title:     "Home",
		VisitorID: "v-1",
		IP:        "1.2.3.4",
		Browser:   "Chrome",
		OS:        "Mac",
		Width:     1920,
		Height:    1080,
		IsBot:     false,
		CreatedAt: time.Now().UnixMilli(),
	}
	if err := store.InsertHit(hit); err != nil {
		t.Fatalf("InsertHit: %v", err)
	}

	// Inserting again with same ID should upsert, not fail.
	if err := store.InsertHit(hit); err != nil {
		t.Fatalf("InsertHit upsert: %v", err)
	}
}

func TestUpdateHit(t *testing.T) {
	store := testStore(t)

	hit := Hit{
		ID:        "hit-upd",
		Path:      "/",
		CreatedAt: time.Now().UnixMilli(),
	}
	if err := store.InsertHit(hit); err != nil {
		t.Fatalf("InsertHit: %v", err)
	}

	// Update with browser-side supplementary data.
	update := Hit{
		ID:               "hit-upd",
		Title:            "Updated Title",
		TimeOnPage:       30000,
		Width:            1440,
		Height:           900,
		DevicePixelRatio: 2,
		Path:             "/",
	}
	if err := store.UpdateHit(update); err != nil {
		t.Fatalf("UpdateHit: %v", err)
	}
}

func TestQueryStats(t *testing.T) {
	store := testStore(t)

	now := time.Now().UTC()
	nowMs := now.UnixMilli()

	// Insert 10 hits from 5 unique visitors, 2 bots.
	for i := 0; i < 10; i++ {
		visitor := fmt.Sprintf("v-%d", i%5)
		isBot := i >= 8
		err := store.InsertHit(Hit{
			ID:         fmt.Sprintf("hit-%d", i),
			Path:       "/",
			VisitorID:  visitor,
			Browser:    "Chrome",
			OS:         "Mac",
			Width:      1920,
			Height:     1080,
			TimeOnPage: 10000,
			IsBot:      isBot,
			CreatedAt:  nowMs,
		})
		if err != nil {
			t.Fatalf("InsertHit %d: %v", i, err)
		}
	}

	// Device and the other breakdowns come from the daily rollups, which the
	// dashboard's summarizer keeps current.
	today := now.Truncate(24 * time.Hour)
	if err := store.Summarize(today); err != nil {
		t.Fatalf("Summarize: %v", err)
	}

	start := today
	end := today.Add(24 * time.Hour)
	stats, err := store.QueryStats(start, end, QueryOptions{})
	if err != nil {
		t.Fatalf("QueryStats: %v", err)
	}

	if stats.TotalHits != 10 {
		t.Errorf("TotalHits = %d, want 10", stats.TotalHits)
	}
	if stats.UniqueVisitors != 5 {
		t.Errorf("UniqueVisitors = %d, want 5", stats.UniqueVisitors)
	}
	// 5 visitors, 2 hits each, same instant: one session each, no bounces.
	if stats.Sessions != 5 {
		t.Errorf("Sessions = %d, want 5", stats.Sessions)
	}
	if stats.BotHits != 2 {
		t.Errorf("BotHits = %d, want 2", stats.BotHits)
	}
	if stats.AvgTimeOnPage != 10000 {
		t.Errorf("AvgTimeOnPage = %d, want 10000", stats.AvgTimeOnPage)
	}
	// All 5 visitors have 2 hits each, so bounce rate should be 0.
	if stats.BounceRate != 0 {
		t.Errorf("BounceRate = %.1f, want 0", stats.BounceRate)
	}
	// All width=1920 → Desktop.
	if stats.DeviceBreakdown["Desktop"] != 10 {
		t.Errorf("DeviceBreakdown[Desktop] = %d, want 10", stats.DeviceBreakdown["Desktop"])
	}
}

func TestQueryStatsBounceRate(t *testing.T) {
	store := testStore(t)

	now := time.Now().UTC()
	nowMs := now.UnixMilli()

	// 3 visitors: one with 1 hit (bounce), two with 2 hits (no bounce).
	hits := []struct {
		id, visitor string
	}{
		{"h1", "v1"}, {"h2", "v2"}, {"h3", "v2"}, {"h4", "v3"}, {"h5", "v3"},
	}
	for _, h := range hits {
		store.InsertHit(Hit{
			ID:        h.id,
			Path:      "/",
			VisitorID: h.visitor,
			CreatedAt: nowMs,
		})
	}

	stats, _ := store.QueryStats(now.Add(-time.Hour), now.Add(time.Hour), QueryOptions{})
	// 1 bounce / 3 unique visitors = 33.33%
	if stats.BounceRate < 33 || stats.BounceRate > 34 {
		t.Errorf("BounceRate = %.2f, want ~33.33", stats.BounceRate)
	}
}

func TestQueryTimeseries(t *testing.T) {
	store := testStore(t)

	now := time.Now().UTC()
	// Spread hits across 3 hours.
	for i := 0; i < 6; i++ {
		hourOffset := i % 3
		ts := now.Add(-time.Duration(hourOffset) * time.Hour).UnixMilli()
		store.InsertHit(Hit{
			ID:        fmt.Sprintf("ts-%d", i),
			Path:      "/",
			VisitorID: "v1",
			CreatedAt: ts,
		})
	}

	// Daily buckets read the rollup, so summarize today first.
	if err := store.Summarize(now.Truncate(24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.Summarize(now.AddDate(0, 0, -1).Truncate(24 * time.Hour)); err != nil {
		t.Fatal(err)
	}

	// Daily bucket for a 7-day range.
	start := now.Add(-7 * 24 * time.Hour)
	end := now.Add(time.Hour)
	points, err := store.QueryTimeseries(start, end, "day", QueryOptions{})
	if err != nil {
		t.Fatalf("QueryTimeseries day: %v", err)
	}
	if len(points) == 0 {
		t.Error("expected at least 1 daily point")
	}
	var totalDaily int64
	for _, p := range points {
		totalDaily += p.Hits
	}
	if totalDaily != 6 {
		t.Errorf("daily total hits = %d, want 6", totalDaily)
	}

	// Hourly bucket for a 24h range.
	points, err = store.QueryTimeseries(now.Add(-24*time.Hour), now.Add(time.Hour), "hour", QueryOptions{})
	if err != nil {
		t.Fatalf("QueryTimeseries hour: %v", err)
	}
	if len(points) == 0 {
		t.Error("expected at least 1 hourly point")
	}
}

func TestSummarizeIdempotency(t *testing.T) {
	store := testStore(t)

	today := time.Now().UTC().Truncate(24 * time.Hour)
	todayMs := today.UnixMilli()

	// Insert 15 hits with same browser so it clears the minCount > 10 threshold.
	for i := 0; i < 15; i++ {
		store.InsertHit(Hit{
			ID:        fmt.Sprintf("sum-%d", i),
			Path:      "/",
			VisitorID: "v1",
			Browser:   "Chrome",
			OS:        "Mac",
			Referer:   "https://google.com",
			Width:     1920,
			Height:    1080,
			CreatedAt: todayMs,
		})
	}

	// First summarize.
	if err := store.Summarize(today); err != nil {
		t.Fatalf("Summarize (1st): %v", err)
	}

	// Query stats from summary tables.
	stats1, err := store.QueryStats(today, today.Add(24*time.Hour), QueryOptions{})
	if err != nil {
		t.Fatalf("QueryStats (1st): %v", err)
	}

	// Second summarize — should replace, not duplicate.
	if err := store.Summarize(today); err != nil {
		t.Fatalf("Summarize (2nd): %v", err)
	}

	stats2, err := store.QueryStats(today, today.Add(24*time.Hour), QueryOptions{})
	if err != nil {
		t.Fatalf("QueryStats (2nd): %v", err)
	}

	// NamedCounts for browser should be the same (not doubled).
	var browserCount1, browserCount2 int64
	for _, nc := range stats1.NamedCounts["browser"] {
		if nc.Name == "Chrome" {
			browserCount1 = nc.Num
		}
	}
	for _, nc := range stats2.NamedCounts["browser"] {
		if nc.Name == "Chrome" {
			browserCount2 = nc.Num
		}
	}
	if browserCount1 == 0 {
		t.Fatal("browser count is 0 after first summarize; expected 15")
	}
	if browserCount1 != browserCount2 {
		t.Errorf("browser count changed: %d → %d (not idempotent)", browserCount1, browserCount2)
	}
}

func TestQueryStatsPathFilter(t *testing.T) {
	store := testStore(t)

	now := time.Now().UTC()
	nowMs := now.UnixMilli()

	// 6 hits on /about, 4 hits on /blog, different browsers per path.
	for i := 0; i < 6; i++ {
		store.InsertHit(Hit{
			ID:        fmt.Sprintf("about-%d", i),
			Path:      "/about",
			VisitorID: fmt.Sprintf("va-%d", i),
			Browser:   "Firefox",
			OS:        "Linux",
			Width:     375, Height: 812, // Mobile
			CreatedAt: nowMs,
		})
	}
	for i := 0; i < 4; i++ {
		store.InsertHit(Hit{
			ID:        fmt.Sprintf("blog-%d", i),
			Path:      "/blog",
			VisitorID: fmt.Sprintf("vb-%d", i),
			Browser:   "Chrome",
			OS:        "Mac",
			Width:     1920, Height: 1080, // Desktop
			CreatedAt: nowMs,
		})
	}

	// No filter: all 10 hits.
	all, err := store.QueryStats(now.Add(-time.Hour), now.Add(time.Hour), QueryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if all.TotalHits != 10 {
		t.Errorf("unfiltered TotalHits = %d, want 10", all.TotalHits)
	}

	// Filter to /about: 6 hits, all Firefox, all Mobile.
	about, err := store.QueryStats(now.Add(-time.Hour), now.Add(time.Hour), QueryOptions{Path: "/about"})
	if err != nil {
		t.Fatal(err)
	}
	if about.TotalHits != 6 {
		t.Errorf("/about TotalHits = %d, want 6", about.TotalHits)
	}
	if about.UniqueVisitors != 6 {
		t.Errorf("/about UniqueVisitors = %d, want 6", about.UniqueVisitors)
	}
	// In drill-down mode, ByPath is skipped.
	if len(about.ByPath) != 0 {
		t.Errorf("/about ByPath len = %d, want 0 (skipped in drill-down)", len(about.ByPath))
	}
	// Browser breakdown computed from raw hits.
	var firefoxCount int64
	for _, nc := range about.NamedCounts["browser"] {
		if nc.Name == "Firefox" {
			firefoxCount = nc.Num
		}
	}
	if firefoxCount != 6 {
		t.Errorf("/about browser[Firefox] = %d, want 6", firefoxCount)
	}
	// Device: all Mobile (width=375).
	if about.DeviceBreakdown["Mobile"] != 6 {
		t.Errorf("/about DeviceBreakdown[Mobile] = %d, want 6", about.DeviceBreakdown["Mobile"])
	}
}

func TestQueryTimeseriesPathFilter(t *testing.T) {
	store := testStore(t)

	now := time.Now().UTC()
	nowMs := now.UnixMilli()

	// 3 hits on /a, 2 hits on /b, all in the same hour.
	for i := 0; i < 3; i++ {
		store.InsertHit(Hit{ID: fmt.Sprintf("a-%d", i), Path: "/a", CreatedAt: nowMs})
	}
	for i := 0; i < 2; i++ {
		store.InsertHit(Hit{ID: fmt.Sprintf("b-%d", i), Path: "/b", CreatedAt: nowMs})
	}

	// No filter: 5 total.
	points, err := store.QueryTimeseries(now.Add(-time.Hour), now.Add(time.Hour), "hour", QueryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for _, p := range points {
		total += p.Hits
	}
	if total != 5 {
		t.Errorf("unfiltered total = %d, want 5", total)
	}

	// Filter to /a: 3.
	points, err = store.QueryTimeseries(now.Add(-time.Hour), now.Add(time.Hour), "hour", QueryOptions{Path: "/a"})
	if err != nil {
		t.Fatal(err)
	}
	total = 0
	for _, p := range points {
		total += p.Hits
	}
	if total != 3 {
		t.Errorf("/a filtered total = %d, want 3", total)
	}
}

// Excluding bots has to move every number, not just the hit count: the
// dashboard's "include bots" toggle is a lie if visitors, time on page, bounce
// rate, breakdowns or the chart still count bots.
func TestQueryStatsExcludeBots(t *testing.T) {
	store := testStore(t)

	today := time.Now().UTC().Truncate(24 * time.Hour)
	nowMs := today.Add(time.Hour).UnixMilli()

	// 8 human hits (2 visitors, 4 hits each) and 4 bot hits (4 distinct
	// visitors, 1 hit each so they each count as a bounce). Enough traffic to
	// clear summarizeMinCount for both browsers.
	for i := 0; i < 8; i++ {
		if err := store.InsertHit(Hit{
			ID:         fmt.Sprintf("human-%d", i),
			Path:       "/",
			VisitorID:  fmt.Sprintf("h-%d", i%2),
			Browser:    "Chrome",
			Width:      1920,
			TimeOnPage: 20000,
			CreatedAt:  nowMs,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 4; i++ {
		if err := store.InsertHit(Hit{
			ID:         fmt.Sprintf("bot-%d", i),
			Path:       "/",
			VisitorID:  fmt.Sprintf("b-%d", i),
			Browser:    "HeadlessChrome",
			Width:      375, // Mobile
			TimeOnPage: 1000,
			IsBot:      true,
			CreatedAt:  nowMs,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Summarize(today); err != nil {
		t.Fatal(err)
	}

	start, end := today, today.Add(24*time.Hour)
	all, err := store.QueryStats(start, end, QueryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	humans, err := store.QueryStats(start, end, QueryOptions{ExcludeBots: true})
	if err != nil {
		t.Fatal(err)
	}

	if all.TotalHits != 12 || all.UniqueVisitors != 6 {
		t.Fatalf("unfiltered: hits=%d visitors=%d, want 12/6", all.TotalHits, all.UniqueVisitors)
	}
	if humans.TotalHits != 8 {
		t.Errorf("ExcludeBots TotalHits = %d, want 8", humans.TotalHits)
	}
	if humans.UniqueVisitors != 2 {
		t.Errorf("ExcludeBots UniqueVisitors = %d, want 2", humans.UniqueVisitors)
	}
	// BotHits still reports what was excluded.
	if humans.BotHits != 4 {
		t.Errorf("ExcludeBots BotHits = %d, want 4", humans.BotHits)
	}
	if humans.AvgTimeOnPage != 20000 {
		t.Errorf("ExcludeBots AvgTimeOnPage = %d, want 20000 (bots' 1s must not drag it down)", humans.AvgTimeOnPage)
	}
	// Humans: 2 visitors with 4 hits each → no bounces. All: 4 bots bounce.
	if humans.BounceRate != 0 {
		t.Errorf("ExcludeBots BounceRate = %.1f, want 0", humans.BounceRate)
	}
	if all.DeviceBreakdown["Mobile"] != 4 {
		t.Errorf("unfiltered Mobile = %d, want 4", all.DeviceBreakdown["Mobile"])
	}
	if humans.DeviceBreakdown["Mobile"] != 0 {
		t.Errorf("ExcludeBots Mobile = %d, want 0", humans.DeviceBreakdown["Mobile"])
	}
	if humans.DeviceBreakdown["Desktop"] != 8 {
		t.Errorf("ExcludeBots Desktop = %d, want 8", humans.DeviceBreakdown["Desktop"])
	}
	// Summary-table breakdowns split by is_bot too.
	var chrome, headless int64
	for _, nc := range humans.NamedCounts["browser"] {
		switch nc.Name {
		case "Chrome":
			chrome = nc.Num
		case "HeadlessChrome":
			headless = nc.Num
		}
	}
	if chrome != 8 {
		t.Errorf("ExcludeBots browser[Chrome] = %d, want 8", chrome)
	}
	if headless != 0 {
		t.Errorf("ExcludeBots browser[HeadlessChrome] = %d, want 0", headless)
	}
	// ByPath reads hits_summary, which is keyed by is_bot.
	if len(humans.ByPath) != 1 || humans.ByPath[0].Num != 8 {
		t.Errorf("ExcludeBots ByPath = %+v, want one entry with 8", humans.ByPath)
	}
}

func TestQueryTimeseriesExcludeBots(t *testing.T) {
	store := testStore(t)

	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		store.InsertHit(Hit{ID: fmt.Sprintf("h-%d", i), Path: "/", CreatedAt: now.UnixMilli()})
	}
	store.InsertHit(Hit{ID: "b-0", Path: "/", IsBot: true, CreatedAt: now.UnixMilli()})

	sum := func(points []TimeseriesPoint) int64 {
		var n int64
		for _, p := range points {
			n += p.Hits
		}
		return n
	}
	all, err := store.QueryTimeseries(now.Add(-time.Hour), now.Add(time.Hour), "hour", QueryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	humans, err := store.QueryTimeseries(now.Add(-time.Hour), now.Add(time.Hour), "hour", QueryOptions{ExcludeBots: true})
	if err != nil {
		t.Fatal(err)
	}
	if sum(all) != 4 {
		t.Errorf("unfiltered total = %d, want 4", sum(all))
	}
	if sum(humans) != 3 {
		t.Errorf("ExcludeBots total = %d, want 3", sum(humans))
	}
}

// Prev is the equal-length window immediately before the requested one, and
// must carry the same filters.
func TestQueryStatsPrevWindow(t *testing.T) {
	store := testStore(t)

	now := time.Now().UTC()
	day := 24 * time.Hour
	// 3 hits in the current window (now-1d .. now), 1 hit in the previous one.
	for i := 0; i < 3; i++ {
		store.InsertHit(Hit{
			ID: fmt.Sprintf("cur-%d", i), Path: "/", VisitorID: fmt.Sprintf("v-%d", i),
			CreatedAt: now.Add(-time.Hour).UnixMilli(),
		})
	}
	store.InsertHit(Hit{
		ID: "prev-0", Path: "/", VisitorID: "v-prev",
		CreatedAt: now.Add(-36 * time.Hour).UnixMilli(),
	})

	stats, err := store.QueryStats(now.Add(-day), now, QueryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Prev == nil {
		t.Fatal("Prev is nil, want the previous window")
	}
	if stats.Prev.TotalHits != 1 {
		t.Errorf("Prev.TotalHits = %d, want 1", stats.Prev.TotalHits)
	}
	if stats.TotalHits != 3 {
		t.Errorf("TotalHits = %d, want 3", stats.TotalHits)
	}

	// A purged previous window has no Prev: reporting it would show a fake
	// traffic collapse rather than "unknown".
	purged, err := store.QueryStats(now.Add(-day), now, QueryOptions{
		RawHitsPurgedBefore: now.Add(-12 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if purged.Prev != nil {
		t.Errorf("Prev = %+v, want nil when the previous window was purged", purged.Prev)
	}
}

func TestQueryStatsByPathRollupFields(t *testing.T) {
	store := testStore(t)

	today := time.Now().UTC().Truncate(24 * time.Hour)
	base := today.Add(time.Hour).UnixMilli()

	// /pricing: one visitor, two hits 60s apart, 4s then 6s on page → one
	// session, no bounce, mean 5s.
	// /about: two visitors with a single hit each → two bouncing sessions.
	for i, h := range []Hit{
		{ID: "p1", Path: "/pricing", VisitorID: "v1", TimeOnPage: 4000, CreatedAt: base},
		{ID: "p2", Path: "/pricing", VisitorID: "v1", TimeOnPage: 6000, CreatedAt: base + 60_000},
		{ID: "a1", Path: "/about", VisitorID: "v2", TimeOnPage: 2000, CreatedAt: base},
		{ID: "a2", Path: "/about", VisitorID: "v3", TimeOnPage: 2000, CreatedAt: base},
	} {
		h.Browser = "Chrome"
		if err := store.InsertHit(h); err != nil {
			t.Fatalf("InsertHit %d: %v", i, err)
		}
	}
	if err := store.Summarize(today); err != nil {
		t.Fatalf("Summarize: %v", err)
	}

	stats, err := store.QueryStats(today, today.Add(24*time.Hour), QueryOptions{})
	if err != nil {
		t.Fatalf("QueryStats: %v", err)
	}
	byPath := map[string]PathCount{}
	for _, p := range stats.ByPath {
		byPath[p.Path] = p
	}

	pricing, ok := byPath["/pricing"]
	if !ok {
		t.Fatalf("ByPath missing /pricing: %+v", stats.ByPath)
	}
	// The snake_case rollup columns must reach the struct — untagged fields
	// scan as zero and the dashboard shows 0s / 0s instead of the real values.
	if pricing.AvgTimeOnPage != 5000 {
		t.Errorf("/pricing AvgTimeOnPage = %d, want 5000", pricing.AvgTimeOnPage)
	}
	if pricing.BounceRate != 0 {
		t.Errorf("/pricing BounceRate = %.1f, want 0", pricing.BounceRate)
	}

	about, ok := byPath["/about"]
	if !ok {
		t.Fatalf("ByPath missing /about: %+v", stats.ByPath)
	}
	if about.AvgTimeOnPage != 2000 {
		t.Errorf("/about AvgTimeOnPage = %d, want 2000", about.AvgTimeOnPage)
	}
	if about.BounceRate != 100 {
		t.Errorf("/about BounceRate = %.1f, want 100", about.BounceRate)
	}
}

func TestResponseTimeRollup(t *testing.T) {
	store := testStore(t)

	today := time.Now().UTC().Truncate(24 * time.Hour)
	base := today.Add(time.Hour).UnixMilli()

	// /slow: three handler hits at 300/300/300ms; /fast: one at 20ms.
	// A beacon-only hit (response_time 0) must not drag a path's average down.
	for i, h := range []Hit{
		{ID: "s1", Path: "/slow", VisitorID: "v1", ResponseTime: 300, CreatedAt: base},
		{ID: "s2", Path: "/slow", VisitorID: "v1", ResponseTime: 300, CreatedAt: base + 1000},
		{ID: "s3", Path: "/slow", VisitorID: "v1", ResponseTime: 300, CreatedAt: base + 2000},
		{ID: "f1", Path: "/fast", VisitorID: "v2", ResponseTime: 20, CreatedAt: base},
		{ID: "b1", Path: "/fast", VisitorID: "v3", ResponseTime: 0, CreatedAt: base},
	} {
		if err := store.InsertHit(h); err != nil {
			t.Fatalf("InsertHit %d: %v", i, err)
		}
	}
	if err := store.Summarize(today); err != nil {
		t.Fatalf("Summarize: %v", err)
	}

	stats, err := store.QueryStats(today, today.Add(24*time.Hour), QueryOptions{})
	if err != nil {
		t.Fatalf("QueryStats: %v", err)
	}
	byPath := map[string]PathCount{}
	for _, p := range stats.ByPath {
		byPath[p.Path] = p
	}
	if got := byPath["/slow"].AvgResponseTime; got != 300 {
		t.Errorf("/slow AvgResponseTime = %d, want 300", got)
	}
	// The 0ms beacon row is excluded from the mean, so /fast stays at 20.
	if got := byPath["/fast"].AvgResponseTime; got != 20 {
		t.Errorf("/fast AvgResponseTime = %d, want 20 (beacon-only row must not dilute)", got)
	}
	// Headline totals read raw hits and cover the same rows.
	if stats.AvgResponseTime != 230 {
		t.Errorf("AvgResponseTime = %d, want 230 (mean of 300,300,300,20)", stats.AvgResponseTime)
	}
}
