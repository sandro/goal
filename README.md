# goal

Self-hosted web analytics. A Go middleware that records page views server-side, a JS beacon that captures browser-side data (viewport, time on page), and a built-in dashboard with time-series charts, breakdowns, and auto-refresh. All data stored in a single SQLite file.

## Quickstart

### Docker (recommended)

```bash
docker compose up -d
```

Dashboard: `http://localhost:8080/dashboard`

The SQLite database persists in a Docker volume (`goal-data`). To back it up, use the `sqlite3` CLI's online backup (WAL-safe — a plain file copy can lose the latest writes that still live in the `-wal` file):

```bash
docker exec $(docker compose ps -q goal) sh -c 'sqlite3 /data/goal.sqlite3 ".backup /data/backup.sqlite3"'
docker cp $(docker compose ps -q goal):/data/backup.sqlite3 ./backup.sqlite3
```

Or `VACUUM INTO '/data/backup.sqlite3'` from a `sqlite3` prompt. Litestream works too.

### Build from source

```bash
go build -o goal ./cmd/server
./goal -addr=:8080 -db=goal.sqlite3
```

### Local development

```bash
go run ./cmd/server -addr=:8080 -db=goal.sqlite3
```

## Flags

| Flag                | Default          | Description                                                           |
|---------------------|------------------|-----------------------------------------------------------------------|
| `-addr`             | `:8080`          | Listen address                                                        |
| `-db`               | `goal.sqlite3`   | SQLite database path                                                  |
| `-secure`           | `false`          | Set Secure flag on cookies (behind HTTPS)                             |
| `-token`            | *(empty)*        | Protect dashboard + stats API with HTTP Basic (token as password)     |
| `-trust-proxy`      | `false`          | Trust `X-Forwarded-For`/`X-Real-IP`/`True-Client-IP` — only behind your own reverse proxy |
| `-hash-ip`          | `false`          | Store daily-salted hashes of visitor IPs instead of raw IPs           |
| `-retention-days`   | `0`              | Delete raw hits older than N days (`0` = keep forever; summaries kept) |
| `-geoip`            | *(empty)*        | Path to a MaxMind-format (MMDB) country database; empty disables country lookup |

## Using the middleware in your Go app

The package-level API (`goal.Start`, `goal.Record`, `goal.GoalMiddleware`) operates on a single default collector — enough for one site per process:

```go
import "github.com/sandro/goal"

func main() {
    goal.Start(goal.DefaultConfig)
    defer goal.Stop()

    handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        w.Write([]byte("hello"))
    })

    // Wrap with GoalMiddleware to record server-side hits.
    http.ListenAndServe(":8080", goal.GoalMiddleware()(handler))
}
```

### Multiple collectors in one process (Instance API)

For multi-tenancy — one collector per site in a single binary — create an `Instance` per site. Each has its own config, database pool, hit queues, and background goroutines:

```go
import "github.com/sandro/goal"

func main() {
    sites := []goal.Configuration{
        {DBPath: "site-a.sqlite3", GoalIDKey: "hitID", StripSensitiveQuery: true},
        {DBPath: "site-b.sqlite3", GoalIDKey: "hitID", StripSensitiveQuery: true},
    }

    var instances []*goal.Instance
    for _, cfg := range sites {
        inst := &goal.Instance{}
        if err := inst.Start(cfg); err != nil {
            log.Fatal(err)
        }
        defer inst.Stop()
        instances = append(instances, inst)
    }

    // Middleware per instance; pass the instance so hits go to its queue.
    mux := http.NewServeMux()
    mux.Handle("/a/", goal.GoalMiddleware(goal.GoalMiddlewareConfig{
        Instance: instances[0],
    })(siteAHandler))
    mux.Handle("/b/", goal.GoalMiddleware(goal.GoalMiddlewareConfig{
        Instance: instances[1],
    })(siteBHandler))

    http.ListenAndServe(":8080", mux)
}
```

The beacon collector, middleware, and Fiber middleware each accept the instance via their config (`CollectorConfig.Instance`, `GoalMiddlewareConfig.Instance`, `FiberConfig.Instance`); nil means the package-level default. The self-hosted `Server` owns its own instance internally.

### Fiber apps

The Fiber middleware lives in a nested module so `gofiber` and `fasthttp` stay out of the root module's dependency graph:

```go
import (
    "github.com/gofiber/fiber/v2"
    goalfiber "github.com/sandro/goal/fiber"
)

app := fiber.New()
app.Use(goalfiber.NewFiberMiddleware(goalfiber.FiberConfig{}))
```

It is a separate module (`goal/fiber/` has its own go.mod); `go get github.com/sandro/goal/fiber` after both are published, or add a `replace` for local development.

The middleware sets an `X-Goal-Hit` response header and a short-lived `_goal_hit` cookie. The embedded `goal.js` beacon POSTs browser-side data (title, time on page, viewport) to `/api/hit` on `visibilitychange`/`pagehide`. The beacon also works standalone on static sites — if the middleware never set the cookie it generates its own hit ID, and sends a `_goal_vid` visitor cookie so uniques are counted across pages.

Add the beacon to your HTML:

```html
<script>window.goal = { url: "/api/hit" }</script>
<script src="/goal.js" defer></script>
```

For cross-origin collection (beacon from a different domain than the collector), set the API key and collector URL. The key is sent in the POST body, not the URL, so it never leaks into access logs or Referer headers:

```html
<script>window.goal = { key: "your-api-key", url: "https://collector.example.com/api/hit" }</script>
<script src="https://collector.example.com/goal.js" defer></script>
```

## Dashboard

The dashboard is at `/dashboard`. It shows:

- **Summary cards**: page views, unique visitors, sessions, avg time on page, avg server response, bounce rate — each with a delta against the previous equal-length window
- **Time-series chart**: hits over time (hourly from raw hits for short ranges, daily from the rollups for long)
- **Top pages**: most-viewed paths with visitors, sessions, avg time, avg server response and bounce rate; click a row to drill into that page's own numbers
- **Map**: world choropleth shaded by visitors per country (needs `-geoip`; empty without it)
- **Breakdowns**: referers, countries, devices (mobile/tablet/desktop), screen sizes, pixel ratio, query strings, browsers, operating systems, user agents
- **Bot toggle**: humans only by default; tick "include bots" to see crawler traffic, which is recorded and flagged rather than dropped
- **Date ranges**: preset (Today / 24h / 7d / 30d) or custom date picker
- **Auto-refresh**: toggle to poll every 30 seconds

Two different "times" are reported and they measure different things: **avg time on page** is the browser's dwell time reported by `goal.js`, **avg server response** is the Go handler's latency (`time.Since(startAt)` stamped by the middleware), which is only recorded for hits that came through the middleware — a beacon-only hit contributes nothing to it.

Sessions are a 30-minute inactivity window per visitor: a hit continues the visitor's session if it lands within 30 minutes of the previous one, and a bounce is a session with a single hit. The middleware sets a sliding `_goal_sid` cookie; the beacon sends its ID too, and the rollup derives sessions from the hit stream so the numbers match whether or not the beacon fired.

## API

| Endpoint              | Method | Description                          |
|-----------------------|--------|--------------------------------------|
| `/api/hit`            | POST   | Beacon collector (from goal.js)      |
| `/api/stats`           | GET    | Aggregated stats JSON (`start`/`end` RFC3339 params; optional `path` for a single page, `exclude_bots=true`) |
| `/api/timeseries`     | GET    | Time-series buckets (`start`/`end` params, auto-selects hourly/daily; same `path`/`exclude_bots` filters) |
| `/goal.js`            | GET    | Embedded JS beacon snippet          |
| `/dashboard`          | GET    | Dashboard HTML                      |

## Architecture

- **Collector**: `GoalMiddleware` records hits server-side via a buffered background flusher. The JS beacon supplements with browser-side data.
- **Storage**: `Store` interface backed by `SQLiteStore` (go-sqlite-lite with statement caching). A future hosted version will implement the same interface with Postgres.
- **Instances**: `Instance` encapsulates one collector (config, DB pool, queues, background goroutines). The package-level `Start`/`Record` API is a thin wrapper over a default instance; the hosted multi-tenant server runs one instance per site, swaps storage via the `Store` interface, and layers on a site registry and billing.
- **Dashboard**: Client-side rendered with Coup (JS); the stylesheet is plain CSS with light/dark variables. All assets — including `countries.json`, the simplified country outlines for the map — are embedded in the binary via `embed.FS`.
- **Migrations**: Run automatically on startup via imigrate (embedded SQL files).

## Standalone vs hosted

goal is a standalone, single-tenant deployable: one server, one site, one SQLite file. Multi-tenancy is deliberately not built into the binary. The planned hosted product is a separate binary in its own repo that *imports this module* (not a fork), so bug fixes here land there for free — it reuses the collector, middleware, and stats aggregation, runs one `Instance` per site, and layers on a site registry, per-site API keys (the collector already has a `Sites` tenancy hook), Redis rate limiting, and billing. The Fiber middleware is a nested module (`goal/fiber`) so it can be imported without pulling gofiber into the hosted server.

## Testing

```bash
go test -race ./...
```

## Deployment notes

- **HTTPS**: Use the `-secure` flag when running behind HTTPS (TLS-terminating reverse proxy) so cookies are set with the Secure flag.
- **Reverse proxy**: Put goal behind nginx/Caddy for TLS. The beacon endpoint handles CORS with `Access-Control-Allow-Origin` echoing the request Origin (plus `Vary: Origin`). Do NOT enable `-trust-proxy` unless the proxy strips client-supplied forwarding headers — otherwise anyone can spoof an IP and bypass the rate limiter.
- **Backups**: The SQLite file at `-db` path is the complete state, but under WAL mode the latest writes live in the `-wal` file. Use Litestream for continuous replication, or the `sqlite3` CLI's `.backup` / `VACUUM INTO` (both WAL-safe); copying only the main file loses recent hits.
- **Data retention**: Raw hits are kept indefinitely unless `-retention-days` is set; the daily summarizer rolls them up into two tables that are never purged, so the dashboard keeps full history:
  - `daily_paths` — one row per (UTC day, path, bot flag): hits, visitors, sessions, bounces, mean time on page, mean server response time, last title seen.
  - `daily_breakdowns` — one row per (UTC day, dimension, value, bot flag) for referer, browser, os, device, viewport, query, dpr, user_agent and country.

  Keying on (day, path) rather than (day, path, title, query) keeps a page one row however its `<title>` or query string changes, and means a day's rollup is small and stable. Rare values are dropped by a noise floor that scales with the day's traffic (bots are exempt, so a crawler can still be shown). The last 7 days are backfilled on startup; the current day is re-summarized every 10 minutes, so the overview's top pages and breakdowns are at most 10 minutes stale and cover whole days (headline totals are live from raw hits and cover the exact window).
- **Privacy**: `-hash-ip` replaces raw IPs with daily-salted hashes (unlinkable across days); sensitive query params (`token`, `code`, `password`, …) are stripped from stored query strings and referers. Country lookup happens from the IP at record time, before hashing, so `-geoip` still works with `-hash-ip`.
- **Geo**: `-geoip` takes an MMDB file (DB-IP's free country Lite database works). Without it, hits store an empty country and the map card says so. A file that cannot be opened fails startup rather than being ignored, so a typo does not silently drop country data; a lookup that finds nothing (private IP, unknown range) records an empty country.