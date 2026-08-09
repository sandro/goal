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

	start := now.Add(-time.Hour)
	end := now.Add(time.Hour)
	stats, err := store.QueryStats(start, end, "")
	if err != nil {
		t.Fatalf("QueryStats: %v", err)
	}

	if stats.TotalHits != 10 {
		t.Errorf("TotalHits = %d, want 10", stats.TotalHits)
	}
	if stats.UniqueVisitors != 5 {
		t.Errorf("UniqueVisitors = %d, want 5", stats.UniqueVisitors)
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

	stats, _ := store.QueryStats(now.Add(-time.Hour), now.Add(time.Hour), "")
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

	// Daily bucket for a 7-day range.
	start := now.Add(-7 * 24 * time.Hour)
	end := now.Add(time.Hour)
	points, err := store.QueryTimeseries(start, end, "day", "")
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
	points, err = store.QueryTimeseries(now.Add(-24*time.Hour), now.Add(time.Hour), "hour", "")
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
	stats1, err := store.QueryStats(today, today.Add(24*time.Hour), "")
	if err != nil {
		t.Fatalf("QueryStats (1st): %v", err)
	}

	// Second summarize — should replace, not duplicate.
	if err := store.Summarize(today); err != nil {
		t.Fatalf("Summarize (2nd): %v", err)
	}

	stats2, err := store.QueryStats(today, today.Add(24*time.Hour), "")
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
	all, err := store.QueryStats(now.Add(-time.Hour), now.Add(time.Hour), "")
	if err != nil {
		t.Fatal(err)
	}
	if all.TotalHits != 10 {
		t.Errorf("unfiltered TotalHits = %d, want 10", all.TotalHits)
	}

	// Filter to /about: 6 hits, all Firefox, all Mobile.
	about, err := store.QueryStats(now.Add(-time.Hour), now.Add(time.Hour), "/about")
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
	points, err := store.QueryTimeseries(now.Add(-time.Hour), now.Add(time.Hour), "hour", "")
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
	points, err = store.QueryTimeseries(now.Add(-time.Hour), now.Add(time.Hour), "hour", "/a")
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
