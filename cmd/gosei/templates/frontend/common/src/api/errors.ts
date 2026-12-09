// What an error of the backend means for the person using the application.
// The backend answers every error with a Problem (RFC 9457) whose errorCode
// is stable; invalid input is 422 invalid_argument with errors[], each at a
// location such as "body.name" and, for a rule of the application, with the
// stable code of the rule ("blank"); a refusal of another status may name
// the members it is about in errors[] too (see "Errors" in the HTTP guide
// of gosei).
// This file turns that into a message to show and a message per field of a
// form, so that no page parses an error itself.
import { ApiError } from './client'
import type { paths } from './schema'

/** The messages of a refused form: per field, and the rest. */
export type FormErrors<Field extends string = string> = {
  /** The message of each field of the form that the backend refused. */
  fields: Partial<Record<Field, string>>
  /**
   * The stable code of the rule each refused field breaks, when the backend
   * gives one (errors[].code): branch on it, never on the message. A field
   * refused by a check of the API's types (a length, a format) has none.
   */
  rules: Partial<Record<Field, string>>
  /** What belongs to no field of the form; '' when there is nothing else. Show it once. */
  message: string
  /** The errorCode of the answer, for branching; '' when there is none. */
  code: string
  /**
   * The seconds to wait before sending again, when the backend says so
   * (Retry-After of a 429 rate_limited); 0 otherwise. message says it in
   * words already; this is for a countdown, or for disabling the button.
   */
  retryAfter: number
}

/**
 * The form field a location of errors[] names: the location without
 * "body.". So "body.email" is "email", "body.address.city" is
 * "address.city" and "body.lines[2].sku" is "lines[2].sku" — the path of
 * the member as the backend writes it. A location outside the body
 * ("query.page", "path.id", "header.…") or the body as a whole ("body") is
 * no field: null.
 */
export function fieldOf(location: string | undefined): string | null {
  if (!location?.startsWith('body.') || location.length === 'body.'.length) return null
  return location.slice('body.'.length)
}

/**
 * Splits an error into the messages of the fields a form has and one
 * message for the rest. An entry of errors[] goes to the field of the form
 * that is its field (fieldOf) or the closest parent of it: with the fields
 * ['name', 'lines'], "body.lines[2].sku" goes to 'lines'. A field keeps the
 * first message it gets. Entries without a field of the form, and errors
 * that are not invalid input, make the message. No error (null, undefined)
 * is no message at all, so a form can call it with the error of its last
 * attempt as it is.
 */
export function formErrors<Field extends string>(error: unknown, fields: readonly Field[]): FormErrors<Field> {
  const out: FormErrors<Field> = { fields: {}, rules: {}, message: '', code: errorCode(error), retryAfter: error instanceof ApiError ? error.retryAfter : 0 }
  if (error === null || error === undefined) return out
  const entries = error instanceof ApiError ? (error.problem.errors ?? []) : []
  if (entries.length === 0) {
    out.message = userMessage(error)
    return out
  }
  const rest: string[] = []
  for (const entry of entries) {
    const field = closestField(fieldOf(entry.location), fields)
    const text = entry.message || 'is not valid'
    if (field === null) {
      rest.push(entry.location ? `${entry.location}: ${text}` : text)
    } else if (out.fields[field] === undefined) {
      out.fields[field] = text
      if (entry.code) out.rules[field] = entry.code
    }
  }
  // A refusal that is not invalid input (409 about one member of a list)
  // says what happened; its errors[] only say where.
  if (error instanceof ApiError && error.problem.status !== 422) rest.unshift(userMessage(error))
  out.message = rest.join('; ')
  return out
}

function closestField<Field extends string>(path: string | null, fields: readonly Field[]): Field | null {
  if (path === null) return null
  let found: Field | null = null
  for (const field of fields) {
    const parent = path === field || path.startsWith(field + '.') || path.startsWith(field + '[')
    if (parent && (found === null || field.length > found.length)) found = field
  }
  return found
}

/**
 * A line to show the person using the application. Unlike describeError,
 * which is for developers, it does not show the errorCode or locations; an
 * error of the server says only that it happened, with the request ID to
 * quote. Too many requests (429 rate_limited) say how long to wait, from
 * Retry-After.
 */
export function userMessage(error: unknown): string {
  if (error instanceof ApiError) {
    const { status = 0, detail, title, requestId, errorCode } = error.problem
    if (status === 0) return 'The server cannot be reached. Check the connection and try again.'
    if (status >= 500) return `Something went wrong on the server${requestId ? ` (request ${requestId})` : ''}. Try again later.`
    if (status === 429 && errorCode === 'rate_limited') return `Too many requests. Try again in ${waitInWords(error.retryAfter)}.`
    return detail || title || `The request failed with status ${status}.`
  }
  return error instanceof Error ? error.message : String(error)
}

/**
 * A wait of seconds as a person reads it: "1 second", "45 seconds",
 * "2 minutes" (rounded up from a minute on), "a moment" when it is not
 * known (0).
 */
export function waitInWords(seconds: number): string {
  if (!(seconds > 0)) return 'a moment'
  if (seconds === 1) return '1 second'
  if (seconds < 60) return `${Math.ceil(seconds)} seconds`
  const minutes = Math.ceil(seconds / 60)
  return minutes === 1 ? '1 minute' : `${minutes} minutes`
}

/** The errorCode of an answer of the backend, or '' for any other error. */
export function errorCode(error: unknown): string {
  return error instanceof ApiError ? (error.problem.errorCode ?? '') : ''
}

type Method = 'get' | 'put' | 'post' | 'delete' | 'patch'

type Responses<M extends Method, P extends keyof paths> = paths[P] extends { [K in M]: { responses: infer R } } ? R : never

/**
 * The codes of the rules an operation declares for the field errors of its
 * answers (web.FieldCodes), as a union: FieldCode<'post', '/v1/orders'> is
 * 'blank' | …. A field refused by a check of the API's types has no code.
 *
 *   const blank: FieldCode<'post', '/v1/orders'> = 'blank'
 *   if (errors.rules.name === blank) …
 */
export type FieldCode<M extends Method, P extends keyof paths> = {
  [S in keyof Responses<M, P>]: S extends 'default'
    ? never
    : Responses<M, P>[S] extends { content: { 'application/problem+json': infer Body } }
      ? Body extends { errors?: unknown }
        ? DeclaredRule<RuleOf<NonNullable<Body['errors']>>>
        : never
      : never
}[keyof Responses<M, P>]

// The code of an entry of errors[]: in a response that declares its rules,
// the entry is ErrorDetail & { code?: 'a' | 'b' }, whose code is the union.
type RuleOf<List> = List extends readonly unknown[] ? Exclude<List[number] extends { code?: infer Code } ? Code : never, undefined> : never

// A response that declares no rules leaves the code a plain string.
type DeclaredRule<Code> = string extends Code ? never : Code

/**
 * The error codes an operation declares in the API document, as a union:
 * ErrorCode<'patch', '/v1/orders/{id}'> is 'order_not_found' | 'no_changes'
 * | 'invalid_argument' | …. Codes no operation declares (a refusal of a
 * middleware, such as a body over the limit) are not in it; branch on
 * them in a default case.
 *
 *   const gone: ErrorCode<'delete', '/v1/orders/{id}'> = 'order_not_found'
 *   if (errorCode(e) === gone) …
 */
export type ErrorCode<M extends Method, P extends keyof paths> = {
  [S in keyof Responses<M, P>]: S extends 'default'
    ? never
    : Responses<M, P>[S] extends { content: { 'application/problem+json': { errorCode: infer Code } } }
      ? Code
      : never
}[keyof Responses<M, P>]
