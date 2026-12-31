package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/huh"
	"github.com/spf13/cobra"
)

// composeFile is the file that describes the services a project needs in
// development: its database first of all.
const composeFile = "compose.yaml"

func newDBCommand(e env) *cobra.Command {
	db := &cobra.Command{
		Use:   "db",
		Short: "Manage the database of the project in development",
		Long: `Manage the PostgreSQL of the project in development: the services described
in compose.yaml, run by Docker. A database of your own — answering where .env
points, with no container of the project — is not gosei's: the commands say
so and what to run instead, before they do anything.

"gosei dev" starts the database by itself when it does not answer; these
commands are for doing it by hand.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}

	yes := false
	reset := &cobra.Command{
		Use:   "reset",
		Short: "Delete the database with all its data and start an empty one",
		Long: `Delete the database with all its data and start an empty one. The
migrations are applied again the next time the application starts.

A database gosei did not start — your own container or server, where .env
points — cannot be deleted by gosei: it is emptied instead. The application
lists every schema of the database with its tables ("go run . migrate
reset"), and once you confirm, drops them and applies every migration again.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return dbReset(cmd.Context(), e, newUI(e), yes)
		},
	}
	reset.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask for confirmation")

	db.AddCommand(
		&cobra.Command{
			Use:   "up",
			Short: "Start the database and wait until it accepts connections",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				return dbUp(cmd.Context(), e, newUI(e))
			},
		},
		&cobra.Command{
			Use:   "down",
			Short: "Stop the database; the data is kept",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				if err := requireOwnDatabase(cmd.Context(), e, "stop"); err != nil {
					return err
				}
				return composeStep(cmd.Context(), e, newUI(e), "Stopping the database", "Stopped the database; the data is kept", "down")
			},
		},
		reset,
		&cobra.Command{
			Use:   "status",
			Short: "Show the state of the services",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				if err := requireCompose(e); err != nil {
					return err
				}
				return e.tool(cmd.Context(), "docker", "compose", "ps")
			},
		},
		&cobra.Command{
			Use:   "psql [-- psql arguments]",
			Short: "Open psql in the database",
			RunE: func(cmd *cobra.Command, args []string) error {
				return dbPsql(cmd.Context(), e, args)
			},
		},
	)
	return db
}

// requireCompose checks that the project has services to manage and that
// Docker is there to run them.
func requireCompose(e env) error {
	if !exists(filepath.Join(e.dir, composeFile)) {
		return fmt.Errorf("there is no %s here: run the command in a project created with a database", composeFile)
	}
	if !e.has("docker") {
		return errors.New("docker is not installed; it runs the database described in " + composeFile)
	}
	return nil
}

// composeStep runs "docker compose <args>" as a reported step. The output
// of Docker is shown only if it fails.
func composeStep(ctx context.Context, e env, u *ui, doing, done string, args ...string) error {
	_, err := composeOutput(ctx, e, u, doing, done, args...)
	return err
}

// composeOutput is composeStep that also returns what Docker printed.
func composeOutput(ctx context.Context, e env, u *ui, doing, done string, args ...string) (string, error) {
	var output bytes.Buffer
	err := u.step(doing, done, func() (string, error) {
		return "", e.exec(ctx, command{
			dir: e.dir, name: "docker", args: append([]string{"compose"}, args...),
			stdout: &output, stderr: &output,
		})
	})
	out := strings.TrimSpace(output.String())
	if err != nil && out != "" {
		err = fmt.Errorf("%w\n\n%s", err, out)
	}
	return out, err
}

// startDatabase starts the services of compose.yaml and waits until they
// are healthy. When they do not start, the error ends with the cause Docker
// named and the next step, below its output; when they do, the database is
// checked to let the project in.
func startDatabase(ctx context.Context, e env, u *ui, doing, done string) error {
	output, err := composeOutput(ctx, e, u, doing, done, "up", "--detach", "--wait")
	addr := databaseAddr(e.dir)
	if err == nil {
		if addr == "" {
			return nil
		}
		return requireAccess(ctx, e, addr)
	}
	if ctx.Err() != nil {
		return err
	}
	cause := composeFailure(ctx, e, output)
	switch {
	case cause != "":
	case output == "":
		cause = "The database could not be started, and Docker did not say why."
	default:
		cause = "The database could not be started; the output of Docker above is all that is known."
	}
	return fmt.Errorf("%w\n\n%s", err, cause)
}

// foreignDatabase returns the address of the database the project is
// configured to use when it answers and is not run by compose.yaml —
// Docker has no container of the project: a server of the person's own,
// which gosei did not start and does not manage. It returns "" otherwise,
// or when it cannot tell.
func foreignDatabase(ctx context.Context, e env) string {
	addr := databaseAddr(e.dir)
	if addr == "" || !answers(addr) {
		return ""
	}
	var out, errs bytes.Buffer
	if err := e.exec(ctx, command{dir: e.dir, name: "docker", args: []string{"compose", "ps", "--all", "--quiet"}, stdout: &out, stderr: &errs}); err != nil {
		return ""
	}
	if strings.TrimSpace(out.String()) != "" {
		return ""
	}
	return addr
}

// requireOwnDatabase checks, before anything is done, that the database the
// project uses is the one of compose.yaml; one that answers and is not is
// not gosei's to stop, delete or open.
func requireOwnDatabase(ctx context.Context, e env, what string) error {
	if err := requireCompose(e); err != nil {
		return err
	}
	addr := foreignDatabase(ctx, e)
	if addr == "" {
		return nil
	}
	if err := requireAccess(ctx, e, addr); err != nil {
		return err
	}
	return fmt.Errorf("the database at %s answers, and it is not the one of %s (Docker has no container of this project): "+
		"gosei did not start it, so it does not %s it.\n\n%s", addr, composeFile, what, foreignHint(e, addr))
}

// foreignHint says what to run on a database of one's own instead.
func foreignHint(e env, addr string) string {
	get := projectEnv(e.dir)
	host, port, _ := net.SplitHostPort(addr)
	user, name := get("DATABASE__USER"), get("DATABASE__NAME")
	if user == "" {
		user = "postgres"
	}
	if name == "" {
		name = "<database>"
	}
	conn := fmt.Sprintf("psql --host %s --port %s --username %s", host, port, user)
	return fmt.Sprintf("Manage it the way it was started. With psql:\n"+
		"  %s --dbname %s                     open it\n"+
		"  %s --dbname postgres --command 'DROP DATABASE %s' --command 'CREATE DATABASE %s'   empty it; the migrations are applied again at the next start\n"+
		"To have gosei manage the database instead, stop that server and run \"gosei db up\".", conn, name, conn, name, name)
}

func dbUp(ctx context.Context, e env, u *ui) error {
	if err := requireCompose(e); err != nil {
		return err
	}
	if addr := foreignDatabase(ctx, e); addr != "" {
		if err := requireAccess(ctx, e, addr); err != nil {
			return err
		}
		u.note("The database at " + addr + " answers already, and it is not the one of " + composeFile + ": nothing to start.")
		return nil
	}
	return startDatabase(ctx, e, u, "Starting the database", "Started the database")
}

func dbReset(ctx context.Context, e env, u *ui, yes bool) error {
	if addr := resetsForeign(ctx, e); addr != "" {
		return resetForeign(ctx, e, u, yes, addr)
	}
	if err := requireCompose(e); err != nil {
		return err
	}
	if others := sharingWith(e); len(others) > 0 {
		u.note("It is also the database of " + pathsOf(others) + ": their data goes with it.")
	}
	if !yes {
		if !e.interactive {
			return errors.New("\"gosei db reset\" deletes all data of the database; pass --yes to confirm")
		}
		confirmed := false
		err := ask(e, huh.NewConfirm().
			Title("Delete the database with all its data?").
			Description("The data of the development database is removed for good.").
			Affirmative("Delete").
			Negative("Cancel").
			Value(&confirmed))
		if err != nil {
			return err
		}
		if !confirmed {
			return errCancelled
		}
	}
	if err := composeStep(ctx, e, u, "Deleting the database", "Deleted the database and its data", "down", "--volumes"); err != nil {
		return err
	}
	return startDatabase(ctx, e, u, "Starting an empty database", "Started an empty database")
}

func dbPsql(ctx context.Context, e env, args []string) error {
	if err := requireOwnDatabase(ctx, e, "open"); err != nil {
		return err
	}
	get := projectEnv(e.dir)
	user, name := get("DATABASE__USER"), get("DATABASE__NAME")
	if user == "" || name == "" {
		return errors.New("DATABASE__USER and DATABASE__NAME are not set in .env; cannot tell which database to open")
	}
	// psql runs inside the container, where it is always installed and
	// always matches the server.
	exec := []string{"compose", "exec", "postgres", "psql", "--username", user, "--dbname", name}
	return e.exec(ctx, command{
		dir: e.dir, name: "docker", args: append(exec, args...),
		stdin: e.stdin, stdout: e.stdout, stderr: e.stderr,
	})
}

// ensureDatabase makes sure the database the project is configured to use
// answers before the application is started, starting the services of
// compose.yaml when it does not. A database that already answers — started
// earlier, or not run by compose at all — is left alone, as long as it lets
// the project in: one that refuses it is another's, and is named.
func ensureDatabase(ctx context.Context, e env, u *ui) error {
	if !exists(filepath.Join(e.dir, composeFile)) {
		return nil
	}
	addr := databaseAddr(e.dir)
	if addr == "" {
		return nil
	}
	if answers(addr) {
		return requireAccess(ctx, e, addr)
	}
	if !e.has("docker") {
		u.note("The database at " + addr + " does not answer, and Docker is not installed to start it.")
		u.note("Start PostgreSQL yourself, or install Docker and run \"gosei db up\".")
		return nil
	}
	return startDatabase(ctx, e, u, "Starting the database", "Started the database · "+addr)
}

// resetsForeign returns the address of the database "gosei db reset"
// empties through the application rather than through Docker: one that
// answers and is not compose's, or any that answers in a project without
// compose.yaml.
func resetsForeign(ctx context.Context, e env) string {
	if !exists(filepath.Join(e.dir, composeFile)) || !e.has("docker") {
		if addr := databaseAddr(e.dir); addr != "" && answers(addr) {
			return addr
		}
		return ""
	}
	return foreignDatabase(ctx, e)
}

// resetForeign empties a database gosei did not start: it cannot delete
// the database, so the application drops every schema in it with
// everything they hold and applies every migration again ("migrate
// reset"). What goes is listed first, by the application itself, and
// nothing is dropped without a yes.
func resetForeign(ctx context.Context, e env, u *ui, yes bool, addr string) error {
	if _, err := projectModulePath(e.dir); err != nil {
		return err
	}
	if err := requireAccess(ctx, e, addr); err != nil {
		return err
	}
	var listing bytes.Buffer
	err := e.exec(ctx, command{dir: e.dir, name: "go", args: []string{"run", ".", "migrate", "reset"}, stdout: &listing, stderr: &listing})
	text := strings.TrimSpace(listing.String())
	switch {
	case strings.Contains(text, `unknown action "reset"`):
		return fmt.Errorf("the database at %s answers, and it is not the one of %s: gosei did not start it, so it cannot delete it, "+
			"and the framework of this project is too old to empty it (its migrate command has no reset: go get github.com/ifzenelse-team/gosei/data@latest).\n\n%s",
			addr, composeFile, foreignHint(e, addr))
	case strings.Contains(text, "refused: it destroys data"):
		for _, line := range strings.Split(text, "\n") {
			if i := strings.Index(line, "migrate reset: refused"); i >= 0 {
				return fmt.Errorf("the database at %s is not the one of %s, and the application refuses to empty it: %s", addr, composeFile, line[i:])
			}
		}
		return fmt.Errorf("the application refuses to empty the database at %s:\n\n%s", addr, text)
	case err == nil || !strings.Contains(text, "pass --yes to drop it"):
		if err == nil {
			err = errors.New("the application listed nothing to drop")
		}
		return fmt.Errorf("could not list what the database holds: %w\n\n%s", err, text)
	}
	u.note("The database at " + addr + " is not the one of " + composeFile + ": gosei did not start it, so it empties it instead of deleting it.")
	inListing := false
	for _, line := range strings.Split(text, "\n") {
		inListing = inListing || strings.HasPrefix(line, "Database ")
		if inListing {
			u.note(line)
		}
		if strings.HasPrefix(line, "Then every migration") {
			break
		}
	}
	if !yes {
		if !e.interactive {
			return errors.New("\"gosei db reset\" drops everything listed above; pass --yes to confirm")
		}
		confirmed := false
		err := ask(e, huh.NewConfirm().
			Title("Drop everything listed above?").
			Description("Every table of the database goes, with its rows, for good.").
			Affirmative("Drop").
			Negative("Cancel").
			Value(&confirmed))
		if err != nil {
			return err
		}
		if !confirmed {
			return errCancelled
		}
	}
	var output bytes.Buffer
	return u.step("Emptying the database", "Emptied the database and applied every migration", func() (string, error) {
		err := e.exec(ctx, command{dir: e.dir, name: "go", args: []string{"run", ".", "migrate", "reset", "--yes"}, stdout: &output, stderr: &output})
		if err != nil {
			return "", fmt.Errorf("%w\n\n%s", err, strings.TrimSpace(output.String()))
		}
		return "", nil
	})
}
