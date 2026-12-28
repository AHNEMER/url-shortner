import { useState } from 'react'
import Dashboard from './Dashboard.jsx'

export default function App() {
  const [view, setView] = useState('shorten')
  const [url, setUrl] = useState('')
  const [result, setResult] = useState(null)
  const [error, setError] = useState('')
  const [copyError, setCopyError] = useState('')
  const [busy, setBusy] = useState(false)
  const [copied, setCopied] = useState(false)

  async function shorten(event) {
    event.preventDefault()
    setError('')
    setCopyError('')
    setCopied(false)
    setResult(null)

    const trimmed = url.trim()
    if (!trimmed) {
      setError('Enter a URL to shorten.')
      return
    }

    setBusy(true)
    try {
      const response = await fetch('/api/shorten', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ url: trimmed }),
      })
      const data = await response.json()
      if (!response.ok) {
        setError(data.error || 'Could not shorten that URL.')
        return
      }
      setResult(data)
    } catch {
      setError('The shortener is not reachable. Start the Go server and try again.')
    } finally {
      setBusy(false)
    }
  }

  async function copyShortUrl() {
    if (!result) return
    setCopyError('')
    try {
      await navigator.clipboard.writeText(result.shortUrl)
      setCopied(true)
    } catch {
      setCopyError('Could not copy the short URL. Select it and copy it yourself.')
    }
  }

  return (
    <div className="page">
      <header className="top">
        <p className="mark">Fold</p>
        <nav className="nav" aria-label="Main">
          <button
            type="button"
            className={view === 'shorten' ? 'nav-btn is-active' : 'nav-btn'}
            onClick={() => setView('shorten')}
          >
            Shorten
          </button>
          <button
            type="button"
            className={view === 'analytics' ? 'nav-btn is-active' : 'nav-btn'}
            onClick={() => setView('analytics')}
          >
            Analytics
          </button>
        </nav>
      </header>

      {view === 'analytics' ? (
        <Dashboard />
      ) : (
        <main className="sheet">
          <h1>Shorten a long URL</h1>
          <p className="lede">
            Paste a full address. Fold returns a short link you can copy and share.
          </p>

          <form className="form" onSubmit={shorten} noValidate>
            <label htmlFor="url">Long URL</label>
            <div className="row">
              <input
                id="url"
                name="url"
                type="text"
                inputMode="url"
                autoComplete="url"
                placeholder="https://example.com/a-very-long-path"
                value={url}
                onChange={(event) => setUrl(event.target.value)}
                aria-invalid={Boolean(error)}
                aria-describedby={error ? 'form-error' : undefined}
              />
              <button type="submit" disabled={busy}>
                {busy ? 'Shortening…' : 'Shorten URL'}
              </button>
            </div>
            {error ? (
              <p className="error" id="form-error" role="alert">
                {error}
              </p>
            ) : null}
          </form>

          {result ? (
            <section className="ticket" aria-live="polite">
              <p className="ticket-label">Short URL</p>
              <div className="ticket-row">
                <a href={result.shortUrl} target="_blank" rel="noreferrer">
                  {result.shortUrl}
                </a>
                <button type="button" className="copy" onClick={copyShortUrl}>
                  {copied ? 'Copied' : 'Copy link'}
                </button>
              </div>
              {copyError ? (
                <p className="error" role="alert">
                  {copyError}
                </p>
              ) : null}
              <p className="original">
                Opens <span>{result.originalUrl}</span>
              </p>
              <button type="button" className="text-btn" onClick={() => setView('analytics')}>
                View analytics
              </button>
            </section>
          ) : null}
        </main>
      )}
    </div>
  )
}
