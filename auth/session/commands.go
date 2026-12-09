package session

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/web"
)

// Commands implements gosei.CommandProvider: the "users" command.
func (m *Module) Commands() []gosei.Command {
	return []gosei.Command{{
		Name:    "users",
		Summary: "administer the users of the accounts (create, list, disable, enable, set-password, set-roles)",
		Run:     m.command,
	}}
}

const usersUsage = `Usage: users <action>

Actions:
  create <email> [--role <role>]... [--password-stdin]
                       create a user; the first administrator: --role admin
  list                 list the users
  disable <email>      disable a user: they cannot sign in, their sessions end
  enable <email>       enable a disabled user
  set-password <email> [--password-stdin]
                       set a new password; the user's sessions end
  set-roles <email> [<role>...]
                       replace the roles of a user (none: no roles)

A new password is generated and printed once, unless --password-stdin reads
it from the standard input (one line). A password is never an argument:
the arguments of a process are visible to every user of the machine.
`

// roleList is a repeatable, comma-separated --role.
type roleList []string

func (r *roleList) String() string { return strings.Join(*r, ",") }
func (r *roleList) Set(v string) error {
	for _, role := range strings.Split(v, ",") {
		if role = strings.TrimSpace(role); role != "" {
			*r = append(*r, role)
		}
	}
	return nil
}

func (m *Module) command(ctx context.Context, out io.Writer, args []string) error {
	fs := flag.NewFlagSet("users", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprint(out, usersUsage) }
	var roles roleList
	fs.Var(&roles, "role", "a role of the new user; repeat or separate with commas")
	fromStdin := fs.Bool("password-stdin", false, "read the password from the standard input")

	// Flags may come after the arguments: "create a@example.com --role admin".
	var positional []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		rest = fs.Args()[1:]
	}

	action := ""
	if len(positional) > 0 {
		action, positional = positional[0], positional[1:]
	}
	need := func(n int) error {
		if len(positional) < n {
			fmt.Fprint(out, usersUsage)
			return fmt.Errorf("users %s: name the user by e-mail address", action)
		}
		return nil
	}
	run := func(fn func(ctx context.Context) error) error { return m.db.Connected(ctx, fn) }

	switch action {
	case "create":
		if err := need(1); err != nil {
			return err
		}
		password, generated, err := m.newPassword(*fromStdin)
		if err != nil {
			return err
		}
		return run(func(ctx context.Context) error {
			u, err := m.CreateUser(ctx, positional[0], password, roles)
			if err != nil {
				return commandError(err)
			}
			fmt.Fprintf(out, "Created %s (%s), roles: %s\n", u.Email, u.ID, rolesText(u.Roles))
			if generated {
				fmt.Fprintf(out, "Password: %s\nIt is shown only now. The user signs in with it and can change it.\n", password)
			}
			return nil
		})
	case "list":
		return run(func(ctx context.Context) error {
			if err := m.list(ctx, out); err != nil {
				return commandError(err)
			}
			return nil
		})
	case "disable", "enable":
		if err := need(1); err != nil {
			return err
		}
		return run(func(ctx context.Context) error {
			u, err := m.UserByEmail(ctx, positional[0])
			if err != nil {
				return commandError(err)
			}
			if u, err = m.SetDisabled(ctx, u.ID, action == "disable"); err != nil {
				return commandError(err)
			}
			if u.Disabled {
				fmt.Fprintf(out, "Disabled %s; their sessions have ended.\n", u.Email)
			} else {
				fmt.Fprintf(out, "Enabled %s.\n", u.Email)
			}
			return nil
		})
	case "set-password":
		if err := need(1); err != nil {
			return err
		}
		password, generated, err := m.newPassword(*fromStdin)
		if err != nil {
			return err
		}
		return run(func(ctx context.Context) error {
			u, err := m.UserByEmail(ctx, positional[0])
			if err != nil {
				return commandError(err)
			}
			if err := m.SetPassword(ctx, u.ID, password); err != nil {
				return commandError(err)
			}
			fmt.Fprintf(out, "Set the password of %s; their sessions have ended.\n", u.Email)
			if generated {
				fmt.Fprintf(out, "Password: %s\nIt is shown only now.\n", password)
			}
			return nil
		})
	case "set-roles":
		if err := need(1); err != nil {
			return err
		}
		newRoles := append(roleList(nil), roles...)
		for _, r := range positional[1:] {
			_ = newRoles.Set(r)
		}
		return run(func(ctx context.Context) error {
			u, err := m.UserByEmail(ctx, positional[0])
			if err != nil {
				return commandError(err)
			}
			if u, err = m.SetRoles(ctx, u.ID, newRoles); err != nil {
				return commandError(err)
			}
			fmt.Fprintf(out, "Roles of %s: %s\n", u.Email, rolesText(u.Roles))
			return nil
		})
	case "":
		fmt.Fprint(out, usersUsage)
		return errors.New("users: an action is required")
	default:
		fmt.Fprint(out, usersUsage)
		return fmt.Errorf("users: unknown action %q", action)
	}
}

// newPassword reads a password from the standard input, or generates one.
func (m *Module) newPassword(fromStdin bool) (password string, generated bool, err error) {
	if !fromStdin {
		return generatePassword(), true, nil
	}
	line, err := bufio.NewReader(m.stdin).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", false, fmt.Errorf("users: read the password from the standard input: %w", err)
	}
	password = strings.TrimRight(line, "\r\n")
	if password == "" {
		return "", false, errors.New("users: --password-stdin read no password; write it as one line to the standard input")
	}
	if reason := checkPassword(password, m.cfg.MinPasswordLength); reason != "" {
		return "", false, fmt.Errorf("users: the password %s", reason)
	}
	return password, false, nil
}

func (m *Module) list(ctx context.Context, out io.Writer) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "EMAIL\tID\tROLES\tSTATE\tCREATED")
	for page := 1; ; page++ {
		p, err := m.Users(ctx, web.PageQuery{Page: page, PageSize: web.MaxPageSize})
		if err != nil {
			return err
		}
		for _, u := range p.Items {
			state := "active"
			if u.Disabled {
				state = "disabled"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", u.Email, u.ID, rolesText(u.Roles), state, u.CreatedAt.UTC().Format("2006-01-02 15:04"))
		}
		if int64(page*web.MaxPageSize) >= p.Total {
			break
		}
	}
	return w.Flush()
}

func rolesText(roles []string) string {
	if len(roles) == 0 {
		return "(none)"
	}
	return strings.Join(roles, ", ")
}

// commandError says what went wrong in the words of a command.
func commandError(err error) error {
	var p *web.Problem
	if errors.As(err, &p) {
		return fmt.Errorf("users: %s", p.Detail)
	}
	var pe *PasswordError
	var ie *InputError
	if errors.As(err, &pe) || errors.As(err, &ie) {
		return fmt.Errorf("users: %w", err)
	}
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "42P01" {
		return errors.New("users: the tables of the accounts do not exist yet; run \"migrate up\" (gosei migrate up), or start the application once")
	}
	return fmt.Errorf("users: %w", err)
}
