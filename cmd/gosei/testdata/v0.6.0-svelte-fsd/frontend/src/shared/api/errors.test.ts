import { describe, expect, it } from 'vitest'
import { ApiError } from './client'
import { errorCode, fieldOf, formErrors, userMessage } from './errors'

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
    expect(errors).toEqual({ fields: { name: 'expected length >= 1' }, rules: {}, message: '', code: 'invalid_argument' })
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
    expect(formErrors(conflict, ['name'])).toEqual({ fields: {}, rules: {}, message: 'the update changes nothing', code: 'no_changes' })
    expect(formErrors(new Error('boom'), ['name'])).toEqual({ fields: {}, rules: {}, message: 'boom', code: '' })
  })

  it('is empty without an error', () => {
    expect(formErrors(null, ['name'])).toEqual({ fields: {}, rules: {}, message: '', code: '' })
    expect(formErrors(undefined, ['name'])).toEqual({ fields: {}, rules: {}, message: '', code: '' })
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
    expect(errors).toEqual({ fields: { forms: 'the form is not live' }, rules: { forms: 'form_not_live' }, message: 'a form is not live', code: 'form_unknown' })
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
