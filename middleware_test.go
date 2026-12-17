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
	if defaultInst.started {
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
		if defaultInst.pool != nil {
			defaultInst.pool.Close()
		}
	})
}

func drainHits() {
	for len(defaultInst.hitQueue) > 0 {
		<-defaultInst.hitQueue
	}
}

// TestMultipleInstances verifies two collectors can run in one process with
// independent queues, pools, and databases — the multi-tenant prerequisite
// the Instance refactor exists for.
func TestMultipleInstances(t *testing.T) {
	dir := t.TempDir()
	a := &Instance{}
	b := &Instance{}
	start := func(inst *Instance, name string) {
		t.Helper()
		if err := inst.Start(Configuration{
			HitBufferSize:   100,
			PersistInterval: time.Hour, // don't flush in the background
			DBPath:          dir + "/" + name + ".sqlite3",
			GoalIDKey:       "hitID",
		}); err != nil {
			t.Fatalf("%s.Start: %v", name, err)
		}
	}
	start(a, "a")
	start(b, "b")
	t.Cleanup(func() { a.Stop(); b.Stop() })

	// Independent queues: a hit on each lands in its own instance's queue.
	a.Record(httptest.NewRequest("GET", "/a", nil), RecordExtra{})
	b.Record(httptest.NewRequest("GET", "/b", nil), RecordExtra{})
	if len(a.hitQueue) != 1 || len(b.hitQueue) != 1 {
		t.Fatalf("queues: a=%d b=%d, want 1 each", len(a.hitQueue), len(b.hitQueue))
	}

	// Independent pools and databases: flush each and confirm the rows landed
	// in the right DB.
	a.persistHits()
	b.persistHits()
	var ca, cb struct {
		Num int64 `db:"num"`
	}
	if err := a.pool.Get(&ca, `SELECT count(*) as num FROM hits`); err != nil {
		t.Fatalf("a query: %v", err)
	}
	if err := b.pool.Get(&cb, `SELECT count(*) as num FROM hits`); err != nil {
		t.Fatalf("b query: %v", err)
	}
	if ca.Num != 1 || cb.Num != 1 {
		t.Errorf("row counts: a=%d b=%d, want 1,1", ca.Num, cb.Num)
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
		defaultInst.sendHit(defaultInst.hitQueue, Hit{ID: fmt.Sprintf("th-%d", i), Path: "/"})
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		var c struct {
			Num int64 `db:"num"`
		}
		if err := defaultInst.pool.Get(&c, `SELECT count(*) as num FROM hits`); err != nil {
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
	if len(defaultInst.hitQueue) != 0 {
		t.Errorf("hitQueue still has %d hits after flush", len(defaultInst.hitQueue))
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

	if got := len(defaultInst.hitQueue); got != 1 {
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

	if got := len(defaultInst.hitQueue); got != 1 {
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

	if got := len(defaultInst.hitQueue); got != 0 {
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

// Start fills in the fields a caller may leave zero. A zero PersistInterval
// used to panic time.NewTicker in the background poller.
func TestStartMergesDefaults(t *testing.T) {
	inst := &Instance{}
	if err := inst.Start(Configuration{
		DBPath: t.TempDir() + "/merge.sqlite3",
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() {
		inst.Stop()
		if inst.pool != nil {
			inst.pool.Close()
		}
	})
	if inst.Config.PersistInterval != DefaultConfig.PersistInterval {
		t.Errorf("PersistInterval = %v, want %v", inst.Config.PersistInterval, DefaultConfig.PersistInterval)
	}
	if inst.Config.HitBufferSize != DefaultConfig.HitBufferSize {
		t.Errorf("HitBufferSize = %d, want %d", inst.Config.HitBufferSize, DefaultConfig.HitBufferSize)
	}
	if inst.Config.GoalIDKey != DefaultConfig.GoalIDKey {
		t.Errorf("GoalIDKey = %q, want %q", inst.Config.GoalIDKey, DefaultConfig.GoalIDKey)
	}
	// Booleans are not merged: false is a deliberate choice.
	if inst.Config.StripSensitiveQuery {
		t.Error("StripSensitiveQuery = true, want false (explicitly zero)")
	}
}
