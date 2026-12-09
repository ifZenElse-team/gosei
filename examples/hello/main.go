// Command hello is the smallest gosei application: typed configuration, one
// module with the full lifecycle, graceful shutdown on Ctrl+C.
//
//	APP__NAME=hello APP__LOG_FORMAT=text go run ./examples/hello
package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/config"
)

type Config struct {
	App    gosei.Config
	Ticker struct {
		Interval time.Duration `default:"1s" doc:"how often to tick"`
	}
}

// ticker is a module: it has a name and takes part in the lifecycle through
// the optional Start, Run and Stop methods.
type ticker struct {
	log      *slog.Logger
	interval time.Duration
	ticks    int
}

func (t *ticker) Name() string { return "ticker" }

func (t *ticker) Start(ctx context.Context) error {
	t.log.InfoContext(ctx, "ticker.ready", "interval", t.interval)
	return nil
}

func (t *ticker) Run(ctx context.Context) error {
	tick := time.NewTicker(t.interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			t.ticks++
			t.log.InfoContext(ctx, "ticker.tick", "n", t.ticks)
		}
	}
}

func (t *ticker) Stop(ctx context.Context) error {
	t.log.InfoContext(ctx, "ticker.stopped", "ticks", t.ticks)
	return nil
}

func main() {
	var cfg Config
	err := config.Load(&cfg)
	app := gosei.New(cfg.App, gosei.WithConfig(&cfg, err))
	app.Use(&ticker{log: app.Logger(), interval: cfg.Ticker.Interval})
	app.Main()
}
