import { describe, expect, it } from 'vitest'
import { isAt, type Page } from './routes'

const page = (path: Page['path']): Page => ({ path, load: () => Promise.reject(new Error('not loaded')) })

describe('isAt', () => {
  it('is the path of the page, its parameters any segment', () => {
    expect(isAt(page('/'), '/')).toBe(true)
    expect(isAt(page('/unsubscribe'), '/unsubscribe')).toBe(true)
    expect(isAt(page('/unsubscribe'), '/unsubscribe/')).toBe(true)
    expect(isAt(page('/orders/:id'), '/orders/42')).toBe(true)
    expect(isAt(page('/Orders'), '/orders')).toBe(true)
  })

  it('is no other path', () => {
    expect(isAt(page('/'), '/orders')).toBe(false)
    expect(isAt(page('/orders'), '/orders/42')).toBe(false)
    expect(isAt(page('/orders/:id'), '/orders')).toBe(false)
    expect(isAt(page('/orders/:id'), '/invoices/42')).toBe(false)
  })
})
