module github.com/ifzenelse-team/gosei/cache/redis

go 1.27.0

require (
	github.com/ifzenelse-team/gosei v0.10.0
	github.com/redis/go-redis/v9 v9.24.1
)

require (
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

// Inside the repository the core is always the current code; the directive
// is ignored by modules that depend on this one.
replace github.com/ifzenelse-team/gosei => ../../
