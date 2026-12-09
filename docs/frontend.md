# Frontend

This page is about a JavaScript frontend in `frontend/`. Pages rendered by
the application itself, with Go templates and htmx, are in
[Server-rendered pages](pages.md).

A gosei project can carry a frontend written in TypeScript:

- **React, Vue or Svelte** — a single-page application built with Vite,
  generated as the skeleton of an application: a router with the pages in
  one list, the shell around them, a query layer over the typed client of
  the API, the errors of the backend under the fields of a form, pages of
  a list in the URL, and — with own accounts — the sign-in page and the
  guards. The first module of the project is a page of it.
- **Astro** — a static site with a page per route, built by Astro (see
  [Astro](#astro)).

Either is developed with its own dev server and shipped inside the Go
binary: one process and one artifact serve both the API and the pages.

```sh
gosei new shop --frontend react     # or vue, svelte, astro; or pick it in the wizard
gosei new shop --frontend react --fsd   # laid out by Feature-Sliced Design
gosei add frontend react            # in a project created without one
```

## What it is made of

gosei picks one library per job, the mainstream one of each framework, and
the template wires them; an application does not choose again.

| Job | React | Vue | Svelte |
|-----|-------|-----|--------|
| routes | [React Router](https://reactrouter.com) 8 | [Vue Router](https://router.vuejs.org) 5 | [sv-router](https://sv-router.dev) 0.20 |
| server state | [TanStack Query](https://tanstack.com/query) 5 (`@tanstack/react-query`) | TanStack Query 5 (`@tanstack/vue-query`) | TanStack Query 6 (`@tanstack/svelte-query`, runes) |
| calls of the API | [openapi-fetch](https://openapi-ts.dev/openapi-fetch/), typed by `schema.d.ts` | the same | the same |
| tests | [Vitest](https://vitest.dev) 5 | the same | the same |

Svelte has no official router for a single-page application — SvelteKit
is a framework of its own, with a server, which a Vite application
embedded in a Go binary does not have. sv-router is the maintained router
of Svelte 5 for that case: routes in the history (`/orders?page=2`, not
`#/orders`), pages loaded when first opened, hooks before a page opens.
It tells a page loaded on demand from a component by its form, `() =>
import(…)`; `routes.ts` writes every page that way.

The query layer and the helpers of errors and pages are the same
TypeScript in all three: only the components differ.

## Layout

A single-page application, in the flat layout (the default; for the other
one see [Two layouts](#two-layouts)), with a first module `orders`:

```
frontend/                 the sources of the application
  src/main.ts|tsx           the entry point: the query client, the router
  src/routes.ts             the pages: path, label, access, component
  src/router.ts|tsx         the router made of them; the guards
  src/App.svelte            Svelte: the shell with the router in it
  src/pages/                a component per page
    HomePage.*                the start page; the state of the backend
    NotFoundPage.*            any path no page has
    SignInPage.*              own accounts: the sign-in form
    OrdersPage.*              the page of the module orders
  src/components/           the parts of pages
    Shell.*                   the bar with the navigation around every page
    Pager.*                   the pages of a list
    BackendStatus.*           the block of the start page
    OrderList.*, OrderForm.*, DeleteOrderButton.*   the parts of OrdersPage
  src/api/                  the client for the backend, and its layer
    schema.d.ts               the types of the API, generated; never edited
    client.ts                 the client, ApiError, describeError, readiness()
    query.ts                  queryOptions, mutationOptions: the query layer
    queryClient.ts            the one query client of the application
    errors.ts                 formErrors, userMessage, errorCode, ErrorCode, FieldCode
    paging.ts                 pageOf, withPage, pageInfo
    session.ts, access.ts     own accounts: who is signed in, the guards
    orders.ts                 the module orders: its type, queries, mutations
    *.test.ts                 the tests of the above (Vitest)
  src/style.css
  vite.config.ts            dev proxy to the backend; build output directory
  go.mod                    keeps the Go tools out of node_modules
internal/frontend/
  embed.go                  embeds dist/ into the Go binary
  dist/                     the built frontend; only .gitkeep is tracked
```

Without a first module there is no page of one; without own accounts no
`session.ts`, `access.ts` or sign-in page.

## Two layouts

A React, Vue or Svelte frontend comes in one of two layouts, with the same
skeleton.

- **Flat** — the default: `src/pages/`, `src/components/`, `src/api/` and
  the two files of the routes. Choose it for a small frontend, a
  prototype, or when your team has a structure of its own.
- **Feature-Sliced Design** — `--fsd`, or "Feature-Sliced Design" in the
  wizard. The code is organised by
  [Feature-Sliced Design](https://feature-sliced.design), a methodology
  with fixed layers and an import rule that a linter checks. Choose it for
  a frontend that will grow — many pages, several people — where the
  question "where does this go, and what may it use" should have one
  answer.

Astro has no such choice: an Astro site is organised by its pages
(`src/pages` is its router), and server-rendered pages live in the modules.

In the Feature-Sliced Design layout, with a first module `orders`:

```
frontend/src/
  app/                      the application: what wraps every page
    main.ts|tsx               the entry point
    router.ts|tsx             the router; the guards
    routes.ts                 the pages: path, label, access, component
    App.svelte                Svelte: the shell with the router in it
    styles/style.css          the global styles
  widgets/
    shell/                    the bar with the navigation around every page
  pages/                    a slice per page
    home/                     the start page: HomePage, BackendStatus, the logos
    not-found/                any path no page has
    sign-in/                  own accounts: the sign-in form
    orders/                   the page of the module orders
  features/                 a slice per user action
    save-order/               OrderForm: adds an order, or renames one
    delete-order/             DeleteOrderButton
  entities/                 a slice per business entity
    order/
      index.ts                  Order, orderQueries, orderMutations, OrderList
      api/orders.ts             the module orders: its type, queries, mutations
      ui/OrderList.*            a page of orders in a table
  shared/                   what has no business meaning
    api/                      the client of the backend and its layer, as above
      index.ts                  its public API: import from '@/shared/api'
    ui/                       Pager
```

**The import rule.** A module imports only from the layers strictly below
its own — `app` → `pages` → `widgets` → `features` → `entities` → `shared`
— and never from another slice of its own layer. `app` and `shared` have
no slices; their segments may import each other. So the form of
`save-order` may use the `order` entity and `shared/api`, but not the page,
and the `order` entity may not use another entity.

**Public API.** Every slice exposes what others may use in its `index.ts`,
and the rest of the application imports only from there, through the `@/`
alias of `src/` (set in `vite.config.ts` and in the `paths` of
`tsconfig.app.json`):

```ts
import { orderQueries } from '@/entities/order'          // yes
import { orderQueries } from '@/entities/order/api/orders' // no: past the public API
```

Inside a slice, files import each other by relative paths. Each segment of
`shared` has an `index.ts` of its own: `@/shared/api`, `@/shared/ui`.

Why the pieces are where they are:

- the routes and the router wrap every page, so they are the application,
  `app`; the list of pages in `app/routes.ts` is what the shell shows,
  handed to it by the router, because a widget may not import `app`;
- the shell is a layout around the pages: a widget (`app` may have no
  `ui` segment);
- the state of the backend is a block of the start page and of no other
  page, so it stays in the page slice, `pages/home/ui/`;
- saving and deleting an order are user actions, so they are features; the
  table of orders shows the entity, so it belongs to the entity, and so do
  its queries and mutations;
- the logos are shown by the start page alone and live next to it; `shared`
  has no `assets` segment, because segments are named by purpose.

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
`components` or `hooks`, a `ui` segment in `app` — each fails the command.
One rule is off in `steiger.config.ts`: `fsd/insignificant-slice`, which
reports a slice that has a single user, or none. In a new project that is
every slice (one page uses the one feature and the one entity); turn it on
when the slices have more users. Steiger needs Node.js 22.18 or later.

## Routes and pages

The pages of the application are listed in one place, `src/routes.ts`
(`src/app/routes.ts`), in the order of the navigation:

```ts
export const pages: Page[] = [
  { path: '/', label: 'Home', load: () => import('./pages/HomePage').then((m) => m.HomePage) },
  { path: '/orders', label: 'Orders', access: { signedIn: true }, load: () => import('./pages/OrdersPage').then((m) => m.OrdersPage) },
  // gosei:pages
]
```

- `path` — `/orders`; `/orders/:id` takes a parameter.
- `label` — the entry in the navigation of the shell; a page without one
  is reached by links.
- `access` — with own accounts: who may open the page (see
  [Signing in](#signing-in)); anybody when it is not given.
- `load` — the component, loaded the first time the page is opened: every
  page is its own chunk of the build.

The router (`router.ts|tsx`) makes the routes of the framework of that
list: every page inside the shell, the sign-in page with own accounts, and
`NotFoundPage` for any other path. A new page is a component in
`src/pages/` (a slice `src/pages/<page>/` with `ui/` and `index.ts`) and a
line in the list. `gosei gen module` adds the page of a new module above
the line `// gosei:pages`; keep the line where the next page should go.

In production the backend answers a page navigation to any path that is
not a file with `index.html` ([below](#production)), so a reload of
`/orders?page=2` and a link to it work.

## The query layer

Every call of the API goes through [TanStack Query](https://tanstack.com/query):
it caches the answers, shares one answer between the parts of a page that
ask the same, refetches what a change made stale. The layer over it,
`src/api/query.ts`, turns an operation of the API into the options the
framework's `useQuery` / `createQuery` and `useMutation` / `createMutation`
take, typed by `schema.d.ts` — the same TypeScript for React, Vue and
Svelte:

```ts
queryOptions('/v1/orders', { params: { query: { page: 2, pageSize: 20 } } })
// { queryKey: ['/v1/orders', { query: { page: 2, pageSize: 20 } }], queryFn }

mutationOptions('patch', '/v1/orders/{id}')
// { mutationKey: ['patch', '/v1/orders/{id}'], mutationFn, meta: { invalidates: '/v1/orders' } }
```

- The path, the parameters, the body and the result are checked against
  `schema.d.ts`: a misspelt path, a missing parameter or a field the
  response does not have is a type error.
- **The key of a query is the path of its operation and its parameters**,
  so the same call is cached once, whoever makes it; nothing writes a key
  by hand.
- **After a mutation succeeds, every query of its module refetches**: the
  queries whose path is under the first two segments of the mutation's,
  `/v1/orders`. `queryClient.ts` does it for every mutation, by
  `meta.invalidates`; a page does nothing for its list to follow an edit.
- The variables of a mutation are the request: `{ params, body }`.
- A call that fails throws `ApiError` (TanStack's `error` is typed so); a
  refusal (4xx) is not asked again, a failure of the network or the server
  twice more.

The module of the API of each module of the backend names its queries and
mutations, so that pages use names, not paths. `gosei gen module orders`
writes it, `src/api/orders.ts` (`src/entities/order/api/orders.ts`):

```ts
/** One order, as the API returns it. */
export type Order = MethodResponse<typeof client, 'get', '/v1/orders/{id}'>

export const orderQueries = {
  page: (page: number, pageSize = 20) => queryOptions('/v1/orders', { params: { query: { page, pageSize } } }),
  one: (id: string) => queryOptions('/v1/orders/{id}', { params: { path: { id } } }),
}

export const orderMutations = {
  create: mutationOptions('post', '/v1/orders'),
  update: mutationOptions('patch', '/v1/orders/{id}'),
  delete: mutationOptions('delete', '/v1/orders/{id}'),
}
```

An operation added to the module later gets its line there the same way.
Using them, in React:

```tsx
const orders = useQuery(orderQueries.page(page))
const rename = useMutation(orderMutations.update)
rename.mutate({ params: { path: { id } }, body: { name } })
```

in Vue — `useQuery(() => orderQueries.page(page.value))`, a getter, so that
the query follows `page` — and in Svelte —
`createQuery(() => orderQueries.page(page))`; `useMutation` /
`createMutation(() => orderMutations.update)` alike.

`gosei gen api` generates `schema.d.ts`, and so the types of all of it;
the layer itself has no generated code, so there is nothing else to keep in
step with the backend. A field the backend no longer sends is a type error
where a page uses it.

## Errors and forms

The backend answers every error with a Problem whose `errorCode` is stable;
invalid input is 422 `invalid_argument` with `errors[]`, each at a location
(see [HTTP](http.md#invalid-input)). `src/api/errors.ts` turns that into what
a page shows:

```ts
const errors = formErrors(mutation.error, ['name', 'lines'])
errors.fields.name   // the message of the field name, or undefined
errors.rules.name    // the code of the rule it breaks ('blank'), when the backend gives one
errors.message       // the rest, once: errors of no field of the form, or the detail
errors.code          // the errorCode, for branching; '' for none
```

**The rule of locations.** The field of an entry of `errors[]` is its
location without `body.`: `body.email` is `email`, `body.address.city` is
`address.city`, `body.lines[2].sku` is `lines[2].sku` — the path of the
member as the backend writes it. The entry goes to the field of the form
that is that field or its closest parent: with the fields `['name',
'lines']`, `body.lines[2].sku` goes to `lines`. A field keeps the first
message it gets. A location outside the body (`query.page`, `path.id`) or
the body as a whole (`body`), and a field the form does not have, go to
`message`, with their location. An error that is not invalid input is
`message` alone: its detail first, and when it names the members it is
about (a 409 about one entry of a list) those go to their fields as
well.

**Rules.** An entry of a rule of the application carries the stable code
of the rule ([HTTP](http.md#invalid-input), "A code per rule"): it is in
`errors.rules`, per field, next to the message. Branch on it to say
something of your own — never on the message. The codes an operation
declares are a type, `FieldCode<'post', '/v1/orders'>` (`'blank' | …`):

```ts
const blank: FieldCode<'post', '/v1/orders'> = 'blank'
if (errors.rules.name === blank) …
``` No error (`null`) is nothing at all, so a form passes the
error of its last attempt as it is.

The form of a generated module shows it like this, in each framework (React
here): a label for every input, the message under the field it names,
`aria-invalid` and `aria-describedby` on the input, and the rest once,
under the form, as an alert. The form sends what the user typed
(`noValidate`): the backend validates, the frontend does not repeat its
rules.

```tsx
<label htmlFor={`${id}-name`}>Name</label>
<input id={`${id}-name`} value={name} onChange={…}
  aria-invalid={errors.fields.name ? true : undefined}
  aria-describedby={errors.fields.name ? `${id}-name-error` : undefined} />
{errors.fields.name && <small id={`${id}-name-error`} className="field-error">{errors.fields.name}</small>}
…
{errors.message && <p className="error" role="alert">{errors.message}</p>}
```

- `userMessage(error)` is a line for the person using the application: the
  detail of a refusal; for a failure of the server only that it happened,
  with the request ID to quote; for a backend that cannot be reached, that.
  `describeError(error)` (`client.ts`) is for developers: code, detail and
  locations.
- `errorCode(error)` is the code of any error, `''` for one that is not an
  answer of the backend. The codes an operation declares
  ([HTTP](http.md#declaring-the-codes-of-an-operation)) are a type:
  `ErrorCode<'patch', '/v1/orders/{id}'>` is `'order_not_found' |
  'no_changes' | 'invalid_argument' | …`. Name a code by it and the type
  checker says when the backend stops declaring it:

  ```ts
  const gone: ErrorCode<'delete', '/v1/orders/{id}'> = 'order_not_found'
  if (errorCode(error) === gone) …
  ```

  Codes no operation declares — a refusal of a middleware, such as a body
  over the limit — are not in the type: branch on them in a default case.

## Pages of a list

A list of the API is a page, `{ items, total, page, pageSize }`
([HTTP](http.md#pagination)). The page a list shows is in the URL —
`/orders?page=2` — so that a reload, a link and the back button keep it;
the first page has no parameter. `src/api/paging.ts`:

- `pageOf(value)` — the page a value of the query string names; anything
  that is not a whole number from 1 up is the first page;
- `withPage(search, page)` — the query string with the page set, other
  parameters kept;
- `pageInfo({ page, pageSize, total })` — the first and last item shown and
  the number of pages.

`Pager` (`src/components/`, `shared/ui`) shows them: "21–40 of 57",
links to the page before and after — real links, which a person can open
in a new tab — in a `<nav aria-label="Pages">`. The page of a generated
module reads the page with `pageOf`, asks
`orderQueries.page(page)` with `placeholderData: keepPreviousData` (the page
shown stays while the next one loads), and puts `Pager` under the list.

## Signing in

In a project with own accounts ([Authentication](auth.md#frontend)):

- `meQuery` is who is signed in, asked once and shared: the shell shows
  the user and a button that signs out, or a link to sign in;
- a page with `access: { signedIn: true }` in `routes.ts` is guarded: the
  router asks `meQuery` before the page opens, and a visitor goes to
  `/sign-in?next=/orders%3Fpage%3D2`, and back after signing in; with
  `access: { roles: ['admin'] }` a user without any of the roles goes to the
  start page, and the navigation leaves the page out for them;
- `next` is kept to a path of the application (`safeNext`): a link to the
  sign-in page cannot send the browser to another site;
- a call refused with 401 `unauthenticated` anywhere — the session expired,
  or was ended on the server — ends the session in the browser and goes to
  the sign-in page, once, and back afterwards; the sign-in page asks
  nothing that could be refused, so there is no loop;
- signing in or out refetches `meQuery` (both are mutations of `/v1/auth`),
  and drops what was asked as somebody else.

The guards serve the person using the browser; what protects the data is
the access every operation declares, checked by the backend.

With gateway headers there is no sign-in page and no guard: the gateway
signs users in in front of the application.

## What `gosei gen module` adds

In a project with this frontend, `gosei gen module invoices` writes, next to
the module of the backend:

| | Flat | Feature-Sliced Design |
|---|---|---|
| the module of the API | `src/api/invoices.ts` | `src/entities/invoice/api/invoices.ts`, `index.ts` |
| a table of invoices | `src/components/InvoiceList.*` | `src/entities/invoice/ui/InvoiceList.*` |
| the form that adds and renames one | `src/components/InvoiceForm.*` | `src/features/save-invoice/` |
| the button that deletes one | `src/components/DeleteInvoiceButton.*` | `src/features/delete-invoice/` |
| the page | `src/pages/InvoicesPage.*` | `src/pages/invoices/` |
| its route and entry in the navigation | a line in `src/routes.ts` | a line in `src/app/routes.ts` |

The page lists the module's items a page at a time, adds one, renames the
one being edited, deletes one after a confirmation, and shows what the
backend refuses under the field. It is a starting point: the fields of the
module change, and the form and the table with them. The line of the route
goes above `// gosei:pages`; a `routes.ts` without that line, exactly once,
is not changed, and the command prints the line to add. `--no-page` writes
the module of the API alone, for a module no page shows.

## What stays the application's choice

The skeleton decides how a page gets to the API, to the router and to the
errors of the backend. It does not decide:

- a UI kit, a design system, icons: the template has a small stylesheet
  of its own, `style.css`, with its colours as CSS variables (`--accent`,
  `--bad`, …), and plain, accessible markup to replace;
- state that is not the server's — what a page remembers between its
  parts, a store (Zustand, Pinia, Svelte stores): TanStack Query holds what
  came from the API, and nothing else;
- translations and formats (dates are shown with `toLocaleString()`);
- client-side validation beyond what the backend answers.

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
- `client.ts` — what the document cannot give: `client`, the `openapi-fetch`
  client for the paths of the document; `unwrap`, which turns a call into
  its data or throws `ApiError`; `ApiError`, carrying the `Problem` the
  backend sent, typed by the schema; `describeError`; and `readiness()`,
  whose types are written by hand because the probes are not operations of
  the API and so are not in the document.
- `query.ts`, `queryClient.ts` — [the query layer](#the-query-layer);
  `errors.ts` — [errors and forms](#errors-and-forms); `paging.ts` —
  [pages of a list](#pages-of-a-list).
- `session.ts`, `access.ts` — in a project with own accounts:
  [signing in](#signing-in).
- `<module>.ts` — the module of the API of one module of the backend: its
  type, queries and mutations. In the Feature-Sliced Design layout it is
  in the entity slice, `src/entities/<entity>/api/<module>.ts`, and imports
  from `@/shared/api`.

**Uploading a file.** An operation that takes a file
([HTTP](http.md#uploads)) has a `multipart/form-data` body whose file part
the document describes as `type: string, format: binary`.
openapi-typescript types such a part as a `string` (it has no option for
`Blob` on its command line), and `openapi-fetch` sends a body as JSON
unless told otherwise. A call that uploads gives the file where the type
says a string and builds the form itself, with `bodySerializer`:

```ts
/** Uploads a CSV file of subscribers. */
export function startImport(file: File, listId: string) {
  return unwrap(
    client.POST('/v1/imports', {
      // The document types the file part as a string; the browser sends a File.
      body: { file: file as unknown as string, listId },
      bodySerializer: (body) => {
        const form = new FormData()
        form.append('file', body.file as unknown as File)
        if (body.listId) form.append('listId', body.listId)
        return form
      },
    }),
  )
}
```

The browser sets the `Content-Type` with the boundary of the form; do not
set it. The errors of a part come back at `body.<part>` (`body.file`), so
`formErrors(error, ['file', 'listId'])` puts them under the input.

Name a type of the API for the code that uses it, as the module of the API
does (`MethodResponse<typeof client, 'get', '/v1/orders/{id}'>`), or
straight from the schema (`components['schemas']['OrdersOrderResponse']`) —
never write its fields out by hand. An `id` is a string — the UUID of the
item.

- A failed call throws `ApiError` with the `Problem` the backend sent:
  `status`, `title`, `detail`, `errorCode`, `requestId`, `errors[]` (see
  [HTTP](http.md#errors)). A backend that cannot be reached gives status 0
  and the detail "the backend is not reachable".
- `readiness()` returns the body of `/readyz` and never throws; when the
  backend cannot be reached its status is `unreachable`.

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
## Testing

The logic of the frontend that is not a component has tests next to it,
`*.test.ts`, run by [Vitest](https://vitest.dev) — Vite's own test runner,
which reads `vite.config.ts` (the `@/` alias included), so it adds no
configuration:

```sh
cd frontend
npm test           # vitest run
```

The template's tests cover the rule of locations (`errors.test.ts`), the
page in the URL (`paging.test.ts`), the keys of queries and the modules of
paths (`query.test.ts`) and, with own accounts, `safeNext`, `signInPath`
and the guards (`access.test.ts`). They run in Node, without a browser.
Write the tests of your own logic the same way; a test of a component
needs a DOM (`npm install -D jsdom` and `environment: 'jsdom'` in
`vite.config.ts`'s `test`) and the testing library of the framework.

**In a browser.** A page is judged in a browser. The project does not carry
an end-to-end runner — Playwright brings a browser of its own, about a
hundred megabytes — but driving the real application with one is a few
lines, from a directory of its own:

```sh
mkdir e2e && cd e2e && npm init -y && npm install -D playwright
npx playwright install chromium
```

```js
// e2e/smoke.mjs — node smoke.mjs http://localhost:5173 you@example.com <password>
import { chromium } from 'playwright'

const [base, email, password] = process.argv.slice(2)
const browser = await chromium.launch()
const page = await browser.newPage()
page.on('pageerror', (e) => { console.error(e); process.exitCode = 1 })

await page.goto(base + '/orders')                        // a guarded page…
await page.getByLabel('E-mail').fill(email)              // …sends to sign-in
await page.getByLabel('Password').fill(password)
await page.getByRole('button', { name: 'Sign in' }).click()
await page.getByRole('heading', { name: 'Orders' }).waitFor()

await page.getByRole('button', { name: 'Add' }).click()  // an empty name:
await page.locator('.field-error').waitFor()             // the backend's message under the field
await page.getByLabel('Name').fill('First order')
await page.getByRole('button', { name: 'Add' }).click()
await page.getByRole('cell', { name: 'First order', exact: true }).waitFor()
await browser.close()
```

Run it against `gosei dev`, or against the built binary (`gosei build`,
then `bin/<project>`, at the API's address).

## Production

```sh
gosei build            # writes bin/<project>
```

builds the frontend into `internal/frontend/dist`, then the Go binary, which
embeds that directory. The binary is the whole product. The build empties
`dist/` first; `frontend/public/.gitkeep` is copied into it, so the tracked
placeholder survives. Every page loaded on demand is a chunk of its own
under `assets/`.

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
| a page navigation (`Accept: text/html`) to anything else without a file extension | the build's `404.html` with status **404** when it has one (an Astro site); otherwise `index.html` with 200, so that the routes of a single-page application — `/orders?page=2` — survive a reload |
| anything else — an unknown API path for a program, a missing asset, another method | 404 in the usual error shape |

A page of the application must not take a path the backend owns — `/v1`,
`/docs`, `/healthz`, `/readyz`, `/metrics`: the backend wins.

Before the frontend is built `dist/` holds only a placeholder; the server
then serves the API alone and logs `web.frontend.not_built` once at
startup. That is the normal state in development, where the pages come from
the dev server. A browser opening the API address in that state gets a short
page saying so and pointing at the dev server and at `gosei build`;
programs get the usual 404.

Building by hand is the same two steps: `npm run build` in `frontend/`, then
`go build`. The `Dockerfile` of the project does them in two stages — the
frontend with `npm ci` from `package-lock.json` in a Node stage, its
`internal/frontend/dist` copied into the Go stage — and `gosei build
--image` builds it ([Deployment](deployment.md#the-image)).

## Checks

```sh
cd frontend
npm run check      # type-check: tsc, vue-tsc, svelte-check or astro check
npm test           # React, Vue, Svelte: the tests of the frontend (Vitest)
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
generates `schema.d.ts` from the API of the project. The first module of
the project that still has the generated API — a name to create and a UUID
key; a module generated by v0.5.0 or earlier, with integer IDs and a list
oldest first, is passed over — gets its page, as `gosei gen module` would
write it (in Astro: its calls, which the start page uses). Asked in a
terminal, the command asks for the layout after the framework. See
[CLI](cli.md#gosei-add).

## Adopting the skeleton

A React, Vue or Svelte frontend generated by gosei v0.6.0 or earlier has
one start page (`src/App.*`, or `pages/home` with a `Demo` card), plain
calls per module (`latestOrders`, `createOrder`) and an account block.
gosei tells it by what it lacks — `query.ts` next to its client — and never
converts it: `gosei gen module` keeps writing the calls of a new module, as
before, and no page; `gosei add auth session` keeps writing the account
block. The documents of the project keep describing what it has.

What the frontend gains by the skeleton is what this page describes: a
router with the pages in one list and the shell around them, the query
layer instead of calls and `useEffect`s (no hand-written keys, lists that
refetch after a change), the errors of the backend under the fields of a
form, the page of a list in the URL, the guards and the reaction to an
ended session, and a page for every new module. To adopt it:

1. Generate a project with the same choices next to yours (`gosei new
   tmp --frontend react [--fsd] [--auth session] --first-module orders
   --yes`) and copy into `frontend/` its `package.json` dependencies
   (`npm install`), `src/api/` — `query.ts`, `queryClient.ts`, `errors.ts`,
   `paging.ts`, their tests, `access.ts` with own accounts; never its
   `schema.d.ts` —, the entry point, `routes.ts`, the router, the shell,
   `Pager`, `NotFoundPage` and, with own accounts, `SignInPage`. In the
   Feature-Sliced Design layout: `app/`, `widgets/shell`, `shared/ui`,
   `pages/not-found`, `pages/sign-in`, and the exports of
   `shared/api/index.ts`.
2. Move your start page into `pages/` and list it in `routes.ts` with your
   other pages; drop the `Account` block — the shell and the sign-in page
   do its work.
3. Replace the calls of each module with its queries and mutations
   (compare `src/api/orders.ts` of the new project), and the `useEffect`s
   and `onMount`s that called them with `useQuery` / `createQuery`.

From then on `gosei gen module` writes the new kind, pages included.

## Astro

An Astro site is static HTML, built once; Astro's own router is its files,
`src/pages/`, and it has neither a client-side router nor the query layer —
a site of pages has no state to cache between them. What it shares with the
single-page frontends is the client of the API, `src/api/` (`client.ts`,
`schema.d.ts`, `errors.ts` with `formErrors` and `userMessage`), and the
calls of a module, `src/api/<module>.ts` (`latestOrders`, `createOrder`),
which `gosei gen module` writes.

An Astro site:

```
frontend/
  src/api/                  the client for the backend, as above, with errors.ts
  src/pages/index.astro     the start page; a page per file
  src/pages/404.astro       the page for paths that are not pages
  src/layouts/Layout.astro  the shell of every page: <head>, styles
  src/style.css
  astro.config.mjs          dev proxy to the backend; build output directory
  go.mod                    keeps the Go tools out of node_modules
internal/frontend/          the same as above
```

What a page shows of the backend is fetched in the browser by a `<script>`
of the page that calls `src/api/`; Astro bundles such scripts with
TypeScript, no UI framework is involved. The start page shows the state of
the backend and lists and creates items of the first module — the newest
five — with a form whose error comes from the backend:

```astro
<ul id="orders"></ul>

<script>
  import { latestOrders } from '../api/orders.ts'

  const list = document.getElementById('orders')!
  const { items } = await latestOrders(20)
  list.replaceChildren(...items.map((o) => Object.assign(document.createElement('li'), { textContent: o.name })))
</script>
```

A page of an Astro site that grows into an application — lists with pages,
forms, signed-in users — is a sign to choose a single-page frontend, or
[server-rendered pages](pages.md), for it.
