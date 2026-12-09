import { describe, expect, it } from 'vitest'
import { mayDo, mayOpen, redirectFor, safeNext, signInPath } from './access'

describe('safeNext', () => {
  it('keeps a path of this application', () => {
    expect(safeNext('/orders')).toBe('/orders')
    expect(safeNext('/orders?page=2#top')).toBe('/orders?page=2#top')
  })

  it('never leads to another site', () => {
    for (const next of ['https://evil.example', '//evil.example', '/\\evil.example', '/\t/evil.example', 'javascript:alert(1)', 'orders', '', null, undefined]) {
      expect(safeNext(next)).toBe('/')
    }
  })

  it('does not come back to the sign-in page', () => {
    expect(safeNext('/sign-in?next=%2Forders')).toBe('/')
  })
})

describe('signInPath', () => {
  it('carries the page to come back to', () => {
    expect(signInPath('/orders?page=2')).toBe('/sign-in?next=%2Forders%3Fpage%3D2')
    expect(signInPath('/')).toBe('/sign-in')
    expect(signInPath('https://evil.example')).toBe('/sign-in')
  })
})

describe('redirectFor', () => {
  const ann = { roles: ['editor'] }

  it('lets anybody open a page without access', () => {
    expect(redirectFor(null, undefined, '/')).toBeNull()
    expect(redirectFor(null, {}, '/about')).toBeNull()
  })

  it('sends a visitor to sign in, and back', () => {
    expect(redirectFor(null, { signedIn: true }, '/orders?page=2')).toBe('/sign-in?next=%2Forders%3Fpage%3D2')
    expect(redirectFor(ann, { signedIn: true }, '/orders')).toBeNull()
  })

  it('sends a user without the role to the start page', () => {
    expect(redirectFor(ann, { roles: ['admin'] }, '/users')).toBe('/')
    expect(redirectFor(ann, { roles: ['admin', 'editor'] }, '/users')).toBeNull()
    expect(redirectFor(null, { roles: ['admin'] }, '/users')).toBe('/sign-in?next=%2Fusers')
  })

  it('leaves out of the navigation what needs a role the user lacks', () => {
    expect(mayOpen(null, { signedIn: true })).toBe(true)
    expect(mayOpen(ann, { roles: ['admin'] })).toBe(false)
    expect(mayOpen(ann, { roles: ['editor'] })).toBe(true)
  })
})

describe('mayDo', () => {
  const ann = { roles: ['editor'] }

  it('lets anybody do what needs no access', () => {
    expect(mayDo(null, undefined)).toBe(true)
    expect(mayDo(null, {})).toBe(true)
  })

  it('wants a signed-in user, and one of the roles', () => {
    expect(mayDo(null, { signedIn: true })).toBe(false)
    expect(mayDo(ann, { signedIn: true })).toBe(true)
    expect(mayDo(null, { roles: ['editor'] })).toBe(false)
    expect(mayDo(ann, { roles: ['operator', 'admin'] })).toBe(false)
    expect(mayDo(ann, { roles: ['operator', 'editor'] })).toBe(true)
  })
})
