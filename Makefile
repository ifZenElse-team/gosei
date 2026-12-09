# The repository holds several Go modules: the dependency-free core in the
# root and the packages with third-party dependencies next to it.
MODULES := . ./web ./rpc ./data ./data/gormdb ./cache/redis ./events/nats ./auth/session ./integration ./cmd/gosei

# Tests of the data layer need a PostgreSQL server to create throwaway
# databases on and are skipped without one. `make db` starts it.
export GOSEI_TEST_DATABASE_URL ?= postgres://gosei:gosei@127.0.0.1:55432/gosei?sslmode=disable

# Tests of the Redis cache store need a Redis server and are skipped
# without a reachable one. `make redis` starts it.
export GOSEI_TEST_REDIS_ADDRESS ?= 127.0.0.1:56379

# Tests of the NATS JetStream broker need a NATS server with JetStream and
# are skipped without a reachable one. `make nats` starts it.
export GOSEI_TEST_NATS_URL ?= nats://127.0.0.1:54222

.PHONY: gate fmt-check test test-short lint fmt db redis nats db-down modules

# The Go files of every module, the fixtures in testdata included. Hidden
# directories (.git, .claude with the worktrees of agents, .idea) and
# node_modules are not the repository's code and are left out: gofmt -l .
# would descend into them.
GOFILES := find . \( -name '.?*' -o -name node_modules \) -prune -o -name '*.go'

# The gate before every commit: formatting, tests, lint, stopping at the
# first failure.
gate:
	@$(MAKE) --no-print-directory fmt-check
	@$(MAKE) --no-print-directory test
	@$(MAKE) --no-print-directory lint

# The Go modules, one per line, for scripts (the govulncheck job of CI).
modules:
	@for m in $(MODULES); do echo $$m; done

db:
	docker compose up -d --wait postgres

redis:
	docker compose up -d --wait redis

nats:
	docker compose up -d --wait nats

db-down:
	docker compose down --volumes

# The end-to-end tests of cmd/gosei generate, build and test whole projects:
# about five minutes alone, and several times that on a busy machine. Go's
# default of ten minutes killed them there.
TEST_TIMEOUT ?= 40m

test:
	@for m in $(MODULES); do (cd $$m && go test -race -timeout $(TEST_TIMEOUT) ./...) || exit 1; done

test-short:
	@for m in $(MODULES); do (cd $$m && go test -short ./...) || exit 1; done

lint:
	@for m in $(MODULES); do (cd $$m && golangci-lint run ./...) || exit 1; done

# gofmt -l lists unformatted files and succeeds anyway; fmt-check fails.
fmt-check:
	@files=$$($(GOFILES) -exec gofmt -l {} +) || exit 1; \
	if [ -n "$$files" ]; then \
		echo "Not gofmt-ed:"; echo "$$files" | sed 's/^/  /'; \
		echo "Run: make fmt"; exit 1; \
	fi

fmt:
	@$(GOFILES) -exec gofmt -l -w {} +
