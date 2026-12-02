# The repository holds several Go modules: the dependency-free core in the
# root and the packages with third-party dependencies next to it.
MODULES := . ./web ./data ./data/gormdb ./cmd/gosei

# Tests of the data layer need a PostgreSQL server to create throwaway
# databases on and are skipped without one. `make db` starts it.
export GOSEI_TEST_DATABASE_URL ?= postgres://gosei:gosei@127.0.0.1:55432/gosei?sslmode=disable

.PHONY: test test-short lint fmt db db-down

db:
	docker compose up -d --wait

db-down:
	docker compose down --volumes

test:
	@for m in $(MODULES); do (cd $$m && go test -race ./...) || exit 1; done

test-short:
	@for m in $(MODULES); do (cd $$m && go test -short ./...) || exit 1; done

lint:
	@for m in $(MODULES); do (cd $$m && golangci-lint run ./...) || exit 1; done

fmt:
	gofmt -l -w .
