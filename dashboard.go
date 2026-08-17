package goal

import (
	_ "embed"
	"crypto/sha1"
	"fmt"
	"net/http"
)

//go:embed web/coup.bundle.js
var coupBundle []byte

//go:embed web/grit.min.css
var gritCSS []byte

//go:embed web/dashboard.html
var dashboardHTML []byte

//go:embed web/dashboard.js
var dashboardJS []byte

//go:embed web/dashboard.css
var dashboardCSS []byte

// DashboardMux returns a ServeMux serving the self-hosted dashboard UI.
// No auth — intended for single-user self-host behind a proxy/firewall.
//
// Routes:
//
//	GET /         → redirect to /dashboard
//	GET /dashboard       → dashboard.html
//	GET /dashboard/app.js  → dashboard.js (coup app)
//	GET /dashboard/app.css → dashboard.css
//	GET /dashboard/coup.js → coup.bundle.js
//	GET /dashboard/grit.css → grit.min.css
func DashboardMux() *http.ServeMux {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
	})

	mux.HandleFunc("GET /dashboard", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(dashboardHTML)
	})

	serveStatic := func(path string, content []byte, contentType string) {
		etag := fmt.Sprintf(`"%x"`, sha1.Sum(content)) // content-addressed: new bundle → new ETag → browser refetches
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", contentType)
			// no-cache, not max-age: these files are embedded at build time
			// with no version in the URL, so a long TTL leaves browsers
			// stuck on stale bundles after an upgrade. Revalidate each load
			// against the ETag; unchanged content returns 304.
			w.Header().Set("Cache-Control", "no-cache")
			w.Header().Set("ETag", etag)
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = w.Write(content)
		})
	}

	serveStatic("/dashboard/app.js", dashboardJS, "application/javascript")
	serveStatic("/dashboard/app.css", dashboardCSS, "text/css")
	serveStatic("/dashboard/coup.js", coupBundle, "application/javascript")
	serveStatic("/dashboard/grit.css", gritCSS, "text/css")

	return mux
}

// ComposeMux combines the collector mux (beacon + stats API + goal.js) and
// the dashboard mux into a single ServeMux. The collector takes /api/* and
// /goal.js; the dashboard takes / and /dashboard/*. This is the single mux
// a self-hosted server serves.
//
// token, when non-empty, protects the dashboard and the stats endpoints with
// HTTP Basic auth (token as password). The beacon endpoint /api/hit stays
// public — it's the collector.
func ComposeMux(collector, dashboard *http.ServeMux, token string) *http.ServeMux {
	top := http.NewServeMux()
	// Collector routes: exact-match the API paths and the beacon snippet.
	top.Handle("POST /api/hit", collector)
	top.Handle("GET /api/stats", requireToken(token, collector))
	top.Handle("GET /api/timeseries", requireToken(token, collector))
	top.Handle("GET /goal.js", collector)
	// Dashboard routes.
	top.Handle("/", requireToken(token, dashboard))
	return top
}
