package goal

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// testStart boots the collector with a long PersistInterval so the background
// flusher doesn't drain the hit queue during tests. Returns a cleanup func.
func testStart(t *testing.T) {
	t.Helper()
	if started {
		Stop()
	}
	if err := Start(Configuration{
		HitBufferSize:   1000,
		PersistInterval: time.Hour, // don't flush during test
		DBPath:          t.TempDir() + "/middleware.sqlite3",
		GoalIDKey:       "hitID",
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		Stop()
		if pool != nil {
			pool.Close()
		}
	})
}

func drainHits() {
	for len(hitQueue) > 0 {
		<-hitQueue
	}
}

func TestGoalMiddlewareSetsHeaderAndCookie(t *testing.T) {
	testStart(t)

	handler := GoalMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	handler.ServeHTTP(rec, req)

	if h := rec.Header().Get("X-Goal-Hit"); h == "" {
		t.Error("X-Goal-Hit header not set")
	}

	var found bool
	for _, c := range rec.Result().Cookies() {
		if c.Name == "_goal_hit" && c.Value != "" {
			found = true
		}
	}
	if !found {
		t.Error("_goal_hit cookie not set")
	}
}

func TestGoalMiddlewareRecordsOnce(t *testing.T) {
	testStart(t)
	drainHits()

	// Handler writes multiple chunks — middleware should only record once.
	handler := GoalMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.Write([]byte("chunk1"))
		w.Write([]byte("chunk2"))
		w.Write([]byte("chunk3"))
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	handler.ServeHTTP(rec, req)

	if got := len(hitQueue); got != 1 {
		t.Errorf("hitQueue len = %d, want 1 (recordOnce failed)", got)
	}
}

func TestGoalMiddlewareRecordsOnceOnWriteOnly(t *testing.T) {
	testStart(t)
	drainHits()

	// Handler doesn't call WriteHeader, only Write — should still record once.
	handler := GoalMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("hello"))
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	handler.ServeHTTP(rec, req)

	if got := len(hitQueue); got != 1 {
		t.Errorf("hitQueue len = %d, want 1", got)
	}
}

func TestGoalMiddlewareNextFilterSkipsRecording(t *testing.T) {
	testStart(t)
	drainHits()

	skipAll := func(r *http.Request) bool { return true }
	handler := GoalMiddleware(GoalMiddlewareConfig{Next: skipAll})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	handler.ServeHTTP(rec, req)

	if got := len(hitQueue); got != 0 {
		t.Errorf("hitQueue len = %d, want 0 (Next filter should skip)", got)
	}
	// Header should NOT be set when filtered.
	if h := rec.Header().Get("X-Goal-Hit"); h != "" {
		t.Error("X-Goal-Hit header set on filtered request")
	}
}

func TestGoalMiddlewarePassesThroughBody(t *testing.T) {
	testStart(t)

	handler := GoalMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("response body"))
	}))

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	handler.ServeHTTP(rec, req)

	if rec.Body.String() != "response body" {
		t.Errorf("body = %q, want %q", rec.Body.String(), "response body")
	}
}
