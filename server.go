package goal

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"time"
)

// ServerConfig configures a self-hosted goal Server.
type ServerConfig struct {
	// Addr is the listen address (e.g. ":8080"). Required.
	Addr string
	// DBPath is the SQLite database path. Defaults to "goal.sqlite3".
	DBPath string
	// Secure sets the Secure flag on cookies. Set to true when serving
	// behind HTTPS. Default false (dev/self-host without TLS).
	Secure bool
	// HitBufferSize is the channel buffer for the middleware-recorded hits.
	// Default 10000. When the buffer fills, request handlers block
	// (backpressure) until the flusher drains it — hits are never dropped.
	HitBufferSize int
	// PersistInterval is how often the background flusher writes buffered
	// hits to the store. Default 2s.
	PersistInterval time.Duration
	// Token, when non-empty, protects the dashboard and /api/stats with HTTP
	// Basic auth (token as the password). The beacon endpoint stays public.
	Token string
	// TrustProxy trusts X-Forwarded-For / X-Real-IP / True-Client-IP. Only
	// enable behind a reverse proxy you control.
	TrustProxy bool
	// HashIPs stores a daily-salted SHA-256 of visitor IPs instead of raw IPs.
	HashIPs bool
	// RetentionDays keeps raw hits for N days (0 = keep forever). Summary
	// tables are always kept.
	RetentionDays int
	// DashboardPath is the mount point for the dashboard UI (default
	// "/dashboard"). The collector, beacon and goal.js stay at their fixed
	// /api/* and /goal.js paths.
	DashboardPath string
	// GeoIPDB is the path to a MaxMind-format (MMDB) country database. Empty
	// disables country lookup.
	GeoIPDB string
	// AssetsDir, when set, serves the dashboard web assets from this
	// directory at runtime instead of the go:embed'd copies — dev only, so
	// dashboard edits don't need a rebuild. Leave empty in production.
	AssetsDir string
}

// DefaultServerConfig returns sensible defaults for a self-hosted server.
func DefaultServerConfig() ServerConfig {
	return ServerConfig{
		Addr:            ":8080",
		DBPath:          "goal.sqlite3",
		Secure:          false,
		HitBufferSize:   10000,
		PersistInterval: 2 * time.Second,
	}
}

// Server is a self-hosted goal analytics server. It runs the collector
// (beacon endpoint + background flusher + daily summarizer) and serves the
// dashboard UI from a single HTTP mux. The server owns its own Instance, so
// it never touches the package-level default instance.
type Server struct {
	cfg    ServerConfig
	store  Store
	httpd  *http.Server
	sites  *siteRegistry
	stopCh chan struct{}
	inst   *Instance
}

// NewServer creates a Server from the given config. It does not start
// anything — call Start to boot.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Addr == "" {
		cfg.Addr = ":8080"
	}
	if cfg.DBPath == "" {
		cfg.DBPath = "goal.sqlite3"
	}
	if cfg.HitBufferSize == 0 {
		cfg.HitBufferSize = 10000
	}
	if cfg.PersistInterval == 0 {
		cfg.PersistInterval = 2 * time.Second
	}
	if cfg.DashboardPath == "" {
		cfg.DashboardPath = "/dashboard"
	}

	store, err := NewSQLiteStore(cfg.DBPath, 5)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	sites := newSiteRegistry() // empty: self-host accepts all beacons

	return &Server{
		cfg:    cfg,
		store:  store,
		sites:  sites,
		stopCh: make(chan struct{}),
		inst:   &Instance{},
	}, nil
}

// Start boots the collector (migrations, background flusher/summarizer) and
// the HTTP server. It returns immediately; the HTTP server runs in a
// goroutine. Call Stop for a graceful shutdown.
func (s *Server) Start() error {
	// Boot the server's own instance (migrations, queues, poller,
	// summarizer). Its pool is shared with the store via the same DBPath.
	if err := s.inst.Start(Configuration{
		HitBufferSize:       s.cfg.HitBufferSize,
		PersistInterval:     s.cfg.PersistInterval,
		DBPath:              s.cfg.DBPath,
		GoalIDKey:           "hitID",
		TrustProxy:          s.cfg.TrustProxy,
		HashIPs:             s.cfg.HashIPs,
		RetentionDays:       s.cfg.RetentionDays,
		StripSensitiveQuery: true,
		GeoIPDB:             s.cfg.GeoIPDB,
	}); err != nil {
		return err
	}

	// Build the collector mux (beacon + stats API + goal.js) wired to our
	// store and instance, and the dashboard mux, then compose them.
	collector := NewCollectorMux(CollectorConfig{
		Store:    s.store,
		Sites:    s.sites,
		Secure:   s.cfg.Secure,
		Instance: s.inst,
	})
	dashboard := DashboardMux(s.cfg.DashboardPath, s.cfg.AssetsDir)
	mux := ComposeMux(collector, dashboard, s.cfg.Token, s.cfg.DashboardPath)

	s.httpd = &http.Server{
		Addr:              s.cfg.Addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln := log.New(log.Writer(), "goal: ", log.LstdFlags)
	go func() {
		ln.Printf("listening on %s (dashboard at http://localhost%s%s)", s.cfg.Addr, s.cfg.Addr, s.cfg.DashboardPath)
		if err := s.httpd.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			ln.Println("HTTP server error:", err)
		}
		close(s.stopCh)
	}()

	return nil
}

// Stop gracefully shuts down the HTTP server and the collector. It gives
// in-flight requests up to 10s to finish, then cancels the collector
// (which flushes any buffered hits).
func (s *Server) Stop() {
	if s.httpd == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.httpd.Shutdown(ctx); err != nil {
		log.Println("goal: HTTP shutdown error:", err)
	}
	s.inst.Stop() // collector: cancel ctx → poll flushes, summarizer exits
	if err := s.store.Close(); err != nil {
		log.Println("goal: store close error:", err)
	}
}

// ServeURL returns the URL the server is listening on, for convenience.
func (s *Server) ServeURL() string {
	return fmt.Sprintf("http://localhost%s", s.cfg.Addr)
}
