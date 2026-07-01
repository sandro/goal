package goal

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"zgo.at/isbot"
)

// VisitorCookieName is the cookie name used to persist a visitor ID across
// sessions. Set via SetVisitorCookie on the beacon response.
const VisitorCookieName = "_goal_vid"
const visitorCookieMaxAge = 60 * 60 * 24 * 365 // 1 year

// NewVisitorID generates a random opaque ID for a visitor. It does not encode
// any PII — it's a random hex string stored in a cookie and the DB.
func NewVisitorID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(buf[:])
}

// SetVisitorCookie sets the persistent visitor cookie on the response. The
// value is the visitor ID; the cookie is SameSite=Lax, Secure (in production),
// HttpOnly (the JS beacon reads it server-side, not client-side), and lasts
// 1 year.
func SetVisitorCookie(w http.ResponseWriter, visitorID string, secure bool) {
	c := &http.Cookie{
		Name:     VisitorCookieName,
		Value:    visitorID,
		Path:     "/",
		MaxAge:   visitorCookieMaxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	}
	http.SetCookie(w, c)
}

// BeaconPayload is the JSON/form body sent by goal.js via navigator.sendBeacon.
type BeaconPayload struct {
	HitID            string `json:"hit_id"`
	Title            string `json:"title"`
	TimeOnPage       int64  `json:"time_on_page"`
	Width            int    `json:"width"`
	Height           int    `json:"height"`
	DevicePixelRatio int    `json:"device_pixel_ratio"`
	Path             string `json:"path"`
	Query            string `json:"query"`
}

// CollectorConfig configures the beacon collector handler.
type CollectorConfig struct {
	Store    Store
	Sites    *siteRegistry
	Secure   bool // set Secure flag on cookies (true in production behind HTTPS)
	// OriginAllowlist, if non-nil, restricts which Origin headers are
	// accepted. Empty/nil means accept all (suitable for self-host dev).
	OriginAllowlist map[string]bool
}

// rateLimiter is a simple per-IP token bucket stub. It prevents a single IP
// from flooding the collector. The hosted version will replace this with a
// Redis-backed limiter; the interface (allow(ip) bool) stays the same.
type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	rate    int           // tokens per second
	burst   int            // max bucket size
}

type tokenBucket struct {
	tokens int
	last   time.Time
}

func newRateLimiter(rate, burst int) *rateLimiter {
	return &rateLimiter{
		buckets: make(map[string]*tokenBucket),
		rate:    rate,
		burst:   burst,
	}
}

func (rl *rateLimiter) allow(ip string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	b, ok := rl.buckets[ip]
	if !ok {
		b = &tokenBucket{tokens: rl.burst, last: time.Now()}
		rl.buckets[ip] = b
	}
	// Refill based on elapsed time.
	elapsed := time.Since(b.last).Seconds()
	b.tokens += int(elapsed * float64(rl.rate))
	if b.tokens > rl.burst {
		b.tokens = rl.burst
	}
	b.last = time.Now()
	if b.tokens <= 0 {
		return false
	}
	b.tokens--
	return true
}

// NewCollectorMux returns a ServeMux with the beacon endpoint wired up.
// Routes:
//
//	POST /api/hit   — collector beacon (from goal.js)
//	GET  /api/stats — dashboard stats JSON
//	GET  /goal.js   — serves the embedded goal.js snippet
func NewCollectorMux(cfg CollectorConfig) *http.ServeMux {
	mux := http.NewServeMux()
	limiter := newRateLimiter(10, 20) // 10 req/s per IP, burst 20

	mux.HandleFunc("/api/hit", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		ip := parseIP(r)

		// Rate limit per IP.
		if !limiter.allow(ip) {
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}

		// CORS: the beacon is sent cross-origin from the customer's site.
		// sendBeacon uses the origin, so we echo it back if allowed.
		origin := r.Header.Get("Origin")
		if origin != "" {
			if cfg.OriginAllowlist != nil && !cfg.OriginAllowlist[origin] {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}

		// API key from header or query param. The JS snippet sets
		// X-Goal-Key (or ?key= for GET fallback).
		apiKey := r.Header.Get("X-Goal-Key")
		if apiKey == "" {
			apiKey = r.URL.Query().Get("key")
		}
		siteID := ""
		if cfg.Sites != nil {
			siteID = cfg.Sites.Lookup(apiKey)
			if siteID == "" {
				// In self-host mode with no registry configured, accept
				// all beacons. In hosted mode this is the auth gate.
				// TODO: enforce strictly in hosted mode.
			}
		}
		_ = siteID // used in hosted mode for tenancy

		// Visitor ID: from cookie, or generate a new one.
		visitorID := ""
		if c, err := r.Cookie(VisitorCookieName); err == nil && c.Value != "" {
			visitorID = c.Value
		}
		isNewVisitor := visitorID == ""
		if isNewVisitor {
			visitorID = NewVisitorID()
		}

		// Parse beacon payload. sendBeacon sends as text/plain with
		// URLSearchParams body (form-encoded) or application/json.
		var payload BeaconPayload
		ct := r.Header.Get("Content-Type")
		if strings.Contains(ct, "application/json") {
			body, err := io.ReadAll(io.LimitReader(r.Body, 1<<14)) // 16KB cap
			if err != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			if err := json.Unmarshal(body, &payload); err != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
		} else {
			// Form-encoded (URLSearchParams from goal.js)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			payload = parseBeaconForm(r.Form)
		}

		// Build the hit. The server-side fields (IP, UA, browser, OS,
		// referer) come from the request; the browser-side fields
		// (title, time_on_page, viewport) come from the payload.
		hit := Hit{
			ID:               payload.HitID,
			Path:             payload.Path,
			Query:            payload.Query,
			Title:            payload.Title,
			VisitorID:        visitorID,
			IP:               ip,
			Referer:          r.Header.Get("Referer"),
			UserAgent:        r.UserAgent(),
			Browser:          parseBrowser(r),
			OS:               parseOS(r),
			TimeOnPage:       payload.TimeOnPage,
			Width:            payload.Width,
			Height:           payload.Height,
			DevicePixelRatio: payload.DevicePixelRatio,
			IsBot:            isbot.Is(isbot.Bot(r)),
			CreatedAt:        time.Now().UnixMilli(),
		}
		if hit.ID == "" {
			hit.ID = GenHitID()
		}
		if hit.DevicePixelRatio == 0 {
			hit.DevicePixelRatio = 1
		}

		// Insert directly via the store. The beacon endpoint writes
		// synchronously (single hit, low volume per request) rather than
		// going through the buffered queue. The middleware path (server-
		// side recording) uses the queue since it's on every request.
		if cfg.Store != nil {
			if err := cfg.Store.InsertHit(hit); err != nil {
				log.Println("goal: beacon insert error:", err)
				// Don't 500 — the beacon is fire-and-forget from the
				// browser; a 5xx just clutters the console.
			}
		}

		// Set the visitor cookie if this is a new visitor.
		if isNewVisitor {
			SetVisitorCookie(w, visitorID, cfg.Secure)
		}

		w.WriteHeader(http.StatusNoContent)
	})

	mux.HandleFunc("/api/stats", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if cfg.Store == nil {
			http.Error(w, "store not configured", http.StatusInternalServerError)
			return
		}

		now := time.Now().UTC()
		// Default: last 7 days.
		end := now
		start := end.AddDate(0, 0, -7)

		if s := r.URL.Query().Get("start"); s != "" {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				start = t
			}
		}
		if e := r.URL.Query().Get("end"); e != "" {
			if t, err := time.Parse(time.RFC3339, e); err == nil {
				end = t
			}
		}

		path := r.URL.Query().Get("path")

		stats, err := cfg.Store.QueryStats(start, end, path)
		if err != nil {
			log.Println("goal: stats query error:", err)
			http.Error(w, "stats query failed", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if err := json.NewEncoder(w).Encode(stats); err != nil {
			log.Println("goal: stats encode error:", err)
		}
	})

	mux.HandleFunc("/api/timeseries", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if cfg.Store == nil {
			http.Error(w, "store not configured", http.StatusInternalServerError)
			return
		}

		now := time.Now().UTC()
		end := now
		start := end.AddDate(0, 0, -7)

		if s := r.URL.Query().Get("start"); s != "" {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				start = t
			}
		}
		if e := r.URL.Query().Get("end"); e != "" {
			if t, err := time.Parse(time.RFC3339, e); err == nil {
				end = t
			}
		}

		// Hourly buckets for short ranges, daily for longer ones.
		bucket := "day"
		if end.Sub(start) <= 36*time.Hour {
			bucket = "hour"
		}

		path := r.URL.Query().Get("path")

		points, err := cfg.Store.QueryTimeseries(start, end, bucket, path)
		if err != nil {
			log.Println("goal: timeseries query error:", err)
			http.Error(w, "timeseries query failed", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if err := json.NewEncoder(w).Encode(TimeseriesResponse{Bucket: bucket, Points: points}); err != nil {
			log.Println("goal: timeseries encode error:", err)
		}
	})

	// Serve the embedded goal.js snippet.
	mux.HandleFunc("/goal.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = io.WriteString(w, GoalJS)
	})

	return mux
}

// parseBeaconForm reads the goal.js URLSearchParams payload into a BeaconPayload.
func parseBeaconForm(form url.Values) BeaconPayload {
	return BeaconPayload{
		HitID:            form.Get("hit_id"),
		Title:            form.Get("title"),
		TimeOnPage:       parseInt64(form.Get("time_on_page")),
		Width:            parseInt(form.Get("width")),
		Height:           parseInt(form.Get("height")),
		DevicePixelRatio: parseInt(form.Get("device_pixel_ratio")),
		Path:             form.Get("path"),
		Query:            form.Get("query"),
	}
}

func parseInt64(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func parseInt(s string) int {
	return int(parseInt64(s))
}