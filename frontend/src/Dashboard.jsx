import { useEffect, useState } from 'react'

function formatHour(value) {
  return new Date(value).toLocaleString([], {
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
  })
}

export default function Dashboard() {
  const [links, setLinks] = useState([])
  const [selected, setSelected] = useState(null)
  const [detail, setDetail] = useState(null)
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(true)

  async function loadList() {
    setBusy(true)
    setError('')
    try {
      const response = await fetch('/api/analytics')
      const data = await response.json()
      if (!response.ok) {
        setError(data.error || 'Could not load analytics.')
        return
      }
      setLinks(data.links || [])
    } catch {
      setError('The shortener is not reachable. Start the Go server and try again.')
    } finally {
      setBusy(false)
    }
  }

  async function loadDetail(code) {
    setSelected(code)
    setDetail(null)
    setError('')
    try {
      const response = await fetch(`/api/analytics/${code}`)
      const data = await response.json()
      if (!response.ok) {
        setError(data.error || 'Could not load that short URL.')
        return
      }
      setDetail(data)
    } catch {
      setError('The shortener is not reachable. Start the Go server and try again.')
    }
  }

  useEffect(() => {
    loadList()
  }, [])

  const maxClicks = Math.max(1, ...(detail?.hours || []).map((hour) => hour.clicks))

  return (
    <main className="sheet">
      <div className="dash-head">
        <div>
          <h1>Link analytics</h1>
          <p className="lede">See how many times each short URL has been opened. The list shows the 50 most opened links.</p>
        </div>
        <button type="button" className="copy" onClick={loadList} disabled={busy}>
          {busy ? 'Refreshing…' : 'Refresh counts'}
        </button>
      </div>

      {error ? (
        <p className="error" role="alert">
          {error}
        </p>
      ) : null}

      {!busy && links.length === 0 ? (
        <p className="empty">No short links yet. Create one, open it, then refresh this page.</p>
      ) : null}

      {detail ? (
        <section className="detail" aria-live="polite">
          <p className="ticket-label">{detail.code}</p>
          <p className="original">
            Opens <span>{detail.originalUrl}</span>
          </p>
          <p className="total-line">{detail.total} {detail.total === 1 ? 'click' : 'clicks'} in total</p>
          {detail.hours.length === 0 ? (
            <p className="empty">This link has not been opened yet.</p>
          ) : (
            <ul className="hours">
              {detail.hours.map((hour) => (
                <li key={hour.hour}>
                  <span>{formatHour(hour.hour)}</span>
                  <span className="bar-track">
                    <span
                      className="bar"
                      style={{ width: `${(hour.clicks / maxClicks) * 100}%` }}
                    />
                  </span>
                  <span>{hour.clicks}</span>
                </li>
              ))}
            </ul>
          )}
        </section>
      ) : null}

      {links.length > 0 ? (
        <ul className="link-list">
          {links.map((link) => (
            <li key={link.code}>
              <button
                type="button"
                className={selected === link.code ? 'link-row is-active' : 'link-row'}
                onClick={() => loadDetail(link.code)}
              >
                <span className="link-code">{link.code}</span>
                <span className="link-url">{link.originalUrl}</span>
                <span className="link-total">{link.total} {link.total === 1 ? 'click' : 'clicks'}</span>
              </button>
            </li>
          ))}
        </ul>
      ) : null}
    </main>
  )
}
