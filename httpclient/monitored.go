package httpclient

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Monitored is implemented by a module that calls another service and
// counts its calls: Client. The web module finds the registered modules
// that do and serves their statistics as metrics; the core has no
// Prometheus dependency.
type Monitored interface {
	CallStats() CallStats
}

// CallStats are the calls a Client has made since it was created. A call is
// one request of the application with every attempt it took; it is counted
// when the head of its last answer has come, or when it failed.
type CallStats struct {
	// Client is the name of the client ("billing").
	Client string
	// Outcomes counts the calls by how they ended: the class of the status
	// of the answer ("2xx", "3xx", "4xx", "5xx"), "timeout", "cancelled" —
	// the caller gave up — or "unreachable": no connection, or one that
	// broke before the answer.
	Outcomes map[string]uint64
	// Retries counts the attempts after the first.
	Retries uint64
	// Count, Sum and Buckets are the histogram of the durations of the
	// calls, the waits between attempts included: how many, their total, and
	// by the upper bound of a bucket in seconds the number of calls that took
	// at most that long.
	Count   uint64
	Sum     time.Duration
	Buckets map[float64]uint64
}

// bounds are the buckets of the durations, those of the requests a server
// answers (http_request_duration_seconds).
var bounds = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10}

// calls counts the calls of a Client.
type calls struct {
	mu sync.Mutex
	s  CallStats
}

func (c *calls) add(res *http.Response, err error, attempts int, took time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.s.Outcomes == nil {
		c.s.Outcomes, c.s.Buckets = map[string]uint64{}, map[float64]uint64{}
	}
	c.s.Outcomes[outcomeOf(res, err)]++
	c.s.Retries += uint64(attempts - 1)
	c.s.Count++
	c.s.Sum += took
	for _, b := range bounds {
		if took.Seconds() <= b {
			c.s.Buckets[b]++
		}
	}
}

func outcomeOf(res *http.Response, err error) string {
	failure := callFailure{err: err}
	switch {
	case err == nil:
		return strconv.Itoa(res.StatusCode/100) + "xx"
	case failure.Timeout():
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	return "unreachable"
}

var _ Monitored = (*Client)(nil)

// CallStats implements Monitored. The web module serves them as metrics
// (http_client_requests_total, http_client_request_duration_seconds,
// http_client_retries_total).
func (c *Client) CallStats() CallStats {
	c.calls.mu.Lock()
	defer c.calls.mu.Unlock()
	s := c.calls.s
	s.Client = c.name
	s.Outcomes = maps.Clone(s.Outcomes)
	s.Buckets = make(map[float64]uint64, len(bounds))
	for _, b := range bounds {
		s.Buckets[b] = c.calls.s.Buckets[b]
	}
	return s
}
