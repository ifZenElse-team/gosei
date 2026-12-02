package main

import (
	"fmt"
	"os"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/gormdb"
	"github.com/ifzenelse-team/gosei/web"

	"shop/internal/orders"
)

func main() {
	var cfg Config
	if err := config.Load(&cfg); err != nil {
		fmt.Fprintf(os.Stderr, "configuration:\n%v\n", err)
		os.Exit(1)
	}

	app := gosei.New(cfg.App)

	// The database goes first: it is started before the modules that use
	// it and closed after them.
	db := data.New(cfg.Database)
	app.Use(db)

	// GORM runs on the connection pool of the database module.
	orm := gormdb.New(db)
	app.Use(orm)

	// Modules are registered in dependency order: what others rely on goes
	// first and is stopped last.
	app.Use(
		orders.New(orm),
		// gosei:modules — `gosei gen module` adds new modules above this line
	)

	// The server goes last: on shutdown it stops accepting requests before
	// the modules it serves are stopped.
	app.Use(web.New(cfg.Web, web.WithVersion("0.1.0")))

	app.Main()
}
