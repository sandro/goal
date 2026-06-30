import { CoupElement, html, repeat, Store } from './coup.js'

// --- Store: shared state for stats data + date range ---

const statsStore = new Store({
  loading: true,
  error: null,
  stats: null,
  range: '7d', // 'today' | '24h' | '7d' | '30d'
})

const RANGES = {
  today: { label: 'Today', days: 0, end: 'now' },
  '24h':  { label: '24 hours', days: 1, end: 'now' },
  '7d':   { label: '7 days', days: 7, end: 'now' },
  '30d':  { label: '30 days', days: 30, end: 'now' },
}

async function fetchStats(range) {
  const r = RANGES[range] || RANGES['7d']
  const end = new Date()
  let start
  if (range === 'today') {
    start = new Date(end.getFullYear(), end.getMonth(), end.getDate())
  } else if (range === '24h') {
    start = new Date(end - 24 * 60 * 60 * 1000)
  } else {
    start = new Date(end - r.days * 24 * 60 * 60 * 1000)
  }

  const qs = new URLSearchParams({
    start: start.toISOString(),
    end: end.toISOString(),
  })

  statsStore.set({ loading: true, error: null })

  try {
    const res = await fetch('/api/stats?' + qs.toString())
    if (!res.ok) throw new Error('HTTP ' + res.status)
    const stats = await res.json()
    statsStore.set({ loading: false, stats })
  } catch (err) {
    statsStore.set({ loading: false, error: err.message })
  }
}

// --- Date range selector ---

class RangeSelector extends CoupElement {
  static tag = 'range-selector'
  static subscribe = { statsStore: 'range' }

  template() {
    const current = statsStore.state.range
    return html`
      <div class="row gap-sm">
        ${Object.entries(RANGES).map(([key, r]) => html`
          <button
            class="btn btn-sm ${current === key ? 'btn-primary' : 'btn-ghost'}"
            @click=${() => this.select(key)}
          >${r.label}</button>
        `)}
      </div>
    `
  }

  select(key) {
    statsStore.set({ range: key })
    fetchStats(key)
  }
}
RangeSelector.define()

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
    return html`
      <div class="grid grid-auto gap-md">
        <stat-card label="Total Hits" .value=${fmt(stats.TotalHits)}></stat-card>
        <stat-card label="Unique Visitors" .value=${fmt(stats.UniqueVisitors)}></stat-card>
        <stat-card label="Bot Hits" .value=${fmt(stats.BotHits)}
          hint="${fmt(stats.TotalHits ? stats.BotHits / stats.TotalHits * 100 : 0)}% of total"></stat-card>
      </div>
    `
  }
}
SummaryRow.define()

// --- Top paths table ---

class TopPaths extends CoupElement {
  static tag = 'top-paths'
  static subscribe = { statsStore: ['loading', 'stats'] }

  template() {
    const { loading, stats } = statsStore.state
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
            <tr>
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

// --- Main dashboard ---

class GoalDashboard extends CoupElement {
  static tag = 'goal-dashboard'
  static subscribe = { statsStore: ['loading', 'error'] }

  connected() {
    fetchStats(statsStore.state.range)
  }

  template() {
    return html`
      <div class="container pad-lg col gap-lg">
        <header class="row between">
          <h1>📊 goal</h1>
          <range-selector></range-selector>
        </header>

        <summary-row></summary-row>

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
          <breakdown-panel type="WxH" title="Screen Sizes"></breakdown-panel>
        </section>

        <footer class="muted text-sm">
          goal analytics — self-hosted
        </footer>
      </div>
    `
  }
}
GoalDashboard.define()