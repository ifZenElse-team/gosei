package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// The failures of "docker compose up" gosei recognises, by what Docker
// prints (composefailure_test.go quotes it).
var (
	dockerDown = regexp.MustCompile(`(?i)cannot connect to the docker daemon|is the docker daemon running|docker daemon is not running|failed to connect to the docker api`)
	noNetwork  = regexp.MustCompile(`(?i)all predefined address pools have been fully subnetted|could not find an available, non-overlapping ipv4 address pool`)
	portTaken  = regexp.MustCompile(`(?i)port is already allocated|address already in use|ports are not available`)
	portNamed  = regexp.MustCompile(`(?:\d+\.\d+\.\d+\.\d+|\[[0-9a-fA-F:]*\]):(\d+)`)
	notHealthy = regexp.MustCompile(`(?i)container (\S+) is unhealthy`)
	exited     = regexp.MustCompile(`(?i)container (\S+) exited \((\d+)\)`)

	// The image could not be had. The first form names it; the others are
	// those of Compose and Docker versions that do not, or not always.
	imageFailed = []*regexp.Regexp{
		regexp.MustCompile(`(?m)^\s*(?:\S\s+)?Image (\S+) Error`),
		regexp.MustCompile(`failed to resolve reference "([^"]+)"`),
		regexp.MustCompile(`manifest for (\S+) not found`),
		regexp.MustCompile(`pull access denied for ([^\s,]+)`),
	}
	registryFailed = regexp.MustCompile(`Get "https?://[^"]*/v2/|toomanyrequests`)
	imageUnknown   = regexp.MustCompile(`(?i)manifest unknown|manifest for \S+ not found|pull access denied|repository does not exist|": not found|\S: not found`)
	composeImage   = regexp.MustCompile(`(?m)^\s+image:\s*["']?([^\s"'#]+)`)
)

// composeFailure says why "docker compose up" failed and what to do next,
// from its output; "" when the output shows none of the causes it knows.
func composeFailure(ctx context.Context, e env, output string) string {
	switch {
	case dockerDown.MatchString(output):
		return "Docker is not running, or does not answer here. Start it, then run the command again."

	case noNetwork.MatchString(output):
		return "Docker has no address range left for the network of this project: the networks of other projects hold them all.\n" +
			"Remove the ones no running container uses (Docker asks first), then run the command again:\n" +
			"  docker network prune"

	case portTaken.MatchString(output):
		return portFailure(ctx, e, output)
	}

	if m := notHealthy.FindStringSubmatch(output); m != nil {
		return fmt.Sprintf("The container %s started, but its health check never passed. Its log says why:\n  docker logs %s", m[1], m[1])
	}
	if m := exited.FindStringSubmatch(output); m != nil {
		return fmt.Sprintf("The container %s started and stopped again (exit status %s). Its log says why:\n  docker logs %s", m[1], m[2], m[1])
	}

	if image, failed := failedImage(e.dir, output); failed {
		if imageUnknown.MatchString(output) {
			return fmt.Sprintf("The registry has no image %s, or does not give it to you. Correct \"image\" in %s, or sign in with \"docker login\", then run the command again.", image, composeFile)
		}
		return fmt.Sprintf("The image %s is not on this machine, and it could not be pulled: its registry did not answer as it should.\n"+
			"Run the command again once it does. A local image under that name is enough, too — one from a mirror, say:\n"+
			"  docker tag <the image you have> %s", image, image)
	}
	return ""
}

// failedImage returns the image that could not be pulled, and whether that
// is what failed. An output that does not name it leaves the image of
// compose.yaml, when there is only one.
func failedImage(dir, output string) (image string, failed bool) {
	for _, form := range imageFailed {
		if m := form.FindStringSubmatch(output); m != nil {
			return strings.TrimPrefix(m[1], "docker.io/library/"), true
		}
	}
	if !registryFailed.MatchString(output) {
		return "", false
	}
	data, _ := os.ReadFile(filepath.Join(dir, composeFile))
	if images := composeImage.FindAllSubmatch(data, -1); len(images) == 1 {
		return string(images[0][1]), true
	}
	return "of a service in " + composeFile, true
}

// portFailure explains a port somebody else holds: who, and the ways out.
func portFailure(ctx context.Context, e env, output string) string {
	_, databasePort, _ := net.SplitHostPort(databaseAddr(e.dir))
	port := databasePort
	if m := portNamed.FindStringSubmatch(output); m != nil {
		port = m[1]
	}
	if port == "" {
		return "A port of " + composeFile + " is taken by another program or container on this machine. Stop it, or change the port."
	}

	var b strings.Builder
	h := portHolder(ctx, e, port)
	if h.container != "" {
		fmt.Fprintf(&b, "Port %s is taken by %s.\n", port, h)
	} else {
		fmt.Fprintf(&b, "Port %s is taken, and no running container publishes it: another program listens there.\n", port)
	}
	if port != databasePort {
		fmt.Fprintf(&b, "%s\nor change that port in %s, and run the command again.", h.stop(port), composeFile)
		return b.String()
	}
	b.WriteString(waysOut(e, h, port))
	return b.String()
}

// waysOut are the two ways out of a port another server holds: stop that
// one, or move the database of this project.
func waysOut(e env, h holder, port string) string {
	n, _ := strconv.Atoi(port)
	return fmt.Sprintf("%s\nor give the database of this project another port, in .env, and run the command again:\n  DATABASE__PORT=%d",
		h.stop(port), freePort(e, n, "", n))
}

// holder is the container that publishes a port of this machine; the zero
// holder, when none is known to.
type holder struct {
	container string
	compose   string // its Compose project; "" when it has none
	project   *projectRecord
}

func (h holder) String() string {
	switch {
	case h.project != nil:
		return fmt.Sprintf("the container %s of the project %s (%s)", h.container, h.project.Name, shortPath(h.project.Path))
	case h.compose != "":
		return fmt.Sprintf("the container %s of the Compose project %s", h.container, h.compose)
	}
	return "the container " + h.container
}

// stop says how to stop what holds the port.
func (h holder) stop(port string) string {
	if h.container == "" {
		return "Either stop it — this shows what it is:\n  lsof -nP -iTCP:" + port + " -sTCP:LISTEN"
	}
	return "Either stop it:\n  docker stop " + h.container
}

// portHolder asks Docker which running container publishes a port of this
// machine, and the registry which project it belongs to.
func portHolder(ctx context.Context, e env, port string) (h holder) {
	if !e.has("docker") {
		return h
	}
	var out bytes.Buffer
	err := e.exec(ctx, command{
		dir: e.dir, name: "docker",
		args:   []string{"ps", "--filter", "publish=" + port, "--format", `{{.Names}} {{.Label "` + composeLabel + `"}}`},
		stdout: &out, stderr: io.Discard,
	})
	if err != nil {
		return h
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return h
	}
	h.container = fields[0]
	if len(fields) > 1 {
		h.compose = fields[1]
		if r, err := loadRegistry(e); err == nil {
			for _, p := range r.Projects {
				if p.Compose == h.compose {
					h.project = &p
					break
				}
			}
		}
	}
	return h
}
