package rpc

import "time"

// Config is the configuration of the gRPC server. Embed it as a section of
// the application config:
//
//	type Config struct {
//		App  gosei.Config
//		Web  web.Config
//		GRPC rpc.Config // GRPC__PORT, GRPC__REFLECTION, …
//	}
//
// The zero value is usable: it listens on a free port chosen by the system,
// which is what tests want, with the limits of grpc-go.
type Config struct {
	Host string `default:"0.0.0.0" doc:"address to listen on"`
	Port int    `default:"9090" doc:"port to listen on; 0 picks a free port"`

	MaxRecvMsgSize int `default:"4194304" doc:"largest message the server receives, in bytes; a larger one is refused with RESOURCE_EXHAUSTED"`
	MaxSendMsgSize int `default:"4194304" doc:"largest message the server sends, in bytes"`

	KeepaliveMinTime time.Duration `default:"1m" doc:"shortest interval between the keep-alive pings of a client; a client pinging more often is disconnected"`
	KeepaliveTime    time.Duration `default:"2h" doc:"idle time after which the server pings a client to see that the connection is alive"`
	KeepaliveTimeout time.Duration `default:"20s" doc:"time the server waits for the answer to its ping before it closes the connection"`

	SlowThreshold time.Duration `default:"2s" doc:"calls slower than this are flagged in the access log"`
	HealthTimeout time.Duration `default:"2s" doc:"time allowed for all readiness checks of one health check"`

	Reflection bool `default:"false" doc:"serve the reflection service, which lists the services and their messages to tools like grpcurl"`
}
