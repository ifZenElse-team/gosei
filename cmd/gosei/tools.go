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
			value = strings.TrimSpace(value)
			if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
				value = value[1 : len(value)-1]
			} else if i := strings.Index(value, " #"); i >= 0 {
				value = strings.TrimSpace(value[:i])
			}
			files[strings.TrimSpace(key)] = value
		}
	}
	return func(key string) string { return files[key] }
}

// databaseAddr returns the host:port of the database the project is
// configured to use, or "" when it has none.
func databaseAddr(dir string) string {
	get := projectEnv(dir)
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
