package main

import (
	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/auth/session"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/web"

	"shop/internal/frontend"
	"shop/internal/orders"
	"shop/migrations"
)

func main() {
	// The application refuses to serve with a configuration that does not
	// load, and names every problem. The commands that need none of the
	// missing settings still run: routes, openapi, env (.env.example).
	var cfg Config
	err := config.Load(&cfg)
	app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))

	// The database goes first: it is started before the modules that use
	// it and closed after them. Starting, it applies the migrations of the
	// project, in migrations/.
	db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
	app.Use(db)

	// Users sign in with an e-mail address and a password; the session is
	// kept in a cookie. The first administrator:
	//   gosei users create you@example.com --role admin
	userAccounts := session.New(db, cfg.Auth)
	app.Use(userAccounts)

	// Modules are registered in dependency order: what others rely on goes
	// first and is stopped last.
	app.Use(
		orders.New(db),
		// gosei:modules — `gosei gen module` adds new modules above this line
	)

	// The server goes last: on shutdown it stops accepting requests before
	// the modules it serves are stopped.
	app.Use(web.New(cfg.Web,
		web.WithVersion("0.1.0"),
		// The built frontend is embedded into the binary and served next to
		// the API. Before it is built, the server serves the API alone.
		web.WithFrontend(frontend.Dist()),
	))

	app.Main()
}
