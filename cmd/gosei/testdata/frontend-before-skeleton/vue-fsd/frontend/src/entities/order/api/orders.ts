// The calls of the orders module. Paths, parameters, bodies and responses
// are all typed by schema.d.ts, generated from the API types of the module
// (dto.go in internal/orders): when the backend changes, whatever here no
// longer matches it fails the type check.
import type { MethodResponse } from 'openapi-fetch'
import { client, unwrap } from '@/shared/api'

/** One order, as the API returns it. */
export type Order = MethodResponse<typeof client, 'get', '/v1/orders/{id}'>

/** The newest items, newest first, and how many there are in total. */
export async function latestOrders(count: number): Promise<{ items: Order[]; total: number }> {
  // The list is newest first, so its first page holds the newest.
  const { items, total } = await unwrap(client.GET('/v1/orders', { params: { query: { page: 1, pageSize: count } } }))
  return { items, total }
}

/** Creates one order; the backend validates the request. */
export function createOrder(name: string): Promise<Order> {
  return unwrap(client.POST('/v1/orders', { body: { name } }))
}
