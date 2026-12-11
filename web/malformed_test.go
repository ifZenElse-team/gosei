package web_test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/logger"
	"github.com/ifzenelse-team/gosei/web"
)

// TestAMalformedRequestIsABadRequestThatQuotesNothing: a request line or
// headers the server cannot read — a space in a query that was not escaped —
// is a 400 problem that says what is wrong, without quoting the request:
// fasthttp's own text carries its bytes, its headers and their secrets
// included, into the answer and the log.
func TestAMalformedRequestIsABadRequestThatQuotesNothing(t *testing.T) {
	var buf syncBuffer
	server := web.New(web.Config{Host: "127.0.0.1"})
	app := gosei.New(gosei.Config{Name: "test", ShutdownTimeout: 5 * time.Second},
		gosei.WithLogger(logger.New(logger.Config{Output: &buf})))
	app.Use(server)
	goseitest.Run(t, app)

	conn, err := net.Dial("tcp", server.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte("GET /v1/issues?q=first or second HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer s3cret\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), `"errorCode":"bad_request"`) ||
		!strings.Contains(string(body), "escaped") || strings.Contains(string(body), "s3cret") {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
	// The record is written once the answer is: wait for it (the bound is
	// for a failure of the test only).
	for start := time.Now(); !strings.Contains(buf.String(), "http.request.completed"); time.Sleep(time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatalf("no record:\n%s", buf.String())
		}
	}
	if strings.Contains(buf.String(), "s3cret") {
		t.Fatalf("the log quotes the request:\n%s", buf.String())
	}
}
