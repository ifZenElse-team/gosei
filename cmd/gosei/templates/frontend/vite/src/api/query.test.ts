import { describe, expect, it } from 'vitest'
import { type QueryKey, belongsTo, moduleOf, queryOptions } from './query'

// Any path, whatever the API of this project has.
const anyQuery = queryOptions as unknown as (path: string, init?: object) => { queryKey: QueryKey }

describe('the keys of queries', () => {
  it('are the path of the operation and its parameters', () => {
    expect(anyQuery('/v1/orders', { params: { query: { page: 2, pageSize: 20 } } }).queryKey).toEqual(['/v1/orders', { query: { page: 2, pageSize: 20 } }])
    expect(anyQuery('/v1/orders/{id}', { params: { path: { id: 'a' } } }).queryKey).toEqual(['/v1/orders/{id}', { path: { id: 'a' } }])
    expect(anyQuery('/v1/orders').queryKey).toEqual(['/v1/orders', {}])
  })

  it('name the module of a path', () => {
    expect(moduleOf('/v1/orders')).toBe('/v1/orders')
    expect(moduleOf('/v1/orders/{id}')).toBe('/v1/orders')
    expect(moduleOf('/v1/auth/me/sessions/{id}')).toBe('/v1/auth')
  })

  it('tell the queries of a module from those of another', () => {
    expect(belongsTo(['/v1/orders', { query: { page: 2 } }], '/v1/orders')).toBe(true)
    expect(belongsTo(['/v1/orders/{id}', { path: { id: 'a' } }], '/v1/orders')).toBe(true)
    expect(belongsTo(['/v1/orderlines', {}], '/v1/orders')).toBe(false)
    expect(belongsTo([42], '/v1/orders')).toBe(false)
  })
})
