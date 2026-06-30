package goal

import (
	"context"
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
	recordOnce  sync.Once
}

func (o *GoalHttpWriter) WriteHeader(code int) {
	o.recordOnce.Do(func() {
		o.RecordExtra.ResponseTime = time.Since(o.startAt).Milliseconds()
		Record(o.Request, o.RecordExtra)
	})
	o.ResponseWriter.WriteHeader(code)
}

func (o *GoalHttpWriter) Write(p []byte) (int, error) {
	o.recordOnce.Do(func() {
		o.RecordExtra.ResponseTime = time.Since(o.startAt).Milliseconds()
		Record(o.Request, o.RecordExtra)
	})
	return o.ResponseWriter.Write(p)
}

type GoalMiddlewareConfig struct {
	Next      func(r *http.Request) bool
	VisitorID func(r *http.Request) string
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
//   - request context (keyed by Config.GoalIDKey) for server-side handlers
//   - X-Goal-Hit response header
//   - _goal_hit short-lived cookie (read by goal.js, since JS can't read
//     navigation response headers directly)
func GoalMiddleware(config ...GoalMiddlewareConfig) func(http.Handler) http.Handler {
	cfg := goalMiddlewareConfigDefault(config...)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cfg.Next != nil && cfg.Next(r) {
				next.ServeHTTP(w, r)
				return
			}
			hitID := GenHitID()
			extra := RecordExtra{HitID: hitID}
			if cfg.VisitorID != nil {
				extra.VisitorID = cfg.VisitorID(r)
			}
			ww := GoalHttpWriter{
				ResponseWriter: w,
				Request:         r,
				startAt:         time.Now(),
				RecordExtra:    extra,
			}
			// Expose the hit_id to the handler via context.
			ctx := context.WithValue(r.Context(), Config.GoalIDKey, hitID)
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
				SameSite: http.SameSiteLaxMode,
			})
			next.ServeHTTP(&ww, r.WithContext(ctx))
		})
	}
}
