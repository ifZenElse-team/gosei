// The session of the application's own accounts: who is signed in, signing
// in and out. The session is a cookie the browser keeps and sends with
// every request by itself — this code never sees it — and the backend
// refuses the requests another site makes the browser send; requests of
// this application pass by themselves.
import { ApiError, client, unwrap } from './client'
import type { components } from './schema'

/** Who is signed in. */
export type Me = components['schemas']['SessionMe']

/** Who is signed in, or null when nobody is. */
export async function me(): Promise<Me | null> {
  try {
    return await unwrap(client.GET('/v1/auth/me'))
  } catch (e) {
    if (e instanceof ApiError && e.problem.errorCode === 'unauthenticated') return null
    throw e
  }
}

/** Signs in; the backend sets the session cookie. */
export async function signIn(email: string, password: string): Promise<void> {
  await unwrap(client.POST('/v1/auth/sign-in', { body: { email, password } }))
}

/** Signs out: the backend ends the session and removes the cookie. */
export async function signOut(): Promise<void> {
  await unwrap(client.POST('/v1/auth/sign-out'))
}
