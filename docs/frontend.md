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
gosei add frontend react            # in a project created without one
```

## Layout

A single-page application:

```
frontend/                 the sources of the application
  src/api.ts                the client for the backend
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
  src/api.ts                the client for the backend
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
lists and creates items through the API of the first module. It is a working
example of everything described below; replace it with your own pages.

In the Astro site the page itself is static HTML, built once; what it shows
of the backend is fetched in the browser by a `<script>` of the page that
calls `api.ts`. Astro bundles such scripts with TypeScript, no UI framework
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

`src/api.ts` is the one place that knows about HTTP:

```ts
import { ApiError, describeError, request, post } from './api'

const page = await request<Page<Order>>('/v1/orders?pageSize=20')
const order = await post<Order>('/v1/orders', { name })

try {
  await post('/v1/orders', { name: '' })
} catch (e) {
  if (e instanceof ApiError && e.problem.errorCode === 'invalid_argument') { … }
  showMessage(describeError(e))
}
```

- A failed request throws `ApiError` with the `Problem` the backend sent:
  `status`, `title`, `detail`, `errorCode`, `requestId`, `errors[]`
  (see [HTTP](http.md#errors)). Branch on `errorCode`.
- `readiness()` returns the body of `/readyz` and never throws; when the
  backend cannot be reached its status is `unreachable`.
- Types of requests and responses are written by hand next to the calls.
  Keep them in step with the `dto.go` of the module they mirror; the OpenAPI
  document (`gosei openapi`) is the reference.

In an Astro page the same calls go into a `<script>`:

```astro
<ul id="orders"></ul>

<script>
  import { type Order, request } from '../api.ts'

  const list = document.getElementById('orders')!
  const page = await request<{ items: Order[] }>('/v1/orders?pageSize=20')
  list.replaceChildren(...page.items.map((o) => Object.assign(document.createElement('li'), { textContent: o.name })))
</script>
```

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
npm run build      # build; React and Vue type-check first
```

## Adding a frontend to an existing project

```sh
gosei add frontend react     # or vue, svelte, astro; without the name it asks
```

writes `frontend/` and `internal/frontend/`, adds the `web.WithFrontend`
option to `main.go`, extends `.gitignore` and installs the dependencies. The
start page is wired to a module of the project that still has the generated
list-and-create API. See [CLI](cli.md#gosei-add).
