// The client of the backend. Every request and response is typed by
// schema.d.ts, which is generated from the OpenAPI document of the backend:
// never edit it, and never write the types of the API by hand. "gosei dev"
// regenerates it whenever it rebuilds the application; "gosei gen api" does
// it on demand.
//
// Paths are relative: in development the
// Vite dev server proxies them to the backend (vite.config.ts), in
// production the backend serves this application itself.
import createClient from 'openapi-fetch'
import type { components, paths } from './schema'

/** Calls the operations of the API: client.GET(path, …), client.POST(path, …). */
export const client = createClient<paths>()

/** The body of every error response of the backend (RFC 9457). */
export type Problem = components['schemas']['Problem']

export class ApiError extends Error {
  problem: Problem

  constructor(problem: Problem) {
    super(problem.detail || problem.title)
    this.name = 'ApiError'
    this.problem = problem
  }
}

/**
 * Waits for a call of the client and returns the body of its response.
 * Throws ApiError when the backend answers with an error, or cannot be
 * reached at all.
 */
export async function unwrap<T>(call: Promise<{ data?: T; error?: unknown; response: Response }>): Promise<T> {
  let result
  try {
    result = await call
  } catch {
    throw new ApiError({ type: 'about:blank', title: 'Network error', status: 0, detail: 'the backend is not reachable' })
  }
  const { data, error, response } = result
  if (!response.ok) {
    // The backend answers every error with a Problem; something between
    // it and the browser (a proxy) may not.
    const fallback: Problem = { type: 'about:blank', title: response.statusText, status: response.status }
    throw new ApiError(typeof error === 'object' && error !== null ? (error as Problem) : fallback)
  }
  return data as T
}

/** Turns any thrown value into a line to show to the user. */
export function describeError(error: unknown): string {
  if (error instanceof ApiError) {
    const { errorCode, detail, title, errors } = error.problem
    const where = errors?.map((e) => (e.location ? `${e.location}: ${e.message}` : e.message)).join('; ')
    return [errorCode, detail || title, where].filter(Boolean).join(' — ')
  }
  return error instanceof Error ? error.message : String(error)
}

// --- Readiness -------------------------------------------------------------
//
// The probes are not part of the OpenAPI document: they are answered for the
// orchestrator, not as operations of the API. So their types are written
// here, by hand.

export type Check = { status: 'up' | 'down'; error?: string; latencyMs: number }

export type Readiness = {
  /** "unreachable" is not from the backend: the request itself failed. */
  status: 'up' | 'down' | 'unreachable'
  /** One entry per module that reports its health; "db" is the database. */
  checks?: Record<string, Check>
}

/** Asks the backend whether it is ready. Never throws. */
export async function readiness(): Promise<Readiness> {
  try {
    // /readyz answers 503 with the same body when something is down.
    const response = await fetch('/readyz')
    return await response.json()
  } catch {
    return { status: 'unreachable' }
  }
}
