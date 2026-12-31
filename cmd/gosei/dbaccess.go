package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// connectTimeout is how long the database may take to accept or refuse the
// project before gosei leaves the question to the application.
const connectTimeout = 5 * time.Second

// databaseRefusal connects to the database the way the application will and
// returns the message of a PostgreSQL that answers but refuses the user, the
// password or the name of the database: "password authentication failed for
// user …". It returns "" when the project is let in, and also when nothing
// certain can be said — nothing answers, the server is still starting,
// something else than PostgreSQL listens there: the application says what
// is wrong then.
func databaseRefusal(ctx context.Context, dir string) string {
	cfg, err := pgconn.ParseConfig(databaseURL(projectEnv(dir)))
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	conn, err := pgconn.ConnectConfig(ctx, cfg)
	if err == nil {
		_ = conn.Close(ctx)
		return ""
	}
	var refused *pgconn.PgError
	if errors.As(err, &refused) {
		switch refused.Code {
		case "28P01", "28000", "3D000": // password, authorization, no such database
			return refused.Message
		}
	}
	return ""
}

// databaseURL is the connection URL of the variables of the data module.
func databaseURL(get func(key string) string) string {
	if raw := get("DATABASE__URL"); raw != "" {
		return raw
	}
	sslMode := get("DATABASE__SSLMODE")
	if sslMode == "" {
		sslMode = "disable"
	}
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(get("DATABASE__USER"), get("DATABASE__PASSWORD")),
		Host:     databaseAddrOf(get),
		Path:     "/" + get("DATABASE__NAME"),
		RawQuery: url.Values{"sslmode": {sslMode}}.Encode(),
	}
	return u.String()
}

// requireAccess checks that the server answering at addr, the database the
// project is configured to use, lets the project in. One that does not is
// most often the database of another project on the same port; the error
// says whose it is and the ways out. It never contains the password.
func requireAccess(ctx context.Context, e env, addr string) error {
	refusal := databaseRefusal(ctx, e.dir)
	if refusal == "" {
		return nil
	}
	head := fmt.Sprintf("the PostgreSQL answering at %s refuses this project: %s\n\n", addr, refusal)
	if projectEnv(e.dir)("DATABASE__URL") != "" {
		return errors.New(head + "Correct DATABASE__URL: the user, the password and the database it names must exist there.")
	}
	host, port, _ := net.SplitHostPort(addr)
	if !localHost(host) {
		return errors.New(head + "Correct DATABASE__USER, DATABASE__PASSWORD and DATABASE__NAME in .env.")
	}

	h := portHolder(ctx, e, port)
	if h.compose != "" && h.compose == composeProject(e.dir) {
		return errors.New(head + "It is the database of this project (the container " + h.container + "), created with other settings: PostgreSQL takes\n" +
			"the user, the password and the name of " + composeFile + " only when it creates its data.\n" +
			"Either put the earlier DATABASE__USER, DATABASE__PASSWORD and DATABASE__NAME back in .env,\n" +
			"or delete the database with all its data and start an empty one:\n  gosei db reset")
	}
	who := "It is not the database of this project, but " + h.String() + ".\n"
	if h.container == "" {
		who = "No running container is known to publish that port: it is not the database of " + composeFile + ", but a server started some other way.\n"
	}
	return errors.New(head + who + waysOut(e, h, port) +
		"\nIf that server is the one you want, correct DATABASE__USER, DATABASE__PASSWORD and DATABASE__NAME in .env.")
}
