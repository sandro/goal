# goal

Self-hosted web analytics. A Go middleware that records page views server-side, a JS beacon that captures browser-side data (viewport, time on page), and a built-in dashboard with time-series charts, breakdowns, and auto-refresh. All data stored in a single SQLite file.

## Quickstart

### Docker (recommended)

```bash
docker compose up -d
```

Dashboard: `http://localhost:8080/dashboard`

The SQLite database persists in a Docker volume (`goal-data`). To back it up, copy the file from the volume:

```bash
docker cp $(docker compose ps -q goal):/data/goal.sqlite3 ./backup.sqlite3
```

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

| Flag     | Default          | Description                              |
|----------|------------------|------------------------------------------|
| `-addr`  | `:8080`          | Listen address                           |
| `-db`    | `goal.sqlite3`   | SQLite database path                     |
| `-secure`| `false`          | Set Secure flag on cookies (behind HTTPS) |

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

The middleware sets an `X-Goal-Hit` response header and a short-lived `_goal_hit` cookie. The embedded `goal.js` beacon reads the cookie and POSTs browser-side data (title, time on page, viewport) to `/api/hit` on `visibilitychange`/`pagehide`.

Add the beacon to your HTML:

```html
<script>window.goal = { url: "/api/hit" }</script>
<script src="/goal.js" defer></script>
```

For cross-origin collection (beacon from a different domain than the collector), set the API key and collector URL:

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
- **Reverse proxy**: Put goal behind nginx/Caddy for TLS. The beacon endpoint handles CORS with `Access-Control-Allow-Origin` echoing the request Origin.
- **Backups**: The SQLite file at `-db` path is the complete state. Use Litestream for continuous replication, or copy the file periodically (SQLite handles concurrent reads safely; brief writes during copy are fine with WAL mode).
- **Data retention**: Hits are stored indefinitely. The daily summarizer rolls up raw hits into `hits_summary` and `named_counts` tables for fast dashboard queries.