// Pages of a list, as the backend serves them (web.Page): the request asks
// for ?page=&pageSize=, the answer is { items, total, page, pageSize }. The
// page a list shows is in the URL — ?page=3 — so that a reload and the back
// button keep it.

/** The query parameter that holds the page of a list. */
export const pageParam = 'page'

/**
 * The page a value of the query string names: a whole number from 1 up.
 * Anything else — absent, empty, 0, -1, 2.5, "abc" — is the first page.
 */
export function pageOf(value: string | number | boolean | null | undefined): number {
  const page = typeof value === 'number' ? value : Number(value)
  return Number.isInteger(page) && page >= 1 ? page : 1
}

/**
 * The query string with the page set, other parameters kept: '?q=x&page=2'.
 * The first page drops the parameter, so its URL is the plain one; '' when
 * nothing is left.
 */
export function withPage(search: string | URLSearchParams, page: number): string {
  const params = new URLSearchParams(search)
  if (page > 1) {
    params.set(pageParam, String(page))
  } else {
    params.delete(pageParam)
  }
  const query = params.toString()
  return query ? '?' + query : ''
}

/** What a pager shows of a page: its first and last item (from 1) and the number of pages. */
export function pageInfo({ page, pageSize, total }: { page: number; pageSize: number; total: number }): {
  from: number
  to: number
  pages: number
} {
  const pages = Math.max(1, Math.ceil(total / Math.max(1, pageSize)))
  const from = total === 0 ? 0 : Math.min(total, (page - 1) * pageSize + 1)
  const to = Math.min(total, page * pageSize)
  return { from, to, pages }
}
