import { type FormEvent, useCallback, useEffect, useState } from 'react'
import { type Readiness, describeError, readiness } from './api/client.ts'
import { type Order, createOrder, latestOrders } from './api/orders.ts'
import { Account } from './Account.tsx'
import goseiLogo from './assets/gosei.svg'
import reactLogo from './assets/react.svg'

function App() {
  return (
    <main>
      <header>
        <div className="logos">
          <a href="https://github.com/ifzenelse-team/gosei" target="_blank" rel="noreferrer">
            <img src={goseiLogo} alt="gosei logo" />
          </a>
          <span className="plus">+</span>
          <a href="https://react.dev" target="_blank" rel="noreferrer">
            <img src={reactLogo} alt="React logo" />
          </a>
        </div>
        <h1>
          <span>gosei</span> + React
        </h1>
        <p className="lead">
          Edit <code>frontend/src/App.tsx</code> and save: the page updates in place.
        </p>
      </header>

      <Account />

      <Status />
      <Demo />

      <footer>
        <a href="/docs">API documentation</a>
        <a href="https://github.com/ifzenelse-team/gosei/tree/main/docs" target="_blank" rel="noreferrer">
          gosei guide
        </a>
        <a href="https://react.dev" target="_blank" rel="noreferrer">
          React
        </a>
      </footer>
    </main>
  )
}

/** Asks the backend whether it is ready, every few seconds. */
function Status() {
  const [ready, setReady] = useState<Readiness | null>(null)

  useEffect(() => {
    let active = true
    const check = () => readiness().then((r) => active && setReady(r))
    check()
    const timer = setInterval(check, 5000)
    return () => {
      active = false
      clearInterval(timer)
    }
  }, [])

  const reachable = ready !== null && ready.status !== 'unreachable'
  const db = ready?.checks?.db

  return (
    <section className="card">
      <h2>Backend</h2>
      <p className="hint">
        Read from <code>GET /readyz</code>, the endpoint an orchestrator probes.
      </p>
      <div className="status">
        <span className={`dot ${ready === null ? '' : reachable ? 'up' : 'down'}`} />
        <span className="name">API</span>
        <span>
          {ready === null ? 'checking…' : reachable ? 'running' : <>not reachable — is <code>gosei dev</code> running?</>}
        </span>
      </div>
      <div className="status">
        <span className={`dot ${db ? db.status : ''}`} />
        <span className="name">Database</span>
        <span>
          {!db
            ? ready === null
              ? 'checking…'
              : 'unknown'
            : db.status === 'up'
              ? `PostgreSQL connected · ${db.latencyMs} ms`
              : `not connected: ${db.error}`}
        </span>
      </div>
    </section>
  )
}

/** Calls the API of the orders module: creates items and lists the newest. */
function Demo() {
  const [items, setItems] = useState<Order[]>([])
  const [total, setTotal] = useState(0)
  const [name, setName] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const load = useCallback(async () => {
    try {
      const latest = await latestOrders(5)
      setItems(latest.items)
      setTotal(latest.total)
      setError('')
    } catch (e) {
      setError(describeError(e))
    }
  }, [])

  useEffect(() => {
    load()
  }, [load])

  async function submit(event: FormEvent) {
    event.preventDefault()
    setBusy(true)
    try {
      await createOrder(name)
      setName('')
      await load()
    } catch (e) {
      // The backend validates the request; its answer is shown as it is.
      setError(describeError(e))
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="card">
      <h2>Try the API</h2>
      <p className="hint">
        The form sends <code>POST /v1/orders</code>; the list is <code>GET /v1/orders</code>.{' '}
        Items are rows of the <code>orders</code> table in PostgreSQL.{' '}
        Submit an empty name to see how the backend reports a validation error.
      </p>
      <form onSubmit={submit}>
        <input value={name} onChange={(e) => setName(e.target.value)} placeholder="Name" aria-label="Name" />
        <button type="submit" disabled={busy}>
          Add
        </button>
      </form>
      {error && <p className="error">{error}</p>}
      {items.length === 0 ? (
        <p className="empty">Nothing yet. Add the first one.</p>
      ) : (
        <>
          <ul className="items">
            {items.map((item) => (
              <li key={item.id}>
                <span>{item.name}</span>
                <span className="meta" title={item.id}>
                  {item.id.slice(0, 8)} · {new Date(item.createdAt).toLocaleTimeString()}
                </span>
              </li>
            ))}
          </ul>
          <p className="empty">
            {total} in total{total > items.length ? `, the newest ${items.length} shown` : ''}.
          </p>
        </>
      )}
    </section>
  )
}

export default App
