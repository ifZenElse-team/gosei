// Who may see a page, for the application's own accounts. The current user
// is a query like any other (meQuery), asked once and shared by every part
// of the application; signing in and out are mutations of /v1/auth, so
// meQuery refetches after either by itself (see query.ts).
import { me } from './session'
import { mutationOptions } from './query'

/** Who may open a page: anybody (no access), a signed-in user, or one with any of the roles. */
export type Access = { signedIn?: boolean; roles?: readonly string[] }

/** The path of the sign-in page. */
export const signInRoute = '/sign-in'

/** The query of who is signed in: null when nobody is. */
export const meQuery = {
  queryKey: ['/v1/auth/me', {}] as const,
  queryFn: me,
  staleTime: 60_000,
}

/** Signs in: { body: { email, password } }. The backend sets the session cookie. */
export const signInMutation = mutationOptions('post', '/v1/auth/sign-in')

/** Signs out: the backend ends the session and removes the cookie. */
export const signOutMutation = mutationOptions('post', '/v1/auth/sign-out')

/**
 * Where a navigation to target must go instead, for the user (null: nobody
 * signed in), or null when the user may open it: the sign-in page, coming
 * back to target afterwards, when the page needs a signed-in user; the
 * start page when it needs a role the user lacks.
 */
export function redirectFor(user: { roles: readonly string[] } | null, access: Access | undefined, target: string): string | null {
  if (!access || (!access.signedIn && !access.roles?.length)) return null
  if (user === null) return signInPath(target)
  if (access.roles?.length && !access.roles.some((role) => user.roles.includes(role))) return '/'
  return null
}

/** Whether the user may open a page of the access: for the navigation, which leaves out what they may not. */
export function mayOpen(user: { roles: readonly string[] } | null, access: Access | undefined): boolean {
  return !access?.roles?.length || (user !== null && access.roles.some((role) => user.roles.includes(role)))
}

/**
 * Whether the user may do what needs the access — for a button or a link
 * of a page, which a user who may not use it should not see: a signed-in
 * user for { signedIn: true }, one with any of the roles for { roles };
 * anybody for no access. It only spares the user a refusal: the backend
 * checks the access of every operation.
 *
 *   mayDo(user, { roles: ['operator', 'admin'] })
 */
export function mayDo(user: { roles: readonly string[] } | null, access: Access | undefined): boolean {
  if (!access || (!access.signedIn && !access.roles?.length)) return true
  if (user === null) return false
  return !access.roles?.length || access.roles.some((role) => user.roles.includes(role))
}

/** The sign-in page, with the page to come back to: /sign-in?next=%2Forders%3Fpage%3D2. */
export function signInPath(next: string): string {
  const back = safeNext(next)
  return back === '/' ? signInRoute : `${signInRoute}?next=${encodeURIComponent(back)}`
}

/**
 * The page to go to after signing in, from the next parameter: a path of
 * this application only, never another site. "/orders?page=2" stays;
 * "https://evil.example", "//evil.example", "/\evil.example",
 * "javascript:…", the sign-in page itself, and anything absent are the
 * start page, "/".
 */
export function safeNext(next: string | null | undefined): string {
  if (!next || !next.startsWith('/') || next.startsWith('//') || next.startsWith('/\\')) return '/'
  // What the browser would make of it: a URL of another origin is refused.
  const base = 'http://local.invalid'
  let url: URL
  try {
    url = new URL(next, base)
  } catch {
    return '/'
  }
  if (url.origin !== base || url.pathname === signInRoute) return '/'
  return url.pathname + url.search + url.hash
}
