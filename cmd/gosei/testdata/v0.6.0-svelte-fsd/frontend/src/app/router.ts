import { createRouter, type HooksContext, type Routes, serializeSearch } from 'sv-router'
import { NotFoundPage } from '@/pages/not-found'
import { meQuery, queryClient, redirectFor, signInPath, signInRoute, whenTheSessionEnds } from '@/shared/api'
import { isAt, pages, type Page } from './routes'

// The routes of sv-router: every page of routes.ts, the sign-in page, and
// the page for any other path; App.svelte draws the shell around all but
// those with shell: false (withShell). In production the backend answers a
// page navigation to any path with index.html, so a reload keeps the page.
const routes: Routes = { '*': NotFoundPage }
for (const page of pages) {
  // A page with access is a level of its own, with the guard as its hook;
  // the start page is the root level, whose hooks are those of every page.
  if (page.access && page.path !== '/') {
    routes[page.path] = { '/': page.load, hooks: { beforeLoad: (context) => guard(page, context) } }
  } else {
    routes[page.path] = page.load
  }
}
const home = pages.find((page) => page.path === '/' && page.access)
if (home) routes.hooks = { beforeLoad: (context) => (context.pathname === '/' ? guard(home, context) : undefined) }
routes[signInRoute] = () => import('@/pages/sign-in').then((m) => ({ default: m.SignInPage }))

/** The router: <Router /> shows the page of the URL. */
export const router = createRouter(routes)

/** Whether the page at path is the one shown, for the navigation; reactive. */
export function isCurrent(path: string): boolean {
  // The paths of routes.ts are strings, not the literal types sv-router checks.
  const active = router.isActive as unknown as { (path: string): boolean; startsWith(path: string): boolean }
  return path === '/' ? active('/') : active.startsWith(path)
}

/** Whether the page shown is drawn inside the shell: all but those with shell: false; reactive. */
export function withShell(): boolean {
  // Reading the route makes it reactive; the address of the browser is the
  // page shown, also on the first render, before sv-router has read it.
  void router.route.pathname
  return !pages.some((page) => page.shell === false && isAt(page, location.pathname))
}

/** Goes to a path that may carry a query string: /sign-in?next=…. */
function go(to: string) {
  const url = new URL(to, location.origin)
  return router.navigate(url.pathname as never, { search: url.search })
}

/**
 * Runs before a page that declares its access opens: a visitor goes to the
 * sign-in page and comes back afterwards; a user without the role goes to
 * the start page.
 */
async function guard(page: Page, { pathname, search }: HooksContext) {
  if (!page.access) return
  // A backend that cannot be reached is nobody signed in: the sign-in page says why.
  const user = await queryClient.ensureQueryData(meQuery).catch(() => null)
  const to = redirectFor(user, page.access, pathname + (serializeSearch(search) ?? ''))
  if (to) throw go(to)
}

// A call refused because the session ended — it expired, or was ended
// elsewhere: to the sign-in page, and back to this page afterwards.
whenTheSessionEnds(() => {
  if (location.pathname !== signInRoute) void go(signInPath(location.pathname + location.search))
})
