package goal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestBeaconPostJSON(t *testing.T) {
	store := testStore(t)

	mux := NewCollectorMux(CollectorConfig{
		Store:  store,
		Sites:  newSiteRegistry(),
		Secure: false,
	})

	body := `{"hit_id":"beacon-1","path":"/about","title":"About","width":1920,"height":1080,"time_on_page":5000,"device_pixel_ratio":2}`
	req := httptest.NewRequest("POST", "/api/hit", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/120.0.0.0")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Errorf("beacon status = %d, want 204", rec.Code)
	}

	// Verify the hit was stored.
	stats, err := store.QueryStats(time.Now().Add(-time.Hour), time.Now().Add(time.Hour), QueryOptions{})
	if err != nil {
		t.Fatalf("QueryStats: %v", err)
	}
	if stats.TotalHits != 1 {
		t.Errorf("TotalHits = %d, want 1 (beacon not stored?)", stats.TotalHits)
	}
}

func TestBeaconPostForm(t *testing.T) {
	store := testStore(t)

	mux := NewCollectorMux(CollectorConfig{
		Store: store,
		Sites: newSiteRegistry(),
	})

	form := "hit_id=beacon-2&path=/&title=Home&width=375&height=812&time_on_page=2000&device_pixel_ratio=3"
	req := httptest.NewRequest("POST", "/api/hit", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 17_2) Safari/605.1.15")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Errorf("beacon status = %d, want 204", rec.Code)
	}
}

func TestBeaconNewVisitorCookie(t *testing.T) {
	store := testStore(t)

	mux := NewCollectorMux(CollectorConfig{
		Store:  store,
		Sites:  newSiteRegistry(),
		Secure: false,
	})

	body := `{"hit_id":"beacon-3","path":"/"}`
	req := httptest.NewRequest("POST", "/api/hit", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 Chrome/120")

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	// New visitor → _goal_vid cookie should be set.
	var found bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == VisitorCookieName && c.Value != "" {
			found = true
		}
	}
	if !found {
		t.Error("_goal_vid cookie not set for new visitor")
	}
}

func TestBeaconMethodNotAllowed(t *testing.T) {
	store := testStore(t)
	mux := NewCollectorMux(CollectorConfig{Store: store})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/hit", nil)
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /api/hit status = %d, want 405", rec.Code)
	}
}

func TestStatsEndpoint(t *testing.T) {
	store := testStore(t)

	now := time.Now().UTC()
	nowMs := now.UnixMilli()
	for i := 0; i < 5; i++ {
		store.InsertHit(Hit{
			ID:        "stats-" + string(rune('a'+i)),
			Path:      "/",
			VisitorID: "v1",
			Browser:   "Chrome",
			OS:        "Mac",
			Width:     1920,
			Height:    1080,
			CreatedAt: nowMs,
		})
	}

	mux := NewCollectorMux(CollectorConfig{Store: store})

	start := now.Add(-time.Hour).Format(time.RFC3339)
	end := now.Add(time.Hour).Format(time.RFC3339)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/stats?start="+start+"&end="+end, nil)
	mux.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("/api/stats status = %d, want 200", rec.Code)
	}

	var stats Stats
	if err := json.Unmarshal(rec.Body.Bytes(), &stats); err != nil {
		t.Fatalf("json decode: %v", err)
	}
	if stats.TotalHits != 5 {
		t.Errorf("TotalHits = %d, want 5", stats.TotalHits)
	}
}

func TestStatsEndpointDefaultRange(t *testing.T) {
	store := testStore(t)

	mux := NewCollectorMux(CollectorConfig{Store: store})

	// No start/end → defaults to last 7 days.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/stats", nil)
	mux.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Errorf("/api/stats (default) status = %d, want 200", rec.Code)
	}
}

func TestTimeseriesEndpoint(t *testing.T) {
	store := testStore(t)

	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		store.InsertHit(Hit{
			ID:        "ts-" + string(rune('a'+i)),
			Path:      "/",
			VisitorID: "v1",
			CreatedAt: now.UnixMilli(),
		})
	}

	mux := NewCollectorMux(CollectorConfig{Store: store})

	start := now.Add(-time.Hour).Format(time.RFC3339)
	end := now.Add(time.Hour).Format(time.RFC3339)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/timeseries?start="+start+"&end="+end, nil)
	mux.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("/api/timeseries status = %d, want 200", rec.Code)
	}

	var ts TimeseriesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &ts); err != nil {
		t.Fatalf("json decode: %v", err)
	}
	if len(ts.Points) == 0 {
		t.Error("expected at least 1 timeseries point")
	}
	// Range <= 36h → hourly buckets.
	if ts.Bucket != "hour" {
		t.Errorf("bucket = %q, want hour (range <= 36h)", ts.Bucket)
	}
}

func TestTimeseriesDailyForLongRange(t *testing.T) {
	store := testStore(t)
	mux := NewCollectorMux(CollectorConfig{Store: store})

	// 7-day range → daily buckets.
	now := time.Now().UTC()
	start := now.Add(-7 * 24 * time.Hour).Format(time.RFC3339)
	end := now.Format(time.RFC3339)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/timeseries?start="+start+"&end="+end, nil)
	mux.ServeHTTP(rec, req)

	var ts TimeseriesResponse
	json.Unmarshal(rec.Body.Bytes(), &ts)
	if ts.Bucket != "day" {
		t.Errorf("bucket = %q, want day (range > 36h)", ts.Bucket)
	}
}

func TestTimeseriesMethodNotAllowed(t *testing.T) {
	store := testStore(t)
	mux := NewCollectorMux(CollectorConfig{Store: store})

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/timeseries", nil)
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /api/timeseries status = %d, want 405", rec.Code)
	}
}

func TestRateLimiter(t *testing.T) {
	rl := newRateLimiter(1, 3) // 1 req/s, burst 3

	// First 3 should pass (burst).
	for i := 0; i < 3; i++ {
		if !rl.allow("1.2.3.4") {
			t.Errorf("request %d: expected allow (burst)", i)
		}
	}

	// 4th should be blocked (burst exhausted).
	if rl.allow("1.2.3.4") {
		t.Error("request 4: expected block (burst exhausted)")
	}

	// Different IP should still be allowed.
	if !rl.allow("5.6.7.8") {
		t.Error("different IP: expected allow")
	}
}

func TestRateLimiterRefill(t *testing.T) {
	rl := newRateLimiter(100, 2) // 100 req/s, burst 2

	// Exhaust burst.
	rl.allow("9.9.9.9")
	rl.allow("9.9.9.9")
	if rl.allow("9.9.9.9") {
		t.Error("expected block after exhausting burst")
	}

	// Wait for refill.
	time.Sleep(50 * time.Millisecond)

	// Should be refilled (100 req/s × 0.05s = 5 tokens).
	if !rl.allow("9.9.9.9") {
		t.Error("expected allow after refill")
	}
}

// TestBeaconRoutesThroughQueue verifies that when the collector is Start()ed,
// beacon hits batch through the same buffered queue as middleware hits rather
// than inserting synchronously — that's what gives beacons one-fsync-per-
// flush and consistent flush-time timestamps.
func TestBeaconRoutesThroughQueue(t *testing.T) {
	testStart(t)

	mux := NewCollectorMux(CollectorConfig{}) // no direct Store: queue is the path
	body := `{"hit_id":"beacon-queue-1","path":"/","title":"Q"}`
	req := httptest.NewRequest("POST", "/api/hit", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("beacon status = %d, want 204", rec.Code)
	}
	if len(defaultInst.hitQueue) != 1 {
		t.Fatalf("hitQueue len = %d, want 1 (beacon should batch through queue)", len(defaultInst.hitQueue))
	}

	// Flush and confirm the hit lands.
	defaultInst.persistHits()
	var c struct {
		Num int64 `db:"num"`
	}
	if err := defaultInst.pool.Get(&c, `SELECT count(*) as num FROM hits WHERE id = 'beacon-queue-1'`); err != nil {
		t.Fatalf("Get: %v", err)
	}
	if c.Num != 1 {
		t.Errorf("stored hits = %d, want 1", c.Num)
	}
}

func TestPreflight(t *testing.T) {
	mux := NewCollectorMux(CollectorConfig{})
	req := httptest.NewRequest("OPTIONS", "/api/hit", nil)
	req.Header.Set("Origin", "https://example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://example.com" {
		t.Errorf("ACAO = %q, want origin echo", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Methods"); got != "POST, OPTIONS" {
		t.Errorf("ACAM = %q, want POST, OPTIONS", got)
	}

	// Allowlisted origins are rejected on the preflight too.
	mux = NewCollectorMux(CollectorConfig{OriginAllowlist: map[string]bool{"https://good.example": true}})
	req = httptest.NewRequest("OPTIONS", "/api/hit", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("disallowed origin preflight status = %d, want 403", rec.Code)
	}
}

func TestParseBeaconForm(t *testing.T) {
	form := url.Values{
		"hit_id":             {"abc123"},
		"key":                {"site-key"},
		"title":              {"My Page"},
		"time_on_page":       {"42000"},
		"width":              {"1920"},
		"height":             {"1080"},
		"device_pixel_ratio": {"2"},
		"path":               {"/blog/post"},
		"query":              {"ref=newsletter"},
	}

	p := parseBeaconForm(form)
	if p.HitID != "abc123" || p.Key != "site-key" || p.Title != "My Page" || p.TimeOnPage != 42000 ||
		p.Width != 1920 || p.Height != 1080 || p.DevicePixelRatio != 2 ||
		p.Path != "/blog/post" || p.Query != "ref=newsletter" {
		t.Errorf("parseBeaconForm mismatch: %+v", p)
	}
}

func TestNewVisitorID(t *testing.T) {
	id1 := NewVisitorID()
	id2 := NewVisitorID()
	if id1 == "" || len(id1) != 32 {
		t.Errorf("NewVisitorID = %q (len %d), want 32-char hex", id1, len(id1))
	}
	if id1 == id2 {
		t.Error("NewVisitorID returned duplicate IDs")
	}
}

// TestMiddlewareBeaconCookieFlow verifies the end-to-end contract that goal.js
// relies on: the middleware sets the _goal_hit cookie, the beacon endpoint
// receives a hit with that hit_id, and a subsequent UpdateHit merges the
// browser-side data into the original server-side hit.
func TestMiddlewareBeaconCookieFlow(t *testing.T) {
	store := testStore(t)

	// Step 1: middleware sets the _goal_hit cookie (simulating a page load
	// through GoalMiddleware).
	mwHandler := GoalMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	mwRec := httptest.NewRecorder()
	mwReq := httptest.NewRequest("GET", "/blog/post", nil)
	mwReq.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/120.0.0.0")
	mwHandler.ServeHTTP(mwRec, mwReq)

	// Extract the hit_id from the cookie.
	var hitID string
	for _, c := range mwRec.Result().Cookies() {
		if c.Name == "_goal_hit" {
			hitID = c.Value
		}
	}
	if hitID == "" {
		t.Fatal("middleware did not set _goal_hit cookie")
	}

	// Step 2: the JS beacon POSTs to /api/hit with the hit_id + browser data.
	// Simulate the cookie being sent back (goal.js reads document.cookie).
	collectorMux := NewCollectorMux(CollectorConfig{
		Store:  store,
		Sites:  newSiteRegistry(),
		Secure: false,
	})
	beaconBody := "hit_id=" + hitID + "&title=My+Blog+Post&time_on_page=25000&width=1920&height=1080&device_pixel_ratio=2&path=/blog/post"
	beaconReq := httptest.NewRequest("POST", "/api/hit", strings.NewReader(beaconBody))
	beaconReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	beaconReq.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/120.0.0.0")
	beaconReq.AddCookie(&http.Cookie{Name: "_goal_hit", Value: hitID})

	beaconRec := httptest.NewRecorder()
	collectorMux.ServeHTTP(beaconRec, beaconReq)
	if beaconRec.Code != http.StatusNoContent {
		t.Fatalf("beacon POST status = %d, want 204", beaconRec.Code)
	}

	// Step 3: verify the hit was stored with both server-side and browser-side data.
	stats, err := store.QueryStats(time.Now().Add(-time.Hour), time.Now().Add(time.Hour), QueryOptions{})
	if err != nil {
		t.Fatalf("QueryStats: %v", err)
	}
	if stats.TotalHits != 1 {
		t.Fatalf("TotalHits = %d, want 1 (beacon hit not stored)", stats.TotalHits)
	}
	// ByPath comes from hits_summary (aggregated), so run Summarize to verify
	// the full pipeline: raw hit → summary table → ByPath.
	today := time.Now().UTC().Truncate(24 * time.Hour)
	if err := store.Summarize(today); err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	stats2, err := store.QueryStats(today, today.Add(24*time.Hour), QueryOptions{})
	if err != nil {
		t.Fatalf("QueryStats after summarize: %v", err)
	}
	if len(stats2.ByPath) == 0 {
		t.Fatal("ByPath still empty after Summarize — path not stored in raw hits")
	}
	if stats2.ByPath[0].Path != "/blog/post" {
		t.Errorf("ByPath[0].Path = %q, want /blog/post", stats2.ByPath[0].Path)
	}
}

// The dashboard's bot toggle and delta arrows are driven entirely by these two
// query params; an older dashboard that omits them must keep the old behavior.
func TestStatsEndpointQueryParams(t *testing.T) {
	store := testStore(t)

	today := time.Now().UTC().Truncate(24 * time.Hour)
	nowMs := today.Add(time.Hour).UnixMilli()
	for i := 0; i < 4; i++ {
		store.InsertHit(Hit{ID: fmt.Sprintf("h-%d", i), Path: "/", VisitorID: "v1", CreatedAt: nowMs})
	}
	store.InsertHit(Hit{ID: "b-0", Path: "/", VisitorID: "bot", IsBot: true, CreatedAt: nowMs})

	mux := NewCollectorMux(CollectorConfig{Store: store})
	start := today.Format(time.RFC3339)
	end := today.Add(24 * time.Hour).Format(time.RFC3339)

	get := func(qs string) Stats {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/api/stats?start="+start+"&end="+end+qs, nil)
		mux.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		var s Stats
		if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return s
	}

	all := get("")
	if all.TotalHits != 5 {
		t.Errorf("default TotalHits = %d, want 5 (bots included)", all.TotalHits)
	}
	if all.Prev == nil {
		t.Error("default Prev is nil, want the previous window")
	}

	humans := get("&exclude_bots=true")
	if humans.TotalHits != 4 {
		t.Errorf("exclude_bots TotalHits = %d, want 4", humans.TotalHits)
	}
	if humans.BotHits != 1 {
		t.Errorf("exclude_bots BotHits = %d, want 1", humans.BotHits)
	}
}

// With RetentionDays set, the previous window may already be deleted. The
// endpoint must not report it as a traffic collapse.
func TestStatsEndpointOmitsPurgedPrev(t *testing.T) {
	store := testStore(t)

	inst := &Instance{}
	inst.Config.RetentionDays = 1
	store.InsertHit(Hit{ID: "h-0", Path: "/", VisitorID: "v1", CreatedAt: time.Now().UnixMilli()})

	mux := NewCollectorMux(CollectorConfig{Store: store, Instance: inst})

	now := time.Now().UTC()
	start := now.Add(-7 * 24 * time.Hour).Format(time.RFC3339)
	end := now.Format(time.RFC3339)

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/stats?start="+start+"&end="+end, nil))

	var s Stats
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if s.Prev != nil {
		t.Errorf("Prev = %+v, want nil: previous window is older than RetentionDays", s.Prev)
	}
}

// DashboardMux must cope with the default (empty) mount path: ServerConfig
// leaves DashboardPath at zero unless the caller sets it, and "GET " is not a
// valid ServeMux pattern — it panicked at boot.
func TestDashboardMuxDefaultPath(t *testing.T) {
	for _, in := range []string{"", "/", "dashboard", "/dashboard", "/dashboard/"} {
		if got := normalizeBasePath(in); got == "" || got[0] != '/' {
			t.Errorf("normalizeBasePath(%q) = %q, want a leading slash", in, got)
		}
	}
	if got := normalizeBasePath(""); got != "/" {
		t.Errorf("normalizeBasePath(\"\") = %q, want \"/\"", got)
	}
	if got := normalizeBasePath("/dashboard/"); got != "/dashboard" {
		t.Errorf("normalizeBasePath(\"/dashboard/\") = %q, want \"/dashboard\"", got)
	}

	// The mux itself must register without panicking for the default path.
	mux := DashboardMux("")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 {
		t.Errorf("GET / on a root-mounted dashboard = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("Content-Type = %q, want html", ct)
	}

	// And a dashboard built at one mount must not advertise the old grit asset.
	rec2 := httptest.NewRecorder()
	DashboardMux("/dashboard").ServeHTTP(rec2, httptest.NewRequest("GET", "/dashboard/grit.css", nil))
	if rec2.Code != 404 {
		t.Errorf("GET /dashboard/grit.css = %d, want 404 (grit was removed)", rec2.Code)
	}
}

// ComposeMux registers the "/" → dashboard redirect. A bare "GET /" is a
// subtree pattern in Go 1.22+ ServeMux and matched the dashboard route too,
// so /dashboard redirected to itself until the browser gave up.
func TestComposeMuxRedirectsToDashboardOnce(t *testing.T) {
	store := testStore(t)
	collector := NewCollectorMux(CollectorConfig{Store: store})
	top := ComposeMux(collector, DashboardMux("/dashboard"), "", "/dashboard")

	rec := httptest.NewRecorder()
	top.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/dashboard" {
		t.Errorf("GET / = %d → %q, want 302 → /dashboard", rec.Code, rec.Header().Get("Location"))
	}

	rec = httptest.NewRecorder()
	top.ServeHTTP(rec, httptest.NewRequest("GET", "/dashboard", nil))
	if rec.Code != 200 {
		t.Errorf("GET /dashboard = %d, want 200 (must not redirect to itself)", rec.Code)
	}
}

// dashboard.js imports from the vendored coup bundle, and the dashboard is
// routed by coup's Router. Vendoring an older bundle than the one the JS was
// written against fails at module load in the browser — a blank page with no
// Go-side symptom — so check every imported name is actually exported.
func TestDashboardJSImportsAreExportedByCoupBundle(t *testing.T) {
	m := regexp.MustCompile(`import\s*\{([^}]*)\}\s*from\s*'\./coup\.js'`).FindSubmatch(dashboardJS)
	if m == nil {
		t.Fatal("dashboard.js: no import from './coup.js' found")
	}

	// The bundle is minified ESM: `export{X as Name, ...}` with local aliases.
	em := regexp.MustCompile(`export\{([^}]*)\}`).FindSubmatch(coupBundle)
	if em == nil {
		t.Fatal("coup.bundle.js: no export{...} list found")
	}
	exported := map[string]bool{}
	for _, part := range strings.Split(string(em[1]), ",") {
		fields := strings.Fields(part) // "Name" or "local as Name"
		exported[fields[len(fields)-1]] = true
	}

	for _, name := range strings.Split(string(m[1]), ",") {
		name = strings.TrimSpace(name)
		if name != "" && !exported[name] {
			t.Errorf("dashboard.js imports %q, which coup.bundle.js does not export — vendor a newer coup bundle", name)
		}
	}

	if !exported["Router"] {
		t.Error("coup.bundle.js does not export Router; the dashboard's hash routing needs it")
	}
}
