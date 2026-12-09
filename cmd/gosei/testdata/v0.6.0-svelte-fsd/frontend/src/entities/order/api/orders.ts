// The orders module of the API for the pages: its type, its queries and
// its mutations. Paths, parameters, bodies and responses are all typed by
// schema.d.ts, generated from the API types of the module (dto.go in
// internal/orders): when the backend changes, whatever no longer matches
// it fails the type check. An operation added to the module later gets its
// line here the same way: queryOptions for a GET, mutationOptions for the
// rest — never a fetch call or a query key of its own.
import type { MethodResponse } from 'openapi-fetch'
import { client, mutationOptions, queryOptions } from '@/shared/api'

/** One order, as the API returns it. */
export type Order = MethodResponse<typeof client, 'get', '/v1/orders/{id}'>

/** The queries of the module; each refetches after any of its mutations. */
export const orderQueries = {
  /** A page of orders, newest first: { items, total, page, pageSize }. */
  page: (page: number, pageSize = 20) => queryOptions('/v1/orders', { params: { query: { page, pageSize } } }),
  /** One order. */
  one: (id: string) => queryOptions('/v1/orders/{id}', { params: { path: { id } } }),
}

/** The mutations of the module; their variables are the request: { params, body }. */
export const orderMutations = {
  /** Creates one: { body: { name } }. */
  create: mutationOptions('post', '/v1/orders'),
  /** Changes what the body gives: { params: { path: { id } }, body: { name } }. */
  update: mutationOptions('patch', '/v1/orders/{id}'),
  /** Deletes one: { params: { path: { id } } }. */
  delete: mutationOptions('delete', '/v1/orders/{id}'),
}
