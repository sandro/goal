package goal

import (
	"crypto/sha1"
	_ "embed"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

//go:embed web/coup.bundle.js
var coupBundle []byte

//go:embed web/dashboard.html
var dashboardHTML []byte

//go:embed web/dashboard.js
var dashboardJS []byte

//go:embed web/dashboard.css
var dashboardCSS []byte

// countries.json is a simplified Natural Earth 110m country outline keyed by
// ISO 3166-1 alpha-2 (same code the geo database stores), drawn as the map
// behind the country breakdown. Public domain (Natural Earth).
//
//go:embed web/countries.json
var countriesJSON []byte

// DashboardMux returns a ServeMux serving the dashboard UI at basePath. The
// consumer chooses the mount path — the mux claims nothing at "/", so it can
// be embedded under an existing app without colliding with the app's root.
// No auth — protect it yourself (e.g. requireToken in ComposeMux).
//
// basePath is normalized: a leading "/" is added if missing and a trailing
// "/" is stripped, so "dashboard", "/dashboard" and "/dashboard/" all mean
// the same mount. Use "/" for a root mount.
//
// assetsDir is an optional dev-mode override. When non-empty, the dashboard
// web assets (dashboard.html/js/css, coup.bundle.js) are read
// from that directory on each request instead of the go:embed'd copies, so
// edits are visible without a rebuild. In production leave it empty to serve
// the embedded assets.
//
// Routes (basePath is "/dashboard" in the examples):
//
//	GET /dashboard           → dashboard.html (asset links rewritten to basePath)
//	GET /dashboard/{file}    → one of app.js, app.css, coup.js; 404 for anything else
func DashboardMux(basePath string, assetsDir ...string) *http.ServeMux {
	base := normalizeBasePath(basePath)
	assets := ""
	if len(assetsDir) > 0 {
		assets = assetsDir[0]
	}

	// load returns the embedded copy, or the on-disk override when assetsDir
	// is set (dev mode). Disk reads are cheap and uncached — the point of the
	// override is to see edits immediately, so files are read per request.
	load := func(name string, embedded []byte) []byte {
		if assets == "" {
			return embedded
		}
		if b, err := os.ReadFile(filepath.Join(assets, name)); err == nil {
			return b
		}
		return embedded // missing override: fall back to the embed
	}

	// A root mount cannot use "GET /" for the page (that pattern matches every
	// path) nor "/" + "/{file}" for the assets, so the two patterns and the
	// asset URL prefix are derived once here.
	pagePattern, assetPattern, assetPrefix := "GET "+base, "GET "+base+"/{file}", base+"/"
	if base == "/" {
		pagePattern, assetPattern, assetPrefix = "GET /{$}", "GET /{file}", "/"
	}

	// The embedded HTML links to assets with absolute /dashboard/ paths;
	// rewrite them to the actual mount point so the page works wherever it
	// is served. When basePath == "/dashboard" the replace is a no-op.
	rewrite := func(html []byte) []byte {
		if base == "/dashboard" {
			return html
		}
		return []byte(strings.ReplaceAll(string(html), "/dashboard/", assetPrefix))
	}

	mux := http.NewServeMux()

	mux.HandleFunc(pagePattern, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(rewrite(load("dashboard.html", dashboardHTML)))
	})

	// Static dashboard assets. {file} is the Go 1.22+ path wildcard; we map
	// only the known files and 404 everything else.
	static := map[string]struct {
		file        string
		embedded    []byte
		contentType string
	}{
		"app.js":         {"dashboard.js", dashboardJS, "application/javascript"},
		"app.css":        {"dashboard.css", dashboardCSS, "text/css"},
		"coup.js":        {"coup.bundle.js", coupBundle, "application/javascript"},
		"countries.json": {"countries.json", countriesJSON, "application/json"},
	}
	mux.HandleFunc(assetPattern, func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("file")
		asset, ok := static[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		content := asset.embedded
		if assets != "" {
			if b, err := os.ReadFile(filepath.Join(assets, asset.file)); err == nil {
				content = b
			}
		}
		// Content-addressed ETag: a new bundle changes the tag, so a browser
		// refetches after an upgrade; unchanged content returns 304.
		etag := fmt.Sprintf(`"%x"`, sha1.Sum(content))
		w.Header().Set("Content-Type", asset.contentType)
		// no-cache, not max-age: these files are embedded at build time with
		// no version in the URL, so a long TTL leaves browsers stuck on stale
		// bundles after an upgrade. Revalidate each load against the ETag.
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", etag)
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(content)
	})

	return mux
}

// normalizeBasePath makes basePath a well-formed mount prefix: guaranteed
// leading "/", no trailing "/". Returns "/" for "" or "/".
func normalizeBasePath(basePath string) string {
	base := strings.TrimRight(basePath, "/")
	if base == "" {
		return "/"
	}
	if !strings.HasPrefix(base, "/") {
		base = "/" + base
	}
	return base
}

// ComposeMux combines the collector mux (beacon + stats API + goal.js) and
// the dashboard mux into a single ServeMux for a self-hosted server. The
// collector takes /api/* and /goal.js; the dashboard takes {basePath}/* and
// "/" redirects to it (the self-host owns the root). The dashboard must have
// been built with the same basePath.
//
// token, when non-empty, protects the dashboard and the stats endpoints with
// HTTP Basic auth (token as password). The beacon endpoint /api/hit stays
// public — it's the collector.
func ComposeMux(collector, dashboard *http.ServeMux, token, basePath string) *http.ServeMux {
	top := http.NewServeMux()
	// Collector routes: exact-match the API paths and the beacon snippet.
	top.Handle("POST /api/hit", collector)
	top.Handle("GET /api/stats", requireToken(token, collector))
	top.Handle("GET /api/timeseries", requireToken(token, collector))
	top.Handle("GET /goal.js", collector)
	// Dashboard routes. "/" redirects to the dashboard for standalone hosts.
	// "GET /{$}" is the exact-match form: a bare "GET /" is a subtree pattern
	// and would catch the dashboard itself, redirecting it to itself forever.
	base := normalizeBasePath(basePath)
	if base != "/" {
		top.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, base, http.StatusFound)
		})
	}
	top.Handle("/", requireToken(token, dashboard))
	return top
}
