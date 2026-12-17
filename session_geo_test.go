package goal

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sandro/go-sqlite-lite/slite"
)

// The sliding session cookie: first request mints an id, a later request
// within the window reuses it, and every response refreshes the Max-Age so
// the session lives as long as the visitor keeps browsing.
func TestMiddlewareSlidingSessionCookie(t *testing.T) {
	testStart(t)

	handler := GoalMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))

	var sid string
	var maxAge int
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookieName {
			sid, maxAge = c.Value, c.MaxAge
		}
	}
	if sid == "" {
		t.Fatal("middleware did not set the session cookie")
	}
	if maxAge != SessionCookieMaxAge {
		t.Errorf("session cookie Max-Age = %d, want %d (sliding window)", maxAge, SessionCookieMaxAge)
	}

	// A follow-up request carrying the cookie keeps the same id and refreshes it.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("GET", "/next", nil)
	req2.AddCookie(&http.Cookie{Name: SessionCookieName, Value: sid})
	handler.ServeHTTP(rec2, req2)
	var sid2 string
	for _, c := range rec2.Result().Cookies() {
		if c.Name == SessionCookieName {
			sid2 = c.Value
		}
	}
	if sid2 != sid {
		t.Errorf("session cookie changed within the window: %q → %q", sid, sid2)
	}
}

// The beacon prefers the server's session cookie over the id goal.js minted:
// the cookie is the id the middleware refreshed, the client one is a fallback
// for static hosts with no middleware.
func TestBeaconPrefersServerSessionCookie(t *testing.T) {
	store := testStore(t)
	mux := NewCollectorMux(CollectorConfig{Store: store, Sites: newSiteRegistry()})

	body := `{"path":"/","session_id":"from-js"}`
	req := httptest.NewRequest("POST", "/api/hit", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh) Chrome/120.0.0.0")
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: "from-cookie"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("beacon status = %d, want 204", rec.Code)
	}

	sid := storedSessionID(t, store)
	if sid != "from-cookie" {
		t.Errorf("stored session_id = %q, want from-cookie", sid)
	}
}

// A static host has no middleware cookie: the id goal.js minted is stored and
// echoed back as a cookie so later beacons reuse it.
func TestBeaconAcceptsClientSessionID(t *testing.T) {
	store := testStore(t)
	mux := NewCollectorMux(CollectorConfig{Store: store, Sites: newSiteRegistry()})

	body := `{"path":"/","session_id":"from-js"}`
	req := httptest.NewRequest("POST", "/api/hit", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh) Chrome/120.0.0.0")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	sid := storedSessionID(t, store)
	if sid != "from-js" {
		t.Errorf("stored session_id = %q, want from-js", sid)
	}
	var cookie string
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookieName {
			cookie = c.Value
		}
	}
	if cookie != "from-js" {
		t.Errorf("response session cookie = %q, want from-js", cookie)
	}
}

// Without -geoip the instance has no geo reader and every country is "". A
// path that cannot be opened is an error at startup, not a silent no-op.
func TestGeoDisabledAndBadPath(t *testing.T) {
	if got := (&geoDB{}).lookup("8.8.8.8"); got != "" {
		t.Errorf("nil geo lookup = %q, want empty", got)
	}
	if _, err := openGeoDB(t.TempDir() + "/nope.mmdb"); err == nil {
		t.Error("openGeoDB(missing file) = nil error, want failure")
	}
	req := httptest.NewRequest("GET", "/", nil)
	if got := (&Instance{}).countryFor(req); got != "" {
		t.Errorf("countryFor without geo = %q, want empty", got)
	}
}

func TestSessionWindowMatchesCookie(t *testing.T) {
	// The rollup derives sessions with bounceWindowMs from the hit stream and
	// the cookie uses SessionCookieMaxAge; they must describe the same window
	// or the two session counts disagree.
	if bounceWindowMs != sessionWindowMs {
		t.Errorf("bounceWindowMs = %d, sessionWindowMs = %d — must match", bounceWindowMs, sessionWindowMs)
	}
	if time.Duration(bounceWindowMs)*time.Millisecond != SessionCookieMaxAge*time.Second {
		t.Errorf("bounceWindowMs = %dms, want %ds", bounceWindowMs, SessionCookieMaxAge)
	}
}

// storedSessionID reads the one hit's session_id. slite's Get only scans into
// a struct, so this uses Query with an explicit text read.
func storedSessionID(t *testing.T, store *SQLiteStore) string {
	t.Helper()
	var sid string
	err := store.pool.Query(`SELECT session_id FROM hits LIMIT 1`, func(row *slite.Row) error {
		sid = row.Text("session_id")
		return nil
	})
	if err != nil {
		t.Fatalf("read session_id: %v", err)
	}
	return sid
}

// The middleware sets extra.SessionID; Record must carry it into the Hit that
// lands in the queue, or every server-side hit stores an empty session and the
// rollup's session derivation has nothing to work with.
func TestMiddlewareRecordCarriesSessionID(t *testing.T) {
	testStart(t)
	drainHits()

	handler := GoalMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))

	var cookieSID string
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookieName {
			cookieSID = c.Value
		}
	}
	if cookieSID == "" {
		t.Fatal("no session cookie set")
	}

	var queued int
	for len(defaultInst.hitQueue) > 0 {
		h := <-defaultInst.hitQueue
		queued++
		if h.SessionID != cookieSID {
			t.Errorf("queued hit SessionID = %q, want the cookie's %q", h.SessionID, cookieSID)
		}
	}
	if queued == 0 {
		t.Fatal("middleware recorded no hit")
	}
}
