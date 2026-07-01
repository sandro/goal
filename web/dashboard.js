import { CoupElement, html, repeat, Store } from './coup.js'

// --- Store: shared state for stats data + date range ---

const statsStore = new Store({
  loading: true,
  error: null,
  stats: null,
  timeseries: null,
  range: '7d',         // 'today' | '24h' | '7d' | '30d' | 'custom'
  customStart: '',     // yyyy-mm-dd for custom range
  customEnd: '',
  autoRefresh: false,
  drillPath: '',      // non-empty = per-page drill-down mode
})

const RANGES = {
  today: { label: 'Today', days: 0, end: 'now' },
  '24h':  { label: '24 hours', days: 1, end: 'now' },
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
    if (s) start = new Date(s + 'T00:00:00')
    if (e) return { start: start, end: new Date(e + 'T23:59:59') }
    return { start: end, end: end }
  } else {
    const r = RANGES[range] || RANGES['7d']
    start = new Date(end - r.days * 24 * 60 * 60 * 1000)
  }
  return { start, end }
}

async function fetchStats() {
  const range = statsStore.state.range
  const { start, end } = computeRange(range)

  const qs = new URLSearchParams({
    start: start.toISOString(),
    end: end.toISOString(),
  })
  if (statsStore.state.drillPath) {
    qs.set('path', statsStore.state.drillPath)
  }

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

function drillDown(path) {
  statsStore.set({ drillPath: path })
  fetchStats()
}

function drillBack() {
  statsStore.set({ drillPath: '' })
  fetchStats()
}

function setAutoRefresh(on) {
  if (refreshTimer) { clearInterval(refreshTimer); refreshTimer = null }
  if (on) refreshTimer = setInterval(fetchStats, 30_000)
  statsStore.set({ autoRefresh: on })
}

// --- Date range selector ---

class RangeSelector extends CoupElement {
  static tag = 'range-selector'
  static subscribe = { statsStore: ['range', 'autoRefresh'] }

  template() {
    const current = statsStore.state.range
    const ar = statsStore.state.autoRefresh
    return html`
      <div class="row gap-sm wrap">
        ${Object.entries(RANGES).map(([key, r]) => html`
          <button
            class="btn btn-sm ${current === key ? 'btn-primary' : 'btn-ghost'}"
            @click=${() => this.select(key)}
          >${r.label}</button>
        `)}
        <button
          class="btn btn-sm ${current === 'custom' ? 'btn-primary' : 'btn-ghost'}"
          @click=${() => statsStore.set({ range: 'custom' })}
        >Custom</button>
        <span class="range-divider"></span>
        <label class="auto-refresh-label">
          <input type="checkbox" .checked=${ar} @change=${(e) => setAutoRefresh(e.target.checked)} />
          <span class="text-sm">Auto-refresh 30s</span>
        </label>
      </div>
    `
  }

  select(key) {
    statsStore.set({ range: key })
    fetchStats()
  }
}
RangeSelector.define()

// --- Custom date range picker ---

class CustomRangePicker extends CoupElement {
  static tag = 'custom-range-picker'
  static subscribe = { statsStore: ['range', 'customStart', 'customEnd'] }

  template() {
    if (statsStore.state.range !== 'custom') return html``
    const { customStart, customEnd } = statsStore.state
    return html`
      <div class="row gap-sm wrap custom-range">
        <label class="text-sm">From:
          <input type="date" .value=${customStart}
            @change=${(e) => statsStore.set({ customStart: e.target.value })} />
        </label>
        <label class="text-sm">To:
          <input type="date" .value=${customEnd}
            @change=${(e) => statsStore.set({ customEnd: e.target.value })} />
        </label>
        <button class="btn btn-sm btn-primary" @click=${() => fetchStats()}>Apply</button>
      </div>
    `
  }
}
CustomRangePicker.define()

// --- Summary stat card ---

class StatCard extends CoupElement {
  static tag = 'stat-card'
  static props = { label: String, value: String, hint: String }

  template() {
    return html`
      <div class="card">
        <div class="card-body">
          <p class="muted text-sm">${this.label}</p>
          <p class="stat-value">${this.value}</p>
          ${this.hint ? html`<p class="muted text-sm">${this.hint}</p>` : ''}
        </div>
      </div>
    `
  }
}
StatCard.define()

function fmtDuration(ms) {
  if (!ms || ms <= 0) return '—'
  const s = Math.round(ms / 1000)
  if (s < 60) return s + 's'
  const m = Math.floor(s / 60)
  const rem = s % 60
  if (m < 60) return m + 'm ' + rem + 's'
  const h = Math.floor(m / 60)
  return h + 'h ' + (m % 60) + 'm'
}

// --- Summary row ---

class SummaryRow extends CoupElement {
  static tag = 'summary-row'
  static subscribe = { statsStore: ['loading', 'stats', 'error'] }

  template() {
    const { loading, stats, error } = statsStore.state
    if (loading) return html`<p class="muted">Loading…</p>`
    if (error) return html`<div class="alert alert-error">Error: ${error}</div>`
    if (!stats) return html`<p class="muted">No data.</p>`

    const fmt = (n) => n == null ? '0' : n.toLocaleString()
    const botPct = stats.TotalHits ? (stats.BotHits / stats.TotalHits * 100) : 0
    return html`
      <div class="grid grid-auto gap-md">
        <stat-card label="Total Hits" .value=${fmt(stats.TotalHits)}></stat-card>
        <stat-card label="Unique Visitors" .value=${fmt(stats.UniqueVisitors)}></stat-card>
        <stat-card label="Bot Hits" .value=${fmt(stats.BotHits)}
          hint="${botPct.toFixed(1)}% of total"></stat-card>
        <stat-card label="Avg Time on Page" .value=${fmtDuration(stats.AvgTimeOnPage)}></stat-card>
        <stat-card label="Bounce Rate" .value=${stats.BounceRate ? stats.BounceRate.toFixed(1) + '%' : '—'}
          hint="single-page visits"></stat-card>
      </div>
    `
  }
}
SummaryRow.define()

// --- Time-series chart (pure SVG, no deps) ---

class TimeseriesChart extends CoupElement {
  static tag = 'timeseries-chart'
  static subscribe = { statsStore: ['loading', 'timeseries'] }

  template() {
    const { loading, timeseries } = statsStore.state
    if (loading) return html`<div class="card"><div class="card-body"><p class="muted">Loading chart…</p></div></div>`
    if (!timeseries || !timeseries.Points || !timeseries.Points.length) {
      return html`<div class="card"><div class="card-body"><p class="muted">No data for chart.</p></div></div>`
    }

    const pts = timeseries.Points
    const maxHits = Math.max(...pts.map(p => p.Hits), 1)
    const w = 800
    const h = 200
    const pad = { top: 20, right: 20, bottom: 30, left: 40 }
    const chartW = w - pad.left - pad.right
    const chartH = h - pad.top - pad.bottom
    const barW = chartW / pts.length
    const isHourly = timeseries.Bucket === 'hour'

    const xLabels = pts.map((p, i) => {
      if (pts.length > 30 && i % Math.ceil(pts.length / 8) !== 0) return null
      const d = new Date(p.Bucket * 1000)
      return {
        x: pad.left + i * barW + barW / 2,
        text: isHourly ? d.getHours() + ':00' : (d.getMonth() + 1) + '/' + d.getDate(),
      }
    }).filter(Boolean)

    const yTicks = [0, 0.25, 0.5, 0.75, 1].map(f => {
      const val = Math.round(maxHits * f)
      const y = pad.top + chartH - (f * chartH)
      return { y, val }
    })

    return html`
      <div class="card">
        <div class="card-body">
          <h3 class="card-title">Hits Over Time</h3>
          <svg class="ts-chart" viewBox="0 0 ${w} ${h}" preserveAspectRatio="xMidYMid meet">
            <!-- Y-axis grid lines + labels -->
            ${yTicks.map(t => html`
              <line x1=${pad.left} y1=${t.y} x2=${w - pad.right} y2=${t.y}
                stroke="var(--grit-border, #e0e0e0)" stroke-width="1" />
              <text x=${pad.left - 8} y=${t.y + 4} text-anchor="end"
                class="ts-axis-label">${t.val}</text>
            `)}
            <!-- Bars -->
            ${pts.map((p, i) => {
              const bh = (p.Hits / maxHits) * chartH
              const x = pad.left + i * barW + 1
              const y = pad.top + chartH - bh
              return html`
                <rect x=${x} y=${y} width=${Math.max(barW - 2, 1)} height=${bh}
                  class="ts-bar" rx="1">
                  <title>${p.Hits} hits — ${new Date(p.Bucket * 1000).toLocaleString()}</title>
                </rect>
              `
            })}
            <!-- X-axis labels -->
            ${xLabels.map(l => html`
              <text x=${l.x} y=${h - 8} text-anchor="middle" class="ts-axis-label">${l.text}</text>
            `)}
          </svg>
        </div>
      </div>
    `
  }
}
TimeseriesChart.define()

// --- Top paths table ---

class TopPaths extends CoupElement {
  static tag = 'top-paths'
  static subscribe = { statsStore: ['loading', 'stats', 'drillPath'] }

  template() {
    const { loading, stats, drillPath } = statsStore.state
    if (drillPath) return html`` // hidden in drill-down mode
    if (loading || !stats) return html``
    const paths = stats.ByPath || []
    if (!paths.length) return html`<p class="muted">No pages recorded.</p>`

    return html`
      <table class="table-striped">
        <thead>
          <tr><th>Path</th><th>Title</th><th class="num">Hits</th></tr>
        </thead>
        <tbody>
          ${repeat(paths, (p) => p.Path + p.Title, (p) => html`
            <tr class="top-path-row" @click=${() => drillDown(p.Path)}>
              <td class="mono">${p.Path}</td>
              <td>${p.Title || '—'}</td>
              <td class="num">${p.Num.toLocaleString()}</td>
            </tr>
          `)}
        </tbody>
      </table>
    `
  }
}
TopPaths.define()

// --- Path detail (drill-down) view ---

// Shows per-page stats: time-series chart, summary cards, and breakdowns
// for a single path. The SummaryRow, TimeseriesChart, BreakdownPanel, and
// DevicePanel components all read from the same statsStore, so they
// automatically render path-filtered data when drillPath is set.
class PathDetail extends CoupElement {
  static tag = 'path-detail'
  static subscribe = { statsStore: ['drillPath', 'loading', 'stats'] }

  template() {
    const { drillPath, stats } = statsStore.state
    if (!drillPath) return html``

    // Find the title for this path from stats.ByPath — but ByPath is skipped
    // in drill-down mode, so derive from NamedCounts or just show the path.
    let title = ''
    if (stats && stats.NamedCounts) {
      // Title isn't in NamedCounts; just show the path.
    }
    title = title || drillPath

    return html`
      <div class="col gap-lg">
        <div class="row between wrap">
          <div>
            <h2>${title}</h2>
            <p class="muted text-sm">Per-page breakdown</p>
          </div>
          <button class="btn btn-sm btn-ghost" @click=${() => drillBack()}>
            ← Back to overview
          </button>
        </div>

        <summary-row></summary-row>
        <timeseries-chart></timeseries-chart>

        <section class="grid grid-2 gap-lg">
          <breakdown-panel type="browser" title="Browsers"></breakdown-panel>
          <breakdown-panel type="os" title="Operating Systems"></breakdown-panel>
        </section>
        <section class="grid grid-2 gap-lg">
          <breakdown-panel type="referer" title="Referers"></breakdown-panel>
          <device-panel></device-panel>
        </section>
        <section>
          <breakdown-panel type="WxH" title="Screen Sizes"></breakdown-panel>
        </section>
      </div>
    `
  }
}
PathDetail.define()

// --- Breakdown panel (for referer/browser/os/viewport) ---

class BreakdownPanel extends CoupElement {
  static tag = 'breakdown-panel'
  static props = { type: String, title: String }
  static subscribe = { statsStore: 'stats' }

  template() {
    const stats = statsStore.state.stats
    if (!stats || !stats.NamedCounts) return html``
    const items = stats.NamedCounts[this.type] || []
    if (!items.length) return html``
    const max = Math.max(...items.map((i) => i.Num), 1)

    return html`
      <div class="card">
        <div class="card-body">
          <h3 class="card-title">${this.title}</h3>
          <div class="col gap-xs">
            ${repeat(items, (i) => i.Name, (i) => html`
              <div class="breakdown-row">
                <span class="breakdown-name">${i.Name || '(none)'}</span>
                <div class="bar-wrap">
                  <div class="bar" style="width: ${(i.Num / max * 100).toFixed(1)}%"></div>
                </div>
                <span class="breakdown-num">${i.Num.toLocaleString()}</span>
              </div>
            `)}
          </div>
        </div>
      </div>
    `
  }
}
BreakdownPanel.define()

// --- Device breakdown panel (from stats.DeviceBreakdown) ---

class DevicePanel extends CoupElement {
  static tag = 'device-panel'
  static subscribe = { statsStore: ['loading', 'stats'] }

  template() {
    const { loading, stats } = statsStore.state
    if (loading || !stats || !stats.DeviceBreakdown) return html``
    const db = stats.DeviceBreakdown
    const entries = Object.entries(db).sort((a, b) => b[1] - a[1])
    if (!entries.length) return html``
    const max = Math.max(...entries.map(e => e[1]), 1)

    return html`
      <div class="card">
        <div class="card-body">
          <h3 class="card-title">Devices</h3>
          <div class="col gap-xs">
            ${repeat(entries, (e) => e[0], (e) => html`
              <div class="breakdown-row">
                <span class="breakdown-name">${e[0]}</span>
                <div class="bar-wrap">
                  <div class="bar" style="width: ${(e[1] / max * 100).toFixed(1)}%"></div>
                </div>
                <span class="breakdown-num">${e[1].toLocaleString()}</span>
              </div>
            `)}
          </div>
        </div>
      </div>
    `
  }
}
DevicePanel.define()

// --- Main dashboard ---

class GoalDashboard extends CoupElement {
  static tag = 'goal-dashboard'
  static subscribe = { statsStore: ['loading', 'error', 'drillPath'] }

  connected() {
    fetchStats()
  }

  disconnected() {
    setAutoRefresh(false)
  }

  template() {
    return html`
      <div class="container pad-lg col gap-lg">
        <header class="row between wrap">
          <h1>📊 goal</h1>
          <range-selector></range-selector>
        </header>

        <custom-range-picker></custom-range-picker>

        <path-detail></path-detail>

        ${statsStore.state.drillPath === '' ? html`
          <summary-row></summary-row>
          <timeseries-chart></timeseries-chart>

          <section>
            <h2>Top Pages</h2>
            <top-paths></top-paths>
          </section>

          <section class="grid grid-2 gap-lg">
            <breakdown-panel type="browser" title="Browsers"></breakdown-panel>
            <breakdown-panel type="os" title="Operating Systems"></breakdown-panel>
          </section>

          <section class="grid grid-2 gap-lg">
            <breakdown-panel type="referer" title="Referers"></breakdown-panel>
            <device-panel></device-panel>
          </section>

          <section>
            <breakdown-panel type="WxH" title="Screen Sizes"></breakdown-panel>
          </section>
        ` : html``}

        <footer class="muted text-sm">
          goal analytics — self-hosted
        </footer>
      </div>
    `
  }
}
GoalDashboard.define()