// The public API of the api segment: the rest of the application imports
// from '@/shared/api', never from the files of this directory.
export { ApiError, client, describeError, readiness, unwrap } from './client'
export type { Check, Problem, Readiness } from './client'
export type { components, paths } from './schema'
