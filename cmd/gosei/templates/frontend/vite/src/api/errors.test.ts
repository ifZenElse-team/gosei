import { describe, expect, it } from 'vitest'
import { ApiError, retryAfterSeconds } from './client'
import { errorCode, fieldOf, formErrors, userMessage, waitInWords } from './errors'

const invalid = (...errors: { location?: string; message?: string; code?: string }[]) =>
  new ApiError({ type: 'about:blank', title: 'Unprocessable Entity', status: 422, detail: 'validation failed', errorCode: 'invalid_argument', errors })

describe('fieldOf', () => {
  it('is the location without body.', () => {
    expect(fieldOf('body.email')).toBe('email')
    expect(fieldOf('body.address.city')).toBe('address.city')
    expect(fieldOf('body.lines[2].sku')).toBe('lines[2].sku')
  })

  it('is no field outside the body or for the body as a whole', () => {
    for (const location of ['body', 'body.', 'query.page', 'path.id', 'header.X-Tenant', '', undefined]) {
      expect(fieldOf(location)).toBeNull()
    }
  })
})

describe('formErrors', () => {
  it('puts each error under its field and keeps the first message of a field', () => {
    const errors = formErrors(invalid({ location: 'body.name', message: 'expected length >= 1' }, { location: 'body.name', message: 'second' }), ['name'])
    expect(errors).toEqual({ fields: { name: 'expected length >= 1' }, rules: {}, message: '', code: 'invalid_argument', retryAfter: 0 })
  })

  it('gives a nested location to the closest field of the form', () => {
    const errors = formErrors(invalid({ location: 'body.lines[2].sku', message: 'unknown' }, { location: 'body.address.city', message: 'required' }), ['lines', 'address', 'address.city'])
    expect(errors.fields).toEqual({ lines: 'unknown', 'address.city': 'required' })
  })

  it('says once what belongs to no field of the form', () => {
    const errors = formErrors(invalid({ location: 'body.name', message: 'too long' }, { location: 'body.note', message: 'too long' }, { location: 'query.page', message: 'too small' }), ['name'])
    expect(errors.fields).toEqual({ name: 'too long' })
    expect(errors.message).toBe('body.note: too long; query.page: too small')
  })

  it('takes an error without field errors as the message', () => {
    const conflict = new ApiError({ type: 'about:blank', title: 'Conflict', status: 409, detail: 'the update changes nothing', errorCode: 'no_changes' })
    expect(formErrors(conflict, ['name'])).toEqual({ fields: {}, rules: {}, message: 'the update changes nothing', code: 'no_changes', retryAfter: 0 })
    expect(formErrors(new Error('boom'), ['name'])).toEqual({ fields: {}, rules: {}, message: 'boom', code: '', retryAfter: 0 })
  })

  it('is empty without an error', () => {
    expect(formErrors(null, ['name'])).toEqual({ fields: {}, rules: {}, message: '', code: '', retryAfter: 0 })
    expect(formErrors(undefined, ['name'])).toEqual({ fields: {}, rules: {}, message: '', code: '', retryAfter: 0 })
  })

  it('keeps the code of the rule a field breaks', () => {
    const errors = formErrors(invalid({ location: 'body.name', message: 'must not be blank', code: 'blank' }, { location: 'body.note', message: 'too long' }), ['name', 'note'])
    expect(errors.fields).toEqual({ name: 'must not be blank', note: 'too long' })
    expect(errors.rules).toEqual({ name: 'blank' })
  })

  it('says what a refusal about a member is, and where', () => {
    const conflict = new ApiError({
      type: 'about:blank', title: 'Conflict', status: 409, detail: 'a form is not live', errorCode: 'form_unknown',
      errors: [{ location: 'body.forms[1]', message: 'the form is not live', code: 'form_not_live' }],
    })
    const errors = formErrors(conflict, ['forms'])
    expect(errors).toEqual({ fields: { forms: 'the form is not live' }, rules: { forms: 'form_not_live' }, message: 'a form is not live', code: 'form_unknown', retryAfter: 0 })
  })

  it('puts a conflict about one field under the field', () => {
    // web.Conflict("subscriber_email_taken", "…", web.FieldError("body.email", "is taken", email))
    const taken = new ApiError({
      type: 'about:blank', title: 'Conflict', status: 409, detail: 'a subscriber with this address exists already', errorCode: 'subscriber_email_taken',
      errors: [{ location: 'body.email', message: 'is taken' }],
    })
    const errors = formErrors(taken, ['email', 'name'])
    expect(errors.fields).toEqual({ email: 'is taken' })
    expect(errors.message).toBe('a subscriber with this address exists already')
    expect(errors.code).toBe('subscriber_email_taken')
  })
})

describe('userMessage', () => {
  it('hides what the server keeps to itself', () => {
    const failed = new ApiError({ type: 'about:blank', title: 'Internal Server Error', status: 500, detail: 'internal', errorCode: 'internal_error', requestId: 'r-1' })
    expect(userMessage(failed)).toBe('Something went wrong on the server (request r-1). Try again later.')
    expect(userMessage(new ApiError({ type: 'about:blank', title: 'Network error', status: 0 }))).toContain('cannot be reached')
    expect(userMessage(new ApiError({ type: 'about:blank', title: 'Not Found', status: 404 }))).toBe('Not Found')
  })

  it('reads the code of the answer', () => {
    expect(errorCode(invalid())).toBe('invalid_argument')
    expect(errorCode(new Error('x'))).toBe('')
  })
})

describe('too many requests', () => {
  const limited = (retryAfter: number) =>
    new ApiError({ type: 'about:blank', title: 'Too Many Requests', status: 429, detail: 'too many requests: try again in 45 s', errorCode: 'rate_limited' }, retryAfter)

  it('says how long to wait, in words, and keeps the seconds for the form', () => {
    expect(userMessage(limited(45))).toBe('Too many requests. Try again in 45 seconds.')
    expect(formErrors(limited(45), ['email'])).toEqual({ fields: {}, rules: {}, message: 'Too many requests. Try again in 45 seconds.', code: 'rate_limited', retryAfter: 45 })
    expect(userMessage(limited(0))).toBe('Too many requests. Try again in a moment.')
  })

  it('leaves another 429 to its detail', () => {
    const locked = new ApiError({ type: 'about:blank', title: 'Too Many Requests', status: 429, detail: 'too many failed sign-ins; wait a few minutes and try again', errorCode: 'too_many_attempts' })
    expect(userMessage(locked)).toBe('too many failed sign-ins; wait a few minutes and try again')
  })

  it('says a wait as a person reads it', () => {
    expect([0, 1, 2, 59, 60, 61, 3600].map(waitInWords)).toEqual(['a moment', '1 second', '2 seconds', '59 seconds', '1 minute', '2 minutes', '60 minutes'])
  })

  it('reads Retry-After in seconds or as a date', () => {
    const now = Date.parse('2026-12-10T12:00:00Z')
    expect(retryAfterSeconds('45', now)).toBe(45)
    expect(retryAfterSeconds(' 7 ', now)).toBe(7)
    expect(retryAfterSeconds('Thu, 10 Dec 2026 12:01:30 GMT', now)).toBe(90)
    expect(retryAfterSeconds('Thu, 10 Dec 2026 11:00:00 GMT', now)).toBe(0)
    for (const header of [null, undefined, '', '-5', '1.5', 'soon']) expect(retryAfterSeconds(header, now)).toBe(0)
  })
})
