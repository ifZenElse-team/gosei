package jobqueue_test

import (
	"bytes"
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/logger"
)

// BenchmarkEnqueueMany enqueues 50 000 jobs with EnqueueMany, 1 000 at a
// time, each in a transaction of its own — the same jobs and transactions
// as BenchmarkThroughput, one statement per transaction instead of 1 000.
// It reports enqueued/s.
func BenchmarkEnqueueMany(b *testing.B) {
	const total, perTx = 50_000, 1_000
	for b.Loop() {
		cfg := datatest.Config(b)
		db := data.New(cfg)
		q := jobqueue.New(db, jobqueue.Config{})
		app := gosei.New(gosei.Config{Name: "bench"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&bytes.Buffer{}))
		app.Use(db, handles(func(context.Context, Send) error { return nil }), q)
		if err := app.Execute(context.Background(), []string{"migrate", "up"}); err != nil {
			b.Fatal(err)
		}
		began := time.Now()
		err := db.Connected(context.Background(), func(ctx context.Context) error {
			for i := 0; i < total; i += perTx {
				items := make([]jobs.Item, perTx)
				for j := range items {
					items[j] = jobs.Item{Job: Send{Campaign: 1, Batch: i + j}, Options: []jobs.Option{jobs.Group("campaign-1")}}
				}
				if err := db.Tx(ctx, func(ctx context.Context) error { return q.EnqueueMany(ctx, items) }); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			b.Fatal(err)
		}
		enqueued := time.Since(began)
		b.ReportMetric(total/enqueued.Seconds(), "enqueued/s")
		b.Logf("enqueued %d in %s", total, enqueued)
	}
}

// BenchmarkThroughput enqueues 50 000 trivial jobs, in transactions of
// 1 000, then measures how fast 1 and 4 instances, with 10 (the default)
// and with 100 workers each, drain them. Run it with
//
//	go test -run '^$' -bench Throughput -benchtime 1x ./jobqueue/
//
// It reports enqueued/s and ran/s.
func BenchmarkThroughput(b *testing.B) {
	const total, perTx = 50_000, 1_000
	for _, run := range []struct{ instances, workers int }{{1, 10}, {4, 10}, {1, 100}, {4, 100}} {
		instances := run.instances
		b.Run(fmt.Sprintf("instances=%d/workers=%d", instances, run.workers), func(b *testing.B) {
			for b.Loop() {
				cfg := datatest.Config(b)
				var ran atomic.Int64
				handle := func(context.Context, Send) error { ran.Add(1); return nil }

				// Enqueue with an application run as a command: no workers.
				db := data.New(cfg)
				q := jobqueue.New(db, jobqueue.Config{})
				app := gosei.New(gosei.Config{Name: "bench"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&bytes.Buffer{}))
				app.Use(db, handles(handle), q)
				if err := app.Execute(context.Background(), []string{"migrate", "up"}); err != nil {
					b.Fatal(err)
				}
				began := time.Now()
				err := db.Connected(context.Background(), func(ctx context.Context) error {
					for i := 0; i < total; i += perTx {
						if err := db.Tx(ctx, func(ctx context.Context) error {
							for j := range perTx {
								if err := q.Enqueue(ctx, Send{Campaign: 1, Batch: i + j}, jobs.Group("campaign-1")); err != nil {
									return err
								}
							}
							return nil
						}); err != nil {
							return err
						}
					}
					return nil
				})
				if err != nil {
					b.Fatal(err)
				}
				enqueued := time.Since(began)

				began = time.Now()
				var queues []*jobqueue.Queue
				for range instances {
					db := data.New(cfg)
					q := jobqueue.New(db, jobqueue.Config{Workers: run.workers})
					app := goseitest.New()
					app.Use(db, handles(handle), q)
					goseitest.Run(b, app)
					queues = append(queues, q)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
				if err := queues[0].Wait(ctx); err != nil {
					b.Fatal(err)
				}
				cancel()
				drained := time.Since(began)
				if n := ran.Load(); n != total {
					b.Fatalf("%d jobs ran, want %d", n, total)
				}
				b.ReportMetric(total/enqueued.Seconds(), "enqueued/s")
				b.ReportMetric(total/drained.Seconds(), "ran/s")
				b.Logf("%d instances of %d workers: enqueued %d in %s, ran them in %s", instances, run.workers, total, enqueued, drained)
			}
		})
	}
}
