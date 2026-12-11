package web_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/events"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/web"
	"github.com/ifzenelse-team/gosei/web/webtest"
)

// stores is a module with an outbox and a queue of jobs of its own, as
// data/outbox and data/jobqueue report them.
type stores struct{ down bool }

func (*stores) Name() string { return "stores" }

func (s *stores) DeliveryStats(context.Context) ([]events.DeliveryStats, error) {
	if s.down {
		return nil, errors.New("the database is down")
	}
	return []events.DeliveryStats{{Subscriber: "billing:orders.created", Pending: 2, Retrying: 1, Parked: 3,
		Oldest: 90 * time.Second, Delivered: 7, Retried: 4, ParkedHere: 1}}, nil
}

func (s *stores) KindStats(context.Context) ([]jobs.KindStats, error) {
	return []jobs.KindStats{{Kind: "mail.send", Pending: 5, Running: 1, Retrying: 2, Parked: 1,
		Late: 30 * time.Second, Done: 9, Retried: 3, ParkedHere: 1}}, nil
}

func TestTheOutboxAndTheQueueAreServedAsMetrics(t *testing.T) {
	s := &stores{}
	c := webtest.New(t, []gosei.Module{s})
	body := string(c.Get(web.PathMetrics).RequireStatus(http.StatusOK).Body)
	for _, want := range []string{
		`events_deliveries{service="test",state="pending",subscriber="billing:orders.created"} 2`,
		`events_deliveries{service="test",state="retrying",subscriber="billing:orders.created"} 1`,
		`events_deliveries{service="test",state="parked",subscriber="billing:orders.created"} 3`,
		`events_deliveries_oldest_seconds{service="test",subscriber="billing:orders.created"} 90`,
		`events_outcomes_total{outcome="delivered",service="test",subscriber="billing:orders.created"} 7`,
		`events_outcomes_total{outcome="retried",service="test",subscriber="billing:orders.created"} 4`,
		`events_outcomes_total{outcome="parked",service="test",subscriber="billing:orders.created"} 1`,
		`jobs_queued{kind="mail.send",service="test",state="pending"} 5`,
		`jobs_queued{kind="mail.send",service="test",state="running"} 1`,
		`jobs_queued{kind="mail.send",service="test",state="retrying"} 2`,
		`jobs_queued{kind="mail.send",service="test",state="parked"} 1`,
		`jobs_late_seconds{kind="mail.send",service="test"} 30`,
		`jobs_outcomes_total{kind="mail.send",outcome="done",service="test"} 9`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q", want)
		}
	}

	// A store that cannot be read leaves out its series, not the others.
	s.down = true
	body = string(c.Get(web.PathMetrics).RequireStatus(http.StatusOK).Body)
	if strings.Contains(body, "events_deliveries{") || !strings.Contains(body, "jobs_queued{") {
		t.Errorf("with the outbox down:\n%s", body)
	}
}

func TestNoQueueMetricsWithoutAnOutboxOrAQueue(t *testing.T) {
	c := webtest.New(t, []gosei.Module{&notes{}})
	body := string(c.Get(web.PathMetrics).RequireStatus(http.StatusOK).Body)
	if strings.Contains(body, "\nevents_") || strings.Contains(body, "\njobs_") {
		t.Error("metrics of queues without one")
	}
}
