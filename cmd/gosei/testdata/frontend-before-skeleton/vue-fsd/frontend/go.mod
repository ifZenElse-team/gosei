// This file has one purpose: it makes the Go tools treat this directory as
// a separate module, so that "go build ./..." and "go vet ./..." of the
// project never wander into node_modules. Nothing here is Go code.
module shop/frontend

go 1.27
