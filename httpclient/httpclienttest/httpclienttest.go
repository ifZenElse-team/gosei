// Package httpclienttest stands up a fake of a remote service for the test
// of a module that calls it through package httpclient. The fake answers
// as scripted and records every request it received, so that the test
// asserts what the module sent:
//
//	notifier := httpclienttest.New(t)
//	notifier.On("POST /notifications/{slug}", httpclienttest.JSON(http.StatusAccepted, map[string]any{"id": "n-1"}))
//
//	client := httpclient.New("notifier", notifier.Config())
//	c := webtest.New(t, []gosei.Module{client, notifications.New(client)})
//	c.Post("/v1/feedback", …).RequireStatus(http.StatusCreated)
//
//	sent := notifier.Wait(t, 1)[0]
//	// sent.Method, sent.Path, sent.Header.Get("X-Request-Id"), sent.Body
package httpclienttest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/httpclient"
)

// Request is one request the fake received.
type Request struct {
	Method string
	// Path is the path of the request, without the query.
	Path   string
	Query  string
	Header http.Header
	Body   []byte
}

// JSON decodes the body of the request into v and fails the test when it
// does not decode.
func (r Request) JSON(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("the body of %s %s does not decode into %T: %v\n%s", r.Method, r.Path, v, err, r.Body)
	}
}

// Response is one scripted answer.
type Response struct {
	// Status defaults to 200.
	Status int
	Header http.Header
	Body   []byte
	// Delay holds the answer back, to test timeouts; it ends early when
	// the client gives up.
	Delay time.Duration
}

// JSON is an answer with status and v encoded to JSON as the body.
func JSON(status int, v any) Response {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("httpclienttest: the answer %T does not encode to JSON: %v", v, err))
	}
	return Response{Status: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: b}
}

// Status is an answer with status and no body.
func Status(status int) Response {
	return Response{Status: status}
}

// Server is a fake remote service. It is safe for concurrent use.
type Server struct {
	// URL is the base URL of the fake, e.g. http://127.0.0.1:53121.
	URL string

	srv *httptest.Server

	mu       sync.Mutex
	mux      *http.ServeMux
	scripts  map[string]*script
	requests []Request
	changed  chan struct{} // closed and replaced on every request
}

type script struct {
	responses []Response
	next      int
}

// New starts a fake remote service that is closed when the test ends.
// Until On scripts a route, it answers every request 404.
func New(t testing.TB) *Server {
	t.Helper()
	s := &Server{mux: http.NewServeMux(), scripts: map[string]*script{}, changed: make(chan struct{})}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	s.URL = s.srv.URL
	t.Cleanup(s.srv.Close)
	return s
}

// Config returns the configuration of a client of the fake: its base URL,
// with the defaults of everything else.
func (s *Server) Config() httpclient.Config {
	return httpclient.Config{BaseURL: s.URL}
}

// On scripts the answers to the requests matching pattern, a pattern of
// http.ServeMux ("POST /notifications/{slug}", "GET /status"). The answers
// are given in order, one per request; the last one is repeated. Scripting
// a pattern again replaces its answers. A request no pattern matches is
// answered 404 (405 for a known path with another method) and recorded
// all the same.
func (s *Server) On(pattern string, responses ...Response) {
	if len(responses) == 0 {
		responses = []Response{{}}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if sc, ok := s.scripts[pattern]; ok {
		sc.responses, sc.next = responses, 0
		return
	}
	sc := &script{responses: responses}
	s.scripts[pattern] = sc
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		res := sc.responses[min(sc.next, len(sc.responses)-1)]
		sc.next++
		s.mu.Unlock()
		if res.Delay > 0 {
			select {
			case <-time.After(res.Delay):
			case <-r.Context().Done():
				return
			}
		}
		for k, v := range res.Header {
			w.Header()[k] = v
		}
		if res.Status == 0 {
			res.Status = http.StatusOK
		}
		w.WriteHeader(res.Status)
		_, _ = w.Write(res.Body)
	})
}

// Requests returns the requests received so far, in the order they came.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Wait returns the requests received once there are at least n, and fails
// the test when they have not come within 10 seconds. It is for calls made
// in the background — by an event handler, say — that a test cannot
// await otherwise.
func (s *Server) Wait(t testing.TB, n int) []Request {
	t.Helper()
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for {
		s.mu.Lock()
		got, changed := len(s.requests), s.changed
		s.mu.Unlock()
		if got >= n {
			return s.Requests()
		}
		select {
		case <-changed:
		case <-deadline.C:
			t.Fatalf("httpclienttest: %d requests came within 10s, want %d", got, n)
			return nil
		}
	}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.requests = append(s.requests, Request{
		Method: r.Method,
		Path:   r.URL.Path,
		Query:  r.URL.RawQuery,
		Header: r.Header.Clone(),
		Body:   body,
	})
	close(s.changed)
	s.changed = make(chan struct{})
	mux := s.mux
	s.mu.Unlock()
	mux.ServeHTTP(w, r)
}
