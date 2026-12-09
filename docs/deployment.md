# Deployment

A gosei application ships as one image: one static binary — the frontend,
the migrations and the templates embedded — that takes its settings from
the environment, says when it is ready, drains and stops on SIGTERM, and
writes logs to the standard output. `gosei new` writes what ships it into
every project; this page is what to know before the first deployment.

| File | Written by | What it is |
|------|-----------|------------|
| `Dockerfile`, `.dockerignore` | every `gosei new`; `gosei add docker` | the image |
| `.github/workflows/ci.yml` | `--ci github`; `gosei add ci github` | the pipeline on GitHub Actions |
| `.gitlab-ci.yml` | `--ci gitlab`; `gosei add ci gitlab` | the pipeline on GitLab CI |
| `deploy/k8s/` | `--deploy k8s`; `gosei add deploy k8s` | plain manifests for Kubernetes, for `kubectl apply -k` |

They are generated files, like `README.md` and `AGENTS.md`: each ends with
a marker in a comment, and `gosei add` and `gosei docs` regenerate it for
the new shape of the project while it is unchanged — a frontend added
later gets its stage in the Dockerfile, gRPC its port, a new gosei moves
the pinned images. Edit one when the project needs it to differ; from then
on it is the project's, and when what gosei writes for it changes,
`gosei docs` puts the new text next to it (`Dockerfile.gosei`) to compare
([CLI](cli.md#gosei-docs)). `gosei docs --check` in CI fails when
one gosei wrote is behind.

## The image

```sh
gosei build --image                      # docker build --tag <project>:latest .
gosei build --image registry.example.com/shop:1.4.0
```

The Dockerfile has up to three stages:

1. **frontend** — only with a JavaScript frontend: `npm ci` from
   `frontend/package-lock.json`, then `npm run build`, into
   `internal/frontend/dist`: what `gosei build` does, with the dependencies
   exactly as locked. Commit the lock file; `gosei build --image` refuses
   a frontend without it, and a package manager other than npm (change the
   stage by hand then).
2. **build** — `go mod download` in a layer of its own, built again only
   when `go.mod` or `go.sum` change; then a static binary
   (`CGO_ENABLED=0`, `-trimpath`) that carries the zone database
   (`-tags timetzdata`, as `gosei build` does), so that the time zones of
   the schedules of jobs need nothing of the image.
3. **the image** — `gcr.io/distroless/static-debian13:nonroot`: CA
   certificates, no shell, no package manager; the binary at
   `/app/<project>`, run as user `65532` (by number: Kubernetes checks
   `runAsNonRoot` only against a number), `APP__NAME` set, ports `8080`
   (and `9090` with gRPC) — the defaults of `WEB__PORT` and `GRPC__PORT`,
   since no `.env` is copied in.

The application writes nothing at run time, so the root filesystem may be
read-only (`docker run --read-only`, `readOnlyRootFilesystem: true`). The
one exception is a multipart upload larger than 16 MiB, which the HTTP
server parses into a temporary file: with `WEB__BODY_LIMIT` above that,
mount a `tmpfs` at `/tmp` (an `emptyDir` in Kubernetes). The default limit
is 4 MiB.

The `HEALTHCHECK` runs the binary's own `health` command, which asks the
running server for `/healthz` — there is no `curl` in the image. Docker
shows it (`docker ps`); orchestrators use the probes below instead.

**It builds against released versions.** The Dockerfile downloads gosei
like any module, at the versions `go.mod` requires. A `replace` that points
a module at a directory — what `gosei new --local` writes — cannot build:
the directory is outside the build context, and `gosei build --image` says
so before building. Build on a commit of an unreleased gosei with a
pseudo-version instead ([CLI](cli.md#gosei-new), "An unreleased
framework").

**Build arguments** change what the file does not hard-code:

| Argument | Default | For |
|----------|---------|-----|
| `IMAGE_PREFIX` | empty | a mirror or a proxy of Docker Hub, in front of the images of Docker Hub (`GO_IMAGE`, `NODE_IMAGE`): `mirror.gcr.io/library/`, a Harbor proxy, the dependency proxy of GitLab; the pipelines pass theirs |
| `GO_IMAGE`, `NODE_IMAGE`, `RUNTIME_IMAGE` | the pinned images | another image, or a digest pin (`golang:1.27-alpine3.25@sha256:…`); the pipelines pass their variable `RUNTIME_IMAGE` when it is set |
| `GOPROXY`, `GOPRIVATE` | Go's | a module proxy of one's own; private modules |
| `REVISION` | empty | the commit, in the label `org.opencontainers.image.revision`; `gosei build --image` and the pipelines pass it |

```sh
gosei build --image --build-arg IMAGE_PREFIX=mirror.gcr.io/library/
docker build --secret id=netrc,src=$HOME/.netrc --build-arg GOPRIVATE=gitlab.com/acme/* .
```

Credentials for private modules go in as a secret, never as an argument,
which would stay in the history of the image.

The pinned images follow the CLI: the Go image follows the minor version
of the project's `go` line (`golang:1.27-alpine3.25` takes the patch
releases of 1.27 — they are security fixes), Node.js is the active LTS
(the frontend templates need 22.18 at least).

## Configuration

Every setting comes from the environment; in the image there is no `.env`.
`gosei env` lists them with their defaults, and marks which are required
and which are **secret** — passwords, tokens, the URL of a database with
its password in it:

```sh
gosei env     # VARIABLE  TYPE  DEFAULT  required,secret  DESCRIPTION
```

A secret comes from the secret store of the platform (a Kubernetes Secret,
a GitLab CI/CD variable marked masked, Vault), never from a file in the
repository. A setting not set takes its default; an empty value is not
set. What the application needs and lacks stops it at start, naming the
variable.

What a deployment sets, beyond what the application itself asks for:

| Variable | Locally | Deployed | Why |
|----------|---------|----------|-----|
| `APP__ENV` | `local` | `production`, `staging` | on every log record |
| `APP__LOG_FORMAT` | `text` | `json` (the default) | one JSON object per line on the standard output |
| `APP__LOG_LEVEL` | `debug` | `info` (the default) | |
| `WEB__HOST` | `127.0.0.1` | `0.0.0.0` (the default) | reachable from outside the container |
| `WEB__DOCS` | `true` | `false` (the default) | the OpenAPI document and `/docs` are for development |
| `WEB__DRAIN_DELAY` | `0s` | `5s` behind a load balancer | see [Shutdown](#shutdown) |
| `DATABASE__URL` | the fields | secret | `postgres://user:pass@host:5432/db?sslmode=require` |
| `DATABASE__SSLMODE` | `disable` | `require` or `verify-full` | |
| `AUTH__LOCAL_HTTP` | `true` | **`false`** | own accounts: the session cookie is `Secure` and `__Host-`; this setting drops that on plain HTTP to localhost, for development only |
| `GRPC__REFLECTION` | `true` | `false` | |

`gosei env --check .env` checks a file of settings before it is used.

## Probes

| Path | Probe | Answers |
|------|-------|---------|
| `/healthz` | liveness, startup | 200 while the process serves |
| `/readyz` | readiness | 200 when every module implementing `gosei.HealthChecker` is healthy (the database, the broker); 503 with the module that is not, and 503 from the moment the application is asked to stop |
| `/metrics` | — | Prometheus metrics |

The server listens only after every module has started — the migrations
applied, the broker connected — so a startup probe on `/healthz` waits for
the migrations; give it a minute. Do not restart on `/readyz`: a database
outage makes every instance unready, and restarting them helps nothing.
With gRPC, `grpc.health.v1.Health` answers the same checks for gRPC load
balancers; one readiness probe on HTTP takes the instance out of both
ports. See [HTTP](http.md#probes-and-metrics).

## Shutdown

On SIGTERM — `docker stop`, a rolling update — the application

1. **drains** for `WEB__DRAIN_DELAY`: `/readyz` answers 503 while requests,
   new ones included, are still served, each response closing its
   connection — the time a load balancer or Kubernetes needs to stop
   sending requests to an instance that is leaving;
2. **stops accepting** and finishes the requests in flight; the gRPC server
   stops with GOAWAY, finishing its calls, and its clients move to the
   other instances;
3. stops the runners — the relay of the outbox, the workers of the queue
   of jobs: a delivery or a job being handled finishes or, past the
   timeout, is handed to another instance when its lease runs out — and
   then the modules, in reverse order;
4. exits with 0.

All of it shares `APP__SHUTDOWN_TIMEOUT` (15s); the drain is taken from it
and must be shorter. The orchestrator must wait longer than that before it
kills the process: `terminationGracePeriodSeconds: 20` in the manifests,
`docker stop --time 20`, `stop_grace_period: 20s` in Compose. Docker's
default of ten seconds cuts a long shutdown short.

## Migrations with several instances

The migrations are applied at start (`DATABASE__MIGRATE=true`), under a
PostgreSQL advisory lock: when several instances start at once, one
migrates and the others wait, then find nothing to do ([Data](data.md#migrations)).
So a rolling update needs nothing more — as long as every migration is
compatible with the version still running beside the new one: add a
column, backfill, and drop the old one in a later release, never in the
same.

The alternative is a separate step that runs before the new version
starts — a Kubernetes Job, a step of the pipeline — with the same image:

```sh
docker run --rm -e DATABASE__URL=… registry.example.com/shop:1.4.0 migrate up
```

and the instances started with `DATABASE__MIGRATE=false`, so that they
never change the schema themselves. It suits migrations that take long
(the startup probe would kill an instance migrating a large table) and a
database user of the instances that may not change the schema.

## What several instances share

| What | Across instances |
|------|------------------|
| the data, the sessions of own accounts | in PostgreSQL: shared |
| the migrations | applied once, under a lock |
| events through the outbox | each delivery handled by one instance; the relay to the broker one at a time, in order |
| the durable queue of jobs (`data/jobqueue`) | each job claimed by one instance; limits across all of them; each tick of a schedule enqueued once |
| the in-memory runner of jobs | **each instance runs its own** jobs and schedules: a schedule fires in every instance |
| events through the in-process bus | within the instance that published |
| the in-memory cache | per instance: a deletion reaches only the instance that made it; the Redis store is shared ([Cache](cache.md#the-two-stores)) |
| rate limits (`web.RateLimit`) | counted in the cache store: with the Redis store for the whole application; with the in-memory store or none, **per instance** — two instances serve twice the limit ([Rate limits](http.md#rate-limits)) |
| the broker | every service gets every event; the instances of one service share its consumer |
| a project without a database | the modules keep their data in memory: run **one** instance |

The manifests run two replicas when the project has a database and one
when it has none; use the durable queue before adding a schedule to an
application with several instances.

## Behind a gateway or a reverse proxy

- **TLS ends at the proxy.** The application serves plain HTTP inside the
  network.
- **The client's address**: set `WEB__TRUST_PROXY=true` only when a proxy
  you control appends to `X-Forwarded-For` (or sets `X-Real-Ip`), and
  `WEB__TRUSTED_PROXIES` to its networks when clients can reach the
  application around it or when several proxies are in a row; otherwise a
  client chooses its own address in the log, in the limits of sign-in and
  in the rate limits (see [HTTP](http.md#client-address)).
- **A service behind a gateway** (`auth/gateway`) trusts the identity
  headers only from `GATEWAY__TRUSTED_NETWORKS` — the network the gateway
  connects from, as narrow as the platform allows — and with
  `GATEWAY__SECRET` (a secret) only when they come with it. It refuses to
  start without one of them. The gateway must remove those headers from
  the requests of clients ([Authentication](auth.md#gateway-headers)).
- **Own accounts** (`auth/session`) need HTTPS as the browser sees it: the
  cookie is `Secure` with the `__Host-` prefix. `AUTH__LOCAL_HTTP` must be
  `false` (the default); the site must be served from its own host, not
  under a path of another application.

## Logs and metrics

The log is JSON on the standard output, one record per line, with the
service, the environment, the request ID and the trace ID — what a log
collector reads as it is ([Application](application.md#logging)). `/metrics` serves
the HTTP metrics, the Go runtime and the process, the caches and gRPC; the manifests annotate the pods for a Prometheus that discovers them
(`prometheus.io/scrape`, `port`, `path`).

## The frontend

A JavaScript frontend is built into the image and embedded in the binary:
one image serves the API and the pages, with long-lived caching of the
hashed assets ([Frontend](frontend.md#production)). There is nothing else to
deploy and no CORS to configure.

## CI

The pipeline (`--ci github` or `--ci gitlab`) runs, for a merge request
and for the default branch, what the project's `AGENTS.md` says a change
must pass:

- `gofmt`, `go vet`, `go test -race` with PostgreSQL as a service
  (`GOSEI_TEST_DATABASE_URL`: without it the database tests skip), and
  Redis or NATS with JetStream when the project uses them;
- `gosei env --check`, `gosei docs --check`, `gosei gen proto --check` with
  gRPC, and with a frontend `npm ci`, `gosei gen api --check`,
  `npm run check`, `npm test`, `npm run lint:fsd`;
- then the image, from the Dockerfile.

It installs the gosei of the framework the project requires —
`go install github.com/ifzenelse-team/gosei/cmd/gosei@$(go list -m -f
'{{.Version}}' github.com/ifzenelse-team/gosei)` — so the generated files
are checked against what that version writes, and moving the project to
a new gosei moves the CLI of the pipeline with it.

**The image is pushed only when you say so**: the variable `PUSH_IMAGE`
set to `true` (GitHub: a repository variable; GitLab: a CI/CD variable),
and only from the default branch — to the GitHub container registry
(`ghcr.io/<owner>/<repo>`, tagged with the commit and `latest`) or to the
registry of the GitLab project (`$CI_REGISTRY_IMAGE:<commit>`). On GitLab
the image is built with Docker in Docker, which needs a runner that allows
privileged containers; a platform with an image-building job of its own
(BuildKit, Kaniko, Buildah) replaces that job.

**A mirror or a proxy of Docker Hub** — a registry behind a proxy, the
rate limits of Docker Hub — is one variable, `IMAGE_PREFIX` (GitHub: a
repository variable; GitLab: a CI/CD variable), empty by default. It goes
in front of every image of Docker Hub the pipeline names — Go, Node.js,
PostgreSQL, Redis, NATS, Docker in Docker — and is passed to the build of
the image, whose Dockerfile puts it in front of its own; the runtime
image, of `gcr.io`, is left as it is. Write it with the slash at the end:
`mirror.gcr.io/library/` for Google's mirror,
`$CI_DEPENDENCY_PROXY_GROUP_IMAGE_PREFIX/` for the dependency proxy of
GitLab (the build of the image, in Docker in Docker, then needs a `docker
login` to it), `harbor.example.com/dockerhub/library/` for a Harbor
proxy.

**The runtime image** (`gcr.io/distroless/static-debian13:nonroot`) is a
variable of its own, `RUNTIME_IMAGE`, empty by default: set, the pipeline
passes it to the build as the argument of that name, in place of the
Dockerfile's — the same image by its full name in a registry the runner
reaches (`harbor.example.com/gcr/distroless/static-debian13:nonroot`), or
a digest pin. Empty, nothing is passed and the Dockerfile's pinned image
is used. Both variables live in the settings of the repository, so the
generated file stays unchanged, and `gosei docs` keeps it current.

The actions and images of the pipelines are pinned by major version; the
CLI moves them, and `gosei docs` brings them to an unchanged file.

## Kubernetes

`--deploy k8s` writes plain manifests — no chart, no templating: Kustomize,
which `kubectl` has, puts them together, and an overlay per environment
changes what differs.

```
deploy/k8s/
  kustomization.yaml    the resources, and the image to run
  deployment.yaml       probes, securityContext, resources, replicas
  service.yaml          http (and grpc)
  configmap.yaml        the settings that are not secret, from .env.example
  secret.example.yaml   the keys of the Secret, without values; not applied
  ingress.yaml          the address outside the cluster; not applied until you add it
```

- **The image**: `kustomization.yaml` names it `registry.example.com/<project>:latest`;
  set yours (`kustomize edit set image <project>=registry.example.com/shop:1.4.0`).
- **The settings**: `configmap.yaml` is made from `.env.example` — every
  variable that is not secret. `.env.example` holds the values of local
  development, so each line is, in this order:
  - set to the value gosei knows for a deployment (the table above);
  - a key left empty, marked, where the application must have it to
    start and gosei cannot know it: the trusted networks of a gateway, the
    servers of NATS, a required setting of the application without a value
    fit for a deployment;
  - commented out with the value of `.env.example` shown, where that value
    is for development only — the development database's host, port, user
    and name, or a value naming the machine itself (`localhost`,
    `127.0.0.1`, `::1`): set the deployment's;
  - set as in `.env.example`, where it sets any other value: a choice of
    the application, such as the names of a gateway's headers, its role
    map (`GATEWAY__ROLE_MAP`, without which every administrator is
    refused) or a timeout, which holds in production as in development;
  - commented out with its default, where `.env.example` leaves the
    variable commented out or empty.

  ```yaml
  # the gateway's roles as the application's, comma-separated gateway:application pairs; …
  GATEWAY__ROLE_MAP: "system_user:admin" # as in .env.example
  # database host
  # DATABASE__HOST: "127.0.0.1" # the value of .env.example, for development: set this deployment's
  # time allowed to read a request
  # WEB__READ_TIMEOUT: "10s"
  ```

  Check every value before the first deployment. The file follows
  `.env.example` until the values of a deployment are set in it; then it
  is the project's.
- **The secrets**: create the Secret named after the project with the keys
  `secret.example.yaml` lists, from the secret manager of the cluster or
  by hand (`kubectl create secret generic shop --from-literal=DATABASE__URL=…`).
  A filled copy never goes into the repository.
- **The pod** runs as `65532`, with a read-only root filesystem, no
  privilege escalation, every capability dropped and the `RuntimeDefault`
  seccomp profile, as the image allows; `terminationGracePeriodSeconds` is
  20 and `WEB__DRAIN_DELAY` 5s ([Shutdown](#shutdown)); the resources are
  placeholders to measure and replace.

```sh
kubectl apply -k deploy/k8s
```

## Before the first production deploy

- [ ] The image builds in CI from released versions of gosei — no `replace`
      to a directory in `go.mod`.
- [ ] Every required setting is set; every secret comes from the secret
      store; `gosei env` shows nothing secret in a file of the repository.
- [ ] `APP__ENV` names the environment; `WEB__DOCS` is `false`.
- [ ] Own accounts: served over HTTPS on a host of their own,
      `AUTH__LOCAL_HTTP=false`; the first administrator created
      (`<binary> users create … --role admin`, run once in a container of
      the image).
- [ ] A service behind a gateway: `GATEWAY__TRUSTED_NETWORKS` as narrow as
      the platform allows, or `GATEWAY__SECRET`; the gateway strips the
      identity headers of clients.
- [ ] `WEB__TRUST_PROXY` is `true` only behind a proxy that appends to
      `X-Forwarded-For`; `WEB__TRUSTED_PROXIES` names its networks when
      clients can go around it or several proxies are in a row.
- [ ] `DATABASE__SSLMODE` is `require` or `verify-full`; the database user
      of the instances may migrate, or migrations run as a separate step
      with `DATABASE__MIGRATE=false`.
- [ ] Migrations are compatible with the version still running during a
      rolling update.
- [ ] The orchestrator waits longer than `APP__SHUTDOWN_TIMEOUT` before it
      kills; behind a load balancer, `WEB__DRAIN_DELAY` is a few seconds.
- [ ] Several instances: schedules of jobs run on the durable queue, and
      what the in-memory cache holds may differ for a moment between them;
      rate limits hold for the whole application only with the Redis store.
- [ ] Logs are collected from the standard output; `/metrics` is scraped;
      readiness is on `/readyz`, liveness on `/healthz`.
