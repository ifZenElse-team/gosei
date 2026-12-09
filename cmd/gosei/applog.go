package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
)

// listening is where the application says it is, read from its own log:
// the address of web.listening, the address of grpc.listening and the
// database of db.connected. It is
// right by construction — whatever the configuration of the application
// calls its sections — because it is what the application did, not what a
// file suggests it would do.
type listening struct {
	api  string // http://host:port, "" when the application has not said
	docs bool   // the API documentation is served under api + "/docs"
	db   string // host:port/name, "" when the application has not connected
	// grpc is the host:port of the gRPC server, "" when the application
	// has none or has not said yet; reflection tells that it serves
	// reflection. The gRPC server is started before the HTTP server, so
	// it has said by the time the HTTP server does.
	grpc       string
	reflection bool
}

// appLog holds back the output of the application until it has logged
// web.listening. Then announce is called with what was learnt, what was held
// is written, and the rest passes through. The banner of gosei dev is
// printed by announce, so it comes before the log of the application and
// names the address the application really listens on.
type appLog struct {
	announce func(listening)
	// found is closed once announce has been called.
	found chan struct{}

	mu        sync.Mutex
	held      []heldWrite
	partial   map[io.Writer]*bytes.Buffer
	seen      listening
	passing   bool // the output is no longer held back
	announced bool // announce has been called
}

type heldWrite struct {
	to   io.Writer
	data []byte
}

func newAppLog(announce func(listening)) *appLog {
	return &appLog{announce: announce, found: make(chan struct{}), partial: map[io.Writer]*bytes.Buffer{}}
}

// writer returns the writer the application's output to out goes through.
func (l *appLog) writer(out io.Writer) io.Writer {
	return appLogWriter{l: l, out: out}
}

type appLogWriter struct {
	l   *appLog
	out io.Writer
}

func (w appLogWriter) Write(p []byte) (int, error) {
	l := w.l
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.announced {
		return w.out.Write(p)
	}

	if l.scan(w.out, p) {
		l.announceLocked()
		return w.out.Write(p)
	}
	if l.passing {
		return w.out.Write(p)
	}
	l.held = append(l.held, heldWrite{to: w.out, data: bytes.Clone(p)})
	return len(p), nil
}

// scan reads the complete lines p finishes and reports whether one of them
// is web.listening.
func (l *appLog) scan(out io.Writer, p []byte) bool {
	buf := l.partial[out]
	if buf == nil {
		buf = &bytes.Buffer{}
		l.partial[out] = buf
	}
	buf.Write(p)
	found := false
	for {
		line, err := buf.ReadString('\n')
		if err != nil {
			// An unfinished line waits for the rest of it.
			buf.Reset()
			buf.WriteString(line)
			return found
		}
		msg, attrs := parseLogLine(strings.TrimSpace(line))
		switch msg {
		case "db.connected":
			if attrs["host"] != "" {
				l.seen.db = net.JoinHostPort(attrs["host"], attrs["port"])
				if attrs["database"] != "" {
					l.seen.db += "/" + attrs["database"]
				}
			}
		case "grpc.listening":
			if addr, ok := openable(attrs["address"]); ok {
				l.seen.grpc = addr
				l.seen.reflection = attrs["reflection"] == "true"
			}
		case "web.listening":
			if addr, ok := openable(attrs["address"]); ok {
				l.seen.api = "http://" + addr
				l.seen.docs = attrs["docs"] == "true"
				found = true
			}
		}
	}
}

// openable is the address a server logged as one to connect to: 0.0.0.0
// and :: are not addresses to open, so they become 127.0.0.1.
func openable(address string) (string, bool) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", false
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port), true
}

// release writes what was held back and lets the rest of the output pass,
// still looking for web.listening: used when the application exited before
// it listened, and what it printed explains why.
func (l *appLog) release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.flush()
	l.passing = true
}

// giveUp announces what is known without the address — the application
// runs but has not logged web.listening (a log level above info, or no web
// server) — and lets the output pass.
func (l *appLog) giveUp() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.announced {
		l.announceLocked()
	}
}

func (l *appLog) announceLocked() {
	l.announced, l.passing = true, true
	l.announce(l.seen)
	l.flush()
	l.partial = nil
	close(l.found)
}

func (l *appLog) flush() {
	for _, h := range l.held {
		_, _ = h.to.Write(h.data)
	}
	l.held = nil
}

// parseLogLine reads a record of slog's JSON or text handler — the two
// formats of gosei's logger — and returns its message and attributes.
// Anything else returns "".
func parseLogLine(line string) (string, map[string]string) {
	attrs := map[string]string{}
	if strings.HasPrefix(line, "{") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			return "", nil
		}
		for k, v := range record {
			switch v := v.(type) {
			case string:
				attrs[k] = v
			case float64:
				attrs[k] = strconv.FormatFloat(v, 'f', -1, 64)
			default:
				attrs[k] = fmt.Sprint(v)
			}
		}
		return attrs["msg"], attrs
	}
	for line != "" {
		key, rest, ok := strings.Cut(line, "=")
		if !ok || strings.ContainsAny(key, " \t") {
			return "", nil
		}
		var value string
		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return "", nil
			}
			value, _ = strconv.Unquote(quoted)
			rest = rest[len(quoted):]
		} else {
			value, rest, _ = strings.Cut(rest, " ")
			rest = " " + rest
		}
		attrs[key] = value
		line = strings.TrimLeft(rest, " ")
	}
	return attrs["msg"], attrs
}
