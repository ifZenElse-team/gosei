// The query layer: the operations of the API as TanStack Query options,
// typed by schema.d.ts. It is the same for React, Vue and Svelte — the
// options are plain objects that useQuery / createQuery and useMutation /
// createMutation take as they are — so no page writes a fetch call, a
// wrapper or a query key of its own.
//
//   queryOptions('/v1/orders', { params: { query: { page: 2 } } })
//     → { queryKey: ['/v1/orders', { query: { page: 2 } }], queryFn }
//   postQueryOptions('/v1/templates/preview', { body: { html } })
//     → { queryKey: ['/v1/templates/preview', { body: { html } }], queryFn }
//   mutationOptions('patch', '/v1/orders/{id}')
//     → { mutationKey: ['patch', '/v1/orders/{id}'], mutationFn, meta: { invalidates: ['/v1/orders'] } }
//
// The key of a query is the path of its operation and its parameters (and
// the body of a POST that only reads), so the same call is cached once,
// whoever makes it. After a mutation succeeds, every query of its module —
// the paths under /v1/<module> — is refetched, and those of the other
// modules it names (queryClient.ts does it for every mutation, by
// meta.invalidates).
import type { FetchResponse, MaybeOptionalInit } from 'openapi-fetch'
import { client, unwrap } from './client'
import type { paths } from './schema'

type Method = 'get' | 'put' | 'post' | 'delete' | 'patch'

/** The paths of the API that have an operation of the method. */
export type PathsWith<M extends Method> = {
  [P in keyof paths]: paths[P] extends { [K in M]: object } ? P : never
}[keyof paths]

/** The request of an operation: params (path, query) and body. */
export type Init<M extends Method, P extends PathsWith<M>> = MaybeOptionalInit<paths[P], M>

type InitArgs<M extends Method, P extends PathsWith<M>> = undefined extends Init<M, P> ? [init?: Init<M, P>] : [init: Init<M, P>]

/** What an operation answers with when it succeeds. */
export type Data<M extends Method, P extends PathsWith<M>> = FetchResponse<paths[P][M] & Record<string | number, unknown>, Init<M, P>, `${string}/${string}`>['data']

/** The key of a query: the path of the operation and its parameters. */
export type QueryKey = readonly [path: string, params: object]

/** The options of the query of a GET operation, for useQuery / createQuery. */
export function queryOptions<P extends PathsWith<'get'>>(path: P, ...[init]: InitArgs<'get', P>) {
  const params = (init as { params?: object } | undefined)?.params ?? {}
  return {
    queryKey: [path, params] as QueryKey,
    queryFn: ({ signal }: { signal: AbortSignal }) => unwrap(call('get', path, { ...(init as object | undefined), signal })) as Promise<NonNullable<Data<'get', P>>>,
  }
}

/**
 * The options of the query of a POST operation that changes nothing — a
 * preview of what the body would make, a lookup by a token kept out of the
 * URL — for useQuery / createQuery. Typed like queryOptions; the body is
 * part of the key, so another body is another query, and an answer to an
 * earlier body never shows for the current one.
 */
export function postQueryOptions<P extends PathsWith<'post'>>(path: P, ...[init]: InitArgs<'post', P>) {
  const { params, body } = (init as { params?: object; body?: unknown } | undefined) ?? {}
  return {
    // A body of null, not undefined, which a key would drop: never the key of a GET of the path.
    queryKey: [path, { ...params, body: body ?? null }] as QueryKey,
    queryFn: ({ signal }: { signal: AbortSignal }) => unwrap(call('post', path, { ...(init as object | undefined), signal })) as Promise<NonNullable<Data<'post', P>>>,
  }
}

/** What a mutation changes besides its own module. */
export type MutationScope = {
  /**
   * The modules (/v1/lists) or paths (/v1/lists/{id}/members) whose
   * queries refetch too once the mutation succeeds: those that show what
   * it changes.
   */
  invalidates?: readonly `/${string}`[]
}

/**
 * The options of the mutation of an operation that changes something, for
 * useMutation / createMutation. Its variables are the request
 * ({ params, body }); once it succeeds, the queries of its module refetch,
 * and those of the modules scope names:
 *
 *   mutationOptions('post', '/v1/subscribers', { invalidates: ['/v1/lists'] })
 */
export function mutationOptions<M extends Exclude<Method, 'get'>, P extends PathsWith<M>>(method: M, path: P, scope: MutationScope = {}) {
  return {
    mutationKey: [method, path] as const,
    mutationFn: (...[init]: InitArgs<M, P>) => unwrap(call(method, path, init)) as Promise<Data<M, P>>,
    meta: { invalidates: [moduleOf(path), ...(scope.invalidates ?? [])] as readonly string[] },
  }
}

/** The module of a path: its first two segments, /v1/orders of /v1/orders/{id}. */
export function moduleOf(path: string): string {
  return path.split('/').slice(0, 3).join('/')
}

/** Whether a query key is of a query under the path of a module, or of any of the modules. */
export function belongsTo(queryKey: readonly unknown[], module: string | readonly string[]): boolean {
  const path = queryKey[0]
  if (typeof path !== 'string') return false
  const modules: readonly string[] = typeof module === 'string' ? [module] : module
  return modules.some((m) => path === m || path.startsWith(m + '/'))
}

function call(method: Method, path: string, init: object | undefined) {
  const send = client[method.toUpperCase() as Uppercase<Method>] as unknown as (path: string, init?: object) => Promise<{ data?: unknown; error?: unknown; response: Response }>
  return send(path, init)
}
