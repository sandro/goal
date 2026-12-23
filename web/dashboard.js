import { CoupElement, html, svg, repeat, nothing, Store, Router } from './coup.js'

// --- Store: shared state for stats data + date range ---

const statsStore = new Store({
  loading: true,
  error: null,
  stats: null,
  timeseries: null,
  range: '7d',         // 'today' | '24h' | '7d' | '30d' | 'custom'
  customStart: '',     // yyyy-mm-dd for custom range
  customEnd: '',
  includeBots: false,
  autoRefresh: false,
  drillPath: '',      // non-empty = the per-page view is showing
  drillTitle: '',     // page title of the drilled path, for the heading
})

const RANGES = {
  today: { label: 'Today', days: 0, end: 'now' },
  '24h':  { label: '24h', days: 1, end: 'now' },
  '7d':   { label: '7 days', days: 7, end: 'now' },
  '30d':  { label: '30 days', days: 30, end: 'now' },
}

let refreshTimer = null

function computeRange(range) {
  const end = new Date()
  let start
  if (range === 'today') {
    start = new Date(end.getFullYear(), end.getMonth(), end.getDate())
  } else if (range === '24h') {
    start = new Date(end - 24 * 60 * 60 * 1000)
  } else if (range === 'custom') {
    const s = statsStore.state.customStart
    const e = statsStore.state.customEnd
    start = s ? new Date(s + 'T00:00:00') : new Date(end)
    return { start, end: e ? new Date(e + 'T23:59:59') : end }
  } else {
    const r = RANGES[range] || RANGES['7d']
    start = new Date(end - r.days * 24 * 60 * 60 * 1000)
  }
  return { start, end }
}

function rangeLabel() {
  const { range, includeBots } = statsStore.state
  const label = range === 'custom' ? 'Custom range' : (RANGES[range] || RANGES['7d']).label
  return label + (includeBots ? ' · including bots' : ' · humans only')
}

async function fetchStats() {
  const { range, drillPath, includeBots } = statsStore.state
  const { start, end } = computeRange(range)

  const qs = new URLSearchParams({
    start: start.toISOString(),
    end: end.toISOString(),
  })
  if (drillPath) qs.set('path', drillPath)
  if (!includeBots) qs.set('exclude_bots', 'true')

  statsStore.set({ loading: true, error: null })

  try {
    const [statsRes, tsRes] = await Promise.all([
      fetch('/api/stats?' + qs.toString()),
      fetch('/api/timeseries?' + qs.toString()),
    ])
    if (!statsRes.ok) throw new Error('HTTP ' + statsRes.status)
    const stats = await statsRes.json()
    let timeseries = null
    if (tsRes.ok) timeseries = await tsRes.json()
    statsStore.set({ loading: false, stats, timeseries })
  } catch (err) {
    statsStore.set({ loading: false, error: err.message })
  }
}

// --- Routing ---
//
// The hash is the source of truth for which view is showing: '/' is the
// overview, '/page/:path' is a drilled page. Routing through the hash (rather
// than a store flag) is what makes the browser's back button and reloads
// work — the router listens for hashchange, so back pops the route the same
// way a click pushes it.
//
// The path is percent-encoded whole, not split on '/': a stored path can end
// in a slash or repeat one ('/about/'), and the router's normalization would
// silently rewrite it into a different path that matches no hits.
const router = new Router(['/', '/page/:path'])

// The hash for a drilled page. Kept as a full '#...' so it can go straight
// into an href; router.go wants it without the '#'.
function pageHref(path, title) {
  const q = title ? '?title=' + encodeURIComponent(title) : ''
  return '#/page/' + encodeURIComponent(path) + q
}

// Mirror the current route into the store, where the views read it. The title
// rides along in the hash query so a reload or a shared link keeps it.
function syncRoute() {
  const { pattern, params, query } = router
  if (pattern === '/page/:path') {
    statsStore.set({ drillPath: params.path, drillTitle: query.title || '' })
  } else {
    statsStore.set({ drillPath: '', drillTitle: '' })
  }
}

router.subscribe(() => {
  syncRoute()
  fetchStats()
})

// The router resolved the initial hash before anyone subscribed, so seed the
// store from it: a reload or a pasted link must land on the page it names.
syncRoute()

function drillDown(path, title) {
  router.go(pageHref(path, title).slice(1)) // go() adds the '#'
}

function setAutoRefresh(on) {
  if (refreshTimer) { clearInterval(refreshTimer); refreshTimer = null }
  if (on) refreshTimer = setInterval(fetchStats, 30_000)
  statsStore.set({ autoRefresh: on })
}

// --- Formatting helpers ---

function fmt(n) {
  return n == null ? '0' : n.toLocaleString()
}

// fmtMs renders a server latency in the unit that reads best at its size:
// milliseconds under a second, seconds above. '—' when nothing was recorded
// (beacon-only hits, or a site that never runs the Go middleware).
function fmtMs(ms) {
  if (ms == null || ms <= 0) return '—'
  if (ms < 1000) return ms + 'ms'
  return (ms / 1000).toFixed(2) + 's'
}

function fmtDuration(ms) {
  if (!ms || ms <= 0) return '—'
  const s = Math.round(ms / 1000)
  if (s < 60) return s + 's'
  const m = Math.floor(s / 60)
  if (m < 60) return m + 'm ' + (s % 60) + 's'
  return Math.floor(m / 60) + 'h ' + (m % 60) + 'm'
}

// delta returns the change against the previous window, or null when there is
// nothing to compare against. prev == 0 means the previous window was empty,
// where a percentage is meaningless — report 'new' instead of Infinity%.
function delta(cur, prev) {
  if (prev == null) return null
  if (prev === 0) return cur > 0 ? { text: 'new', up: true } : null
  const pct = (cur - prev) / prev * 100
  return { text: Math.abs(pct).toFixed(1) + '%', up: pct >= 0 }
}

// --- Date range selector + bot toggle ---

class RangeSelector extends CoupElement {
  static tag = 'range-selector'
  static subscribe = [statsStore]

  template() {
    const { range, autoRefresh, includeBots } = statsStore.state
    return html`
      <div class="filters">
        <div class="seg">
          ${Object.entries(RANGES).map(([key, r]) => html`
            <button class=${range === key ? 'on' : ''} @click=${() => this.select(key)}>${r.label}</button>
          `)}
          <button class=${range === 'custom' ? 'on' : ''}
            @click=${() => statsStore.set({ range: 'custom' })}>Custom</button>
        </div>
        <label class="toggle">
          <input type="checkbox" .checked=${includeBots}
            @change=${(e) => this.toggleBots(e.target.checked)} />
          include bots
        </label>
        <label class="toggle">
          <input type="checkbox" .checked=${autoRefresh}
            @change=${(e) => setAutoRefresh(e.target.checked)} />
          auto-refresh
        </label>
      </div>
    `
  }

  select(key) {
    statsStore.set({ range: key })
    fetchStats()
  }

  toggleBots(on) {
    statsStore.set({ includeBots: on })
    fetchStats()
  }
}
RangeSelector.define()

// --- Custom date range picker ---

class CustomRangePicker extends CoupElement {
  static tag = 'custom-range-picker'
  static subscribe = [statsStore]

  template() {
    if (statsStore.state.range !== 'custom') return nothing
    const { customStart, customEnd } = statsStore.state
    return html`
      <div class="filters">
        <label class="field">From
          <input type="date" .value=${customStart}
            @change=${(e) => statsStore.set({ customStart: e.target.value })} />
        </label>
        <label class="field">To
          <input type="date" .value=${customEnd}
            @change=${(e) => statsStore.set({ customEnd: e.target.value })} />
        </label>
        <button class="btn primary" @click=${() => fetchStats()}>Apply</button>
      </div>
    `
  }
}
CustomRangePicker.define()

// --- Stat cards ---

class StatCards extends CoupElement {
  static tag = 'stat-cards'
  // mode 'overview' is the whole site; 'page' is the drilled page, where the
  // hit count is that page's views.
  static props = { mode: String }
  static subscribe = [statsStore]

  template() {
    const { stats } = statsStore.state
    if (!stats) return nothing
    const prev = stats.Prev || null

    return html`
      <div class="hero-row">
        ${this.card(this.mode === 'page' ? 'Views' : 'Page views',
          fmt(stats.TotalHits), stats.TotalHits, prev && prev.TotalHits)}
        ${this.card('Unique visitors',
          fmt(stats.UniqueVisitors), stats.UniqueVisitors, prev && prev.UniqueVisitors)}
        ${this.card('Sessions',
          fmt(stats.Sessions), stats.Sessions, prev && prev.Sessions)}
        ${this.card('Avg time on page',
          fmtDuration(stats.AvgTimeOnPage), stats.AvgTimeOnPage, prev && prev.AvgTimeOnPage)}
        ${this.card('Avg server response',
          fmtMs(stats.AvgResponseTime), stats.AvgResponseTime, prev && prev.AvgResponseTime, true)}
        ${this.card('Bounce rate',
          stats.Sessions ? stats.BounceRate.toFixed(1) + '%' : '—',
          stats.BounceRate, prev && prev.BounceRate, true)}
      </div>
    `
  }

  // lowerIsBetter flips the colour: a falling bounce rate is good news.
  card(label, value, cur, prev, lowerIsBetter = false) {
    const d = delta(cur, prev)
    let cls = ''
    if (d) cls = (d.up !== lowerIsBetter) ? 'up' : 'down'
    return html`
      <div class="stat">
        <div class="l">${label}</div>
        <div class="v">${value}</div>
        <div class="d ${cls}">
          ${d
            ? html`${d.up ? '▲' : '▼'} ${d.text} <span class="vs">vs prev</span>`
            : html`<span class="vs">${prev == null ? 'no comparison' : ''}</span>`}
        </div>
      </div>
    `
  }
}
StatCards.define()

// --- Time-series chart (pure SVG, no deps) ---

class TimeseriesChart extends CoupElement {
  static tag = 'timeseries-chart'
  static subscribe = [statsStore]

  template() {
    const { timeseries, drillPath } = statsStore.state
    if (!timeseries || !timeseries.Points || !timeseries.Points.length) {
      return html`
        <div class="card">
          <h2>Hits over time <span class="hint">${drillPath ? 'this page only' : rangeLabel()}</span></h2>
          <p class="empty">No hits in this range.</p>
        </div>
      `
    }

    const pts = timeseries.Points
    const isHourly = timeseries.Bucket === 'hour'
    const W = 900, H = 170
    const pad = { l: 42, r: 10, t: 10, b: 24 }
    const cw = W - pad.l - pad.r
    const ch = H - pad.t - pad.b
    const max = Math.max(...pts.map(p => p.Hits), 1) * 1.15
    const bw = cw / pts.length

    const xy = pts.map((p, i) => [pad.l + i * bw + bw / 2, pad.t + ch - (p.Hits / max) * ch])

    const grid = [0, 0.25, 0.5, 0.75, 1].map(f => {
      const y = pad.t + ch - f * ch
      return { y, val: Math.round(max * f) }
    })

    // Thin out x labels on long ranges so they don't collide.
    const every = Math.ceil(pts.length / 8)
    const labelAt = (i) => {
      const d = new Date(pts[i].Bucket * 1000)
      return isHourly ? d.getHours() + ':00' : (d.getMonth() + 1) + '/' + d.getDate()
    }

    // Close the area at the last point, not at the right edge: the last bucket
    // is centred half a band in, and extending past it draws a fake ramp.
    const lastX = xy[xy.length - 1][0].toFixed(1)
    const area = `M${xy[0][0].toFixed(1)},${pad.t + ch} `
      + xy.map(([x, y]) => `L${x.toFixed(1)},${y.toFixed(1)}`).join(' ')
      + ` L${lastX},${pad.t + ch} Z`
    const line = xy.map(([x, y], i) => `${i ? 'L' : 'M'}${x.toFixed(1)},${y.toFixed(1)}`).join(' ')

    return html`
      <div class="card">
        <h2>Hits over time
          <span class="hint">${drillPath ? 'this page · ' : ''}${rangeLabel()} · ${isHourly ? 'hourly' : 'daily'}</span>
        </h2>
        <svg class="chart" viewBox="0 0 ${W} ${H}" preserveAspectRatio="xMidYMid meet" role="img"
          aria-label="Hits over time">
          ${grid.map(g => svg`
            <line class="grid" x1=${pad.l} y1=${g.y} x2=${W - pad.r} y2=${g.y} />
            <text class="axis" x=${pad.l - 7} y=${g.y + 3} text-anchor="end">${g.val}</text>
          `)}
          <path class="area" d=${area} />
          <path class="line" d=${line} />
          ${pts.map((p, i) => svg`
            <circle cx=${xy[i][0].toFixed(1)} cy=${xy[i][1].toFixed(1)} r="3" class="dot">
              <title>${fmt(p.Hits)} hits — ${new Date(p.Bucket * 1000).toLocaleString()}</title>
            </circle>
          `)}
          ${pts.map((p, i) => i % every === 0
            ? svg`<text class="axis" x=${xy[i][0].toFixed(1)} y=${H - 7} text-anchor="middle">${labelAt(i)}</text>`
            : nothing)}
        </svg>
      </div>
    `
  }
}
TimeseriesChart.define()

// --- Top paths table ---

class TopPaths extends CoupElement {
  static tag = 'top-paths'
  static subscribe = [statsStore]

  template() {
    const { stats } = statsStore.state
    if (!stats) return nothing
    const paths = stats.ByPath || []
    if (!paths.length) {
      return html`<p class="empty">No pages recorded yet. Rows are rolled up every 10 minutes.</p>`
    }

    // Share is against the pages listed, not the headline total: the headline
    // comes from live raw hits while this table comes from the summary, and
    // raw hits expire after RetentionDays, so the two can legitimately differ.
    const max = Math.max(...paths.map(p => p.Num), 1)
    const total = paths.reduce((a, p) => a + p.Num, 0)

    return html`
      <table>
        <thead>
          <tr>
            <th>Page</th><th>Title</th>
            <th class="num">Views</th><th class="num">Visitors</th>
            <th class="num">Avg time</th><th class="num">Response</th><th class="num">Bounce</th>
            <th class="num">Share</th>
          </tr>
        </thead>
        <tbody>
          ${repeat(paths, (p) => p.Path + p.Title, (p) => html`
            <tr class="clickable" @click=${(e) => { if (!e.target.closest('a')) drillDown(p.Path, p.Title) }}>
              <td>
                <a class="mono" href=${pageHref(p.Path, p.Title)}>${p.Path}</a>
                <div class="share-bar" style="width: ${(p.Num / max * 100).toFixed(0)}%"></div>
              </td>
              <td class="title-cell">${p.Title || '—'}</td>
              <td class="num">${fmt(p.Num)}</td>
              <td class="num">${fmt(p.Visitors)}</td>
              <td class="num">${fmtDuration(p.AvgTimeOnPage)}</td>
              <td class="num">${fmtMs(p.AvgResponseTime)}</td>
              <td class="num">${p.Sessions ? p.BounceRate.toFixed(0) + '%' : '—'}</td>
              <td class="num share">${total ? (p.Num / total * 100).toFixed(1) + '%' : '—'}</td>
            </tr>
          `)}
        </tbody>
      </table>
    `
  }
}
TopPaths.define()

// --- Breakdown list (referers, browsers, OS, screen sizes) ---

// labelFor renders a stored breakdown value the way a person reads it.
// The stored form stays raw (a URL, a UA string, a WxH pair) so the same
// table can be queried directly; only the display is prettified.
function labelFor(type, name) {
  if (type === 'dpr') return name + '×'
  if (type === 'query') {
    try { return decodeURIComponent(name.replace(/^\?/, '')) } catch { return name }
  }
  if (type === 'country') return countryName(name)
  if (type === 'referer') {
    try { const u = new URL(name); return u.hostname + (u.pathname !== '/' ? u.pathname : '') } catch { return name }
  }
  if (type === 'user_agent' && name.length > 70) return name.slice(0, 68) + '…'
  return name || '(none)'
}

class BreakdownList extends CoupElement {
  static tag = 'breakdown-list'
  static props = { type: String, title: String }
  static subscribe = [statsStore]

  template() {
    const stats = statsStore.state.stats
    const items = (stats && stats.NamedCounts && stats.NamedCounts[this.type]) || []
    if (!items.length) {
      return html`<div class="card"><h2>${this.title}</h2><p class="empty">Nothing recorded in this range.</p></div>`
    }
    const max = Math.max(...items.map(i => i.Num), 1)
    return html`
      <div class="card">
        <h2>${this.title}</h2>
        <div class="list">
          ${repeat(items, (i) => i.Name, (i) => html`
            <div class="it">
              <span class="nm" title=${i.Name}>${labelFor(this.type, i.Name)}</span>
              <span class="n">${fmt(i.Num)}</span>
              <div class="track"><div class="fill" style="width: ${(i.Num / max * 100).toFixed(1)}%"></div></div>
            </div>
          `)}
        </div>
      </div>
    `
  }
}
BreakdownList.define()


// countryName maps an ISO 3166-1 alpha-2 code to a display name. Kept short:
// the map's own hover shows the code, and unknown codes fall back to the code.
const COUNTRY_NAMES = {
  US: 'United States', GB: 'United Kingdom', CA: 'Canada', AU: 'Australia',
  DE: 'Germany', FR: 'France', NL: 'Netherlands', ES: 'Spain', IT: 'Italy',
  SE: 'Sweden', NO: 'Norway', DK: 'Denmark', FI: 'Finland', PL: 'Poland',
  RU: 'Russia', CN: 'China', JP: 'Japan', KR: 'South Korea', IN: 'India',
  BR: 'Brazil', MX: 'Mexico', AR: 'Argentina', CL: 'Chile', CO: 'Colombia',
  ZA: 'South Africa', NG: 'Nigeria', EG: 'Egypt', TR: 'Turkey', IL: 'Israel',
  AE: 'United Arab Emirates', SA: 'Saudi Arabia', SG: 'Singapore', HK: 'Hong Kong',
  TW: 'Taiwan', TH: 'Thailand', VN: 'Vietnam', ID: 'Indonesia', MY: 'Malaysia',
  PH: 'Philippines', NZ: 'New Zealand', IE: 'Ireland', PT: 'Portugal',
  CH: 'Switzerland', AT: 'Austria', BE: 'Belgium', CZ: 'Czechia', GR: 'Greece',
  UA: 'Ukraine', RO: 'Romania', HU: 'Hungary', PK: 'Pakistan', BD: 'Bangladesh',
  IR: 'Iran', IQ: 'Iraq', MA: 'Morocco', KE: 'Kenya', ET: 'Ethiopia',
  PE: 'Peru', VE: 'Venezuela', EC: 'Ecuador', UY: 'Uruguay', PY: 'Paraguay',
  BO: 'Bolivia', CR: 'Costa Rica', PA: 'Panama', GT: 'Guatemala', CU: 'Cuba',
}
function countryName(code) {
  return COUNTRY_NAMES[code] || code
}

// The country outline is 35KB of simplified Natural Earth polygons, fetched
// once per page load and drawn only when the country breakdown has rows.
let countriesPromise = null
// Resolved against the module URL, not a hardcoded /dashboard/, so the
// dashboard works wherever DashboardMux mounts it.
const loadCountries = () => (countriesPromise ||= fetch(new URL('./countries.json', import.meta.url)).then((r) => {
  if (!r.ok) throw new Error('countries ' + r.status)
  return r.json()
}).catch(() => ({})))

// WorldMap is an equirectangular SVG choropleth: x = lon + 180, y = 90 - lat.
// It answers "where are these visitors" at a glance; the country list next
// to it carries the exact numbers.
class WorldMap extends CoupElement {
  static tag = 'world-map'
  static subscribe = [statsStore]

  connected() {
    loadCountries().then((map) => {
      this._countries = map
      this.render()
    })
  }

  template() {
    const stats = statsStore.state.stats
    const items = (stats && stats.NamedCounts && stats.NamedCounts.country) || []
    if (!items.length) {
      return html`<div class="card"><h2>Where visitors are</h2><p class="empty">No country data in this range. Configure <code>GeoIPDB</code> (see <code>-geoip</code>) to record it.</p></div>`
    }
    const byCode = new Map(items.map((i) => [i.Name, i.Num]))
    const max = Math.max(...items.map(i => i.Num), 1)
    const countries = this._countries || {}
    const shapes = []
    for (const [code, rings] of Object.entries(countries)) {
      const n = byCode.get(code) || 0
      const path = rings.map((flat) => {
        let d = ''
        for (let i = 0; i < flat.length; i += 2) {
          const x = (flat[i] + 180).toFixed(1)
          const y = (90 - flat[i + 1]).toFixed(1)
          d += (i === 0 ? 'M' : 'L') + x + ',' + y
        }
        return d + 'Z'
      }).join(' ')
      const t = n ? Math.max(0.15, n / max) : 0
      shapes.push(svg`
        <path class=${n ? 'country has' : 'country'} d=${path}
          style=${n ? `fill-opacity:${t.toFixed(2)}` : ''}>
          <title>${countryName(code)}${n ? ' — ' + fmt(n) + ' hits' : ''}</title>
        </path>
      `)
    }
    return html`
      <div class="card">
        <h2>Where visitors are <span class="hint">shaded by hits</span></h2>
        <div class="map-wrap">
          <svg class="worldmap" viewBox="0 0 360 180" preserveAspectRatio="xMidYMid meet"
            role="img" aria-label="Visitors by country">
            ${shapes}
          </svg>
        </div>
      </div>
    `
  }
}
WorldMap.define()

// --- Device breakdown (from stats.DeviceBreakdown) ---

class DeviceList extends CoupElement {
  static tag = 'device-list'
  static subscribe = [statsStore]

  template() {
    const stats = statsStore.state.stats
    const db = (stats && stats.DeviceBreakdown) || {}
    const entries = Object.entries(db).filter(([, n]) => n > 0).sort((a, b) => b[1] - a[1])
    if (!entries.length) {
      return html`<div class="card"><h2>Devices</h2><p class="empty">Nothing recorded in this range.</p></div>`
    }
    const max = Math.max(...entries.map(e => e[1]), 1)
    return html`
      <div class="card">
        <h2>Devices</h2>
        <div class="list">
          ${repeat(entries, (e) => e[0], (e) => html`
            <div class="it">
              <span class="nm">${e[0]}</span>
              <span class="n">${fmt(e[1])}</span>
              <div class="track"><div class="fill" style="width: ${(e[1] / max * 100).toFixed(1)}%"></div></div>
            </div>
          `)}
        </div>
      </div>
    `
  }
}
DeviceList.define()

// --- Overview ---

class OverviewView extends CoupElement {
  static tag = 'overview-view'
  static subscribe = [statsStore]

  template() {
    const { loading, error, stats } = statsStore.state
    if (loading && !stats) return html`<p class="empty">Loading…</p>`
    if (error) return html`<div class="error">Could not load stats: ${error}</div>`
    if (!stats) return html`<p class="empty">No data.</p>`

    return html`
      <div class="site-line">${rangeLabel()}</div>

      <stat-cards .mode=${'overview'}></stat-cards>

      <timeseries-chart></timeseries-chart>

      <div class="card">
        <h2>Top pages <span class="hint">click a page to see its own numbers</span></h2>
        <top-paths></top-paths>
      </div>

      <world-map></world-map>

      <div class="split">
        <breakdown-list .type=${'referer'} .title=${'Referers'}></breakdown-list>
        <breakdown-list .type=${'country'} .title=${'Countries'}></breakdown-list>
      </div>

      <div class="split three">
        <device-list></device-list>
        <breakdown-list .type=${'viewport'} .title=${'Screen sizes'}></breakdown-list>
        <breakdown-list .type=${'dpr'} .title=${'Pixel ratio'}></breakdown-list>
      </div>

      <div class="split three">
        <breakdown-list .type=${'query'} .title=${'Query strings'}></breakdown-list>
        <breakdown-list .type=${'browser'} .title=${'Browsers'}></breakdown-list>
        <breakdown-list .type=${'os'} .title=${'Operating systems'}></breakdown-list>
      </div>

      <breakdown-list .type=${'user_agent'} .title=${'User agents'}></breakdown-list>

      <p class="note">
        Totals are live from raw hits; top pages and breakdowns are rolled up every 10 minutes
        and cover whole days.
        ${stats.BotHits ? html`<span class="bots-note">${fmt(stats.BotHits)} bot hits in this range.</span>` : nothing}
      </p>
    `
  }
}
OverviewView.define()

// --- Per-page view ---

class PageView extends CoupElement {
  static tag = 'page-view'
  static subscribe = [statsStore]

  template() {
    const { loading, error, drillPath, drillTitle } = statsStore.state

    return html`
      <div class="crumbs">
        <a href="#/">Overview</a>
        <span class="sep">/</span>
        <span>${drillPath}</span>
      </div>

      <div class="detail-head">
        <div>
          <h1 class="mono">${drillPath}</h1>
          <div class="t">${drillTitle || ''} · ${rangeLabel()}</div>
        </div>
        <div class="spacer"></div>
        <a class="btn" href="#/">← Back to overview</a>
      </div>

      ${error
        ? html`<div class="error">Could not load stats: ${error}</div>`
        : html`
          <stat-cards .mode=${'page'}></stat-cards>
          <timeseries-chart></timeseries-chart>
          <div class="split">
            <breakdown-list .type=${'browser'} .title=${'Browsers'}></breakdown-list>
            <breakdown-list .type=${'os'} .title=${'Operating systems'}></breakdown-list>
          </div>
          <div class="split three">
            <breakdown-list .type=${'referer'} .title=${'Referers'}></breakdown-list>
            <breakdown-list .type=${'country'} .title=${'Countries'}></breakdown-list>
            <breakdown-list .type=${'query'} .title=${'Query strings'}></breakdown-list>
          </div>
          <breakdown-list .type=${'user_agent'} .title=${'User agents'}></breakdown-list>
        `}

      <p class="note">
        ${loading ? 'Loading… ' : ''}
        This page's numbers come from raw hits, so they are empty for ranges older than the
        site's retention window.
      </p>
    `
  }
}
PageView.define()

// --- Main dashboard ---

class GoalDashboard extends CoupElement {
  static tag = 'goal-dashboard'
  static subscribe = [statsStore]

  connected() {
    fetchStats()
  }

  disconnected() {
    setAutoRefresh(false)
  }

  template() {
    const { drillPath } = statsStore.state
    return html`
      <div class="wrap">
        ${drillPath
          ? nothing
          : html`<header><h1>Overview</h1></header>`}

        <range-selector></range-selector>
        <custom-range-picker></custom-range-picker>

        ${drillPath
          ? html`<page-view></page-view>`
          : html`<overview-view></overview-view>`}
      </div>
    `
  }
}
GoalDashboard.define()
