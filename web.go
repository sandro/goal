package goal

import (
	"crypto/rand"
	"crypto/subtle"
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

// VisitorCookieMaxAge is the lifetime of the visitor cookie (1 year).
const VisitorCookieMaxAge = 60 * 60 * 24 * 365 // 1 year

// SessionCookieName is the sliding session cookie. A visitor keeps the same
// session id for as long as they keep browsing within SessionCookieMaxAge of
// their last hit; a gap longer than that starts a new session.
const SessionCookieName = "_goal_sid"

// SessionCookieMaxAge is the inactivity gap that ends a session (30 minutes).
const SessionCookieMaxAge = 30 * 60

// sessionWindowMs is SessionCookieMaxAge in milliseconds, for SQL.
const sessionWindowMs = SessionCookieMaxAge * 1000

// NewVisitorID generates a random opaque ID for a visitor. It does not encode
// any PII — it's a random hex string stored in a cookie and the DB.
func NewVisitorID() string { return randomID() }

// NewSessionID generates a random opaque id for a session.
func NewSessionID() string { return randomID() }

func randomID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(buf[:])
}

// SetSessionCookie sets or refreshes the sliding session cookie. Called on
// every recorded request: the Max-Age restarts each time, so the cookie lives
// exactly as long as the visitor keeps browsing.
func SetSessionCookie(w http.ResponseWriter, sessionID string, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:   SessionCookieName,
		Value:  sessionID,
		Path:   "/",
		MaxAge: SessionCookieMaxAge,
		// Readable by goal.js: a cross-origin beacon cannot rely on the cookie
		// travelling with it, so the snippet echoes the id in the payload.
		HttpOnly: false,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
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
		MaxAge:   VisitorCookieMaxAge,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	}
	http.SetCookie(w, c)
}

// BeaconPayload is the JSON/form body sent by goal.js via navigator.sendBeacon.
type BeaconPayload struct {
	HitID            string `json:"hit_id"`
	Key              string `json:"key"` // site API key (body, never the URL)
	Title            string `json:"title"`
	TimeOnPage       int64  `json:"time_on_page"`
	Width            int    `json:"width"`
	Height           int    `json:"height"`
	DevicePixelRatio int    `json:"device_pixel_ratio"`
	Path             string `json:"path"`
	Query            string `json:"query"`
	SessionID        string `json:"session_id"`
	// IsBot is the headless-browser signal computed by goal.js (window
	// automation globals, navigator.webdriver). The server ORs it into the
	// result of its own UA/IP-range check: a request that carries a normal UA
	// but runs in headless Chrome is still a bot.
	IsBot bool `json:"is_bot"`
}

// CollectorConfig configures the beacon collector handler.
type CollectorConfig struct {
	Store  Store
	Sites  *siteRegistry
	Secure bool // set Secure flag on cookies (true in production behind HTTPS)
	// OriginAllowlist, if non-nil, restricts which Origin headers are
	// accepted. Empty/nil means accept all (suitable for self-host dev).
	OriginAllowlist map[string]bool
	// Instance is the collector the beacon hits are queued to. Nil means the
	// package-level default instance (DefaultInstance); when it hasn't been
	// Start()ed either, hits fall back to direct Store inserts.
	Instance *Instance
	// RetentionDays mirrors Instance.Config.RetentionDays. When zero it is
	// read from Instance, so a caller that sets it at Start gets the correct
	// answer without repeating it here.
	RetentionDays int
}

// rateLimiter is a simple per-IP token bucket stub. It prevents a single IP
// from flooding the collector. The hosted version will replace this with a
// Redis-backed limiter; the interface (allow(ip) bool) stays the same.
type rateLimiter struct {
	mu        sync.Mutex
	buckets   map[string]*tokenBucket
	rate      int       // tokens per second
	burst     int       // max bucket size
	lastSweep time.Time // last time idle buckets were evicted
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
	now := time.Now()
	// Evict buckets idle for over an hour so spoofed or churned IPs can't
	// grow the map without bound.
	if now.Sub(rl.lastSweep) > time.Hour {
		for k, b := range rl.buckets {
			if now.Sub(b.last) > time.Hour {
				delete(rl.buckets, k)
			}
		}
		rl.lastSweep = now
	}
	b, ok := rl.buckets[ip]
	if !ok {
		b = &tokenBucket{tokens: rl.burst, last: now}
		rl.buckets[ip] = b
	}
	// Refill based on elapsed time.
	elapsed := now.Sub(b.last).Seconds()
	b.tokens += int(elapsed * float64(rl.rate))
	if b.tokens > rl.burst {
		b.tokens = rl.burst
	}
	b.last = now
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
	if cfg.RetentionDays == 0 && cfg.Instance != nil {
		cfg.RetentionDays = cfg.Instance.Config.RetentionDays
	}

	mux.HandleFunc("/api/hit", func(w http.ResponseWriter, r *http.Request) {
		inst := cfg.Instance
		if inst == nil {
			inst = defaultInst
		}
		// CORS preflight: browsers ask before a cross-origin beacon carrying
		// custom headers (X-Goal-Key). Answer 204 with allowed methods instead
		// of a 405, and enforce the allowlist on the preflight too.
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
			w.Header().Set("Access-Control-Max-Age", "86400")
			w.Header().Add("Vary", "Origin, Access-Control-Request-Method")
			if origin := r.Header.Get("Origin"); origin != "" {
				if cfg.OriginAllowlist != nil && !cfg.OriginAllowlist[origin] {
					http.Error(w, "origin not allowed", http.StatusForbidden)
					return
				}
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Add("Vary", "Origin")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		ip := inst.parseIP(r)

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
			// Vary so shared caches don't serve one origin's ACAO to another.
			w.Header().Add("Vary", "Origin")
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

		// API key: from the POST body (goal.js) so it stays out of access
		// logs and Referer headers, falling back to header and query for
		// backward compat. (r.Form already merges body + query params, so
		// the body value wins.)
		apiKey := payload.Key
		if apiKey == "" {
			apiKey = r.Header.Get("X-Goal-Key")
		}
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

		// Session ID: the sliding cookie the middleware set wins (it is the
		// server's own id and is refreshed on every page request). A static
		// host without the middleware has no cookie, so the id goal.js minted
		// is accepted instead, and stored in a cookie so later beacons reuse it.
		sessionID := ""
		if c, err := r.Cookie(SessionCookieName); err == nil && c.Value != "" {
			sessionID = truncate(c.Value, maxIDLen)
		} else if payload.SessionID != "" {
			sessionID = truncate(payload.SessionID, maxIDLen)
		}
		newSession := sessionID == ""
		if newSession {
			sessionID = NewSessionID()
		}

		// Build the hit. The server-side fields (IP, UA, browser, OS,
		// referer) come from the request; the browser-side fields
		// (title, time_on_page, viewport) come from the payload. All
		// client-supplied fields are capped so a hostile beacon can't
		// store unbounded junk.
		hit := Hit{
			ID:               truncate(payload.HitID, 64),
			Path:             truncate(payload.Path, maxPathLen),
			Query:            inst.cleanQuery(payload.Query),
			Title:            truncate(payload.Title, maxTitleLen),
			VisitorID:        visitorID,
			SessionID:        sessionID,
			IP:               inst.ipFor(r),
			Referer:          inst.cleanReferer(r.Header.Get("Referer")),
			UserAgent:        truncate(r.UserAgent(), 512),
			Browser:          parseBrowser(r),
			OS:               parseOS(r),
			Country:          inst.countryFor(r),
			TimeOnPage:       clampInt64(payload.TimeOnPage, 0, 86400000), // max 24h
			Width:            clampInt(payload.Width, 0, 100000),
			Height:           clampInt(payload.Height, 0, 100000),
			DevicePixelRatio: clampInt(payload.DevicePixelRatio, 0, 8),
			IsBot:            isbot.Is(botResult(r, inst.clientIP(r))) || payload.IsBot,
			CreatedAt:        time.Now().UnixMilli(),
		}
		if hit.ID == "" {
			hit.ID = GenHitID()
		}
		if hit.DevicePixelRatio == 0 {
			hit.DevicePixelRatio = 1
		}

		// Route through the same buffered queue as middleware hits so beacons
		// batch into the flusher's single transaction (one fsync per flush)
		// and get consistent flush-time timestamps. When the collector hasn't
		// been Start()ed (tests, embedded use), fall back to a direct insert.
		if inst.hitQueue != nil {
			inst.sendHit(inst.hitQueue, hit)
		} else if cfg.Store != nil {
			if err := cfg.Store.InsertHit(hit); err != nil {
				log.Println("goal: beacon insert error:", err)
				// Don't 500 — the beacon is fire-and-forget from the
				// browser; a 5xx just clutters the console.
			}
		}

		// Set the visitor cookie if this is a new visitor; always refresh the
		// session cookie so it slides forward with activity.
		if isNewVisitor {
			SetVisitorCookie(w, visitorID, cfg.Secure)
		}
		SetSessionCookie(w, sessionID, cfg.Secure)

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

		opts := queryOptionsFrom(r)
		if cfg.RetentionDays > 0 {
			opts.RawHitsPurgedBefore = time.Now().AddDate(0, 0, -cfg.RetentionDays)
		}

		stats, err := cfg.Store.QueryStats(start, end, opts)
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

		points, err := cfg.Store.QueryTimeseries(start, end, bucket, queryOptionsFrom(r))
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

// queryOptionsFrom reads the shared query parameters of /api/stats and
// /api/timeseries. exclude_bots defaults to off so an older dashboard keeps
// working; the dashboard sends it explicitly.
func queryOptionsFrom(r *http.Request) QueryOptions {
	q := r.URL.Query()
	excludeBots, _ := strconv.ParseBool(q.Get("exclude_bots"))
	return QueryOptions{Path: q.Get("path"), ExcludeBots: excludeBots}
}

// parseBeaconForm reads the goal.js URLSearchParams payload into a BeaconPayload.
func parseBeaconForm(form url.Values) BeaconPayload {
	return BeaconPayload{
		HitID:            form.Get("hit_id"),
		Key:              form.Get("key"),
		Title:            form.Get("title"),
		TimeOnPage:       parseInt64(form.Get("time_on_page")),
		Width:            parseInt(form.Get("width")),
		Height:           parseInt(form.Get("height")),
		DevicePixelRatio: parseInt(form.Get("device_pixel_ratio")),
		Path:             form.Get("path"),
		Query:            form.Get("query"),
		SessionID:        form.Get("session_id"),
		IsBot:            form.Get("is_bot") == "1",
	}
}

func parseInt64(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func parseInt(s string) int {
	return int(parseInt64(s))
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampInt64(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// requireToken wraps next with HTTP Basic auth (any username, token as the
// password). An empty token disables auth. The dashboard's JS fetches /api/*
// same-origin, so after the browser's first 401→login prompt the cached
// Basic credentials are attached to those fetches automatically.
func requireToken(token string, next http.Handler) http.Handler {
	if token == "" {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pass, ok := r.BasicAuth()
		if !ok || subtle.ConstantTimeCompare([]byte(pass), []byte(token)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="goal", charset="UTF-8"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}
