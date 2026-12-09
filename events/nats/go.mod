module github.com/ifzenelse-team/gosei/events/nats

go 1.27.0

require (
	github.com/ifzenelse-team/gosei v0.6.0
	github.com/nats-io/nats.go v1.56.0
)

require (
	github.com/klauspost/compress v1.20.0 // indirect
	github.com/nats-io/nkeys v0.4.16 // indirect
	github.com/nats-io/nuid v1.0.1 // indirect
	golang.org/x/crypto v0.57.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
)

// Inside the repository the core is always the current code; the directive
// is ignored by modules that depend on this one.
replace github.com/ifzenelse-team/gosei => ../../
