package goal

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

// TestFlushOnBatchThreshold verifies the "min" half of batch-or-timeout:
// once the queue crosses half its capacity, sendHit wakes the flusher and the
// hits land in the DB immediately, without waiting for the persist ticker
// (which testStart sets to an hour — so only the wake can flush here).
func TestFlushOnBatchThreshold(t *testing.T) {
	testStart(t)

	const n = 500 // exactly HitBufferSize/2, the flush threshold
	for i := 0; i < n; i++ {
		sendHit(hitQueue, Hit{ID: fmt.Sprintf("th-%d", i), Path: "/"})
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		var c struct {
			Num int64 `db:"num"`
		}
		if err := pool.Get(&c, `SELECT count(*) as num FROM hits`); err != nil {
			t.Fatalf("Get: %v", err)
		}
		if c.Num == n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("threshold flush never fired: %d of %d hits in DB", c.Num, n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(hitQueue) != 0 {
		t.Errorf("hitQueue still has %d hits after flush", len(hitQueue))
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

// The wrapper must forward the optional interfaces (Flusher, Hijacker,
// Pusher, ReaderFrom) or handlers that type-assert them — SSE, websockets,
// HTTP/2 push — break behind the middleware.
func TestGoalHttpWriterForwardsOptionalInterfaces(t *testing.T) {
	// A ResponseWriter that supports Flusher and ReaderFrom but nothing else.
	special := &specialResponseWriter{header: http.Header{}}
	ww := &GoalHttpWriter{
		ResponseWriter: special,
		Request:        httptest.NewRequest("GET", "/", nil),
	}

	asIface := interface{}(ww)
	if _, ok := asIface.(http.Flusher); !ok {
		t.Error("GoalHttpWriter does not implement http.Flusher")
	}
	if _, ok := asIface.(http.Hijacker); !ok {
		t.Error("GoalHttpWriter does not implement http.Hijacker")
	}
	if _, ok := asIface.(http.Pusher); !ok {
		t.Error("GoalHttpWriter does not implement http.Pusher")
	}
	if _, ok := asIface.(io.ReaderFrom); !ok {
		t.Error("GoalHttpWriter does not implement io.ReaderFrom")
	}

	// Flush should reach the underlying writer.
	ww.Flush()
	if !special.flushed {
		t.Error("Flush did not reach underlying ResponseWriter")
	}

	// ReaderFrom should use the underlying optimized path.
	n, err := ww.ReadFrom(strings.NewReader("hello"))
	if err != nil || n != 5 || !special.readFromCalled {
		t.Errorf("ReadFrom = (%d, %v), readFromCalled=%v; want (5, nil, true)", n, err, special.readFromCalled)
	}
}

type specialResponseWriter struct {
	header         http.Header
	flushed        bool
	readFromCalled bool
}

func (s *specialResponseWriter) Header() http.Header         { return s.header }
func (s *specialResponseWriter) Write(b []byte) (int, error) { return len(b), nil }
func (s *specialResponseWriter) WriteHeader(int)             {}
func (s *specialResponseWriter) Flush()                      { s.flushed = true }
func (s *specialResponseWriter) ReadFrom(r io.Reader) (int64, error) {
	s.readFromCalled = true
	return io.Copy(io.Discard, r)
}
