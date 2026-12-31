package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// The outputs are those of Docker: Compose v5.8 with Engine 29 unless said
// otherwise.
const (
	outNoImage = ` Image postgres:18 Pulling 
 Image postgres:18 Error Get "https://registry-1.docker.io/v2/": EOF
Error response from daemon: Get "https://registry-1.docker.io/v2/": EOF`
	outUnknownImage = ` Image example.com/postgres:81 Pulling 
 Image example.com/postgres:81 Error manifest for example.com/postgres:81 not found: manifest unknown: Failed to fetch "81"
Error response from daemon: manifest for example.com/postgres:81 not found: manifest unknown: Failed to fetch "81"`
	outNoNetwork = ` Network shop-1_default Creating 
 Network shop-1_default Error Error response from daemon: all predefined address pools have been fully subnetted
failed to create network shop-1_default: Error response from daemon: all predefined address pools have been fully subnetted`
	outDown      = `failed to connect to the docker API at unix:///var/run/docker.sock; check if the path is correct and if the daemon is running: dial unix /var/run/docker.sock: connect: no such file or directory`
	outUnhealthy = ` Container shop-1-postgres-1 Started 
 Container shop-1-postgres-1 Waiting 
container shop-1-postgres-1 is unhealthy`
	outExited = ` Container shop-1-postgres-1 Started 
 Container shop-1-postgres-1 Waiting 
container shop-1-postgres-1 exited (1)`
)

func outPortTaken(port string) string {
	return ` Container shop-1-postgres-1 Starting 
Error response from daemon: failed to set up container networking: driver failed programming external connectivity on endpoint shop-1-postgres-1 (a57e8f21): Bind for 127.0.0.1:` + port + ` failed: port is already allocated`
}

// A database that could not be started: the output of Docker, then the
// cause it shows and the next step — and no guess when it shows none.
func TestWhyTheDatabaseDidNotStart(t *testing.T) {
	_, closed := ports(t)
	for name, c := range map[string]struct {
		output, holder, compose string
		want                    []string
	}{
		"Docker is not running": {output: outDown, want: []string{"Docker is not running, or does not answer here. Start it, then run the command again."}},
		"Docker is not running, before Engine 29": {output: "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?",
			want: []string{"Docker is not running, or does not answer here."}},
		"the registry does not answer": {output: outNoImage, want: []string{
			"The image postgres:18 is not on this machine, and it could not be pulled", "A local image under that name is enough", "docker tag <the image you have> postgres:18"}},
		"an output that does not name the image": {output: `Error response from daemon: Get "https://registry-1.docker.io/v2/": context deadline exceeded`,
			compose: "services:\n  postgres:\n    image: postgres:18\n", want: []string{"The image postgres:18 is not on this machine"}},
		"the containerd image store": {output: `Error response from daemon: failed to resolve reference "docker.io/library/postgres:18": failed to do request: Head "https://registry-1.docker.io/v2/library/postgres/manifests/18": EOF`,
			want: []string{"The image postgres:18 is not on this machine"}},
		"no such image": {output: outUnknownImage, want: []string{"The registry has no image example.com/postgres:81, or does not give it to you."}},
		"no network left": {output: outNoNetwork, want: []string{
			"Docker has no address range left for the network of this project", "docker network prune"}},
		"the port, by a container": {output: outPortTaken(closed), holder: "crm-db-1 crm", want: []string{
			"Port " + closed + " is taken by the container crm-db-1 of the Compose project crm.", "docker stop crm-db-1", "DATABASE__PORT="}},
		"the port, by a program": {output: "Error response from daemon: ports are not available: exposing port TCP 127.0.0.1:" + closed + " -> 127.0.0.1:0: listen tcp 127.0.0.1:" + closed + ": bind: address already in use",
			want: []string{"Port " + closed + " is taken, and no running container publishes it", "lsof -nP -iTCP:" + closed, "DATABASE__PORT="}},
		"the port of another service": {output: outPortTaken("1"), want: []string{"Port 1 is taken", "or change that port in compose.yaml"}},
		"never healthy":               {output: outUnhealthy, want: []string{"The container shop-1-postgres-1 started, but its health check never passed.", "docker logs shop-1-postgres-1"}},
		"stopped at once":             {output: outExited, want: []string{"The container shop-1-postgres-1 started and stopped again (exit status 1).", "docker logs shop-1-postgres-1"}},
		"something else":              {output: "yaml: line 3: mapping values are not allowed in this context", want: []string{"The database could not be started; the output of Docker above is all that is known."}},
		"not allowed to use Docker": {output: "permission denied while trying to connect to the docker API at unix:///var/run/docker.sock",
			want: []string{"the output of Docker above is all that is known."}},
		"no output": {want: []string{"The database could not be started, and Docker did not say why."}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, args := range [][]string{{"dev"}, {"db", "up"}, {"db", "reset", "--yes"}} {
				r := &recorder{fail: map[string]string{"docker compose up": c.output}, onRun: publishing(closed, c.holder)}
				e, out := r.env(projectWithDatabase(t, closed))
				write(t, filepath.Join(e.dir, "main.go"), "package main\n")
				e.home, e.listening = t.TempDir(), func(int) bool { return false }
				if c.compose != "" {
					write(t, filepath.Join(e.dir, composeFile), c.compose)
				}
				err := run(context.Background(), args, e)
				if err == nil {
					t.Fatalf("%v: want an error", args)
				}
				_, cause, ok := strings.Cut(err.Error(), "docker compose up --detach --wait: exit status 1\n\n")
				if raw := strings.TrimSpace(c.output); raw != "" && ok {
					// What Docker printed stays, above the cause.
					cause, ok = strings.CutPrefix(cause, raw+"\n\n")
				}
				if !ok {
					t.Fatalf("%v: the output of Docker is missing:\n%v", args, err)
				}
				for _, w := range c.want {
					if !strings.Contains(cause, w) {
						t.Errorf("%v: the cause lacks %q:\n%s", args, w, cause)
					}
				}
				if !strings.Contains(out.String(), "✖ Starting") {
					t.Errorf("%v: the failed step must be shown:\n%s", args, out)
				}
			}
		})
	}
}
