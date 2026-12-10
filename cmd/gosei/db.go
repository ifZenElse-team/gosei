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
migrations are applied again the next time the application starts.`,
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
	var output bytes.Buffer
	err := u.step(doing, done, func() (string, error) {
		return "", e.exec(ctx, command{
			dir: e.dir, name: "docker", args: append([]string{"compose"}, args...),
			stdout: &output, stderr: &output,
		})
	})
	if err != nil {
		if out := strings.TrimSpace(output.String()); out != "" {
			return fmt.Errorf("%w\n\n%s", err, out)
		}
	}
	return err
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
		u.note("The database at " + addr + " answers already, and it is not the one of " + composeFile + ": nothing to start.")
		return nil
	}
	return composeStep(ctx, e, u, "Starting the database", "Started the database", "up", "--detach", "--wait")
}

func dbReset(ctx context.Context, e env, u *ui, yes bool) error {
	if err := requireOwnDatabase(ctx, e, "delete"); err != nil {
		return err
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
	return composeStep(ctx, e, u, "Starting an empty database", "Started an empty database", "up", "--detach", "--wait")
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
// earlier, or not run by compose at all — is left alone.
func ensureDatabase(ctx context.Context, e env, u *ui) error {
	if !exists(filepath.Join(e.dir, composeFile)) {
		return nil
	}
	addr := databaseAddr(e.dir)
	if addr == "" || answers(addr) {
		return nil
	}
	if !e.has("docker") {
		u.note("The database at " + addr + " does not answer, and Docker is not installed to start it.")
		u.note("Start PostgreSQL yourself, or install Docker and run \"gosei db up\".")
		return nil
	}
	if err := composeStep(ctx, e, u, "Starting the database", "Started the database · "+addr, "up", "--detach", "--wait"); err != nil {
		return fmt.Errorf("%w\n\nthe database at %s does not answer and could not be started; is Docker running, is the port free?", err, addr)
	}
	return nil
}
