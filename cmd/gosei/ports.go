package main

import (
	"fmt"
	"net"
	"strconv"
)

// The usual ports of local development: what a project gets while nothing
// else on the machine uses them.
const (
	usualHTTPPort     = 8080
	usualDatabasePort = 5432
)

// portsTried bounds the search for a free port.
const portsTried = 1000

// freePort returns the port a new project gets by default: the first one
// from usual up that no project recorded on this machine is configured
// with — running or not: two projects that share a port work until both are
// started —, that nothing listens on now, and that is not one of others.
// The project at the path self does not count.
//
// It is a suggestion made once, when the project is created, and written to
// its files like any port: a checkout on another machine keeps it.
func freePort(e env, usual int, self string, others ...int) int {
	taken := recordedPorts(e, self)
	for _, port := range others {
		taken[port] = true
	}
	for port := usual; port < usual+portsTried && port <= 65535; port++ {
		if !taken[port] && !e.listens(port) {
			return port
		}
	}
	return usual
}

// portNotes say which ports a new project gets by default instead of the
// usual ones, and why.
func portNotes(o newOptions) []string {
	var notes []string
	if !o.isGiven("port") && o.Port != usualHTTPPort {
		notes = append(notes, portNote("HTTP port", usualHTTPPort, o.Port, "port"))
	}
	if o.DB != dbNone && !o.isGiven("db-port") && o.DBPort != usualDatabasePort {
		notes = append(notes, portNote("Database port", usualDatabasePort, o.DBPort, "db-port"))
	}
	return notes
}

func portNote(what string, usual, port int, flag string) string {
	return fmt.Sprintf("%s %d: %d is used on this machine, by another project or a running program (--%s to choose).", what, port, usual, flag)
}

// recordedPorts are the local ports the projects of the registry are
// configured with, but the project at the path self. They are read from the
// projects themselves, so they are right for a project whose .env was
// changed and for one recorded by an earlier version.
func recordedPorts(e env, self string) map[int]bool {
	ports := map[int]bool{}
	r, err := loadRegistry(e)
	if err != nil {
		return ports
	}
	for _, p := range r.Projects {
		if p.Path == self {
			continue
		}
		if _, err := projectModulePath(p.Path); err != nil {
			continue // gone, or no longer a project
		}
		get := envFiles(p.Path, ".env.example", ".env", ".env.local")
		if port, err := strconv.Atoi(get("WEB__PORT")); err == nil {
			ports[port] = true
		} else {
			ports[usualHTTPPort] = true
		}
		if host, port, err := net.SplitHostPort(databaseAddrOf(get)); err == nil && localHost(host) {
			if n, err := strconv.Atoi(port); err == nil {
				ports[n] = true
			}
		}
	}
	return ports
}

func localHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// listens reports whether something on this machine listens on the port. It
// connects rather than binds: where Docker listens on every address, the
// loopback address can still be bound.
func (e env) listens(port int) bool {
	if e.listening != nil {
		return e.listening(port)
	}
	return answers(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}
