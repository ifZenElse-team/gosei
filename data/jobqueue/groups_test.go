package jobqueue_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/datatest"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
	"github.com/ifzenelse-team/gosei/jobs"
	"github.com/ifzenelse-team/gosei/jobs/jobstest"
	"github.com/ifzenelse-team/gosei/logger"
)

// startSuite starts the queue for the behaviour every implementation has,
// on a database of its own.
func startSuite(t *testing.T, clock jobs.Clock, modules ...gosei.Module) jobstest.Implementation {
	cfg := jobqueue.Config{PollInterval: 100 * time.Millisecond, MinBackoff: time.Second, MaxBackoff: 10 * time.Minute}
	_, q := start(t, datatest.Config(t), cfg, []jobqueue.Option{jobqueue.WithClock(clock)}, modules...)
	return q
}

func TestFailures(t *testing.T) { jobstest.RunFailureTests(t, startSuite) }

func TestCancelByKey(t *testing.T) { jobstest.RunCancelTests(t, startSuite) }

func TestGroups(t *testing.T) { jobstest.RunGroupTests(t, startSuite) }

func TestDynamicSchedules(t *testing.T) { jobstest.RunScheduleTests(t, startSuite) }

const mailing = "campaigns.mailing"

// ends records the ends of groups a module handles.
type ends struct {
	mu  sync.Mutex
	got map[string][]jobs.GroupDone // by key
	ids map[string]int              // the job ID of each run → runs
}

func newEnds() *ends { return &ends{got: map[string][]jobs.GroupDone{}, ids: map[string]int{}} }

func (e *ends) handle(ctx context.Context, d jobs.GroupDone) error {
	info, _ := jobs.InfoFrom(ctx)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.got[d.Group.Key] = append(e.got[d.Group.Key], d)
	e.ids[info.ID]++
	return nil
}

func (e *ends) of(key string) []jobs.GroupDone {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]jobs.GroupDone(nil), e.got[key]...)
}

// mailer handles Send with handle and the end of mailings with e.
func mailer(handle func(context.Context, Send) error, e *ends, settings ...jobs.Setting) *worker {
	return &worker{"campaigns", func(r *jobs.Registry) {
		jobs.On(r, handle, settings...)
		jobs.OnGroupDone(r, mailing, e.handle)
	}}
}

// TestSteeringIsPartOfTheCallersTransaction pauses, seals and schedules
// in transactions that roll back and that commit, of db.Tx and of an
// executor as gormdb gives one.
func TestSteeringIsPartOfTheCallersTransaction(t *testing.T) {
	e := newEnds()
	db, q := start(t, datatest.Config(t), fast, nil, mailer(newRecord().handle, e))
	ctx := context.Background()
	state := func(key string) string {
		t.Helper()
		var s string
		err := db.Pool().QueryRow(ctx, `SELECT state FROM gosei_jobs_groups WHERE group_key = $1`, mailing+":"+key).Scan(&s)
		if errors.Is(err, pgx.ErrNoRows) {
			return "none"
		}
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	rollback := errors.New("roll back")
	err := db.Tx(ctx, func(ctx context.Context) error {
		if err := q.PauseGroup(ctx, mailing, "1"); err != nil {
			return err
		}
		if err := q.SealGroup(ctx, mailing, "1"); err != nil {
			return err
		}
		if err := q.Schedule(ctx, "campaigns.weekly-1", weeklySpec, "Europe/Moscow", Send{}); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if s := state("1"); s != "none" {
		t.Errorf("a rolled-back pause left the group %s", s)
	}
	if _, err := q.Scheduled(ctx, "campaigns.weekly-1"); !errors.Is(err, jobs.ErrNoSchedule) {
		t.Errorf("a rolled-back schedule: %v", err)
	}
	wait(t, q)
	if len(e.of("1")) != 0 {
		t.Error("a rolled-back seal ended the group")
	}

	if err := db.Tx(ctx, func(ctx context.Context) error {
		if err := q.PauseGroup(ctx, mailing, "1"); err != nil {
			return err
		}
		return q.Schedule(ctx, "campaigns.weekly-1", weeklySpec, "Europe/Moscow", Send{})
	}); err != nil {
		t.Fatal(err)
	}
	if s := state("1"); s != "paused" {
		t.Errorf("a committed pause: %s", s)
	}
	if info, err := q.Scheduled(ctx, "campaigns.weekly-1"); err != nil || !info.Dynamic {
		t.Errorf("a committed schedule: %+v %v", info, err)
	}

	// The executor of a transaction that is not db.Tx's, as gormdb hands
	// it over.
	tx, err := db.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gctx := db.WithTxExecutor(ctx, func(ctx context.Context, sql string, args ...any) error {
		_, err := tx.Exec(ctx, sql, args...)
		return err
	})
	if err := q.CancelGroup(gctx, mailing, "2"); err != nil {
		t.Fatal(err)
	}
	if err := q.SealGroup(gctx, mailing, "2"); err != nil {
		t.Fatal(err)
	}
	if s := state("2"); s != "none" {
		t.Errorf("before the commit: %s", s)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if s := state("2"); s != "cancelled" {
		t.Errorf("after the commit: %s", s)
	}
	wait(t, q)
	if got := e.of("2"); len(got) != 1 || got[0].Counts != (jobs.Counts{}) {
		t.Errorf("an empty group cancelled and sealed: %+v", got)
	}
}

// TestNoJobOfAPausedGroupIsClaimedAfterThePause pauses a group while four
// instances claim its jobs as fast as they can. In the transaction of the
// pause, after the row of the group is locked, it counts the attempts of
// the group's jobs: once the pause is committed no claim may add one.
func TestNoJobOfAPausedGroupIsClaimedAfterThePause(t *testing.T) {
	cfg := datatest.Config(t)
	var ran atomic.Int32
	handle := func(ctx context.Context, s Send) error {
		ran.Add(1)
		time.Sleep(time.Millisecond)
		return nil
	}
	var queues []*jobqueue.Queue
	var db *data.DB
	for range 4 {
		d, q := start(t, cfg, jobqueue.Config{Workers: 10, PollInterval: 50 * time.Millisecond}, nil, mailer(handle, newEnds()))
		queues, db = append(queues, q), d
	}
	ctx := context.Background()
	const n = 2000
	items := make([]jobs.Item, n)
	for i := range items {
		items[i] = jobs.Item{Job: Send{Batch: i}, Options: []jobs.Option{jobs.Group(mailing, "hot")}}
	}
	if err := queues[0].EnqueueMany(ctx, items); err != nil {
		t.Fatal(err)
	}
	for ran.Load() < 200 {
		time.Sleep(time.Millisecond)
	}
	var claimed int
	err := db.Tx(ctx, func(ctx context.Context) error {
		if err := queues[1].PauseGroup(ctx, mailing, "hot"); err != nil {
			return err
		}
		return db.Conn(ctx).QueryRow(ctx, `SELECT coalesce(sum(attempts), 0) FROM gosei_jobs WHERE group_key = $1`, mailing+":hot").Scan(&claimed)
	})
	if err != nil {
		t.Fatal(err)
	}
	wait(t, queues[0])
	time.Sleep(200 * time.Millisecond) // four instances keep looking
	after := count(t, db, `SELECT coalesce(sum(attempts), 0)::int FROM gosei_jobs WHERE group_key = $1`, mailing+":hot")
	if after != claimed {
		t.Fatalf("%d attempts when the pause was committed, %d after it", claimed, after)
	}
	if claimed == n {
		t.Fatal("every job ran before the pause: the test proves nothing")
	}
	c, err := queues[2].Progress(ctx, mailing, "hot")
	if err != nil || c.Paused != n-claimed || c.Done != claimed || c.Total() != n {
		t.Errorf("progress of the paused group: %+v %v (claimed %d)", c, err, claimed)
	}
	if err := queues[3].ResumeGroup(ctx, mailing, "hot"); err != nil {
		t.Fatal(err)
	}
	wait(t, queues[0])
	if c, _ := queues[0].Progress(ctx, mailing, "hot"); c != (jobs.Counts{Done: n}) {
		t.Errorf("after the resume: %+v", c)
	}
	if got := int(ran.Load()); got != n {
		t.Errorf("%d runs, want %d", got, n)
	}
	t.Logf("paused after %d of %d jobs were claimed", claimed, n)
}

// TestAGroupEndsOnceAcrossInstances runs a group on four instances: it is
// sealed while its jobs run, and ends exactly once, with the right counts.
func TestAGroupEndsOnceAcrossInstances(t *testing.T) {
	cfg := datatest.Config(t)
	e := newEnds()
	handle := func(ctx context.Context, s Send) error {
		if s.Batch%50 == 0 {
			return errors.New("bounced")
		}
		return nil
	}
	var queues []*jobqueue.Queue
	for range 4 {
		_, q := start(t, cfg, jobqueue.Config{Workers: 10, PollInterval: 50 * time.Millisecond, MaxAttempts: 1}, nil, mailer(handle, e))
		queues = append(queues, q)
	}
	ctx := context.Background()
	const groups, n = 5, 200
	for g := range groups {
		key := fmt.Sprint(g)
		for part := range 2 {
			items := make([]jobs.Item, 0, n/2)
			for i := part * n / 2; i < (part+1)*n/2; i++ {
				items = append(items, jobs.Item{Job: Send{Batch: i}, Options: []jobs.Option{jobs.Group(mailing, key)}})
			}
			if err := queues[(g+part)%4].EnqueueMany(ctx, items); err != nil {
				t.Fatal(err)
			}
		}
		if err := queues[g%4].SealGroup(ctx, mailing, key); err != nil {
			t.Fatal(err)
		}
	}
	waitParked(t, queues[0])
	for g := range groups {
		got := e.of(fmt.Sprint(g))
		if len(got) != 1 {
			t.Errorf("group %d ended %d times", g, len(got))
			continue
		}
		if got[0].Counts != (jobs.Counts{Done: n - n/50, Failed: n / 50}) {
			t.Errorf("group %d ended with %+v", g, got[0].Counts)
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	for id, runs := range e.ids {
		if runs != 1 {
			t.Errorf("the end %s ran %d times", id, runs)
		}
	}
}

// TestARetriedGroupEndsAgain parks a job of a sealed group, which ends the
// group; "jobs retry" opens it again, and it ends again.
func TestARetriedGroupEndsAgain(t *testing.T) {
	var broken atomic.Bool
	broken.Store(true)
	e := newEnds()
	_, q := start(t, datatest.Config(t), fast, nil, mailer(func(context.Context, Send) error {
		if broken.Load() {
			return errors.New("down")
		}
		return nil
	}, e))
	ctx := context.Background()
	if err := q.Enqueue(ctx, Send{}, jobs.Group(mailing, "r")); err != nil {
		t.Fatal(err)
	}
	if err := q.SealGroup(ctx, mailing, "r"); err != nil {
		t.Fatal(err)
	}
	waitParked(t, q)
	if got := e.of("r"); len(got) != 1 || got[0].Counts != (jobs.Counts{Failed: 1}) {
		t.Fatalf("after the job was parked: %+v", got)
	}
	broken.Store(false)
	if _, err := command(t, q, "retry"); err != nil {
		t.Fatal(err)
	}
	wait(t, q)
	if got := e.of("r"); len(got) != 2 || got[1].Counts != (jobs.Counts{Done: 1}) {
		t.Errorf("after the retry: %+v", got)
	}
}

// TestCancelAJobEndsItsGroup cancels the last waiting job of a sealed
// group by its ID.
func TestCancelAJobEndsItsGroup(t *testing.T) {
	e := newEnds()
	db, q := start(t, datatest.Config(t), fast, nil, mailer(newRecord().handle, e))
	ctx := context.Background()
	if err := q.Enqueue(ctx, Send{}, jobs.Group(mailing, "c"), jobs.After(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := q.SealGroup(ctx, mailing, "c"); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := db.Pool().QueryRow(ctx, `SELECT uid::text FROM gosei_jobs`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := command(t, q, "cancel", id); err != nil {
		t.Fatal(err)
	}
	wait(t, q)
	if got := e.of("c"); len(got) != 1 || got[0].Counts != (jobs.Counts{Cancelled: 1}) {
		t.Errorf("after the cancellation: %+v", got)
	}
}

// TestAGroupEndsAfterACrash kills a process in the middle of the last job
// of a sealed group, with SIGKILL; the next instance runs the job once its
// lease runs out, and the group ends once.
func TestAGroupEndsAfterACrash(t *testing.T) {
	if url := os.Getenv("JOBQUEUE_GROUP_CRASH_URL"); url != "" {
		crashingGroup(url)
		return
	}
	cfg := datatest.Config(t)
	child := exec.Command(os.Args[0], "-test.run=^TestAGroupEndsAfterACrash$")
	child.Env = append(os.Environ(), "JOBQUEUE_GROUP_CRASH_URL="+cfg.URL)
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	child.Stderr = os.Stderr
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(stdout)
	started := false
	for lines.Scan() {
		if lines.Text() == "running the last job" {
			started = true
			break
		}
	}
	if !started {
		_ = child.Process.Kill()
		t.Fatalf("the instance did not start the job: %v", lines.Err())
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = child.Wait()

	e := newEnds()
	got := newRecord()
	_, q := start(t, cfg, jobqueue.Config{PollInterval: 100 * time.Millisecond}, nil, mailer(got.handle, e, jobs.Timeout(250*time.Millisecond)))
	wait(t, q)
	if ends := e.of("crash"); len(ends) != 1 || ends[0].Counts != (jobs.Counts{Done: 3}) {
		t.Errorf("after the crash: %+v", ends)
	}
	if got.runs() != 1 {
		t.Errorf("%d jobs ran after the crash, want the interrupted one", got.runs())
	}
}

// crashingGroup is the process killed by the test above: it runs a sealed
// group of three jobs and blocks in the handler of the last.
func crashingGroup(url string) {
	db := data.New(data.Config{URL: url, Migrate: true})
	q := jobqueue.New(db, jobqueue.Config{Workers: 1, PollInterval: 100 * time.Millisecond})
	app := gosei.New(gosei.Config{Name: "crashing"}, gosei.WithLogger(logger.Discard()))
	app.Use(db, mailer(func(ctx context.Context, s Send) error {
		if s.Batch == 2 {
			fmt.Println("running the last job")
			select {} // until killed
		}
		return nil
	}, newEnds(), jobs.Timeout(250*time.Millisecond)), q)
	app.OnStart("enqueue", func(ctx context.Context) error {
		go func() {
			_ = db.Tx(context.Background(), func(ctx context.Context) error {
				items := make([]jobs.Item, 3)
				for i := range items {
					// Due one after another, so that the last runs last.
					items[i] = jobs.Item{Job: Send{Batch: i}, Options: []jobs.Option{
						jobs.Group(mailing, "crash"), jobs.After(time.Duration(i) * 100 * time.Millisecond)}}
				}
				if err := q.EnqueueMany(ctx, items); err != nil {
					return err
				}
				return q.SealGroup(ctx, mailing, "crash")
			})
		}()
		return nil
	})
	_ = app.Run(context.Background())
	os.Exit(1)
}

// TestDynamicSchedulesAcrossInstances runs four instances on one clock: a
// schedule one of them stores fires once per tick, in instances whose code
// does not declare it, and keeps firing after every instance restarted.
func TestDynamicSchedulesAcrossInstances(t *testing.T) {
	cfg := datatest.Config(t)
	clock := jobstest.NewClock(sunday)
	got := newRecord()
	var stops []func()
	var queues []*jobqueue.Queue
	var db *data.DB
	for range 4 {
		d, q, stop := instance(t, cfg, clock, newsletter(got, false))
		db, queues, stops = d, append(queues, q), append(stops, stop)
	}
	ctx := context.Background()
	if err := db.Tx(ctx, func(ctx context.Context) error {
		return queues[2].Schedule(ctx, "campaigns.n-7", weeklySpec, "Europe/Moscow", Send{Campaign: 7})
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		clock.Set(firstTick.Add(time.Duration(i) * week))
		wait(t, queues[i%4])
		if got.runs() != i+1 {
			t.Fatalf("after tick %d: %d runs", i+1, got.runs())
		}
	}
	for _, stop := range stops {
		stop()
	}
	// Down for two weeks: the latest missed tick, once.
	clock.Set(firstTick.Add(4*week + time.Hour))
	_, q, _ := instance(t, cfg, clock, newsletter(got, true))
	wait(t, q)
	if got.runs() != 4 {
		t.Fatalf("after the restart: %d runs, want 4", got.runs())
	}
	latest := false
	got.mu.Lock()
	for _, infos := range got.got {
		latest = latest || infos[0].RunAt.Equal(firstTick.Add(4*week))
	}
	got.mu.Unlock()
	if !latest {
		t.Error("the missed tick that ran is not the latest")
	}
	info, err := q.Scheduled(ctx, "campaigns.n-7")
	if err != nil || !info.Next.Equal(firstTick.Add(5*week)) || !info.Last.Equal(firstTick.Add(4*week)) {
		t.Errorf("Scheduled: %+v %v", info, err)
	}
	out, err := command(t, q, "status")
	if err != nil || !strings.Contains(out, "campaigns.n-7 (dynamic)  0 9 * * MON  Europe/Moscow  campaigns.send") || !strings.Contains(out, "newsletter:weekly ") {
		t.Errorf("status: %v\n%s", err, out)
	}
}

// TestTheCommandSteersGroups pauses, resumes and cancels a group from the
// command line and shows the groups that have not ended.
func TestTheCommandSteersGroups(t *testing.T) {
	db, q := start(t, datatest.Config(t), fast, nil, mailer(newRecord().handle, newEnds()))
	ctx := context.Background()
	for i := range 3 {
		if err := q.Enqueue(ctx, Send{Batch: i}, jobs.Group(mailing, "42"), jobs.After(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := command(t, q, "pause", "--group", "campaigns.mailing:42"); err != nil || out != "group campaigns.mailing:42 is paused\n" {
		t.Errorf("pause: %v %q", err, out)
	}
	out, err := command(t, q, "status")
	if err != nil || !strings.Contains(out, "GROUP                 STATE   SEALED          WAITING  PAUSED  RUNNING  FAILED  DONE  CANCELLED\n"+
		"campaigns.mailing:42  paused  no: never ends  0        3       0        0       0     0") {
		t.Errorf("status: %v\n%s", err, out)
	}
	if out, err := command(t, q, "resume", "--group", "campaigns.mailing:42"); err != nil || out != "group campaigns.mailing:42 is active\n" {
		t.Errorf("resume: %v %q", err, out)
	}
	if out, err := command(t, q, "cancel", "--group", "campaigns.mailing:42"); err != nil || out != "group campaigns.mailing:42 is cancelled\n" {
		t.Errorf("cancel: %v %q", err, out)
	}
	if out, err := command(t, q, "resume", "--group", "campaigns.mailing:42"); err != nil || !strings.Contains(out, "stays cancelled") {
		t.Errorf("resume a cancelled group: %v %q", err, out)
	}
	wait(t, q)
	if n := count(t, db, `SELECT count(*) FROM gosei_jobs WHERE state = 'cancelled'`); n != 3 {
		t.Errorf("%d jobs cancelled, want 3", n)
	}
	for _, args := range [][]string{
		{"pause"}, {"pause", "--group", "campaigns.mailing"}, {"pause", "--group", "Bad:1"}, {"resume", "--group"},
	} {
		if _, err := command(t, q, args...); err == nil {
			t.Errorf("%v: no error", args)
		}
	}
}
