package main

import (
	"fmt"
	"os"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
	"github.com/ifzenelse-team/gosei/web"

	"shop/internal/frontend"
	"shop/internal/orders"
)

func main() {
	var cfg Config
	if err := config.Load(&cfg); err != nil {
		fmt.Fprintf(os.Stderr, "configuration:\n%v\n", err)
		os.Exit(1)
	}

	app := gosei.New(cfg.App)

	// Modules are registered in dependency order: what others rely on goes
	// first and is stopped last.
	app.Use(
		orders.New(),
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
