package jobqueue_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
	"github.com/ifzenelse-team/gosei/goseitest"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/jobs/jobstest"
	"github.com/ifzenelse-team/gosei/logger"
)

// Send is the job of the tests.
type Send struct {
	Campaign int64
	Batch    int
}

func (Send) JobName() string { return "campaigns.send" }

// worker is a module that registers with the given function.
type worker struct {
	name     string
	register func(r *jobs.Registry)
}

func (m *worker) Name() string          { return m.name }
func (m *worker) Jobs(r *jobs.Registry) { m.register(r) }

// handles returns a module named campaigns that handles Send with handle.
func handles(handle func(ctx context.Context, s Send) error, settings ...jobs.Setting) *worker {
	return &worker{"campaigns", func(r *jobs.Registry) { jobs.On(r, handle, settings...) }}
}

// record collects what handlers got: job ID → the attempts that ran.
type record struct {
	mu      sync.Mutex
	got     map[string][]jobs.Info
	batches []int
}

// noJob is the ID of no job.
const noJob = "0d1f6a3c-7b2e-4c59-8a0d-5e9f3b7c1a24"

// isUUID reports whether id is a UUID, in lower case.
func isUUID(id string) bool {
	return regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`).MatchString(id)
}

func newRecord() *record { return &record{got: map[string][]jobs.Info{}} }

func (r *record) handle(ctx context.Context, s Send) error {
	info, _ := jobs.InfoFrom(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got[info.ID] = append(r.got[info.ID], info)
	r.batches = append(r.batches, s.Batch)
	return nil
}

func (r *record) sorted() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := append([]int(nil), r.batches...)
	slices.Sort(b)
	return b
}

func (r *record) runs() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.batches)
}

// fast is a configuration for tests: quick retries.
var fast = jobqueue.Config{PollInterval: 200 * time.Millisecond, MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond, MaxAttempts: 3}

// start runs an application of the database cfg, the modules and a
// queue, and returns the database and the queue.
func start(t testing.TB, dbCfg data.Config, cfg jobqueue.Config, opts []jobqueue.Option, modules ...gosei.Module) (*data.DB, *jobqueue.Queue) {
	t.Helper()
	if dbCfg.MaxConns == 0 {
		dbCfg.MaxConns = 4 // tests with several instances share the server with others
	}
	db := data.New(dbCfg)
	q := jobqueue.New(db, cfg, opts...)
	app := goseitest.New()
	app.Use(db).Use(modules...).Use(q)
	goseitest.Run(t, app)
	return db, q
}

func wait(t testing.TB, q *jobqueue.Queue) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := q.Wait(ctx); err != nil {
		t.Fatal(err)
	}
}

// waitParked is wait where something is parked; it returns what Wait says.
func waitParked(t testing.TB, q *jobqueue.Queue) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := q.Wait(ctx)
	if !errors.Is(err, jobs.ErrParked) {
		t.Fatalf("Wait with something parked: %v", err)
	}
	return err.Error()
}

func count(t testing.TB, db *data.DB, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := db.Pool().QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCommittedJobsRunRolledBackOnesDoNot(t *testing.T) {
	got := newRecord()
	db, q := start(t, datatest.Config(t), fast, nil, handles(got.handle))
	ctx := context.Background()
	if _, err := db.Pool().Exec(ctx, "CREATE TABLE campaigns (id bigint PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	launch := func(id int64, fail bool) error {
		return db.Tx(ctx, func(ctx context.Context) error {
			if _, err := db.Conn(ctx).Exec(ctx, "INSERT INTO campaigns VALUES ($1)", id); err != nil {
				return err
			}
			if err := q.Enqueue(ctx, Send{Campaign: id, Batch: int(id)}); err != nil {
				return err
			}
			if n := count(t, db, "SELECT count(*) FROM gosei_jobs WHERE (payload->>'Campaign')::bigint = $1", id); n != 0 {
				t.Error("the job is visible outside the transaction before it commits")
			}
			if fail {
				return errors.New("the campaign has no subscribers")
			}
			return nil
		})
	}
	if err := launch(1, false); err != nil {
		t.Fatal(err)
	}
	if err := launch(2, true); err == nil {
		t.Fatal("the transaction did not fail")
	}
	if err := launch(3, false); err != nil {
		t.Fatal(err)
	}
	wait(t, q)
	if b := got.sorted(); !slices.Equal(b, []int{1, 3}) {
		t.Errorf("ran %v; want 1 and 3, not the rolled back 2", b)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs"); n != 2 {
		t.Errorf("%d jobs stored, want 2", n)
	}
}

func TestTheHandlerGetsTheInfoAndTheRequestID(t *testing.T) {
	type seen struct {
		info      jobs.Info
		requestID string
		err       error
	}
	ch := make(chan seen, 1)
	_, q := start(t, datatest.Config(t), fast, nil, handles(func(ctx context.Context, s Send) error {
		info, _ := jobs.InfoFrom(ctx)
		ch <- seen{info, logger.RequestID(ctx), ctx.Err()}
		return nil
	}))
	ctx, cancel := context.WithCancel(logger.WithRequestID(context.Background(), "req-7"))
	if err := q.Enqueue(ctx, Send{Campaign: 1}, jobs.Group("campaigns.mailing", "campaign-1")); err != nil {
		t.Fatal(err)
	}
	cancel() // the request ends before the job runs
	s := <-ch
	if !isUUID(s.info.ID) || s.info.Kind != "campaigns.send" || s.info.Attempt != 1 || s.info.Group != (jobs.GroupID{Kind: "campaigns.mailing", Key: "campaign-1"}) ||
		s.info.RunAt.IsZero() || s.info.EnqueuedAt.IsZero() {
		t.Errorf("info %+v", s.info)
	}
	if s.requestID != "req-7" || s.err != nil {
		t.Errorf("request ID %q, context error %v", s.requestID, s.err)
	}
}

type unknownJob struct{}

func (unknownJob) JobName() string { return "billing.charge" }

type badName struct{}

func (badName) JobName() string { return "" }

func TestEnqueueRefusesWhatCannotRun(t *testing.T) {
	db, q := start(t, datatest.Config(t), fast, nil, handles(newRecord().handle))
	if err := q.Enqueue(context.Background(), unknownJob{}); err == nil || !strings.Contains(err.Error(), `no module handles "billing.charge"`) {
		t.Errorf("a kind nobody handles: %v", err)
	}
	if err := q.Enqueue(context.Background(), badName{}); err == nil || !strings.Contains(err.Error(), "lower-case words") {
		t.Errorf("a bad name: %v", err)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs"); n != 0 {
		t.Errorf("%d jobs stored", n)
	}
	if err := jobqueue.New(db, fast).Enqueue(context.Background(), Send{}); err == nil || !strings.Contains(err.Error(), "not part of the application") {
		t.Errorf("before Init: %v", err)
	}
}

func TestUniqueKey(t *testing.T) {
	got := newRecord()
	db, q := start(t, datatest.Config(t), fast, nil, handles(got.handle))
	ctx := context.Background()
	for range 3 {
		if err := q.Enqueue(ctx, Send{Campaign: 42}, jobs.Unique("campaign-42")); err != nil {
			t.Fatal(err)
		}
	}
	// In one transaction too.
	if err := db.Tx(ctx, func(ctx context.Context) error {
		for range 2 {
			if err := q.Enqueue(ctx, Send{Campaign: 42}, jobs.Unique("campaign-42")); err != nil {
				return err
			}
		}
		return q.Enqueue(ctx, Send{Campaign: 43}, jobs.Unique("campaign-43"))
	}); err != nil {
		t.Fatal(err)
	}
	wait(t, q)
	// Done but kept: the key still holds.
	if err := q.Enqueue(ctx, Send{Campaign: 42}, jobs.Unique("campaign-42")); err != nil {
		t.Fatal(err)
	}
	wait(t, q)
	if n := got.runs(); n != 2 {
		t.Errorf("%d runs, want one per key", n)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs"); n != 2 {
		t.Errorf("%d jobs stored", n)
	}
}

func TestRunAtAndDelaysFollowTheClock(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC)
	clock := jobstest.NewClock(t0)
	got := newRecord()
	_, q := start(t, datatest.Config(t), fast, []jobqueue.Option{jobqueue.WithClock(clock)}, handles(got.handle))
	ctx := context.Background()
	if err := q.Enqueue(ctx, Send{Batch: 1}, jobs.After(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(ctx, Send{Batch: 2}, jobs.At(t0.Add(2*time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(ctx, Send{Batch: 3}); err != nil {
		t.Fatal(err)
	}
	wait(t, q)
	if b := got.sorted(); !slices.Equal(b, []int{3}) {
		t.Fatalf("at once: %v", b)
	}
	clock.Advance(59 * time.Minute)
	wait(t, q)
	if b := got.sorted(); !slices.Equal(b, []int{3}) {
		t.Fatalf("a minute early: %v", b)
	}
	clock.Advance(time.Minute)
	wait(t, q)
	if b := got.sorted(); !slices.Equal(b, []int{1, 3}) {
		t.Fatalf("after an hour: %v", b)
	}
	clock.Advance(time.Hour)
	wait(t, q)
	if b := got.sorted(); !slices.Equal(b, []int{1, 2, 3}) {
		t.Fatalf("after two hours: %v", b)
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	for _, infos := range got.got {
		if infos[0].Attempt == 1 && infos[0].RunAt.Equal(t0.Add(time.Hour)) {
			return
		}
	}
	t.Errorf("no job ran with RunAt = t0 + 1h: %+v", got.got)
}

// command runs the jobs command and returns its output.
func command(t *testing.T, q *jobqueue.Queue, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := q.Commands()[0].Run(context.Background(), &out, args)
	return out.String(), err
}

func TestFailuresAreRetriedParkedAndRetriedOnRequest(t *testing.T) {
	var broken atomic.Bool
	broken.Store(true)
	var attempts atomic.Int32
	db, q := start(t, datatest.Config(t), fast, nil, handles(func(ctx context.Context, s Send) error {
		attempts.Add(1)
		if broken.Load() {
			return fmt.Errorf("the mail server is down\nsecond line")
		}
		return nil
	}))
	if err := q.Enqueue(context.Background(), Send{}, jobs.Group("campaigns.mailing", "g")); err != nil {
		t.Fatal(err)
	}
	waitParked(t, q) // returns when the job is parked
	if n := attempts.Load(); n != 3 {
		t.Errorf("%d attempts, want MaxAttempts = 3", n)
	}
	var id, state, lastErr string
	if err := db.Pool().QueryRow(context.Background(), "SELECT uid::text, state, last_error FROM gosei_jobs").Scan(&id, &state, &lastErr); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || lastErr != "the mail server is down" {
		t.Errorf("parked as %q with %q", state, lastErr)
	}
	if c, err := q.Progress(context.Background(), "campaigns.mailing", "g"); err != nil || c != (jobs.Counts{Failed: 1}) {
		t.Errorf("progress %+v %v", c, err)
	}

	out, err := command(t, q, "status")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"KIND            PENDING  RUNNING  RETRYING  FAILED  DONE\ncampaigns.send  0        0        0         1       0\n",
		"Jobs with errors, newest first:",
		id + "  campaigns.send  failed  3         -             the mail server is down",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("jobs status lacks %q:\n%s", want, out)
		}
	}

	time.Sleep(100 * time.Millisecond)
	if n := attempts.Load(); n != 3 {
		t.Errorf("a parked job was retried: %d attempts", n)
	}

	broken.Store(false)
	if _, err := command(t, q, "retry", "nobody.works"); err == nil || !strings.Contains(err.Error(), `no kind of job "nobody.works"`) {
		t.Errorf("retry of an unknown kind: %v", err)
	}
	out, err = command(t, q, "retry", "campaigns.send")
	if err != nil || out != "re-queued 1 failed job of campaigns.send\n" {
		t.Fatalf("retry: %v %q", err, out)
	}
	wait(t, q)
	if n := attempts.Load(); n != 4 {
		t.Errorf("%d attempts after the retry, want 4", n)
	}
	out, err = command(t, q, "status")
	if err != nil || !strings.Contains(out, "campaigns.send  0        0        0         0       1\n") || strings.Contains(out, "with errors") {
		t.Errorf("status after the retry: %v\n%s", err, out)
	}

	// retry <id>, and cancel.
	broken.Store(true)
	if err := q.Enqueue(context.Background(), Send{Batch: 2}); err != nil {
		t.Fatal(err)
	}
	waitParked(t, q)
	if err := db.Pool().QueryRow(context.Background(), "SELECT uid::text FROM gosei_jobs WHERE state = 'failed'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := command(t, q, "retry", noJob); err == nil || !strings.Contains(err.Error(), "job "+noJob+" is not failed") {
		t.Errorf("retry of a job that is not failed: %v", err)
	}
	broken.Store(false)
	out, err = command(t, q, "retry", strings.ToUpper(id)) // as some tools print it
	if err != nil || out != "re-queued job "+id+"\n" {
		t.Fatalf("retry <id>: %v %q", err, out)
	}
	wait(t, q)
	if _, err := command(t, q, "cancel", id); err == nil || !strings.Contains(err.Error(), "is already done") {
		t.Errorf("cancel of a done job: %v", err)
	}
}

func TestCancelAWaitingJob(t *testing.T) {
	got := newRecord()
	db, q := start(t, datatest.Config(t), fast, nil, handles(got.handle))
	if err := q.Enqueue(context.Background(), Send{Batch: 1}, jobs.After(time.Hour), jobs.Group("campaigns.mailing", "g")); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := db.Pool().QueryRow(context.Background(), "SELECT uid::text FROM gosei_jobs").Scan(&id); err != nil {
		t.Fatal(err)
	}
	out, err := command(t, q, "cancel", id)
	if err != nil || out != "cancelled job "+id+"\n" {
		t.Fatalf("cancel: %v %q", err, out)
	}
	if c, _ := q.Progress(context.Background(), "campaigns.mailing", "g"); c != (jobs.Counts{Cancelled: 1}) {
		t.Errorf("progress %+v", c)
	}
	if _, err := command(t, q, "cancel", id); err == nil || !strings.Contains(err.Error(), "is already cancelled") {
		t.Errorf("cancel twice: %v", err)
	}
	if _, err := command(t, q, "cancel", noJob); err == nil || !strings.Contains(err.Error(), "no job "+noJob) {
		t.Errorf("cancel of no job: %v", err)
	}
	for _, notAnID := range []string{"abc", "42"} {
		if _, err := command(t, q, "cancel", notAnID); err == nil || !strings.Contains(err.Error(), `"`+notAnID+`" is not the ID of a job`) {
			t.Errorf("cancel of a non-ID: %v", err)
		}
	}

	// A running job cannot be cancelled.
	started, release := make(chan string), make(chan struct{})
	db2, q2 := start(t, datatest.Config(t), fast, nil, handles(func(ctx context.Context, s Send) error {
		info, _ := jobs.InfoFrom(ctx)
		started <- info.ID
		<-release
		return nil
	}))
	_ = db2
	if err := q2.Enqueue(context.Background(), Send{}); err != nil {
		t.Fatal(err)
	}
	running := <-started
	if _, err := command(t, q2, "cancel", running); err == nil || !strings.Contains(err.Error(), "is running; a running job cannot be cancelled") {
		t.Errorf("cancel of a running job: %v", err)
	}
	close(release)
	wait(t, q2)
}

func TestAPanicIsAFailure(t *testing.T) {
	db, q := start(t, datatest.Config(t), jobqueue.Config{MaxAttempts: 1},
		nil, handles(func(context.Context, Send) error { panic("nil map") }))
	if err := q.Enqueue(context.Background(), Send{}); err != nil {
		t.Fatal(err)
	}
	waitParked(t, q)
	var lastErr string
	if err := db.Pool().QueryRow(context.Background(), "SELECT last_error FROM gosei_jobs WHERE state = 'failed'").Scan(&lastErr); err != nil {
		t.Fatal(err)
	}
	if lastErr != "panic: nil map" {
		t.Errorf("last error %q", lastErr)
	}
}

func TestTheKindSetsAttemptsAndTimeout(t *testing.T) {
	var attempts atomic.Int32
	db, q := start(t, datatest.Config(t), fast, nil, handles(func(ctx context.Context, s Send) error {
		attempts.Add(1)
		<-ctx.Done()
		return ctx.Err()
	}, jobs.MaxAttempts(2), jobs.Timeout(20*time.Millisecond)))
	if err := q.Enqueue(context.Background(), Send{}); err != nil {
		t.Fatal(err)
	}
	waitParked(t, q)
	if n := attempts.Load(); n != 2 {
		t.Errorf("%d attempts, want the kind's 2", n)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs WHERE state = 'failed' AND last_error = 'context deadline exceeded'"); n != 1 {
		t.Error("the job is not parked with the timeout as its error")
	}
}

func TestTheCommand(t *testing.T) {
	_, q := start(t, datatest.Config(t), fast, nil, handles(newRecord().handle))
	if out, err := command(t, q); err == nil || !strings.Contains(out, "Usage: jobs <action>") {
		t.Errorf("no action: %v\n%s", err, out)
	}
	if _, err := command(t, q, "replay"); err == nil || !strings.Contains(err.Error(), `unknown action "replay"`) {
		t.Errorf("unknown action: %v", err)
	}
	if _, err := command(t, q, "cancel"); err == nil || !strings.Contains(err.Error(), "name the job by its ID") {
		t.Errorf("cancel without an ID: %v", err)
	}
	out, err := command(t, q, "retry")
	if err != nil || out != "re-queued 0 failed jobs\n" {
		t.Errorf("retry with nothing failed: %v %q", err, out)
	}
	out, err = command(t, q, "status")
	if err != nil || out != "KIND            PENDING  RUNNING  RETRYING  FAILED  DONE\ncampaigns.send  0        0        0         0       0\n" {
		t.Errorf("status: %v\n%q", err, out)
	}
	if out, err := command(t, q, "-h"); err != nil || !strings.Contains(out, "cancel <id>") {
		t.Errorf("-h: %v\n%s", err, out)
	}
}

func TestTheCommandRunsWithoutStart(t *testing.T) {
	cfg := datatest.Config(t)
	start(t, cfg, fast, nil) // creates the tables

	db := data.New(cfg)
	q := jobqueue.New(db, jobqueue.Config{})
	var out bytes.Buffer
	app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&out))
	app.Use(db, &worker{"newsletter", func(r *jobs.Registry) {
		jobs.On(r, newRecord().handle)
		jobs.Every(r, "weekly", "0 9 * * MON", "Europe/Moscow", Send{})
	}}, q)
	if err := app.Execute(context.Background(), []string{"jobs", "status"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"campaigns.send  0", "Schedules:\nSCHEDULE           CRON         ZONE           JOB             NEXT RUN", "newsletter:weekly  0 9 * * MON  Europe/Moscow  campaigns.send  "} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("jobs status lacks %q:\n%s", want, out.String())
		}
	}
}

func TestJobsOfAnUnknownKindAreLeftAlone(t *testing.T) {
	cfg := datatest.Config(t)
	// A job of a kind the application no longer handles, enqueued by an
	// earlier version (as a command, which starts no workers).
	{
		db := data.New(cfg)
		q := jobqueue.New(db, fast)
		app := gosei.New(gosei.Config{Name: "test"}, gosei.WithLogger(logger.Discard()), gosei.WithStdout(&bytes.Buffer{}))
		app.Use(db, &worker{"billing", func(r *jobs.Registry) {
			jobs.On(r, func(context.Context, unknownJob) error { return nil })
		}}, q)
		if err := app.Execute(context.Background(), []string{"migrate", "up"}); err != nil {
			t.Fatal(err)
		}
		if err := db.Connected(context.Background(), func(ctx context.Context) error { return q.Enqueue(ctx, unknownJob{}) }); err != nil {
			t.Fatal(err)
		}
	}
	got := newRecord()
	db, q := start(t, cfg, fast, nil, handles(got.handle))
	if err := q.Enqueue(context.Background(), Send{Batch: 2}); err != nil {
		t.Fatal(err)
	}
	wait(t, q)
	if b := got.sorted(); !slices.Equal(b, []int{2}) {
		t.Errorf("ran %v", b)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs WHERE kind = 'billing.charge' AND state = 'pending' AND attempts = 0"); n != 1 {
		t.Errorf("the job of the unknown kind was touched")
	}
	out, err := command(t, q, "status")
	if err != nil || !strings.Contains(out, "billing.charge (not handled in this application)  1") ||
		!strings.Contains(out, "DELETE FROM gosei_jobs WHERE kind = '<kind>'") {
		t.Errorf("status: %v\n%s", err, out)
	}
}

func TestFinishedJobsAreDeletedAfterTheRetention(t *testing.T) {
	cfg := fast
	cfg.Retention = time.Millisecond
	cfg.MaxAttempts = 1
	db, q := start(t, datatest.Config(t), cfg, nil, handles(func(ctx context.Context, s Send) error {
		if s.Batch == 2 {
			return errors.New("refused")
		}
		return nil
	}))
	for i := range 3 {
		if err := q.Enqueue(context.Background(), Send{Batch: i}, jobs.Group("campaigns.mailing", "g"), jobs.Unique(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	// And one cancelled before it ran.
	if err := q.Enqueue(context.Background(), Send{Batch: 9}, jobs.Group("campaigns.mailing", "g"), jobs.After(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var later string
	if err := db.Pool().QueryRow(context.Background(), "SELECT uid::text FROM gosei_jobs WHERE payload->>'Batch' = '9'").Scan(&later); err != nil {
		t.Fatal(err)
	}
	if _, err := command(t, q, "cancel", later); err != nil {
		t.Fatal(err)
	}
	waitParked(t, q)
	// The queue prunes every second at this retention.
	deadline := time.Now().Add(15 * time.Second)
	for count(t, db, "SELECT count(*) FROM gosei_jobs") != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("after the retention: %d jobs; want the failed one", count(t, db, "SELECT count(*) FROM gosei_jobs"))
		}
		time.Sleep(50 * time.Millisecond)
	}
	if c, _ := q.Progress(context.Background(), "campaigns.mailing", "g"); c != (jobs.Counts{Failed: 1, Done: 2, Cancelled: 1}) {
		t.Errorf("progress after the retention: %+v; the progress of a group outlives its jobs", c)
	}
	// The key of a deleted job is free again.
	if err := q.Enqueue(context.Background(), Send{Batch: 0}, jobs.Unique("0")); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db, "SELECT count(*) FROM gosei_jobs WHERE unique_key = '0'"); n != 1 {
		t.Error("the key of a deleted job still holds")
	}
}

func TestProgressOfAGroup(t *testing.T) {
	release := make(chan struct{})
	db, q := start(t, datatest.Config(t), jobqueue.Config{Workers: 2, MaxAttempts: 1}, nil, handles(func(ctx context.Context, s Send) error {
		if s.Batch < 0 {
			return errors.New("bounced")
		}
		if s.Batch < 2 {
			<-release
		}
		return nil
	}))
	ctx := context.Background()
	err := db.Tx(ctx, func(ctx context.Context) error {
		for i := -1; i < 10; i++ {
			if err := q.Enqueue(ctx, Send{Campaign: 42, Batch: i}, jobs.Group("campaigns.mailing", "campaign-42")); err != nil {
				return err
			}
		}
		// Uncommitted, but this transaction sees them.
		c, err := q.Progress(ctx, "campaigns.mailing", "campaign-42")
		if err == nil && c.Total() != 11 {
			t.Errorf("in the transaction: %+v", c)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(ctx, Send{Campaign: 43}, jobs.Group("campaigns.mailing", "campaign-43")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		c, err := q.Progress(ctx, "campaigns.mailing", "campaign-42")
		if err != nil {
			t.Fatal(err)
		}
		if c.Running == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("progress: %+v", c)
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	waitParked(t, q)
	if c, _ := q.Progress(ctx, "campaigns.mailing", "campaign-42"); c != (jobs.Counts{Done: 10, Failed: 1}) {
		t.Errorf("progress at the end: %+v", c)
	}
	if c, _ := q.Progress(ctx, "campaigns.mailing", "nobody"); c.Total() != 0 {
		t.Errorf("an unknown group: %+v", c)
	}
}

// TestSeveralInstancesRunEachJobOnce runs four instances of an application
// on one database: without failures, every job runs exactly once.
func TestSeveralInstancesRunEachJobOnce(t *testing.T) {
	cfg := datatest.Config(t)
	got := newRecord()
	var queues []*jobqueue.Queue
	var by [4]atomic.Int32 // runs by instance
	for i := range 4 {
		// A short timeout: an outcome the database failed to record is
		// retried after a lease of 10s, not of 2m.
		_, q := start(t, cfg, jobqueue.Config{Workers: 4, PollInterval: 100 * time.Millisecond, Timeout: 5 * time.Second}, nil, handles(func(ctx context.Context, s Send) error {
			by[i].Add(1)
			return got.handle(ctx, s)
		}))
		queues = append(queues, q)
	}
	const n = 400
	var enqueuers sync.WaitGroup
	for i, q := range queues {
		enqueuers.Go(func() {
			for j := range n / len(queues) {
				if err := q.Enqueue(context.Background(), Send{Batch: i*1000 + j}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	enqueuers.Wait()
	wait(t, queues[0])

	got.mu.Lock()
	defer got.mu.Unlock()
	if len(got.got) != n {
		t.Errorf("%d jobs ran, want %d", len(got.got), n)
	}
	for id, infos := range got.got {
		if len(infos) != 1 {
			t.Errorf("job %s ran %d times", id, len(infos))
		}
	}
	working := 0
	for i := range by {
		if by[i].Load() > 0 {
			working++
		}
	}
	if working < 2 {
		t.Errorf("one instance did all the work: %v %v %v %v", by[0].Load(), by[1].Load(), by[2].Load(), by[3].Load())
	}
}

// TestTheConcurrencyLimitHoldsAcrossInstances runs three instances with
// ten workers each; the kind allows three jobs at once in all.
func TestTheConcurrencyLimitHoldsAcrossInstances(t *testing.T) {
	cfg := datatest.Config(t)
	var running, peak, done atomic.Int32
	release := make(chan struct{})
	handle := func(ctx context.Context, s Send) error {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if s.Batch < 3 {
			<-release // the first three hold their places
		} else {
			time.Sleep(5 * time.Millisecond)
		}
		running.Add(-1)
		done.Add(1)
		return nil
	}
	var queues []*jobqueue.Queue
	for range 3 {
		_, q := start(t, cfg, jobqueue.Config{Workers: 10, PollInterval: 50 * time.Millisecond}, nil, handles(handle, jobs.Concurrency(3)))
		queues = append(queues, q)
	}
	for i := range 3 {
		if err := queues[i].Enqueue(context.Background(), Send{Batch: i}); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(10 * time.Second)
	for running.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("%d jobs running, want 3", running.Load())
		}
		time.Sleep(time.Millisecond)
	}
	const n = 60
	for i := 3; i < n; i++ {
		if err := queues[i%3].Enqueue(context.Background(), Send{Batch: i}); err != nil {
			t.Fatal(err)
		}
	}
	// Three instances look every 50ms and are woken by every enqueue:
	// none starts a fourth job while three hold their places.
	time.Sleep(200 * time.Millisecond)
	if r := running.Load(); r != 3 || done.Load() != 0 {
		t.Fatalf("%d running and %d done while the limit was taken", r, done.Load())
	}
	started := time.Now()
	close(release)
	wait(t, queues[0])
	elapsed := time.Since(started)
	if d := done.Load(); d != n {
		t.Errorf("%d jobs done, want %d", d, n)
	}
	if p := peak.Load(); p != 3 {
		t.Errorf("at most %d jobs ran at once, want the limit, 3", p)
	}
	// A finished job wakes the other instances, so the rest does not wait
	// for poll intervals.
	if elapsed > 10*time.Second {
		t.Errorf("57 jobs took %s", elapsed)
	}
	t.Logf("57 jobs of 5ms, 3 at a time, on 3 instances: %s", elapsed)
}

// TestTheRateLimitHoldsAcrossInstances runs four instances on one clock,
// moved by hand; the kind allows ten jobs to start in any minute. Each
// minute, exactly ten of the jobs run, whichever instances claim them.
func TestTheRateLimitHoldsAcrossInstances(t *testing.T) {
	cfg := datatest.Config(t)
	clock := jobstest.NewClock(time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC))
	var ran atomic.Int32
	handle := func(ctx context.Context, s Send) error { ran.Add(1); return nil }
	var queues []*jobqueue.Queue
	for range 4 {
		_, q := start(t, cfg, jobqueue.Config{Workers: 8, PollInterval: 50 * time.Millisecond},
			[]jobqueue.Option{jobqueue.WithClock(clock)}, handles(handle, jobs.Rate(10, time.Minute)))
		queues = append(queues, q)
	}
	for i := range 35 {
		if err := queues[i%4].Enqueue(context.Background(), Send{Batch: i}, jobs.Group("campaigns.mailing", "g")); err != nil {
			t.Fatal(err)
		}
	}
	settled := func(want int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			c, err := queues[0].Progress(context.Background(), "campaigns.mailing", "g")
			if err != nil {
				t.Fatal(err)
			}
			if c.Done == want && c.Running == 0 {
				break
			}
			if c.Done > want || time.Now().After(deadline) {
				t.Fatalf("%d jobs done, want %d", c.Done, want)
			}
			time.Sleep(5 * time.Millisecond)
		}
		// Four instances keep looking (every 50ms, and woken by each
		// other): nothing else starts while the clock stands still.
		time.Sleep(150 * time.Millisecond)
		if n := ran.Load(); int(n) != want {
			t.Fatalf("%d jobs ran, want %d", n, want)
		}
	}
	settled(10)
	clock.Advance(59 * time.Second)
	settled(10)
	clock.Advance(time.Second)
	settled(20)
	clock.Advance(time.Minute)
	settled(30)
	clock.Advance(time.Minute)
	settled(35)
}

// TestTheRateLimitOnTheSystemClock runs four instances on the system
// clock; the kind allows ten jobs to start in any 300ms. The limit counts
// claims, which the test cannot see, so it checks the time all the jobs
// take and only reports the most handlers that started within one period.
func TestTheRateLimitOnTheSystemClock(t *testing.T) {
	cfg := datatest.Config(t)
	const limit, per = 10, 300 * time.Millisecond
	var mu sync.Mutex
	var starts []time.Time
	handle := func(ctx context.Context, s Send) error {
		mu.Lock()
		starts = append(starts, time.Now())
		mu.Unlock()
		return nil
	}
	var queues []*jobqueue.Queue
	for range 4 {
		_, q := start(t, cfg, jobqueue.Config{Workers: 8, PollInterval: time.Second}, nil, handles(handle, jobs.Rate(limit, per)))
		queues = append(queues, q)
	}
	const n = 45
	begun := time.Now()
	for i := range n {
		if err := queues[i%4].Enqueue(context.Background(), Send{Batch: i}); err != nil {
			t.Fatal(err)
		}
	}
	wait(t, queues[0])
	elapsed := time.Since(begun)
	mu.Lock()
	defer mu.Unlock()
	if len(starts) != n {
		t.Fatalf("%d jobs ran, want %d", len(starts), n)
	}
	// 45 jobs at 10 per 300ms need at least four full periods after the
	// first ten.
	if elapsed < 4*per {
		t.Errorf("45 jobs ran in %s: the rate was not applied", elapsed)
	}
	if elapsed > 4*per+5*time.Second {
		t.Errorf("45 jobs took %s: far slower than the rate allows", elapsed)
	}
	slices.SortFunc(starts, func(a, b time.Time) int { return a.Compare(b) })
	most := 0
	for i := range starts {
		in := 0
		for j := i; j < len(starts) && starts[j].Sub(starts[i]) < per; j++ {
			in++
		}
		most = max(most, in)
	}
	t.Logf("45 jobs at %d per %s on 4 instances: %s; at most %d handlers started within %s", limit, per, elapsed, most, per)
}

// TestAJobInterruptedByACrashRunsAgain kills a process in the middle of a
// job, with SIGKILL: nothing of it is recorded, and the next instance runs
// the job once its lease runs out, and logs that it took it back.
func TestAJobInterruptedByACrashRunsAgain(t *testing.T) {
	if goseitest.IsChild(t) {
		crashingInstance(os.Getenv("JOBQUEUE_CRASH_URL"))
		return
	}
	cfg := datatest.Config(t)
	child := goseitest.Child(t, t.Name(), "JOBQUEUE_CRASH_URL="+cfg.URL)
	jobID := strings.TrimPrefix(child.WaitFor(t, "running ", 60*time.Second), "running ")
	child.Kill() // SIGKILL: no shutdown at all

	got := newRecord()
	db := data.New(cfg)
	q := jobqueue.New(db, jobqueue.Config{PollInterval: 100 * time.Millisecond})
	app := goseitest.New()
	app.Use(db, handles(got.handle, jobs.Timeout(250*time.Millisecond)), q)
	goseitest.Run(t, app)
	wait(t, q)
	got.mu.Lock()
	defer got.mu.Unlock()
	infos := got.got[jobID]
	if len(got.got) != 1 || len(infos) != 1 || infos[0].Attempt != 2 {
		t.Errorf("after the crash: %+v", got.got)
	}
	var reclaimed []string
	for _, line := range goseitest.Logs(app, "") {
		if strings.Contains(line, "msg=jobs.reclaimed") {
			reclaimed = append(reclaimed, line)
		}
	}
	if len(reclaimed) != 1 || !strings.Contains(reclaimed[0], "kind=campaigns.send job_id="+jobID+" attempt=2 lease_ended=") {
		t.Errorf("the job taken back is not logged as such: %q", reclaimed)
	}
}

// crashingInstance is the process killed by the test above: it enqueues a
// job and blocks in its handler.
func crashingInstance(url string) {
	db := data.New(data.Config{URL: url, Migrate: true})
	q := jobqueue.New(db, jobqueue.Config{Workers: 1, PollInterval: 100 * time.Millisecond})
	app := gosei.New(gosei.Config{Name: "crashing"}, gosei.WithLogger(logger.Discard()))
	app.Use(db, handles(func(ctx context.Context, s Send) error {
		info, _ := jobs.InfoFrom(ctx)
		fmt.Printf("running %s\n", info.ID)
		select {} // until killed
	}, jobs.Timeout(250*time.Millisecond)), q)
	app.OnStart("enqueue", func(ctx context.Context) error {
		go func() { _ = q.Enqueue(context.Background(), Send{Campaign: 1}) }()
		return nil
	})
	_ = app.Run(context.Background())
}

// TestAJobCutByTheShutdownIsReleased stops the queue while two jobs run:
// one finishes before the deadline and is recorded as done; the other
// ignores its cancelled context, is abandoned at the deadline and given
// back — the attempt not counted, due at once on the clock of the queue —
// before Stop returns, so that another instance runs it now, not after the
// lease. The deadline is a context the test ends: nothing depends on how
// fast the machine is.
func TestAJobCutByTheShutdownIsReleased(t *testing.T) {
	cfg := datatest.Config(t)
	cfg.MaxConns = 4
	clock := jobstest.NewClock(time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC))
	taken := make(chan int, 2)
	release, never := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(never) })
	// A lease of two hours on the clock, which the other instance must not wait for.
	db, q := start(t, cfg, jobqueue.Config{Workers: 2}, []jobqueue.Option{jobqueue.WithClock(clock)}, handles(func(ctx context.Context, s Send) error {
		taken <- s.Batch
		if s.Batch == 1 {
			<-release // finishes during the stop
			return nil
		}
		<-never // deaf to the cancellation
		return nil
	}, jobs.Timeout(time.Hour)))
	for _, b := range []int{1, 2} {
		if err := q.Enqueue(context.Background(), Send{Batch: b}); err != nil {
			t.Fatal(err)
		}
	}
	<-taken
	<-taken
	deadline, cut := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- q.Stop(deadline) }()
	close(release)
	for count(t, db, "SELECT count(*) FROM gosei_jobs WHERE state = 'done'") != 1 {
		time.Sleep(10 * time.Millisecond) // until the first job is recorded
	}
	cut()
	if err := <-stopped; err == nil || !strings.Contains(err.Error(), "1 released") {
		t.Errorf("the stop returned %v; want the job cut and released", err)
	}
	var attempts int
	var due bool
	if err := db.Pool().QueryRow(context.Background(), "SELECT attempts, run_at <= $1 FROM gosei_jobs WHERE state = 'pending'", clock.Now()).
		Scan(&attempts, &due); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 || !due {
		t.Errorf("after the stop: %d attempts, due %v; want the attempt given back and the job due", attempts, due)
	}

	got := newRecord()
	_, q2 := start(t, cfg, jobqueue.Config{PollInterval: time.Hour}, []jobqueue.Option{jobqueue.WithClock(clock)}, handles(got.handle))
	wait(t, q2)
	got.mu.Lock()
	defer got.mu.Unlock()
	if len(got.got) != 1 {
		t.Fatalf("the other instance ran %+v; want the released job only", got.got)
	}
	for _, infos := range got.got {
		if len(infos) != 1 || infos[0].Attempt != 1 {
			t.Errorf("the released job ran as %+v; want its first attempt", infos)
		}
	}
}

// TestAnIdleQueueStopsAfterItsDeadline: a deadline already over when an
// instance holding nothing stops interrupts nothing — no error, nothing
// reported as cut.
func TestAnIdleQueueStopsAfterItsDeadline(t *testing.T) {
	_, q := start(t, datatest.Config(t), fast, nil, handles(func(context.Context, Send) error { return nil }))
	if err := q.Enqueue(context.Background(), Send{Batch: 1}); err != nil {
		t.Fatal(err)
	}
	wait(t, q) // done: nothing in hand
	deadline, cancel := context.WithCancel(context.Background())
	cancel()
	if err := q.Stop(deadline); err != nil {
		t.Errorf("an idle queue failed to stop: %v", err)
	}
}
