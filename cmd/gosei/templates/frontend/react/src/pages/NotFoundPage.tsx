import { Link, useLocation } from 'react-router'

/** The page for a path no page of routes.ts has. */
export function NotFoundPage() {
  const { pathname } = useLocation()
  return (
    <section className="card">
      <h1>Page not found</h1>
      <p>
        There is no page at <code>{pathname}</code>. <Link to="/">Go to the start page</Link>.
      </p>
    </section>
  )
}
