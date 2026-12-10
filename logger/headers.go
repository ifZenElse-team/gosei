package logger

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

// The HTTP headers that carry the IDs of the context between services. The
// server of the web module reads them into the context of a request; the
// client of the httpclient package writes them from the context of a call.
// They are declared here, next to the IDs, so that both use one spelling.
const (
	// HeaderRequestID carries the request ID (request_id) in both
	// directions: the server keeps a sane one it receives, or generates one,
	// and answers it; the client sends the one of its context.
	HeaderRequestID = "X-Request-Id"

	// HeaderTraceparent carries the trace ID (trace_id) as a W3C Trace
	// Context traceparent: "00-<trace id>-<parent id>-<flags>". The server
	// takes the trace ID of a valid one; the client sends one when the trace
	// ID of its context is a W3C trace ID (see ValidTraceID).
	HeaderTraceparent = "traceparent"
)

// The attributes that carry the IDs of the context in the envelope of an
// event on a broker (events.Envelope, a CloudEvents event). The trace ID
// travels as HeaderTraceparent, which is also the name of the attribute of
// the CloudEvents distributed tracing extension. The request ID cannot keep
// the name of its header: a CloudEvents attribute name is lower-case
// letters and digits only.
const (
	// AttributeRequestID carries the request ID (request_id).
	AttributeRequestID = "requestid"
	// AttributeTraceparent carries the trace ID (trace_id) as a W3C
	// traceparent, the value of HeaderTraceparent.
	AttributeTraceparent = HeaderTraceparent
)

// ValidRequestID reports whether a request ID received from a client is
// one to keep: 1 to 128 ASCII letters, digits, dashes and underscores. A
// server generates its own ID in place of any other value, so that a log
// record never carries what a client chose to inject. How long the ID is,
// within the bound, is the client's choice: "saga-1" is kept.
func ValidRequestID(s string) bool {
	if len(s) < 1 || len(s) > MaxRequestIDLength {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= '0' && ch <= '9', ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z', ch == '-', ch == '_':
		default:
			return false
		}
	}
	return true
}

// MaxRequestIDLength is the longest request ID a server keeps.
const MaxRequestIDLength = 128

// TraceIDFromTraceparent returns the trace ID of a W3C traceparent header
// value, and false when the value is not a valid traceparent of version 00,
// or of a later version that starts like one.
func TraceIDFromTraceparent(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if len(v) < 55 || v[2] != '-' || v[35] != '-' || v[52] != '-' {
		return "", false
	}
	version, traceID, parentID, flags := v[0:2], v[3:35], v[36:52], v[53:55]
	switch {
	case !lowerHex(version) || version == "ff":
		return "", false
	case version == "00" && len(v) != 55:
		return "", false
	case len(v) > 55 && v[55] != '-':
		return "", false
	case !lowerHex(flags) || !lowerHex(parentID) || allZero(parentID):
		return "", false
	case !ValidTraceID(traceID):
		return "", false
	}
	return traceID, true
}

// ValidTraceID reports whether id is a W3C trace ID: 32 lower-case
// hexadecimal digits, not all zero.
func ValidTraceID(id string) bool {
	return len(id) == 32 && lowerHex(id) && !allZero(id)
}

// Traceparent returns a W3C traceparent header value for traceID with a new
// random parent ID, and false when traceID is not a W3C trace ID. The
// sampled flag is set: the caller has recorded the trace, since every log
// record of the context carries trace_id.
func Traceparent(traceID string) (string, bool) {
	if !ValidTraceID(traceID) {
		return "", false
	}
	var parent [8]byte
	for parent == [8]byte{} {
		_, _ = rand.Read(parent[:]) // never fails
	}
	return "00-" + traceID + "-" + hex.EncodeToString(parent[:]) + "-01", true
}

func lowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func allZero(s string) bool {
	return strings.Trim(s, "0") == ""
}
