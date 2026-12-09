# The image of shop: one static binary with the frontend embedded, run
# as a user without privileges on distroless, which has no shell. It writes
# nothing at run time, so the root filesystem may be read-only.
#
#   gosei build --image [tag]          # docker build --tag shop:latest .
#
# It builds against the gosei that go.mod requires, downloaded like any
# module. A go.mod that replaces a module with a directory — a project made
# with "gosei new --local" — does not build here: the directory is outside
# the build context ("gosei build --image" says so before building).
#
# BuildKit, which Docker uses by default, reads it (the mounts of RUN).
# The base images are pinned; "gosei docs" moves them to what the current
# gosei writes while this file is unchanged. A registry mirror, or a digest
# pin, is a build argument:
#   docker build --build-arg GO_IMAGE=mirror.gcr.io/library/golang:1.27-alpine3.25 .
ARG GO_IMAGE=golang:1.27-alpine3.25
ARG NODE_IMAGE=node:26-alpine3.25
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian13:nonroot

# The frontend, built as "gosei build" builds it — the dependencies its lock
# file names, then its build script — into internal/frontend/dist.
FROM ${NODE_IMAGE} AS frontend
WORKDIR /src/frontend
COPY frontend/package.json frontend/package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci
COPY frontend/ ./
RUN npm run build

FROM ${GO_IMAGE} AS build
WORKDIR /src
# A module proxy of your own, and private modules: GOPRIVATE, with the
# credentials as a secret — never an argument, which stays in the history
# of the image:
#   docker build --secret id=netrc,src=$HOME/.netrc --build-arg GOPRIVATE=gitlab.com/acme/* .
ARG GOPROXY
ARG GOPRIVATE
# The modules first: this layer is built again only when go.mod or go.sum
# change.
COPY go.mod go.sum ./
RUN --mount=type=secret,id=netrc,target=/root/.netrc \
    --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY . .
COPY --from=frontend /src/internal/frontend/dist ./internal/frontend/dist
# Static, and carrying the time zones of the schedules of jobs (timetzdata),
# like the binary of "gosei build".
RUN --mount=type=secret,id=netrc,target=/root/.netrc \
    --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -tags timetzdata -ldflags="-s -w" -o /out/shop .

FROM ${RUNTIME_IMAGE}
ARG REVISION=""
LABEL org.opencontainers.image.title="shop" \
      org.opencontainers.image.revision="${REVISION}"
COPY --from=build /out/shop /app/shop
WORKDIR /app
# nonroot, by number: Kubernetes checks runAsNonRoot only against a number.
USER 65532:65532
# The settings come from the environment (gosei env lists them); the image
# sets only the name, which every instance shares. No .env is copied in.
ENV APP__NAME=shop
# The defaults of WEB__PORT.
EXPOSE 8080
# The binary asks its own /healthz: there is no curl here. Orchestrators
# use the probes (/healthz, /readyz) instead.
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
    CMD ["/app/shop", "health"]
ENTRYPOINT ["/app/shop"]

# gosei:generated format=1 kind=app sha256=8198fd5f99f86aff3028894bf31a07b0069cde1ccde25718e764f21784ba760f — gosei docs and gosei add regenerate this file while it is unchanged; once edited, it is left alone
