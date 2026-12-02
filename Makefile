# The repository holds several Go modules: the dependency-free core in the
# root and the packages with third-party dependencies next to it.
MODULES := . ./web ./cmd/gosei

.PHONY: test test-short lint fmt

test:
	@for m in $(MODULES); do (cd $$m && go test -race ./...) || exit 1; done

test-short:
	@for m in $(MODULES); do (cd $$m && go test -short ./...) || exit 1; done

lint:
	@for m in $(MODULES); do (cd $$m && golangci-lint run ./...) || exit 1; done

fmt:
	gofmt -l -w .
