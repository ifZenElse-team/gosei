# Frontend

This page is about a JavaScript frontend in `frontend/`. Pages rendered by
the application itself, with Go templates and htmx, are in
[Server-rendered pages](pages.md).

A gosei project can carry a frontend written in TypeScript:

- **React, Vue or Svelte** — a single-page application built with Vite: one
  `index.html`, routes handled in the browser;
- **Astro** — a static site with a page per route, built by Astro.

Either is developed with its own dev server and shipped inside the Go
binary: one process and one artifact serve both the API and the pages.

```sh
gosei new shop --frontend react     # or vue, svelte, astro; or pick it in the wizard
gosei new shop --frontend react --fsd   # laid out by Feature-Sliced Design
gosei add frontend react            # in a project created without one
```

## Layout

A single-page application, in the flat layout (the default; for the other
one see [Two layouts](#two-layouts)):

```
frontend/                 the sources of the application
  src/api/                  the client for the backend
    schema.d.ts               the types of the API, generated; never edited
    client.ts                 the client, ApiError, describeError, readiness()
    <module>.ts               the calls of a module
  src/App.tsx|vue|svelte    the start page
  src/style.css
  vite.config.ts            dev proxy to the backend; build output directory
  go.mod                    keeps the Go tools out of node_modules
internal/frontend/
  embed.go                  embeds dist/ into the Go binary
  dist/                     the built frontend; only .gitkeep is tracked
```

An Astro site:

```
frontend/
  src/api/                  the client for the backend, as above
  src/pages/index.astro     the start page; a page per file
  src/pages/404.astro       the page for paths that are not pages
  src/layouts/Layout.astro  the shell of every page: <head>, styles
  src/style.css
  astro.config.mjs          dev proxy to the backend; build output directory
  go.mod                    keeps the Go tools out of node_modules
internal/frontend/          the same as above
```

The start page shows the gosei logo next to the logo of the framework and
talks to the backend: it reads `/readyz` to show that the API is running and
— in a project with a database — that the database is connected, and it
lists and creates items through the API of the first module: the newest
five, each with the start of its UUID (`item.id.slice(0, 8)`, the whole of
it in the `title`). It neither updates nor deletes, though the module's API
does both. It is a working example of everything described below; replace
it with your own pages.

## Two layouts

A React, Vue or Svelte frontend comes in one of two layouts.

- **Flat** — the default. The start page is one component, `src/App.*`, the
  client of the API is in `src/api/`, and how the rest is organised is up
  to you. Choose it for a small frontend, a prototype, or when your team
  has a structure of its own.
- **Feature-Sliced Design** — `--fsd`, or "Feature-Sliced Design" in the
  wizard. The code is organised by
  [Feature-Sliced Design](https://feature-sliced.design), a methodology
  with fixed layers and an import rule that a linter checks. Choose it for
  a frontend that will grow — many pages, several people — where the
  question "where does this go, and what may it use" should have one
  answer.

Astro has no such choice: an Astro site is organised by its pages
(`src/pages` is its router), and server-rendered pages live in the modules.

The start page looks and works the same in both. In the Feature-Sliced
Design layout, with a first module `orders`:

```
frontend/src/
  app/                      the application: what wraps every page
    main.tsx                  the entry point (main.ts for Vue and Svelte)
    App.tsx                   the root component; providers and a router go here
    styles/style.css          the global styles
  pages/                    a slice per page
    home/                     the start page
      index.ts                  its public API: HomePage
      ui/HomePage.tsx           the page: header, the blocks below, footer
      ui/BackendStatus.tsx      the state of the backend, from readiness()
      ui/Demo.tsx               the card that lists and creates orders
      ui/gosei.svg, react.svg   the logos the page shows
  features/                 a slice per user action
    create-order/             creating an order
      index.ts                  CreateOrderForm
      ui/CreateOrderForm.tsx    the form; shows the error the backend answers
  entities/                 a slice per business entity
    order/
      index.ts                  Order, latestOrders, createOrder, OrderList
      api/orders.ts             the calls of the orders module
      ui/OrderList.tsx          the newest orders and their count
  shared/                   what has no business meaning
    api/                      the client of the backend
      index.ts                  its public API: client, unwrap, ApiError, …
      client.ts                 the client, ApiError, describeError, readiness()
      schema.d.ts               the types of the API, generated; never edited
```

Without a first module there is no `features/`, no `entities/` and no
`Demo` card: layers that would hold nothing are not created.

**The import rule.** A module imports only from the layers strictly below
its own — `app` → `pages` → `features` → `entities` → `shared` — and never
from another slice of its own layer. `app` and `shared` have no slices;
their segments may import each other. So the form of `create-order` may use
the `order` entity and `shared/api`, but not the page, and the `order`
entity may not use another entity.

**Public API.** Every slice exposes what others may use in its `index.ts`,
and the rest of the application imports only from there, through the `@/`
alias of `src/` (set in `vite.config.ts` and in the `paths` of
`tsconfig.app.json`):

```ts
import { createOrder } from '@/entities/order'          // yes
import { createOrder } from '@/entities/order/api/orders' // no: past the public API
```

Inside a slice, files import each other by relative paths. Each segment of
`shared` has an `index.ts` of its own: `@/shared/api`.

Why the pieces are where they are:

- the state of the backend is a block of the start page and of no other
  page, so it stays in the page slice, `pages/home/ui/` — the methodology
  puts a block that one page uses into that page, not into a widget; what
  it calls, `readiness()`, is part of the API client in `shared/api`;
- creating an order is a user action, so it is a feature; the list shows
  the entity, so it belongs to the entity;
- the logos are shown by the start page alone and live next to it; `shared`
  has no `assets` segment, because segments are named by purpose.

**Where the API goes.** The client and the generated types are in
`src/shared/api/`. `gosei gen api` and `gosei dev` find them there by
looking at the project — which `client.ts` exists — and nothing else
records the layout. `gosei gen module <name>` writes the calls of the new
module as an entity slice, `src/entities/<entity>/` with `api/<name>.ts`
and `index.ts`; it invents no UI for an entity no page shows yet.

**The linter.** The project carries
[Steiger](https://github.com/feature-sliced/steiger), the linter of
Feature-Sliced Design, with its recommended rules, configured in
`frontend/steiger.config.ts`:

```sh
cd frontend
npm run lint:fsd       # steiger ./src
```

An import from a higher layer, a cross-import between two slices of a
layer, an import past a public API, a slice without one, a segment named
`components` or `hooks` — each fails the command. One rule is off in
`steiger.config.ts`: `fsd/insignificant-slice`, which reports a slice that
has a single user, or none. In a new project that is every slice (one page
uses the one feature and the one entity, and an entity written by
`gosei gen module` has no user yet); turn it on when the slices have more
users. Steiger needs Node.js 22.18 or later.

In the Astro site the page itself is static HTML, built once; what it shows
of the backend is fetched in the browser by a `<script>` of the page that
calls `src/api/`. Astro bundles such scripts with TypeScript, no UI framework
is involved.

## Development

```sh
gosei dev
```

runs the application and, next to it, the dev server of the frontend
(installing the dependencies first if `node_modules` is missing). Open the
frontend at the address `gosei dev` prints — **http://localhost:5173** for
Vite, **http://localhost:4321** for Astro, or the next free port when that
one is taken; edits appear without a reload.

The browser sees one origin. The dev server proxies the API paths — `/v1`,
`/healthz`, `/readyz`, `/docs`, `/openapi.json`, `/openapi.yaml`, `/schemas`
— to the backend, whose port it reads from `../.env` (`WEB__PORT`): the list
is in `vite.config.ts`, or under `vite.server.proxy` in `astro.config.mjs`.
So the frontend calls the API with relative paths, exactly as it will in
production, and there is no CORS to configure.

When you add an API under a new prefix, add the prefix to that proxy list.

The package manager is chosen by the lock file in `frontend/` (`bun.lock`,
`pnpm-lock.yaml`, `yarn.lock`), npm otherwise.

Astro runs its dev server detached, in the background, when it detects that
an AI agent started it. `gosei dev` owns the dev server and stops it with
itself, so it starts it with `ASTRO_DEV_BACKGROUND=0`, Astro's opt-out.

## Talking to the backend

The frontend never declares the shape of a request or a response itself: it
takes it from the backend. The chain is

```
internal/<module>/internal/core/dto.go  →  OpenAPI document  →  frontend/src/api/schema.d.ts
   (Go types)                             (gosei openapi)       (openapi-typescript)
```

(`internal/<module>/dto.go` in a flat module, generated before modules had
a closed part; see [Modules and their boundaries](modules.md).)

The backend generates its OpenAPI document from the Go types of the modules
(see [HTTP](http.md#openapi)), so the document cannot drift from
the code. `schema.d.ts` is generated from that document with
[openapi-typescript](https://openapi-ts.dev), and the calls are made with
[openapi-fetch](https://openapi-ts.dev/openapi-fetch/), a small `fetch`
wrapper typed by it. A change of a `dto.go` that the frontend does not
follow is then a type error in the frontend, not a bug in production.

`src/api/` — `src/shared/api/` in the
[Feature-Sliced Design layout](#two-layouts) — holds everything that knows
about HTTP, and nothing else:

- `schema.d.ts` — generated; **never edit it**. It starts with a comment
  that says so and names the command that writes it.
- `session.ts` — in a project with own accounts: `me()`, `signIn()`,
  `signOut()`. The session is a cookie the browser sends with every call of
  the client (same origin); a 401 is an `ApiError` whose
  `problem.errorCode` is `unauthenticated`. The start page has an account
  block (`src/Account.*`, or the slice `features/sign-in`) with the
  sign-in form. See [Authentication](auth.md#frontend).
- `client.ts` — what the document cannot give: `client`, the `openapi-fetch`
  client for the paths of the document; `unwrap`, which turns a call into
  its data or throws `ApiError`; `ApiError`, carrying the `Problem` the
  backend sent, typed by the schema; `describeError`; and `readiness()`,
  whose types are written by hand because the probes are not operations of
  the API and so are not in the document.
- `<module>.ts` — the calls of one module. `gosei gen module` writes one for
  a new module; for the first module of a new project it is part of the
  template. In the Feature-Sliced Design layout the calls of a module are
  not here but in its entity slice, `src/entities/<entity>/api/<module>.ts`,
  and import the client from `@/shared/api`.

The calls of a module, as `gosei gen module orders` writes them:

```ts
import type { MethodResponse } from 'openapi-fetch'
import { client, unwrap } from './client'

/** One order, as the API returns it. */
export type Order = MethodResponse<typeof client, 'get', '/v1/orders/{id}'>

/** The newest orders, newest first, and how many there are in total. */
export async function latestOrders(count: number): Promise<{ items: Order[]; total: number }> {
  // The list is newest first, so its first page holds the newest.
  const { items, total } = await unwrap(client.GET('/v1/orders', { params: { query: { page: 1, pageSize: count } } }))
  return { items, total }
}

export function createOrder(name: string): Promise<Order> {
  return unwrap(client.POST('/v1/orders', { body: { name } }))
}
```

An `id` is a string — the UUID of the item. The calls of the other
operations are written the same way, should a page need them:

```ts
export function renameOrder(id: string, name: string): Promise<Order> {
  return unwrap(client.PATCH('/v1/orders/{id}', { params: { path: { id } }, body: { name } }))
}

export async function deleteOrder(id: string): Promise<void> {
  await unwrap(client.DELETE('/v1/orders/{id}', { params: { path: { id } } }))
}
```

The path, the parameters, the body and the result are all checked against
`schema.d.ts`: a misspelt path, a missing required field or a field the
response does not have is a type error. Name a type for the code that uses
it as above, or straight from the schema
(`components['schemas']['OrdersOrderResponse']`) — but never write its
fields out by hand.

Errors:

```ts
import { ApiError, describeError } from './api/client'

try {
  await createOrder('')
} catch (e) {
  if (e instanceof ApiError && e.problem.errorCode === 'invalid_argument') { … }
  showMessage(describeError(e))
}
```

- A failed call throws `ApiError` with the `Problem` the backend sent:
  `status`, `title`, `detail`, `errorCode`, `requestId`, `errors[]` (see
  [HTTP](http.md#errors)). Branch on `errorCode`. A backend that cannot be
  reached gives status 0 and the detail "the backend is not reachable".
- The codes an operation answers with are in `schema.d.ts` too, a union
  per status, as the backend declares them with `web.ErrorCodes` (see
  [HTTP](http.md#declaring-the-codes-of-an-operation)):
  `operations['orders-get']['responses'][404]['content']['application/problem+json']['errorCode']`
  is `'order_not_found'`, and every operation has 500 `'internal_error'`
  and, when it takes input, 422 `'invalid_argument'`. `ApiError` is not
  tied to one operation, so its `errorCode` is a `string`; take a type of
  the codes from that path to make a `switch` over them exhaustive.
- `readiness()` returns the body of `/readyz` and never throws; when the
  backend cannot be reached its status is `unreachable`.

In an Astro page the same calls go into a `<script>`:

```astro
<ul id="orders"></ul>

<script>
  import { latestOrders } from '../api/orders.ts'

  const list = document.getElementById('orders')!
  const { items } = await latestOrders(20)
  list.replaceChildren(...items.map((o) => Object.assign(document.createElement('li'), { textContent: o.name })))
</script>
```

### Keeping the types current

```sh
gosei gen api            # regenerate schema.d.ts (frontend/src/api/, or src/shared/api/)
gosei gen api --check    # write nothing; fail when it is out of date
```

`gosei gen api` asks the application for its document (`go run . openapi
-json`) and runs `openapi-typescript` from the frontend's own
`node_modules`, with the project's package manager: nothing is downloaded,
and the frontend's dependencies must be installed. The file is written only
when its content changes.

You rarely run it by hand: **`gosei dev` regenerates `schema.d.ts` after
every build of the application**, from the binary it has just built (no
second compile), and writes the file only when it changed. Change a
`dto.go` (`internal/<module>/internal/core/dto.go`), save, and the types of
the frontend follow; the dev server
reports in the browser or in the editor what no longer type-checks. When
the types cannot be generated — say, the dependencies are not installed —
`gosei dev` says why once and carries on.

`gosei gen module` and `gosei add frontend` regenerate the file too. If they
cannot (no `node_modules`, the application does not compile), they say so
and what to run; `gosei add frontend` then leaves no `schema.d.ts` behind
rather than one that might not describe the project.

`schema.d.ts` is committed with the change of the API that produced it. So
the frontend type-checks without a Go tool chain, and a reviewer sees the
change of the API in the diff. A new project's `schema.d.ts` is already the
one the generator would write.

In CI, after installing the frontend's dependencies:

```sh
gosei gen api --check          # schema.d.ts is what the backend produces
(cd frontend && npm run check) # and the frontend agrees with it
```

The generator, `openapi-typescript`, is pinned to an exact version in
`package.json`, so that every machine writes the same file. It needs the
JavaScript TypeScript compiler, version 5 or 6; the `overrides` entry in
`package.json` lets it use the project's TypeScript 6.

## Production

```sh
gosei build            # writes bin/<project>
```

builds the frontend into `internal/frontend/dist`, then the Go binary, which
embeds that directory. The binary is the whole product. The build empties
`dist/` first; `frontend/public/.gitkeep` is copied into it, so the tracked
placeholder survives.

In `main.go`:

```go
app.Use(web.New(cfg.Web,
	web.WithFrontend(frontend.Dist()),
))
```

How `web.WithFrontend` answers a request, in this order:

| Request | Answer |
|---------|--------|
| an API route, `/healthz`, `/readyz`, `/metrics` | the API, always — routes win over files |
| a GET or HEAD for a path that names a file of the build | the file; `Cache-Control: public, max-age=31536000, immutable` under `assets/` (Vite) and `_astro/` (Astro) — the names carry a content hash — and `no-cache` for the rest |
| a path whose `<path>/index.html` exists | that page: `/about` and `/about/` both get `about/index.html`; `no-cache` |
| a page navigation (`Accept: text/html`) to anything else without a file extension | the build's `404.html` with status **404** when it has one (an Astro site); otherwise `index.html` with 200, so that client-side routes of a single-page application survive a reload |
| anything else — an unknown API path for a program, a missing asset, another method | 404 in the usual error shape |

A page of an Astro site must not take a path the backend owns — `/v1`,
`/docs`, `/healthz`, `/readyz`, `/metrics`: the backend wins.

Before the frontend is built `dist/` holds only a placeholder; the server
then serves the API alone and logs `web.frontend.not_built` once at
startup. That is the normal state in development, where the pages come from
the dev server. A browser opening the API address in that state gets a short
page saying so and pointing at the dev server and at `gosei build`;
programs get the usual 404.

Building by hand is the same two steps: `npm run build` in `frontend/`, then
`go build`. In a Dockerfile, build the frontend in a Node stage, copy
`internal/frontend/dist` into the Go stage, build the binary.

## Checks

```sh
cd frontend
npm run check      # type-check: tsc, vue-tsc, svelte-check or astro check
npm run lint:fsd   # the Feature-Sliced Design layout only: the import rules
cd ..
gosei gen api --check  # the API types are those of the backend
npm run build      # build; React and Vue type-check first
```

## Adding a frontend to an existing project

```sh
gosei add frontend react     # or vue, svelte, astro; without the name it asks
gosei add frontend react --fsd   # laid out by Feature-Sliced Design
```

writes `frontend/` and `internal/frontend/`, adds the `web.WithFrontend`
option to `main.go`, extends `.gitignore`, installs the dependencies and
generates `schema.d.ts` from the API of the project. The start page is wired
to a module of the project that still has the generated API — a name to
create and a UUID key; a module generated by v0.5.0 or earlier, with
integer IDs and a list oldest first, is passed over — and gets its calls
in `src/api/<module>.ts` — with `--fsd`, the entity slice of the module. Asked in a terminal, the command asks for the layout after
the framework. See [CLI](cli.md#gosei-add).
