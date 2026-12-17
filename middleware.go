package goal

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"
)

// GoalHttpWriter wraps http.ResponseWriter and records a hit exactly once:
// on the first Write or WriteHeader call, whichever comes first. Subsequent
// writes pass through without recording. This prevents duplicate hits for
// chunked/streaming responses that call Write many times.
type GoalHttpWriter struct {
	http.ResponseWriter
	Request     *http.Request
	startAt     time.Time
	RecordExtra RecordExtra
	// Inst is the instance the hit is recorded to. Nil means the package-
	// level default instance (DefaultInstance).
	Inst       *Instance
	recordOnce sync.Once
}

// record resolves the target instance and records the hit exactly once.
func (o *GoalHttpWriter) record() {
	inst := o.Inst
	if inst == nil {
		inst = defaultInst
	}
	o.RecordExtra.ResponseTime = time.Since(o.startAt).Milliseconds()
	inst.Record(o.Request, o.RecordExtra)
}

func (o *GoalHttpWriter) WriteHeader(code int) {
	o.recordOnce.Do(func() {
		o.record()
	})
	o.ResponseWriter.WriteHeader(code)
}

func (o *GoalHttpWriter) Write(p []byte) (int, error) {
	o.recordOnce.Do(func() {
		o.record()
	})
	return o.ResponseWriter.Write(p)
}

// Flush forwards http.Flusher (SSE, streaming). Handlers that type-assert
// w.(http.Flusher) would otherwise break behind the wrapper.
func (o *GoalHttpWriter) Flush() {
	if f, ok := o.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack forwards http.Hijacker (WebSockets).
func (o *GoalHttpWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := o.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("goal: underlying ResponseWriter does not support hijacking")
}

// Push forwards http.Pusher (HTTP/2 server push).
func (o *GoalHttpWriter) Push(target string, opts *http.PushOptions) error {
	if p, ok := o.ResponseWriter.(http.Pusher); ok {
		return p.Push(target, opts)
	}
	return http.ErrNotSupported
}

// ReadFrom forwards io.ReaderFrom so io.Copy can use sendfile/optimized paths
// instead of falling back to a buffered copy.
func (o *GoalHttpWriter) ReadFrom(r io.Reader) (int64, error) {
	if rf, ok := o.ResponseWriter.(io.ReaderFrom); ok {
		o.recordOnce.Do(func() {
			o.record()
		})
		return rf.ReadFrom(r)
	}
	return io.Copy(struct{ io.Writer }{o.ResponseWriter}, r)
}

type GoalMiddlewareConfig struct {
	Next      func(r *http.Request) bool
	VisitorID func(r *http.Request) string
	// Secure sets the Secure flag on cookies. Set when serving behind HTTPS.
	Secure bool
	// Instance is the collector the hits are recorded to. Nil means the
	// package-level default instance (DefaultInstance).
	Instance *Instance
}

var GoalMiddlewareConfigDefault = GoalMiddlewareConfig{
	Next:      nil,
	VisitorID: nil,
}

func goalMiddlewareConfigDefault(config ...GoalMiddlewareConfig) GoalMiddlewareConfig {
	if len(config) < 1 {
		return GoalMiddlewareConfigDefault
	}
	return config[0]
}

// GoalMiddleware records a hit exactly once per request, on the first Write
// or WriteHeader. The hit_id is exposed three ways for the JS beacon:
//   - request context (keyed by the instance's GoalIDKey) for server-side handlers
//   - X-Goal-Hit response header
//   - _goal_hit short-lived cookie (read by goal.js, since JS can't read
//     navigation response headers directly)
func GoalMiddleware(config ...GoalMiddlewareConfig) func(http.Handler) http.Handler {
	cfg := goalMiddlewareConfigDefault(config...)
	inst := cfg.Instance
	if inst == nil {
		inst = defaultInst
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cfg.Next != nil && cfg.Next(r) {
				next.ServeHTTP(w, r)
				return
			}
			hitID := GenHitID()
			extra := RecordExtra{HitID: hitID}

			// Session: a sliding 30-minute cookie. The same id is reused for
			// every page view within the window; the Max-Age restarts on each
			// response, so the cookie expires only after 30 idle minutes.
			// goal.js echoes the id in its beacon, which is what makes the
			// session id available to the collector when the beacon arrives
			// from a different origin (where the cookie would not be sent).
			sessionID := ""
			if c, err := r.Cookie(SessionCookieName); err == nil {
				sessionID = c.Value
			}
			if sessionID == "" {
				sessionID = NewSessionID()
			}
			extra.SessionID = sessionID
			SetSessionCookie(w, sessionID, cfg.Secure)

			if cfg.VisitorID != nil {
				extra.VisitorID = cfg.VisitorID(r)
			} else {
				// Persist a visitor cookie so server-side-only tracking (no
				// goal.js beacon) still gets unique visitors. First visit
				// sets the cookie; subsequent visits reuse it.
				visitorID := ""
				if c, err := r.Cookie(VisitorCookieName); err == nil {
					visitorID = c.Value
				}
				if visitorID == "" {
					visitorID = NewVisitorID()
					http.SetCookie(w, &http.Cookie{
						Name:     VisitorCookieName,
						Value:    visitorID,
						Path:     "/",
						MaxAge:   VisitorCookieMaxAge,
						HttpOnly: true,
						Secure:   cfg.Secure,
						SameSite: http.SameSiteLaxMode,
					})
				}
				extra.VisitorID = visitorID
			}
			ww := GoalHttpWriter{
				ResponseWriter: w,
				Request:        r,
				startAt:        time.Now(),
				RecordExtra:    extra,
				Inst:           inst,
			}
			// Expose the hit_id to the handler via context.
			ctx := context.WithValue(r.Context(), inst.Config.GoalIDKey, hitID)
			// Expose via response header (visible to fetch/XHR; navigation
			// headers aren't readable by JS, so we also set a cookie).
			w.Header().Set("X-Goal-Hit", hitID)
			// Short-lived cookie so goal.js (loaded on the same page) can
			// read the hit_id. HttpOnly=false since JS needs to read it.
			http.SetCookie(w, &http.Cookie{
				Name:     "_goal_hit",
				Value:    hitID,
				Path:     "/",
				MaxAge:   60, // 1 minute — just long enough for the beacon script
				HttpOnly: false,
				Secure:   cfg.Secure,
				SameSite: http.SameSiteLaxMode,
			})
			next.ServeHTTP(&ww, r.WithContext(ctx))
		})
	}
}
