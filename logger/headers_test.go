package logger_test

import (
	"strings"
	"testing"

	"github.com/ifzenelse-team/gosei/logger"
)

const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"

func TestTraceIDFromTraceparent(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  string
	}{
		{"00-" + traceID + "-00f067aa0ba902b7-01", traceID},
		{" 00-" + traceID + "-00f067aa0ba902b7-00 ", traceID},
		{"01-" + traceID + "-00f067aa0ba902b7-01-later-fields", traceID},
		{"", ""},
		{"00-" + traceID + "-00f067aa0ba902b7-01-x", ""},                // version 00 has four fields
		{"ff-" + traceID + "-00f067aa0ba902b7-01", ""},                  // forbidden version
		{"00-" + strings.ToUpper(traceID) + "-00f067aa0ba902b7-01", ""}, // upper case
		{"00-00000000000000000000000000000000-00f067aa0ba902b7-01", ""}, // zero trace ID
		{"00-" + traceID + "-0000000000000000-01", ""},                  // zero parent ID
		{"00-" + traceID + "-00f067aa0ba902b7-0g", ""},
		{"00_" + traceID + "_00f067aa0ba902b7_01", ""},
	} {
		got, ok := logger.TraceIDFromTraceparent(tc.value)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("TraceIDFromTraceparent(%q) = %q, %v; want %q", tc.value, got, ok, tc.want)
		}
	}
}

func TestTraceparentRoundTrips(t *testing.T) {
	v, ok := logger.Traceparent(traceID)
	if !ok || !strings.HasPrefix(v, "00-"+traceID+"-") || !strings.HasSuffix(v, "-01") {
		t.Fatalf("Traceparent = %q, %v", v, ok)
	}
	if got, ok := logger.TraceIDFromTraceparent(v); !ok || got != traceID {
		t.Fatalf("the traceparent %q does not parse back: %q, %v", v, got, ok)
	}
	if again, _ := logger.Traceparent(traceID); again == v {
		t.Fatalf("every traceparent has a new parent ID, got %q twice", v)
	}
	if v, ok := logger.Traceparent("trace-1"); ok || v != "" {
		t.Fatalf("a trace ID that is not a W3C one gives no traceparent, got %q", v)
	}
}

func TestValidRequestID(t *testing.T) {
	for id, want := range map[string]bool{
		"req-0001":               true,
		"A_b-1234":               true,
		"saga-1":                 true, // short is the client's choice
		"7":                      true,
		"":                       false,
		strings.Repeat("a", 129): false,
		"has space 1":            false,
		"new\nline1":             false,
		"ünïcode1":               false,
	} {
		if got := logger.ValidRequestID(id); got != want {
			t.Errorf("ValidRequestID(%q) = %v, want %v", id, got, want)
		}
	}
}
