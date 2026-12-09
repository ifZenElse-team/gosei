// The one query client of the application: the cache of every answer of
// the API, and what happens around every call — a refusal (4xx) is not
// asked again, a mutation refetches the queries of its module and of the
// modules it names, and a
// call refused because nobody is signed in ends the session in the browser.
import { MutationCache, QueryCache, QueryClient } from '@tanstack/svelte-query'
import { ApiError } from './client'
import { belongsTo } from './query'
import { meQuery } from './access'

declare module '@tanstack/svelte-query' {
  interface Register {
    // Every call of the query layer fails with ApiError: the Problem the
    // backend answered, or status 0 when it could not be reached.
    defaultError: ApiError
    // The modules whose queries refetch once a mutation succeeds; the
    // mutations of the query layer set it (mutationOptions in query.ts).
    mutationMeta: { invalidates?: readonly string[] }
  }
}

let sessionEnded: () => void = () => {}

/**
 * Sets what happens when a call is refused because nobody is signed in —
 * the session expired, or was ended elsewhere: the router sends the
 * browser to the sign-in page. It runs once per lost session, however
 * many calls are refused.
 */
export function whenTheSessionEnds(handler: () => void): void {
  sessionEnded = handler
}

function refused(error: unknown): void {
  // 401 unauthenticated; a failed sign-in is 401 too, with another code.
  // "me" never refuses: it answers nobody with 200.
  if (!(error instanceof ApiError) || error.problem.errorCode !== 'unauthenticated') return
  // Known already: the session ended with an earlier call.
  if (queryClient.getQueryData(meQuery.queryKey) === null) return
  queryClient.setQueryData(meQuery.queryKey, null)
  sessionEnded()
}

export const queryClient: QueryClient = new QueryClient({
  queryCache: new QueryCache({ onError: (error) => refused(error) }),
  mutationCache: new MutationCache({
    onSuccess: (_data, _variables, _context, mutation) => {
      const modules = mutation.options.meta?.invalidates
      if (modules?.length) {
        return queryClient.invalidateQueries({ predicate: (query) => belongsTo(query.queryKey, modules) })
      }
    },
    onError: (error) => refused(error),
  }),
  defaultOptions: {
    queries: {
      // The backend refused (4xx): asking again gets the same answer.
      retry: (failures, error) => {
        const status = error.problem.status ?? 0
        return !(status >= 400 && status < 500) && failures < 2
      },
    },
  },
})
