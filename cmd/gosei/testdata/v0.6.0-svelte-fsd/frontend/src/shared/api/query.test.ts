import { describe, expect, it } from 'vitest'
import { type MutationScope, type QueryKey, belongsTo, moduleOf, mutationOptions, postQueryOptions, queryOptions } from './query'

// Any path, whatever the API of this project has.
const anyQuery = queryOptions as unknown as (path: string, init?: object) => { queryKey: QueryKey }
const anyPostQuery = postQueryOptions as unknown as (path: string, init?: object) => { queryKey: QueryKey }
const anyMutation = mutationOptions as unknown as (method: string, path: string, scope?: MutationScope) => { meta: { invalidates: readonly string[] } }

describe('the keys of queries', () => {
  it('are the path of the operation and its parameters', () => {
    expect(anyQuery('/v1/orders', { params: { query: { page: 2, pageSize: 20 } } }).queryKey).toEqual(['/v1/orders', { query: { page: 2, pageSize: 20 } }])
    expect(anyQuery('/v1/orders/{id}', { params: { path: { id: 'a' } } }).queryKey).toEqual(['/v1/orders/{id}', { path: { id: 'a' } }])
    expect(anyQuery('/v1/orders').queryKey).toEqual(['/v1/orders', {}])
  })

  it('of a POST that only reads carry its body, and are never those of a GET', () => {
    expect(anyPostQuery('/v1/templates/preview', { body: { html: '<p>Hi</p>' } }).queryKey).toEqual(['/v1/templates/preview', { body: { html: '<p>Hi</p>' } }])
    expect(anyPostQuery('/v1/lists/{id}/preview', { params: { path: { id: 'a' } }, body: { limit: 5 } }).queryKey).toEqual(['/v1/lists/{id}/preview', { path: { id: 'a' }, body: { limit: 5 } }])
    expect(anyPostQuery('/v1/orders/preview').queryKey).toEqual(['/v1/orders/preview', { body: null }])
    // Another body is another query.
    expect(anyPostQuery('/v1/templates/preview', { body: { html: 'a' } }).queryKey).not.toEqual(anyPostQuery('/v1/templates/preview', { body: { html: 'b' } }).queryKey)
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

describe('what a mutation refetches', () => {
  it('is its own module', () => {
    expect(anyMutation('patch', '/v1/orders/{id}').meta.invalidates).toEqual(['/v1/orders'])
  })

  it('and the modules it names', () => {
    expect(anyMutation('post', '/v1/subscribers', { invalidates: ['/v1/lists', '/v1/delivery/messages'] }).meta.invalidates).toEqual(['/v1/subscribers', '/v1/lists', '/v1/delivery/messages'])
  })

  it('is every query under any of them', () => {
    const modules = ['/v1/subscribers', '/v1/lists/{id}/members']
    expect(belongsTo(['/v1/subscribers/{id}', {}], modules)).toBe(true)
    expect(belongsTo(['/v1/lists/{id}/members', { path: { id: 'a' } }], modules)).toBe(true)
    expect(belongsTo(['/v1/lists/{id}', { path: { id: 'a' } }], modules)).toBe(false)
    expect(belongsTo(['/v1/orders', {}], [])).toBe(false)
  })
})
