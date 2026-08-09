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

## Using the middleware in your Go app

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

- **Summary cards**: total hits, unique visitors, bot %, avg time on page, bounce rate
- **Time-series chart**: hits over time (hourly for short ranges, daily for long)
- **Top pages**: most-viewed paths with hit counts
- **Breakdowns**: browsers, operating systems, referers, devices (mobile/tablet/desktop), screen sizes
- **Date ranges**: preset (Today / 24h / 7d / 30d) or custom date picker
- **Auto-refresh**: toggle to poll every 30 seconds

## API

| Endpoint              | Method | Description                          |
|-----------------------|--------|--------------------------------------|
| `/api/hit`            | POST   | Beacon collector (from goal.js)      |
| `/api/stats`           | GET    | Aggregated stats JSON (`start`/`end` RFC3339 params) |
| `/api/timeseries`     | GET    | Time-series buckets (`start`/`end` params, auto-selects hourly/daily) |
| `/goal.js`            | GET    | Embedded JS beacon snippet          |
| `/dashboard`          | GET    | Dashboard HTML                      |

## Architecture

- **Collector**: `GoalMiddleware` records hits server-side via a buffered background flusher. The JS beacon supplements with browser-side data.
- **Storage**: `Store` interface backed by `SQLiteStore` (go-sqlite-lite with statement caching). A future hosted version will implement the same interface with Postgres.
- **Dashboard**: Client-side rendered with Coup (JS) and Grit (CSS). All assets embedded in the binary via `embed.FS`.
- **Migrations**: Run automatically on startup via imigrate (embedded SQL files).

## Testing

```bash
go test -race ./...
```

## Deployment notes

- **HTTPS**: Use the `-secure` flag when running behind HTTPS (TLS-terminating reverse proxy) so cookies are set with the Secure flag.
- **Reverse proxy**: Put goal behind nginx/Caddy for TLS. The beacon endpoint handles CORS with `Access-Control-Allow-Origin` echoing the request Origin (plus `Vary: Origin`). Do NOT enable `-trust-proxy` unless the proxy strips client-supplied forwarding headers — otherwise anyone can spoof an IP and bypass the rate limiter.
- **Backups**: The SQLite file at `-db` path is the complete state, but under WAL mode the latest writes live in the `-wal` file. Use Litestream for continuous replication, or the `sqlite3` CLI's `.backup` / `VACUUM INTO` (both WAL-safe); copying only the main file loses recent hits.
- **Data retention**: Raw hits are kept indefinitely unless `-retention-days` is set; the daily summarizer rolls them up into `hits_summary` and `named_counts` tables (which are never purged, so the dashboard keeps full history) and backfills the last 7 days on startup. The current day is re-summarized every 10 minutes, so the Today/24h views' top pages and breakdowns are at most 10 minutes stale (totals are live from raw hits).
- **Privacy**: `-hash-ip` replaces raw IPs with daily-salted hashes (unlinkable across days); sensitive query params (`token`, `code`, `password`, …) are stripped from stored query strings and referers.