import { describe, expect, it } from 'vitest'
import { pageInfo, pageOf, withPage } from './paging'

describe('pageOf', () => {
  it('reads a whole number from 1 up', () => {
    expect(pageOf('3')).toBe(3)
    expect(pageOf(2)).toBe(2)
  })

  it('takes anything else for the first page', () => {
    for (const value of [null, undefined, '', '0', '-1', '2.5', 'abc', true]) {
      expect(pageOf(value)).toBe(1)
    }
  })
})

describe('withPage', () => {
  it('sets the page and keeps the other parameters', () => {
    expect(withPage('?q=tea', 2)).toBe('?q=tea&page=2')
    expect(withPage(new URLSearchParams('page=4&q=tea'), 5)).toBe('?page=5&q=tea')
  })

  it('drops the parameter on the first page', () => {
    expect(withPage('?page=3', 1)).toBe('')
    expect(withPage('?q=tea&page=3', 1)).toBe('?q=tea')
  })
})

describe('pageInfo', () => {
  it('counts the items and pages', () => {
    expect(pageInfo({ page: 2, pageSize: 20, total: 57 })).toEqual({ from: 21, to: 40, pages: 3 })
    expect(pageInfo({ page: 3, pageSize: 20, total: 57 })).toEqual({ from: 41, to: 57, pages: 3 })
  })

  it('has one page when there is nothing', () => {
    expect(pageInfo({ page: 1, pageSize: 20, total: 0 })).toEqual({ from: 0, to: 0, pages: 1 })
  })
})
