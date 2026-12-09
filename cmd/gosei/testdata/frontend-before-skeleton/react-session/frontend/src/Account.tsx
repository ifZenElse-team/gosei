import { type FormEvent, useEffect, useState } from 'react'
import { describeError } from './api/client.ts'
import { type Me, me, signIn, signOut } from './api/session.ts'

/**
 * Who is signed in, with a form to sign in or a button to sign out. After
 * either the page reloads, so that everything on it asks the backend again
 * as the new user.
 */
export function Account() {
  const [user, setUser] = useState<Me | null | undefined>(undefined)
  const [email, setEmail] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')

  useEffect(() => {
    me().then(setUser, (e) => setError(describeError(e)))
  }, [])

  async function submit(event: FormEvent) {
    event.preventDefault()
    try {
      await signIn(email, password)
      location.reload()
    } catch (e) {
      setError(describeError(e))
    }
  }

  async function leave() {
    try {
      await signOut()
      location.reload()
    } catch (e) {
      setError(describeError(e))
    }
  }

  return (
    <section className="card">
      <h2>Account</h2>
      {user === undefined ? null : user ? (
        <p>
          Signed in as <strong>{user.email || user.id}</strong>{' '}
          <button type="button" onClick={leave}>
            Sign out
          </button>
        </p>
      ) : (
        <form onSubmit={submit}>
          <input type="email" value={email} onChange={(e) => setEmail(e.target.value)} placeholder="E-mail" aria-label="E-mail" autoComplete="username" />
          <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} placeholder="Password" aria-label="Password" autoComplete="current-password" />
          <button type="submit">Sign in</button>
        </form>
      )}
      {error && <p className="error">{error}</p>}
    </section>
  )
}
