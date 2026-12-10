package jobqueue_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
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
					items[j] = jobs.Item{Job: Send{Campaign: 1, Batch: i + j}, Options: []jobs.Option{jobs.Group("campaigns.mailing", "campaign-1")}}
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
								if err := q.Enqueue(ctx, Send{Campaign: 1, Batch: i + j}, jobs.Group("campaigns.mailing", "campaign-1")); err != nil {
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

// BenchmarkSteerAGroupOf100000Jobs enqueues a group of 100 000 due jobs
// and measures, with no worker running, how long a pause, a resume, a
// cancellation and a seal take — each changes the row of the group only —
// and how long a claim takes while the paused group fills the head of the
// queue, with its plan. Then one instance drains the cancelled group's
// rows in the background (the sweep), which is reported too. Run it with
//
//	go test -run '^$' -bench SteerAGroup -benchtime 1x ./jobqueue/
func BenchmarkSteerAGroupOf100000Jobs(b *testing.B) {
	const total, perTx = 100_000, 1_000
	for b.Loop() {
		cfg := datatest.Config(b)
		db := data.New(cfg)
		q := jobqueue.New(db, jobqueue.Config{})
		app := gosei.New(gosei.Config{Name: "bench"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&bytes.Buffer{}))
		app.Use(db, handles(func(context.Context, Send) error { return nil }), q)
		if err := app.Execute(context.Background(), []string{"migrate", "up"}); err != nil {
			b.Fatal(err)
		}
		measure := func(what string, fn func(ctx context.Context) error) time.Duration {
			b.Helper()
			began := time.Now()
			if err := db.Connected(context.Background(), fn); err != nil {
				b.Fatal(err)
			}
			d := time.Since(began)
			b.Logf("%-55s %s", what, d)
			return d
		}
		past := time.Now().Add(-time.Hour)
		measure("enqueue 100 000 jobs into the group", func(ctx context.Context) error {
			for i := 0; i < total; i += perTx {
				items := make([]jobs.Item, perTx)
				for j := range items {
					items[j] = jobs.Item{Job: Send{Batch: i + j}, Options: []jobs.Option{jobs.Group("campaigns.mailing", "big"), jobs.At(past)}}
				}
				if err := q.EnqueueMany(ctx, items); err != nil {
					return err
				}
			}
			// Ten jobs of no group, due after all of the group's.
			for i := range 10 {
				if err := q.Enqueue(ctx, Send{Batch: -i}); err != nil {
					return err
				}
			}
			_, err := db.Pool().Exec(ctx, "ANALYZE gosei_jobs")
			return err
		})
		claim := func(ctx context.Context, explain bool) error {
			return db.Tx(ctx, func(ctx context.Context) error {
				sql := jobqueue.ClaimDue
				if explain {
					sql = "EXPLAIN (ANALYZE, BUFFERS, COSTS OFF) " + sql
				}
				rows, err := db.Conn(ctx).Query(ctx, sql, time.Now(), []string{"campaigns.send"}, 10, []int64{120_000}, []int64{})
				if err != nil {
					return err
				}
				defer rows.Close()
				var plan strings.Builder
				for rows.Next() {
					if explain {
						var line string
						if err := rows.Scan(&line); err != nil {
							return err
						}
						plan.WriteString(line + "\n")
					}
				}
				if explain {
					b.Logf("the claim while the paused group is due:\n%s", plan.String())
				}
				if err := rows.Err(); err != nil {
					return err
				}
				return errors.New("roll back") // leave the jobs as they are
			})
		}
		rolledBack := func(err error) error {
			if err != nil && err.Error() == "roll back" {
				return nil
			}
			return err
		}
		measure("a claim of 10 jobs of an active group", func(ctx context.Context) error { return rolledBack(claim(ctx, false)) })
		b.ReportMetric(float64(measure("pause the group", func(ctx context.Context) error {
			return q.PauseGroup(ctx, "campaigns.mailing", "big")
		}).Microseconds()), "pause-µs")
		measure("progress of the paused group", func(ctx context.Context) error {
			c, err := q.Progress(ctx, "campaigns.mailing", "big")
			if err == nil && c.Paused != total {
				err = fmt.Errorf("progress %+v", c)
			}
			return err
		})
		measure("a claim of the 10 jobs behind the paused group", func(ctx context.Context) error { return rolledBack(claim(ctx, false)) })
		_ = db.Connected(context.Background(), func(ctx context.Context) error { return rolledBack(claim(ctx, true)) })
		b.ReportMetric(float64(measure("resume the group", func(ctx context.Context) error {
			return q.ResumeGroup(ctx, "campaigns.mailing", "big")
		}).Microseconds()), "resume-µs")
		measure("seal the group", func(ctx context.Context) error { return q.SealGroup(ctx, "campaigns.mailing", "big") })
		b.ReportMetric(float64(measure("cancel the group", func(ctx context.Context) error {
			return q.CancelGroup(ctx, "campaigns.mailing", "big")
		}).Microseconds()), "cancel-µs")

		// The sweep, by a running instance.
		began := time.Now()
		run := goseitest.New()
		db2 := data.New(cfg)
		q2 := jobqueue.New(db2, jobqueue.Config{PollInterval: 100 * time.Millisecond})
		run.Use(db2, handles(func(context.Context, Send) error { return nil }), q2)
		goseitest.Run(b, run)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		if err := q2.Wait(ctx); err != nil {
			b.Fatal(err)
		}
		cancel()
		b.Logf("%-55s %s", "the rows of the cancelled group moved, by one instance", time.Since(began))
		c, err := q2.Progress(context.Background(), "campaigns.mailing", "big")
		if err != nil || c != (jobs.Counts{Cancelled: total}) {
			b.Fatalf("progress %+v %v", c, err)
		}
	}
}
