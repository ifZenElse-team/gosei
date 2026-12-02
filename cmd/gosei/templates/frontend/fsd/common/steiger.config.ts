// Steiger checks the rules of Feature-Sliced Design (https://feature-sliced.design):
// a module imports only from the layers below its own, never from another
// slice of its layer, and only through the public API (index.ts) of a slice.
// Run it with "npm run lint:fsd".
import fsd from '@feature-sliced/steiger-plugin'
import { defineConfig } from 'steiger'

export default defineConfig([
  ...fsd.configs.recommended,
  {
    rules: {
      // The rule reports a slice that only one other slice uses, or none, and
      // suggests merging it into its user. In a new project that is every
      // slice: the one page is the only user of the one feature and of the
      // entity, and an entity written by "gosei gen module" has no user yet.
      // Turn it back on once the slices have more than one user each.
      'fsd/insignificant-slice': 'off',
    },
  },
])
