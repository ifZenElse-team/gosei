package web

import (
	"context"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/ifzenelse-team/gosei"
)

type healthCheck struct {
	name  string
	check func(context.Context) error
}

type checkReport struct {
	Status    string `json:"status"`
	Error     string `json:"error,omitempty"`
	LatencyMs int64  `json:"latencyMs"`
}

const (
	statusUp   = "up"
	statusDown = "down"
)

func healthChecks(app *gosei.App) []healthCheck {
	var checks []healthCheck
	for _, m := range app.Modules() {
		if hc, ok := m.(gosei.HealthChecker); ok {
			checks = append(checks, healthCheck{name: m.Name(), check: hc.CheckHealth})
		}
	}
	return checks
}

// live answers the liveness probe: the process is up and serving.
func live(c fiber.Ctx) error {
	return c.JSON(fiber.Map{"status": statusUp})
}

// ready answers the readiness probe: 200 when every module implementing
// gosei.HealthChecker is healthy, 503 with per-module details otherwise, and
// 503 from the moment the application is asked to stop.
// Checks run concurrently and share one timeout.
func (s *Server) ready(checks []healthCheck) fiber.Handler {
	timeout := s.cfg.HealthTimeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	return func(c fiber.Ctx) error {
		if s.draining.Load() {
			// The instance is leaving: no new requests, whatever the checks say.
			return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{"status": statusDown, "reason": "shutting down"})
		}
		ctx, cancel := context.WithTimeout(c.Context(), timeout)
		defer cancel()

		reports := make([]checkReport, len(checks))
		var wg sync.WaitGroup
		for i, ch := range checks {
			wg.Go(func() {
				start := time.Now()
				err := ch.check(ctx)
				reports[i] = checkReport{Status: statusUp, LatencyMs: time.Since(start).Milliseconds()}
				if err != nil {
					reports[i].Status = statusDown
					reports[i].Error = err.Error()
				}
			})
		}
		wg.Wait()

		overall, status := statusUp, fiber.StatusOK
		details := make(map[string]checkReport, len(checks))
		for i, r := range reports {
			details[checks[i].name] = r
			if r.Status == statusDown {
				overall, status = statusDown, fiber.StatusServiceUnavailable
			}
		}
		return c.Status(status).JSON(fiber.Map{"status": overall, "checks": details})
	}
}
