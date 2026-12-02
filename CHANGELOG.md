# Changelog

All modules of the repository are released together, under one version.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/);
versions follow [Semantic Versioning](https://semver.org/). Before v1.0 a
minor version may change the API.

## [Unreleased]

### Added

- Server-rendered pages. `web/view` is a view engine on `html/template`:
  templates are owned by modules, rendered inside the layout of the
  application, or one block at a time for htmx (`"orders/index#list"`);
  static files are served with content-versioned URLs; a browser sees an
  error as a page. `web.WithViews` gives the engine to the server.
- `gosei new --frontend templates` (and a choice in the wizard): a site
  module with the layout, the start page and htmx, and pages for the first
  module. `gosei gen module` generates pages in such a project;
  `gosei add frontend templates` adds them to an existing one.
- `gosei dev` restarts the application when a template, a static file or a
  migration is saved, and the page in the browser reloads itself.
- Astro as a frontend: `gosei new --frontend astro` (and a choice in the
  wizard), `gosei add frontend astro`. A static site with a page per route
  in `frontend/`, developed with `astro dev` behind `gosei dev` and embedded
  into the binary by `gosei build`.
- `web.WithFrontend` serves a multi-page static build: `/about` and
  `/about/` get `about/index.html`, and a page navigation to a path that is
  not a page gets the build's `404.html` with status 404. A build without
  `404.html` is served as a single-page application, as before. Files under
  `_astro/` are cached like those under `assets/`.

### Fixed

- A value taken from a request — a form field, a path or query parameter,
  also in a typed operation — could change after the handler returned,
  because it pointed into a buffer Fiber reuses for the next request. The
  server now runs Fiber in its immutable mode.
- A plain handler that returned `web.NotFound(…)` and the like was answered
  with status 500; the status and the code of the problem are now used.

## [v0.3.0] — 2026-12-02

### Added

- `gosei add`: a frontend or a database for a project created without one.
  Without arguments it looks at the project and offers what it lacks;
  `gosei add frontend react|vue|svelte` and `gosei add db pgx|gorm` add one
  thing directly. Existing code is extended, never rewritten.

- `gosei dev` says where everything is once it is up — the frontend, the
  API and its documentation, the database — and what to do next, before the
  log takes over. The address of the frontend is read from its dev server.
- A browser opening the API address of a project whose frontend is not
  built yet gets a page saying so and where the frontend is, instead of a
  bare 404.

- `gosei list`: the projects created on this machine. `gosei remove`: delete
  a project and its development database, after a confirmation.

### Fixed

- A new project could inherit the development database of a deleted project
  with the same name: Docker Compose named both after the directory. Every
  project now has a Compose project name of its own, and `gosei new` offers
  to delete a database an earlier project of the same name left behind.
- Generated projects no longer depend on the deprecated `fiber/v2`: the
  Fiber v3 adapter of Huma lives in `gosei/web`, so the package that bundles
  the adapters of both versions is not imported.
- The start page of a generated frontend says where the items of the demo
  are stored according to the module it calls, not to the project.

## [v0.2.0] — 2026-12-02

### Added

- Frontend templates: `gosei new --frontend react|vue|svelte` (and a step in
  the wizard) adds a Vite + TypeScript application in `frontend/`. Its start
  page shows the gosei logo next to the framework's, the state of the API
  and of the database, and calls the API of the first module.
- `web.WithFrontend`: the HTTP server serves a built single-page application
  embedded into the binary, with a fallback to `index.html` for client-side
  routes.
- `gosei dev` starts the database of the project (`docker compose up
  --detach --wait`) when it does not answer, and runs the dev server of the
  frontend next to the application.
- `gosei db up | down | reset | psql | status`.
- `gosei build`: the frontend, then one binary that embeds it.
- A draft logo, `docs/assets/logo.svg`.

### Fixed

- `gosei new` could fail with "module … found, but does not contain
  package" in the first minutes after a release. The framework modules are
  now required by name instead of through `go get`.

## [v0.1.1] — 2026-12-02

### Changed

- `gosei new`: the interactive mode is one continuous flow. Answers stay on
  screen, the suggested module path follows the directory, the database port
  is asked only with a database, the last step offers to change the answers,
  and the creation of the project reports its steps instead of printing the
  output of `go mod tidy`. Non-interactive runs report the same steps as
  plain text.

### Fixed

- `gosei new` requires the framework modules at the version of the CLI
  instead of leaving the choice to the module proxy, whose idea of "latest"
  lags behind a release.

## [v0.1.0] — 2026-12-02

The first release.

### Added

- **Core** (`github.com/ifzenelse-team/gosei`, standard library only)
  - `gosei.App` and modules with the `Init` / `Start` / `Run` / `Stop`
    lifecycle, hooks, `Find` for extension points, panics turned into errors.
  - `gosei.HealthChecker` and commands of the application binary
    (`gosei.CommandProvider`, `App.Execute`).
  - `config`: typed configuration from the environment and `.env` files.
  - `logger`: `slog` with correlation fields from the context and masking of
    secrets.
  - `goseitest`: an application for the duration of a test.
- **web** (`…/gosei/web`): HTTP on Fiber v3 and Huma v2 — typed operations,
  OpenAPI 3.1, RFC 9457 errors with `errorCode` and `requestId`, pagination,
  request id, access log, recovery, Prometheus metrics, probes, the
  `openapi` and `routes` commands, `webtest`.
- **data** (`…/gosei/data`): PostgreSQL on pgx v5 — connection pool,
  per-module goose migrations applied at startup under an advisory lock,
  transactions carried in the context, a sqlc-compatible `Conn`, the
  `migrate` command, `datatest`.
- **gormdb** (`…/gosei/data/gormdb`): GORM on the same pool.
- **CLI** (`…/gosei/cmd/gosei`): `gosei new` with a step-by-step wizard,
  `gosei gen module`, `gosei dev`, `gosei routes`, `gosei openapi`,
  `gosei migrate`.
- The guide in `docs/` and `AGENTS.md` for AI agents, in the repository and
  in every generated project.

[Unreleased]: https://github.com/ifZenElse-team/gosei/compare/v0.3.0...HEAD
[v0.3.0]: https://github.com/ifZenElse-team/gosei/compare/v0.2.0...v0.3.0
[v0.2.0]: https://github.com/ifZenElse-team/gosei/compare/v0.1.1...v0.2.0
[v0.1.1]: https://github.com/ifZenElse-team/gosei/compare/v0.1.0...v0.1.1
[v0.1.0]: https://github.com/ifZenElse-team/gosei/releases/tag/v0.1.0
