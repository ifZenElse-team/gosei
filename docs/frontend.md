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
    client.ts                 the client, ApiError, retryAfterSeconds, describeError, readiness()
    query.ts                  queryOptions, mutationOptions: the query layer
    queryClient.ts            the one query client of the application
    errors.ts                 formErrors, userMessage, waitInWords, errorCode, ErrorCode, FieldCode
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
`session.ts`, `access.ts` or sign-in page. The files of `src/api/` but
`schema.d.ts` and those of the modules, and the router, are
[the framework's](#the-frameworks-files): gosei keeps them current, and the
application does not edit them.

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
  features/                 a slice per user action, grouped by entity
    order/                    the group of the order: a folder, not a slice
      save/                     OrderForm: adds an order, or renames one
      delete/                   DeleteOrderButton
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
`order/save` may use the `order` entity and `shared/api`, but not the page
nor `order/delete`, and the `order` entity may not use another entity.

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
- the features of an entity are grouped in a folder named after it
  (`features/order/save`, `features/order/delete`): every module brings
  two, and Steiger refuses a layer of more than 20 ungrouped slices
  (`fsd/excessive-slicing`), which ten modules would reach. A group is a
  folder without segments; its slices are slices like any other and never
  import each other. Pages and entities come one per module and are not
  grouped: past twenty of either, the rule asks the project to group them
  by domain, a choice only the project can make;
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
- `shell: false` — the page is drawn alone, without the shell
  ([a page outside the shell](#a-page-outside-the-shell)).

The router (`router.ts|tsx`) makes the routes of the framework of that
list: every page inside the shell but those with `shell: false`, the
sign-in page with own accounts, and `NotFoundPage` for any other path. A new page is a component in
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

postQueryOptions('/v1/templates/preview', { body: { subject, html } })
// { queryKey: ['/v1/templates/preview', { body: { subject, html } }], queryFn }

mutationOptions('patch', '/v1/orders/{id}')
// { mutationKey: ['patch', '/v1/orders/{id}'], mutationFn, meta: { invalidates: ['/v1/orders'] } }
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
  A mutation whose change shows in other modules names them
  ([below](#refreshing-another-module-after-a-change)).
- **A POST that changes nothing** — a preview, a lookup by a token — is a
  query too: `postQueryOptions`, with the body in its key
  ([below](#a-post-that-only-reads)).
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
errors.retryAfter    // the seconds to wait (Retry-After of a 429 rate_limited); 0 for none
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
```

No error (`null`) is nothing at all, so a form passes the error of its
last attempt as it is.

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
  with the request ID to quote; for a backend that cannot be reached, that;
  over a rate limit (429 `rate_limited`), how long to wait — "Too many
  requests. Try again in 45 seconds." — from `Retry-After`, which `unwrap`
  keeps on the error (`ApiError.retryAfter`, in seconds; `0` when the
  backend does not say). A page that says it its own way — "Too many
  sign-ins from this address" — branches on the code and words the wait
  with `waitInWords(errors.retryAfter)`, never by reading the detail.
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
  and drops what was asked as somebody else;
- `mayDo(user, access)` says whether the user may use a button or a link
  that needs the access ([buttons for some roles](#buttons-for-some-roles)).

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
| the form that adds and renames one | `src/components/InvoiceForm.*` | `src/features/invoice/save/` |
| the button that deletes one | `src/components/DeleteInvoiceButton.*` | `src/features/invoice/delete/` |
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
  `--bad`, …), and plain, accessible markup to replace (the classes it
  uses are [listed below](#the-classes-of-the-skeleton));
- state that is not the server's — what a page remembers between its
  parts, a store (Zustand, Pinia, Svelte stores): TanStack Query holds what
  came from the API, and nothing else;
- translations and formats (dates are shown with `toLocaleString()`);
- client-side validation beyond what the backend answers.

## The framework's files

Part of the skeleton is the framework's logic rather than the
application's: the same in every project, tested by gosei, and improved by
its releases. These files end with a marker, a comment line:

```ts
// gosei:generated format=1 kind=app sha256=… — the framework's file: gosei docs and gosei add refresh it while it is unchanged; once edited, it is left alone ("The framework's files" in docs/frontend.md)
```

| File (flat; Feature-Sliced Design in `src/shared/api/`, `src/app/`) | What it is |
|---|---|
| `src/api/client.ts` | the client, `ApiError`, `unwrap`, `describeError`, `readiness()` |
| `src/api/query.ts`, `queryClient.ts` | the query layer and the one query client |
| `src/api/errors.ts`, `paging.ts` | the errors of a form, the page of a list |
| `src/api/session.ts`, `access.ts` | own accounts: the session calls, who may open a page |
| `src/router.ts`/`.tsx` | the router made of `routes.ts`, the guards |
| their `*.test.ts` | their tests |
| `src/shared/api/index.ts` | Feature-Sliced Design: the public API of the files above |

Everything else in `frontend/` is the application's from the first minute
and gosei never touches it again: `routes.ts` (the pages; in Svelte also
`isAt` and its test), the entry point, the shell, the pages, `Pager`, the
components, the styles, the configuration and `package.json`.
`schema.d.ts` is generated from the backend by `gosei gen api`
([below](#keeping-the-types-current)).

After moving to a newer gosei, `gosei docs` brings every framework's file
that is still unchanged to what this gosei writes, as it does the
documents and the files of shipping ([CLI](cli.md#gosei-docs)); every
`gosei add` does it too. `gosei docs --check` in CI fails while one is
behind. A framework's file the frontend lacks is written.

**Do not edit them.** A file whose text no longer matches its marker is
the application's: gosei leaves it alone and, when what it writes for the
file changes, puts the new text next to it, in `<name>.gosei`
(`query.ts.gosei`), to compare and take from — then delete that file
([CLI](cli.md#gosei-docs) has the rule; a file without its marker is
offered nothing unless `gosei docs --offer`). When the application needs other behaviour, put it
in a file of its own and leave the framework's file as it is:

- another rule around every call (a header, a retry, a toast on an
  error) — a module of the application that wraps `client` or the
  options of `queryOptions`, or the `QueryClient` options set in the entry
  point (`queryClient.setDefaultOptions`, `getQueryCache().subscribe`);
- a helper of its own next to them — `src/lib/` (in Feature-Sliced
  Design another segment, `src/shared/lib/`, with its own `index.ts`),
  never a new export in `src/shared/api/index.ts`;
- a different guard or page outside the shell — `routes.ts` says it
  (`access`, `shell: false`), and the router reads it;
- a change gosei itself should have — an issue of gosei, so that every
  project gets it.

The marker forgives what tools do without anybody editing: CRLF line
endings and whitespace or blank lines at the end of the file. Nothing
else: a formatter run with other settings than the files are written in
(Prettier with semicolons or double quotes, `eslint --fix` with a rule of
its own) changes them, and they become the application's. Leave them out
of the formatter, e.g. in `.prettierignore`:

```
src/api/client.ts
src/api/query*.ts
…
```

A frontend generated by gosei v0.6.0 has these files without the marker;
gosei recognises them by their text — every rendering v0.6.0 wrote — and
the first `gosei docs` gives them the marker. A file that is not one of
them is the application's, as above.

A refreshed file may use a newer version of a library than
`package.json` asks: `gosei docs` compares the versions the files are
written for (openapi-fetch, TanStack Query, the router, Vitest) with
`package.json` and prints the `npm install` that takes them. It never
changes `package.json`.

A frontend generated before the skeleton and an Astro site have no
framework's files: their `client.ts` and `errors.ts` are the
application's.

## Recipes

What an application of several modules needs beyond the generated page,
each the way the skeleton expects it. The examples are React; where Vue or
Svelte differ, the difference follows. A newsletter application is the
example: templates, subscribers, lists, campaigns.

### A page outside the shell

A page that is not part of the application's frame — the page a link in an
e-mail opens for somebody who has no account, a page to print — is a line
of `routes.ts` with `shell: false`:

```ts
{ path: '/unsubscribe', shell: false, load: () => import('./pages/UnsubscribePage').then((m) => m.UnsubscribePage) },
```

(in Vue and Svelte with the `load` of the other lines). The router draws
it alone: no bar, no navigation (Svelte: `App.svelte` leaves the shell out
while `withShell()` of `router.ts` is false, by `isAt` of `routes.ts`).
The page puts its content in a `<main>` of its own, which the shell gives
every other page. It keeps
everything else of a page: `access` guards it like any other, and without
`access` anybody opens it. Its operations declare `web.Public()` in the
backend ([Authentication](auth.md)). A secret the page reads — a token —
goes after `#` in the link (`/unsubscribe#k3J9…`), which the browser never
sends to a server, so it is in no log; the page takes it from
`location.hash` and sends it in a body ([below](#a-post-that-only-reads)).

### The classes of the skeleton

The components of the skeleton use these classes, styled by `style.css`.
An application with a stylesheet or a UI kit of its own keeps the names
(and gives them its look) or changes them in the components. In
`style.css` they are the part from the comment "The classes the components
of the skeleton use" to the end, and the few rules above it that comment
names, which an Astro site shares.

| Where | Classes and elements |
|-------|----------------------|
| the shell | `header.bar`, `.bar .brand`, `.bar nav` (`a[aria-current='page']` is the page shown), `.bar .who` |
| a card of a page | `.card` (`.card h1`), `.card.narrow` (the sign-in page), `.hint` under the title |
| a form | `form.entry` (fields in a row, `.buttons` beside them), `form.stack` (fields one under another), `.field` (a label above its input), `.field-error` (the backend's message under the field), `input[aria-invalid='true']` (and `textarea`, `select`), `.error` (the message of the rest, `role="alert"`) |
| buttons | `button` (the main action), `button.secondary`, `button.secondary.danger` |
| a list | `table.items` (`.meta` a quiet cell, `.actions` the buttons of a row), `.empty` (no items) |
| the pages of a list | `nav.pager` (`.count`, `[aria-disabled='true']` for no page before or after) |
| anywhere | `.visually-hidden` (for a screen reader only), `code` |

The start page adds `.logos`, `.lead`, `.status`, `.dot` (`.up`, `.down`)
for the state of the backend; it is the first page an application replaces.

### A refusal that belongs to one field

A conflict with the state of things — the address is taken, the name is
used — is not invalid input: it is 409 with a code of its own. When it is
about one field of the form, the backend names the field in `errors[]`
([HTTP](http.md#a-refusal-about-a-member)):

```go
import "github.com/ifzenelse-team/gosei/web"

if taken {
	return nil, web.Conflict("subscriber_email_taken", "a subscriber with this address exists already",
		web.FieldError("body.email", "is taken", in.Body.Email))
}
```

and declares the code where the operation is registered
(`web.ErrorCodes(http.StatusConflict, "subscriber_email_taken")`).
`formErrors` then does the rest with no line of the form's own:
`errors.fields.email` is "is taken", under the input, and `errors.message`
the detail, once — what happened and where. Without the field error the
409 is `errors.message` alone, and the form would have to move it under
the field itself. To say something of your own, branch on the code, never
on the text:

```tsx
const taken: ErrorCode<'post', '/v1/subscribers'> = 'subscriber_email_taken'
const errors = formErrors(create.error, ['email', 'name'])
if (errors.code === taken) errors.fields.email = 'Another subscriber has this address.'
```

### Refreshing another module after a change

A mutation refetches the queries of its own module. When its change shows
in another one — adding a subscriber changes the counts of `/v1/lists`, a
campaign that starts fills `/v1/delivery/messages` — the mutation names
those modules, or a path under one, in the module of the API:

```ts
export const subscriberMutations = {
  create: mutationOptions('post', '/v1/subscribers', { invalidates: ['/v1/lists'] }),
  unsubscribe: mutationOptions('post', '/v1/subscribers/{id}/unsubscribe', { invalidates: ['/v1/lists/{id}/members'] }),
}
```

The `meta.invalidates` of `create` is then `['/v1/subscribers',
'/v1/lists']`, and `queryClient.ts` refetches every query under any of
them, the shown ones at once, the others when next shown. A key holds the
path as the document declares it, so `/v1/lists/{id}/members` is the
members of every list. Name what the change shows in, not
every module: a refetch is a request. A change that comes from
elsewhere — a job of the backend, which no mutation of the page started —
is followed by polling the query that shows it (`refetchInterval`), or by
refetching by hand where the page knows it happened:
`queryClient.invalidateQueries({ predicate: (q) => belongsTo(q.queryKey, '/v1/delivery') })`.

### A POST that only reads

Some operations read with a POST: a preview of a template whose content
is in the body, a lookup by a token kept out of the URL. They change
nothing, so they are queries, not mutations — cached by what they read,
asked again when it changes — and `postQueryOptions` makes them, typed by
`schema.d.ts` like `queryOptions`, with the body in the key:

```ts
// src/api/templates.ts
export type PreviewRequest = components['schemas']['TemplatesPreviewRequest']

export const templateQueries = {
  …
  /** A template rendered for sample data, saved or not: a POST that changes nothing. */
  preview: (body: PreviewRequest) => postQueryOptions('/v1/templates/preview', { body }),
}
```

```tsx
const preview = useQuery(templateQueries.preview(content))
```

Its key is `['/v1/templates/preview', { body }]`: another body is another
query, and a mutation of `/v1/templates` refetches it like the rest of the
module. Never make it a mutation, and never call a mutation's `mutationFn`
from a query of your own with a key written by hand: the key is the layer's
job. A lookup by a token is the same; the query client never asks a
refusal (4xx) again, so a token the backend refuses is asked once:

```tsx
const token = location.hash.slice(1)
const subscription = useQuery({ ...subscriberQueries.byToken(token), enabled: token !== '' })
```

### Buttons for some roles

`access` in `routes.ts` decides who opens a page. A button of a page that
only some roles may use — start a campaign, delete a user — asks
`mayDo(user, access)` of `access.ts`, with the same `access` as a page:

```tsx
const senders = { roles: ['operator', 'admin'] }

const user = useQuery(meQuery).data ?? null
…
{mayDo(user, senders) && <button type="button" onClick={() => start.mutate(path)}>Start now</button>}
```

In Vue `const user = useQuery(meQuery)` and
`computed(() => mayDo(user.data.value ?? null, senders))`; in Svelte
`createQuery(() => meQuery)` and `$derived(mayDo(user.data ?? null, senders))`.
`mayDo(null, …)` is false for anything that needs a user; `mayDo(user,
undefined)` is true. It spares the user a refusal, nothing more: the
backend checks the access of the operation (`web.Role("operator",
"admin")`), and a refused call shows its 403 like any error.

### A form of long texts

A text of many lines — the HTML of a template, a description — is a
`textarea` with the same label, `aria-invalid` and message under it as an
input; `style.css` gives `textarea` and `select` the look of an input:

```tsx
<div className="field">
  <label htmlFor={`${id}-html`}>HTML</label>
  <textarea id={`${id}-html`} rows={16} value={html} onChange={(e) => setHtml(e.target.value)} spellCheck={false}
    aria-invalid={errors.fields.html ? true : undefined}
    aria-describedby={errors.fields.html ? `${id}-html-error` : undefined} />
  {errors.fields.html && <small id={`${id}-html-error`} className="field-error">{errors.fields.html}</small>}
</div>
```

- The limit is the backend's: `maxLength` on the field of `dto.go` comes
  back as a field error under the textarea; a body over `WEB__BODY_LIMIT`
  (4 MiB) is 413 `payload_too_large`, in `errors.message`. A rule of the
  content — a template that does not parse — is `web.Invalid` at the
  field, with the line in its message.
- A form people spend minutes on should not be lost by a click on a link:
  ask before leaving while it has unsaved changes — React Router's
  `useBlocker(dirty)`, Vue Router's `onBeforeRouteLeave`, sv-router's
  `blockNavigation(() => !dirty || confirm('Leave without saving?'))`.

### A form in steps

A form too long for one screen — a campaign: what, from whom, to whom, a
last look — is one form with a step in the state of the page. The values
of every step stay in the state across the steps, and the request is sent
once, at the end, by one mutation; the backend validates the whole of it,
as for any form. What it refuses takes the user back to the first step
with a refused field:

```tsx
const steps = ['What', 'From', 'To', 'Check'] as const
const fields = ['name', 'templateId', 'senderId', 'listIds'] as const
// The step each field is on.
const stepOf: Record<(typeof fields)[number], number> = { name: 0, templateId: 0, senderId: 1, listIds: 2 }

export function CampaignWizard({ onSaved }: { onSaved: (c: Campaign) => void }) {
  const [step, setStep] = useState(0)
  const [name, setName] = useState('')
  …
  const create = useMutation({
    ...campaignMutations.create,
    onSuccess: (c) => c && onSaved(c),
    onError: (error) => {
      const refused = formErrors(error, fields).fields
      setStep(Math.min(steps.length - 1, ...fields.filter((f) => refused[f]).map((f) => stepOf[f])))
    },
  })
  const errors = formErrors(create.error, fields)

  function submit(event: FormEvent) {
    event.preventDefault()
    if (step < steps.length - 1) setStep(step + 1)
    else create.mutate({ body: { name, templateId, senderId, listIds } })
  }

  return (
    <form className="card stack" onSubmit={submit} noValidate>
      {step === 0 && …}  {/* the fields of each step, with errors.fields.… under them */}
      {errors.message && <p className="error" role="alert">{errors.message}</p>}
      {step > 0 && <button type="button" className="secondary" onClick={() => setStep(step - 1)}>Back</button>}
      <button type="submit" disabled={create.isPending}>{step < steps.length - 1 ? 'Next' : 'Create'}</button>
    </form>
  )
}
```

The last step shows what will be sent. A step does not check its fields
itself — the backend is the one rule; to stop at a step before the end,
make that step an operation of the backend of its own (a draft saved, then
changed), not a second set of rules. A refusal of no field (a conflict)
leaves the wizard on the last step, where `errors.message` shows it. In
Vue and Svelte the same: a `ref` / `$state` for the step, and `onError` in
the options of `useMutation` / `createMutation`.

### A live preview

A preview the backend renders as the user types — a template, a price —
is the query of a POST that only reads, asked with what the form holds
once the user pauses:

```tsx
/** The value, once it has not changed for ms. */
function useDebounced<T>(value: T, ms = 400): T {
  const [settled, setSettled] = useState(value)
  useEffect(() => {
    const timer = setTimeout(() => setSettled(value), ms)
    return () => clearTimeout(timer)
  }, [value, ms])
  return settled
}

// In the form: debounce a string, never a new object (below).
const settled = useDebounced(JSON.stringify({ subject, html, text }))
const content = useMemo(() => JSON.parse(settled) as PreviewRequest, [settled])
const preview = useQuery({ ...templateQueries.preview(content), placeholderData: keepPreviousData })
```

Two traps, both handled above:

- **A stale answer over a fresh one.** A request per pause, and answers
  that come back in any order: a hand-written `useEffect` that fetches and
  sets the state shows whichever answer arrives last, which may be of the
  text before. With the body in the key, every answer lands in the query of
  its own body, and the page shows only the query of the current one; the
  query layer passes TanStack's `signal` to the call, so a request whose
  body is no longer asked is cancelled. `placeholderData:
  keepPreviousData` keeps the last good preview on screen meanwhile
  instead of a blank, and `preview.isPlaceholderData` says it is the old
  one (dim it). A template the backend refuses (422) is not asked again
  until it changes; the placeholder is only for the wait, so a refused
  body has no `data`: show `formErrors(preview.error, ['subject', 'html',
  'text'])` in place of the preview.
- **Debouncing an object that is new every render** (React). `{ subject,
  html }` written in the component is a new object on every render, so
  the effect of `useDebounced` restarts its timer on every render; when the
  timer fires, the settled value renders the component again, with a new
  object, which starts the timer again: a render every 400 ms for as long
  as the form is open. Debounce a string (`JSON.stringify`) or the
  primitive fields one by one, and parse back with `useMemo`, as above.

In Vue the trap of the object does not exist — a `watch` runs when what it
reads changes, not on a render — and the debounce is a `watch` with a timer:

```ts
const settled = ref<PreviewRequest>({ subject: subject.value, html: html.value, text: text.value })
let timer: ReturnType<typeof setTimeout> | undefined
watch([subject, html, text], ([subject, html, text]) => {
  clearTimeout(timer)
  timer = setTimeout(() => (settled.value = { subject, html, text }), 400)
})
const preview = useQuery(() => ({ ...templateQueries.preview(settled.value), placeholderData: keepPreviousData }))
```

In Svelte, an `$effect` whose cleanup clears the timer (`untrack` is
imported from `svelte`):

```ts
// untrack: the values the fields start with, read once.
let settled = $state<PreviewRequest>(untrack(() => ({ subject, html, text })))
$effect(() => {
  const next = { subject, html, text }
  const timer = setTimeout(() => (settled = next), 400)
  return () => clearTimeout(timer)
})
const preview = createQuery(() => ({ ...templateQueries.preview(settled), placeholderData: keepPreviousData }))
```

Show the HTML of a preview in a sandboxed frame — `<iframe sandbox=""
srcDoc={preview.data.html} />` — never with `dangerouslySetInnerHTML`,
`v-html` or `{@html}`: the content is the user's, and the frame runs no
script of it.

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
paths (`query.test.ts`), in Svelte the page of an address
(`routes.test.ts`, for the pages outside the shell) and, with own
accounts, `safeNext`, `signInPath`, the guards and `mayDo`
(`access.test.ts`). They run in Node, without a browser.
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

A React, Vue or Svelte frontend generated by gosei v0.5.0 or earlier has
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

From then on `gosei gen module` writes the new kind, pages included, and
`gosei docs` keeps the copied framework's files current while they still
carry their marker ([The framework's files](#the-frameworks-files)).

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
