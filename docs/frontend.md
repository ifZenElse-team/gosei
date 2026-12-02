# Frontend

This page is about a single-page frontend. Pages rendered by the
application itself, with Go templates and htmx, are in
[Server-rendered pages](pages.md).

A gosei project can carry a single-page application — React, Vue or Svelte,
built with Vite and written in TypeScript. It is developed with its own dev
server and shipped inside the Go binary: one process and one artifact serve
both the API and the pages.

```sh
gosei new shop --frontend react     # or vue, svelte; or pick it in the wizard
gosei add frontend react            # in a project created without one
```

## Layout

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

The start page shows the gosei logo next to the logo of the framework and
talks to the backend: it reads `/readyz` to show that the API is running and
— in a project with a database — that the database is connected, and it
lists and creates items through the API of the first module. It is a working
example of everything described below; replace it with your own pages.

## Development

```sh
gosei dev
```

runs the application and, next to it, the dev server of the frontend
(installing the dependencies first if `node_modules` is missing). Open the
frontend at **http://localhost:5173**; edits appear without a reload.

The browser sees one origin. `vite.config.ts` proxies the API paths — `/v1`,
`/healthz`, `/readyz`, `/docs`, `/openapi.json`, `/openapi.yaml`, `/schemas`
— to the backend, whose port it reads from `../.env` (`WEB__PORT`). So the
frontend calls the API with relative paths, exactly as it will in
production, and there is no CORS to configure.

When you add an API under a new prefix, add the prefix to that proxy list.

The package manager is chosen by the lock file in `frontend/` (`bun.lock`,
`pnpm-lock.yaml`, `yarn.lock`), npm otherwise.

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

## Production

```sh
gosei build            # writes bin/<project>
```

builds the frontend into `internal/frontend/dist`, then the Go binary, which
embeds that directory. The binary is the whole product.

In `main.go`:

```go
app.Use(web.New(cfg.Web,
	web.WithFrontend(frontend.Dist()),
))
```

How `web.WithFrontend` serves it:

| Request | Answer |
|---------|--------|
| an API route, `/healthz`, `/readyz`, `/metrics` | the API, always — routes win over files |
| a path that names a file of the build | the file; `Cache-Control: public, max-age=31536000, immutable` under `assets/` (the names carry a content hash), `no-cache` for the rest |
| a page navigation (`Accept: text/html`) to anything else without a file extension | `index.html`, so client-side routes survive a reload |
| anything else — an unknown API path, a missing asset | 404 in the usual error shape |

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
npm run check      # type-check
npm run build      # type-check and build
```

## Adding a frontend to an existing project

```sh
gosei add frontend react     # or vue, svelte; without the name it asks
```

writes `frontend/` and `internal/frontend/`, adds the `web.WithFrontend`
option to `main.go`, extends `.gitignore` and installs the dependencies. The
start page is wired to a module of the project that still has the generated
list-and-create API. See [CLI](cli.md#gosei-add).
