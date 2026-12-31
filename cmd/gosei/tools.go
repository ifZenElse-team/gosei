package main

import (
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// packageManager tells which JavaScript package manager the project in dir
// uses, by its lock file; npm when there is none yet.
func packageManager(dir string) string {
	for _, m := range []struct{ lock, name string }{
		{"bun.lock", "bun"},
		{"bun.lockb", "bun"},
		{"pnpm-lock.yaml", "pnpm"},
		{"yarn.lock", "yarn"},
	} {
		if _, err := os.Stat(filepath.Join(dir, m.lock)); err == nil {
			return m.name
		}
	}
	return "npm"
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// projectEnv reads the variables a project is configured with, the way the
// application itself does: the process environment first, then .env.local,
// then .env.
func projectEnv(dir string) func(key string) string {
	files := envFiles(dir, ".env", ".env.local")
	return func(key string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		return files(key)
	}
}

// envFiles reads variables from .env-style files of a project; a later
// file overrides an earlier one. Files that do not exist are skipped.
func envFiles(dir string, names ...string) func(key string) string {
	files := map[string]string{}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "export "))
			key, value, ok := strings.Cut(line, "=")
			if !ok || strings.HasPrefix(line, "#") {
				continue
			}
			files[strings.TrimSpace(key)] = envValue(strings.TrimSpace(value))
		}
	}
	return func(key string) string { return files[key] }
}

// envValue is the value of a line of a .env file as the application reads
// it: quoted, with a comment behind it or not, or up to a comment.
func envValue(raw string) string {
	if raw == "" {
		return ""
	}
	switch raw[0] {
	case '\'':
		if value, _, ok := strings.Cut(raw[1:], "'"); ok {
			return value
		}
	case '"':
		var b strings.Builder
		for i := 1; i < len(raw); i++ {
			switch {
			case raw[i] == '"':
				return b.String()
			case raw[i] == '\\' && i+1 < len(raw):
				i++
				switch raw[i] {
				case 'n':
					b.WriteByte('\n')
				case 't':
					b.WriteByte('\t')
				case 'r':
					b.WriteByte('\r')
				default:
					b.WriteByte(raw[i])
				}
			default:
				b.WriteByte(raw[i])
			}
		}
	}
	for i := 1; i < len(raw); i++ {
		if raw[i] == '#' && (raw[i-1] == ' ' || raw[i-1] == '\t') {
			return strings.TrimSpace(raw[:i])
		}
	}
	return raw
}

// databaseAddr returns the host:port of the database the project is
// configured to use, or "" when it has none.
func databaseAddr(dir string) string { return databaseAddrOf(projectEnv(dir)) }

// databaseAddrOf is databaseAddr for the variables get returns.
func databaseAddrOf(get func(key string) string) string {
	if raw := get("DATABASE__URL"); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || u.Hostname() == "" {
			return ""
		}
		port := u.Port()
		if port == "" {
			port = "5432"
		}
		return net.JoinHostPort(u.Hostname(), port)
	}
	if get("DATABASE__NAME") == "" && get("DATABASE__USER") == "" {
		return ""
	}
	host, port := get("DATABASE__HOST"), get("DATABASE__PORT")
	if host == "" {
		host = "localhost"
	}
	if port == "" {
		port = "5432"
	}
	return net.JoinHostPort(host, port)
}

// answers reports whether something accepts connections at addr.
func answers(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
