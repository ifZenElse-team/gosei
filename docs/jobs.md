# Jobs

A request that has to do slow work, or work that may fail and must be
retried — send campaign 42 to 200 000 subscribers, build the weekly
newsletter, call a payment provider — does not do it itself. It hands the
work to the background as **jobs**: the job is stored, the request
answers, and workers run the job, retry it when it fails, and keep it
across restarts and instances.

Package `github.com/ifzenelse-team/gosei/jobs` (the core) holds the model,
the cron syntax and an in-memory runner; package
`github.com/ifzenelse-team/gosei/data/jobqueue` holds the durable queue on
PostgreSQL. [Modules and their
boundaries](modules.md#reacting-to-another-module-events) has a complete
example in which an event handler enqueues a job.

## Event or job?

| | Publish an event | Enqueue a job |
|---|---|---|
| Says | something happened | this must be done |
| Who decides what follows | each subscriber | whoever enqueues |
| Handlers | any number, each subscriber its own | exactly one, in the module that executes the job |
| Dependency | subscriber → publisher | whoever enqueues → the module that executes |
| Timing | as soon as possible | now, at a given time, or on a schedule |
| Limits | none | attempts, timeout, concurrency, rate |

They compose. An event handler that has slow work to do enqueues a job in
its own transaction; a job that changes something publishes an event in
its transaction. With the outbox and the queue both on the database, each
step is committed with what caused it, or not at all.

## Declaring a job

A job is a Go value type with a stable name, declared by the module that
executes it, where its handler is. A job only the module enqueues is
unexported (`type send struct`); one other modules enqueue is part of the
contract, declared in `api.go`:

```go
// internal/campaigns/api.go — a job is a plain type; its handlers use "github.com/ifzenelse-team/gosei/jobs"

// Send sends one batch of a campaign.
type Send struct {
	Campaign int64 `json:"campaign"`
	Batch    int   `json:"batch"`
}

// JobName implements jobs.Job. The name is stored with every job: never
// change it.
func (Send) JobName() string { return "campaigns.send" }
```

- **The name is what counts**, not the Go type: it is stored with the job
  and matched against the handlers. A name is lower-case words separated
  by dots, the module first.
- **It carries IDs**, not whole objects: the handler loads what it needs.
  It is encoded to JSON.
- **It only ever gains fields.** A stored job is decoded by the code of a
  later version — a job enqueued before a deployment runs after it.

## Handling jobs

The module that executes a job implements `jobs.Worker` and registers a
typed handler with `jobs.On`, with the settings of the kind:

```go
// Jobs implements jobs.Worker: the jobs the module executes.
func (m *Module) Jobs(r *jobs.Registry) {
	jobs.On(r, m.service.send,
		jobs.Rate(100, time.Second), // the mail provider's limit
		jobs.Concurrency(8),
		jobs.MaxAttempts(5),
		jobs.Timeout(2*time.Minute),
	)
	jobs.Every(r, "weekly", "0 9 * * MON", "Europe/Moscow", Weekly{})
}
```

| Setting | Default | |
|---|---|---|
| `jobs.MaxAttempts(n)` | `JOBS__MAX_ATTEMPTS` | attempts before the job is parked as failed |
| `jobs.Timeout(d)` | `JOBS__TIMEOUT` | time given to one attempt; its context is cancelled after it |
| `jobs.Concurrency(n)` | no limit | at most n jobs of the kind run at once, across all instances |
| `jobs.Rate(n, per)` | no limit | at most n jobs of the kind start in any period of length `per`, across all instances |

**What a rate counts.** The limit is applied when a worker claims a job;
the handler starts right after the claim — within milliseconds, more on a
loaded machine. So the start times of the handlers, and what reaches the
service the limit protects, can bunch slightly: in a window of length
`per`, a few more than `n` handlers may start when the claims at the two
ends of the window were followed by different delays (the queue's own test
saw 11 and 12 starts in a 300 ms window with `jobs.Rate(10, 300*time.Millisecond)`
on four instances). Against a provider that counts strictly at its side,
set the rate a little below its limit. A test of the rate counts claims
with a `jobstest.Clock` (see [Testing](#testing)), not handler start times
on the system clock.

A kind of job has **one handler in the application**. A second `jobs.On`
for the same name — in the same module or another — a pointer type, an
invalid name or an invalid setting fail the start of the application with
an error that says which.

The handler gets a context of its own, not the one of the request that
enqueued the job. It carries:

- the request, trace and user IDs of whoever enqueued, for the logs. The
  handler runs as the system: its context has **no identity**
  (`auth.From` is empty), even when a signed-in user enqueued the job — a
  scheduled tick has nobody behind it at all. A handler that must act for
  a user takes the user ID from the arguments of the job, and checks what
  that user may do itself (see [Authentication](auth.md#the-model));
- `jobs.InfoFrom(ctx)`: the job ID, the kind, the attempt (1, 2, …), the
  group, when the job was due (`RunAt` — for a schedule, the tick) and
  when it was enqueued;
- the deadline of the timeout.

A handler that returns an error, or panics, has failed; it is retried
after a backoff that doubles from `JOBS__MIN_BACKOFF` up to
`JOBS__MAX_BACKOFF`, with jitter (a random wait between half of it and all
of it), and parked after its last attempt.

### Permanent failures

Some failures stay what they are however often the work is tried. A handler
says so with `gosei.Permanent`, and the job is **parked at once**, with the
error as its reason, instead of after ten attempts and several minutes:

```go
func (s *service) remind(ctx context.Context, j Remind) error {
	order, err := s.repo.get(ctx, j.Order)
	if errors.Is(err, errNotFound) {
		return gosei.Permanent(fmt.Errorf("remind of order %s: %w", j.Order, err))
	}
	…
}
```

It is for work a person should look at. Work that is simply no longer
wanted is done: return `nil`.

- The error keeps its text and its chain; wrapping it keeps the mark.
- Errors that say so themselves, with a method `Permanent() bool`, need no
  mark: an answer of another service that refuses the call for good
  ([Errors of a call](httpclient.md#errors-of-a-call)), a payload that does
  not decode into the type of the job.
- `gosei.Retryable(err)` takes it back: the outermost word counts.
- Several failures returned as one — `errors.Join`, `fmt.Errorf` with more
  than one `%w` — are permanent only when **every** one of them is, in
  whatever order: a refused call next to one that may succeed is tried
  again. An error that says nothing counts as one that may succeed, a
  sentinel joined for its name too
  (`fmt.Errorf("%w: %w", errNotSent, err)`). `gosei.Permanent` or
  `gosei.Retryable` around the whole decides for all of it.
- `jobs status` shows such a job as failed, after whatever attempt, its
  error starting with `permanent:`; `jobs.parked` in the log has
  `permanent=true`. `jobs retry` runs it again.

The outbox does the same with the handler of an event.

### Idempotency

A job runs **at least once**. After a crash, a lost connection or a
handler that outlived its lease, a job that has already done its work runs
again. Handlers must be idempotent: running a job twice must have the
effect of running it once.

The job ID, the same on every attempt, is the key. It is a UUID, a
string like the ID of an event (`events.DeliveryFrom(ctx).ID`), so one
`uuid` column records what was done for jobs and events alike. Store it
with the effect, under a unique constraint, in the same transaction:

```go
func (s *service) send(ctx context.Context, j campaigns.Send) error {
	info, _ := jobs.InfoFrom(ctx)
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		done, err := s.repo.markBatchSent(ctx, info.ID) // INSERT … ON CONFLICT DO NOTHING
		if err != nil || done {
			return err
		}
		return s.mailer.SendBatch(ctx, j.Campaign, j.Batch)
	})
}
```

When the effect is outside your database — a mail provider — pass a key
derived from the job to the provider as its idempotency key when it
accepts one, so that a second attempt is not a second e-mail: the job ID
when the job makes one call, the job ID and what tells the calls apart
(the recipient) when it makes several. The job ID is unique beyond your
database — after a `gosei db reset`, in another environment — so a
provider shared by staging and production does not take one job for
another.

## Enqueueing

A module takes a `jobs.Enqueuer` in its constructor, like any dependency,
and enqueues:

```go
err := queue.Enqueue(ctx, campaigns.Send{Campaign: 42, Batch: 7},
	jobs.Group("campaigns.mailing", "42"),
)
```

| Option | |
|---|---|
| `jobs.After(d)` | the job is due d after it is enqueued |
| `jobs.At(t)` | the job is due at t ("send at 09:00 on Monday"); a time in the past means now |
| `jobs.Unique(key)` | a job of the same kind with the same key is not enqueued again while the first one is kept; [cancels it](#cancelling-a-job-by-its-key) while it waits |
| `jobs.Group(kind, key)` | the job belongs to the group `key` of the kind of groups `kind` — the messages of one campaign — which can be steered, report its progress and tell when it is done ([Groups](#groups)) |

`Enqueue` returns once the job is stored (or queued), not when it has
run. It fails when the job has an invalid name, does not encode to JSON,
is of a kind no module of the application handles, or names an invalid
group.

**Enqueue in the transaction of the change.** With the durable queue,
`Enqueue` writes into the transaction the context carries — of `db.Tx`,
or of `orm.Tx` in a GORM project — so the job is committed with the
change or not at all:

```go
func (s *service) start(ctx context.Context, id int64) error {
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.markStarted(ctx, id); err != nil {
			return err
		}
		return s.queue.Enqueue(ctx, Prepare{Campaign: id}, jobs.Unique(fmt.Sprint("campaign-", id)))
	})
}
```

Without a transaction in the context, it is stored at once.

**Uniqueness.** The key holds per kind, for as long as a job with it is
in the table: waiting, running, failed, or done and not yet deleted by
the retention (`JOBS__RETENTION`). A second `Enqueue` with the key does
nothing and is not an error. Use it for "the same logical work": the
campaign that is started, the event that asked for the work
(`jobs.Unique(events.DeliveryFrom(ctx).ID)`), the tick of a schedule.

### Cancelling a job by its key

A job enqueued for later is often pointless by then: the order that was to
expire is paid. Give it a key, and cancel it in the transaction that makes
it pointless, with `Cancel` of `jobs.Canceler` — which the durable queue and
the runner both have:

```go
// queue is what the module needs of the queue of jobs.
type queue interface {
	jobs.Enqueuer
	jobs.Canceler
}

// The order expires in an hour …
err := s.queue.Enqueue(ctx, Expire{Order: id}, jobs.After(time.Hour), jobs.Unique(id.String()))

// … unless it is paid.
err := s.tx.Tx(ctx, func(ctx context.Context) error {
	if err := s.repo.markPaid(ctx, id); err != nil {
		return err
	}
	return s.queue.Cancel(ctx, Expire{}.JobName(), id.String())
})
```

- It cancels the job that **waits** — for its time, a worker, a retry, in a
  paused group — for good. One that is running finishes its attempt, so the
  handler still checks that the work is wanted; one that is done or parked
  stays.
- The key is **free again**: a job enqueued with it afterwards is a new one,
  in the same transaction too. That is how a job is moved to another time.
- No job waiting under the key is not an error. A kind no module handles is.
- `Progress` counts it as `Cancelled`, and a sealed group ends when it was
  the last.

### Splitting large work

Sending a campaign to 200 000 subscribers is not one job — a job that
fails at subscriber 150 000 would start again from the first. Split it:

1. the request marks the campaign as started and enqueues one job,
   `campaigns.prepare`, in the same transaction;
2. `campaigns.prepare` enqueues one `campaigns.send` per batch of, say,
   500 subscribers, all with `jobs.Group("campaigns.mailing", "42")`, with
   `EnqueueMany` (`jobs.Unique` per batch makes a retry of the preparation
   harmless), and **seals the group** after the last batch
   (`SealGroup`, [below](#the-end-of-a-group));
3. each `campaigns.send` sends its batch, under the rate limit of the
   provider, and is retried alone when it fails;
4. when the group is sealed and its last job is final, the handler the
   module registered with `jobs.OnGroupDone` marks the campaign sent.

`EnqueueMany` enqueues many jobs as `Enqueue` would each, with options per
job, in the order given — **one statement**, in the transaction the
context carries, all of them or none:

```go
func (s *service) prepare(ctx context.Context, p Prepare) error {
	batches, err := s.repo.batches(ctx, p.Campaign, 500)
	if err != nil {
		return err
	}
	key := fmt.Sprint(p.Campaign)
	items := make([]jobs.Item, 0, len(batches))
	for i := range batches {
		items = append(items, jobs.Item{
			Job:     Send{Campaign: p.Campaign, Batch: i},
			Options: []jobs.Option{jobs.Group(Mailings, key), jobs.Unique(fmt.Sprintf("campaign-%s-%d", key, i))},
		})
	}
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.queue.EnqueueMany(ctx, items); err != nil {
			return err
		}
		return s.queue.SealGroup(ctx, Mailings, key) // every job of the group is enqueued
	})
}
```

- It fails, enqueueing nothing, when one of the jobs would fail
  `Enqueue`; the error names the item (`item 3: …`).
- A `jobs.Unique` key holds as with `Enqueue`: of the items that share
  one, and against the jobs kept in the table, the first is enqueued.
- With the durable queue it is one round trip whatever the number of jobs,
  where `Enqueue` in a loop is one per job (see the numbers below). The
  in-memory runner queues them under one lock.

## Groups

A group is the set of jobs enqueued with one `jobs.Group(kind, key)`: the
messages of campaign 42 are `jobs.Group("campaigns.mailing", "42")`.

- **The kind is a namespace.** It is named like a job — lower-case words
  separated by dots, the module that owns the groups first — so two
  modules cannot meet in one group by accident, and the end of a group
  goes to the module that registered the handler for its kind. Keep the
  kind as a constant next to the code that enqueues
  (`const Mailings = "campaigns.mailing"`).
- **The key** is any non-empty string, usually the ID of what the jobs
  work for. `jobs status` shows a group as `campaigns.mailing:42`.
- **The jobs of a group may be of any kinds**, executed by any modules: a
  campaign puts the `delivery.send` jobs of the delivery module into its
  own group, and steers them as its own.

Three interfaces, implemented by both the runner and the durable queue,
work on groups; a module takes what it uses in its constructor:

| Interface | Methods | For |
|---|---|---|
| `jobs.Tracker` | `Progress(ctx, kind, key)` | how far a group has come |
| `jobs.Groups` | `PauseGroup`, `ResumeGroup`, `CancelGroup`, `SealGroup` (each `(ctx, kind, key)`) | steering it while it runs, and saying that it is complete |
| — | `jobs.OnGroupDone(r, kind, handler)` in `Jobs` | reacting when one is done |

```go
// Queue is what the campaigns module needs of the queue.
type Queue interface {
	jobs.Enqueuer
	jobs.Tracker
	jobs.Groups
}
```

### Progress

```go
c, err := tracker.Progress(ctx, "campaigns.mailing", "42")
// c.Done = 120000, c.Total() = 200000: "sent 120 000 of 200 000"
```

`jobs.Counts` has `Pending` (waiting for its first attempt, perhaps for a
later time), `Paused` (waiting in a paused group, for a first attempt or a
retry), `Running`, `Retrying`, `Failed` (parked), `Done` and `Cancelled`.
Every job is in exactly one of them, so `Total()` stays the number of jobs
enqueued through a pause, a resume, a cancellation and the retention;
`Final()` is `Done + Failed + Cancelled`. A finished job stays counted
after the retention deleted it: a group that was "5 000 of 5 000" a week
ago still is. The durable queue keeps the counts of deleted jobs in the
row of the group in `gosei_jobs_groups`, kept until deleted by hand; the
in-memory runner keeps them for as long as the process runs. A group
nobody enqueued into counts zero everywhere — tell "unknown" from "empty"
in your own data.

The progress counts jobs, not work: it is the queue's view, not a report.
What each job did — 4 980 sent, 20 bounced, and why — is business data,
stored by the handlers in the module's own tables.

### Steering a group

```go
func (s *service) pause(ctx context.Context, id uuid.UUID) error {
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.setState(ctx, id, StatePaused); err != nil {
			return err
		}
		return s.queue.PauseGroup(ctx, Mailings, id.String())
	})
}
```

- **In the transaction of the caller.** With the durable queue every
  method writes into the transaction the context carries (`db.Tx`, or
  `orm.Tx` with GORM), so the campaign and its group change together or
  not at all — one transaction where a module owns the group, even when
  the jobs are another module's (see [a state change across two
  modules](modules.md#a-state-change-across-two-modules)). Without a transaction it is committed at once.
- **Idempotent and cheap.** Each method changes the row of the group, not
  the rows of its jobs: it costs the same for ten jobs and for a million
  (measured below). Calling one twice is calling it once.
- **A group that does not exist yet** is created by any of them, so jobs
  enqueued into it later find it paused, cancelled or sealed.

What each does to the jobs of the group:

| | `PauseGroup` | `ResumeGroup` | `CancelGroup` |
|---|---|---|---|
| waiting jobs (pending, waiting for a retry) | do not start; counted as `Paused` | start again, in their order | cancelled for good; counted as `Cancelled` at once |
| a job running at that moment | finishes its attempt | — | finishes its attempt |
| …which then fails and would be retried | waits for its retry with the others | — | is cancelled instead of retried |
| jobs enqueued into the group afterwards | are stored and wait | start | are stored as cancelled |
| failed (parked) jobs | stay failed; `jobs retry` puts them back, paused | — | stay failed |
| a cancelled group | stays cancelled | stays cancelled | — |

- **Once a pause is committed, no job of the group starts.** The claim of
  a job locks the row of its group (`FOR SHARE`); a pause updates that
  row, so it waits for the claims under way, and every claim after it
  sees the group paused. Cancelling a running handler stays out of scope:
  a message being sent is sent.
- **A job enqueued into a cancelled group is stored as cancelled, not
  refused**, because the producer is often a preparation job still
  fanning out when the user cancels: refusing would fail it, and it would
  be retried into the same refusal. Stored as cancelled, it shows in the
  progress as what it is.
- With the durable queue the rows of the waiting jobs of a cancelled group
  are moved to `cancelled` in the background, within
  `JOBS__POLL_INTERVAL`; the progress counts them as cancelled from the
  commit on, and nothing starts them meanwhile.
- The limits of a kind keep holding: a paused job is not claimed, so it
  takes no place of a concurrency limit and no start of a rate. Schedules
  are not affected by groups.

### The end of a group

A module learns that a group is done by registering a handler for its
kind of groups:

```go
func (m *Module) Jobs(r *jobs.Registry) {
	jobs.OnGroupDone(r, "campaigns.mailing", m.service.mailingDone)
}

// MailingDone marks the campaign sent: every message is final.
func (s *service) mailingDone(ctx context.Context, d jobs.GroupDone) error {
	id, err := uuid.Parse(d.Group.Key)
	if err != nil {
		return err
	}
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		// Idempotent: a campaign that is sent already stays as it is.
		return s.repo.markSent(ctx, id, d.Counts.Done, d.Counts.Failed, d.Counts.Cancelled)
	})
}
```

**A group is done when it is sealed and every job of it is final** —
done, failed (parked) or cancelled. Sealing is the producer saying "every
job of this group is enqueued": without it, a group whose fan-out is
still enqueueing would be done the moment its first batch finished. The
pattern is

1. a preparation job enqueues the jobs in batches (`EnqueueMany`, with
   `jobs.Unique` per job so that a retried preparation adds nothing);
2. after the last batch it calls `SealGroup(ctx, kind, key)` — in the
   transaction of that batch, so that the seal is committed with it.

Then:

- **The handler is a job.** When a transaction makes a group done — the
  outcome of its last job, the seal of a group whose jobs are all final
  already, a cancellation — it enqueues a job of the kind `<kind>:done`
  in that same transaction, so the end is stored with what caused it. The
  job runs at least once, with retries, like any job, with the settings
  given to `OnGroupDone`; `jobs status` lists it under that kind.
- **It receives the final counts** (`jobs.GroupDone`: the group and its
  `Counts`; `Pending`, `Paused`, `Running` and `Retrying` are zero). The
  key is the string given to `jobs.Group`, as stored: the handler parses
  it back into the ID it was made of, as above — one line, the same as
  for the ID of a path.
- **At least once, not exactly once.** Without failures it runs once per
  time the group becomes done, whatever the number of instances; after a
  crash it may run twice. Make it idempotent — the group is the key.
- **A group can be done more than once.** `jobs retry` of a failed job
  opens a done group again (the job is pending), and so does a job
  enqueued into it after it was done; when that job is final, the group
  is done again and the handler runs again, with the new counts. The
  alternative — never again after the first time — would leave a campaign
  whose bounced messages were retried by hand reporting its first counts.
- **A group that is never sealed is never done.** `jobs status` lists it
  with `SEALED  no: never ends`. A group of a kind without a handler is
  done silently.
- An empty group that is sealed is done at once, with zero counts — a
  campaign with no recipients ends. So seal after the last enqueue, not
  before the first: a job enqueued into a done group opens it again.

## Schedules

A module declares its recurring work next to its handlers:

```go
jobs.Every(r, "weekly", "0 9 * * MON", "Europe/Moscow", newsletter.Build{})
```

At every time the cron expression fires in the time zone, the job is
enqueued — once, whatever the number of instances. The schedule is named
`<module>:<name>` (`newsletter:weekly`); the name is stored, so renaming
it makes a new schedule. The job must be handled by a module of the
application; an invalid expression or zone fails the start.

### The cron syntax

Five fields: minute, hour, day of the month, month, day of the week.

```
┌───────────── minute        0–59
│ ┌─────────── hour          0–23
│ │ ┌───────── day of month  1–31
│ │ │ ┌─────── month         1–12 or JAN–DEC
│ │ │ │ ┌───── day of week   0–7 or SUN–SAT (0 and 7 are Sunday)
│ │ │ │ │
0 9 * * MON
```

| Form | Example | Means |
|---|---|---|
| `*` | `* * * * *` | every value: every minute |
| value | `30 2 * * *` | 02:30 every day |
| range | `0 9 * * MON-FRI` | 09:00 on weekdays |
| list | `0 9,18 * * *` | 09:00 and 18:00 |
| step | `*/15 * * * *` | every 15 minutes |
| range with step | `0 8-20/4 * * *` | 08:00, 12:00, 16:00, 20:00 |
| value with step | `5/20 * * * *` | minutes 5, 25, 45 |
| names | `0 0 1 JAN,JUL *` | midnight on January 1st and July 1st |

Shortcuts: `@yearly` (`@annually`), `@monthly`, `@weekly` (Sunday
midnight), `@daily` (`@midnight`), `@hourly`. Names are not case
sensitive. When both the day of the month and the day of the week are
restricted, a day matches when either does (`0 0 13 * FRI`: the 13th and
every Friday), as in every cron; when one of them is `*`, both must
match. An expression that can never fire (`0 0 30 2 *`) is an error.

### Time zones

The expression is matched against the wall clock of the zone: a schedule
at `0 9 * * MON` in `Europe/Moscow` fires at 09:00 Moscow time every
Monday. The zone is required — `"UTC"` for none — and must be in the zone
database of the system, or of the binary with `import _ "time/tzdata"`
in `main.go` (a container image without one needs that).

When the clocks change:

- **a time skipped when the clocks go forward** fires once, at the moment
  they jump: `30 2 * * *` fires at 03:00 on the day the clocks go from
  02:00 to 03:00; every matching time inside the gap fires that once;
- **a time that occurs twice when the clocks go back** fires once, at its
  first occurrence: `30 2 * * *` fires at 02:30 summer time and not again
  an hour later, and `*/15 * * * *` does not fire during the repeated
  hour.

### Missed ticks

A tick that passes while no instance of the application runs is
**enqueued late, once: the latest missed tick, not every one.** Down from
Sunday to Wednesday, a weekly Monday newsletter is built once on
Wednesday, with `jobs.InfoFrom(ctx).RunAt` set to Monday 09:00; down for
three weeks, it is still built once, for the latest Monday. The scheduler
logs the ticks it skipped (`jobs.schedule.missed`). A handler that must
not run late compares `RunAt` with the time and returns early.

- A schedule added to the code starts with the first tick after the
  first instance with it starts: ticks before it existed are not missed.
- A schedule whose expression or zone changes starts again from the first
  tick of the new one.
- **A schedule removed from the code no longer fires.** Its row stays in
  `gosei_jobs_schedules`, read by no instance.

### Schedules that are data

A newsletter's "every Monday at 09:00, Europe/Moscow" is chosen by a user,
per newsletter. `jobs.Scheduler`, implemented by both the runner and the
durable queue, keeps such schedules:

```go
// Create stores the newsletter and its schedule together.
func (s *service) create(ctx context.Context, n Newsletter) error {
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.create(ctx, &n); err != nil {
			return err
		}
		return s.scheduler.Schedule(ctx, "newsletters.issue-"+n.ID.String(), n.Cron, n.Zone, Issue{Newsletter: n.ID})
	})
}

// Delete deletes it, and its schedule.
func (s *service) delete(ctx context.Context, id uuid.UUID) error {
	return s.tx.Tx(ctx, func(ctx context.Context) error {
		if err := s.repo.delete(ctx, id); err != nil {
			return err
		}
		return s.scheduler.Unschedule(ctx, "newsletters.issue-"+id.String())
	})
}
```

| Method | |
|---|---|
| `Schedule(ctx, name, spec, zone, job)` | creates the schedule, or changes it |
| `Unschedule(ctx, name)` | deletes it: it fires no more; a job it already enqueued stays; deleting one that does not exist is not an error |
| `Scheduled(ctx, name)` | the schedule with its next and last tick (`jobs.ScheduleInfo`), or `jobs.ErrNoSchedule` — a schedule of the code too |

- **The same guarantees as a schedule of the code**: the cron syntax, a
  named zone, the rules for the changes of the clocks, every tick enqueued
  once whatever the number of instances, and of the ticks missed while no
  instance ran the latest once (`jobs.InfoFrom(ctx).RunAt` is the tick).
- **In the transaction of the caller**, with the durable queue: the
  newsletter and its schedule are created, changed and deleted together.
- **The name** is lower-case words separated by dots whose first word is
  the first word of the job's name — the module that executes it:
  `newsletters.issue-3f2b…` for a `newsletters.issue` job. That is its
  namespace: the schedules of two modules cannot meet, and none can meet a
  schedule of the code, named `<module>:<name>`. Put the ID of the owner
  into it.
- **A change** of the expression or the zone starts the schedule again
  from the first tick of the new expression after the moment of the
  change; the tick that was due under the old one is not enqueued. A
  change of the job only (another payload) keeps the next tick, which
  enqueues the new job.
- **It is not part of the code.** A version of the application that does
  not create it keeps it firing, and it is not "removed from the code"
  when no code names it. Its job must be of a kind the application
  handles: `Schedule` refuses another, and a stored schedule whose kind no
  instance handles any more is left alone (and listed `(not handled)`).
- `jobs status` lists the dynamic schedules after those of the code,
  marked `(dynamic)`, soonest first, 20 at most.
- With the runner they live in the process: lost when it stops, like its
  jobs.

## Two implementations

`main.go` chooses; a module cannot tell which it has.

| | `jobs.Runner` (core) | `jobqueue.Queue` (data) |
|---|---|---|
| Needs | nothing | PostgreSQL |
| Stored | in memory | in `gosei_jobs`, in the transaction of whoever enqueues |
| Rolled back with the transaction of whoever enqueues | **no**: queued at once | yes |
| Runs a job | until the process stops: what is queued, running or failed then is lost | **at least once**: retried, survives a crash |
| Retries, parking, delays, uniqueness, groups — progress, pause, resume, cancel, end | in the process | across instances and restarts |
| Steering a group, dynamic schedules | at once | in the transaction of the caller |
| Concurrency and rate limits | per process | across all instances |
| Several instances | each runs what it enqueued, and its own schedules | the instances share the jobs; a tick is enqueued once |
| Missed ticks | not remembered | the latest runs once |
| Dynamic schedules | lost when the process stops | stored, fire in every instance |
| Commands | none | `jobs status`, `jobs retry`, `jobs cancel`, `jobs pause`, `jobs resume` |
| For | applications without a database, tests | everything that must not be lost |

### Wiring

With the durable queue:

```go
// main.go
import (
	"github.com/ifzenelse-team/gosei/data"
	"github.com/ifzenelse-team/gosei/data/jobqueue"
)

db := data.New(cfg.Database, data.WithMigrations(migrations.Files()))
app.Use(db)

queue := jobqueue.New(db, cfg.Jobs)
app.Use(
	campaigns.New(db, queue),
	newsletter.New(db),
	// gosei:modules — `gosei gen module` adds new modules above this line
)

// The workers go after the modules whose handlers they run, so that
// they stop before them.
app.Use(queue)

app.Use(web.New(cfg.Web, web.WithVersion("0.1.0")))
```

and a section in `config.go`:

```go
type Config struct {
	App      gosei.Config
	Web      web.Config
	Database data.Config
	Jobs     jobqueue.Config // JOBS__WORKERS, JOBS__MAX_ATTEMPTS, …
}
```

With the runner, `queue := jobs.NewRunner(cfg.Jobs)` and
`Jobs jobs.RunnerConfig`; the rest is the same. With events too,
register the outbox and the queue together after the modules:
`app.Use(bus, queue)`.

On shutdown the HTTP server stops first; then the queue stops claiming
and lets the running jobs finish up to `APP__SHUTDOWN_TIMEOUT`. A job that
has not finished at the deadline has its context cancelled, and is not
waited for if it ignores it; the durable queue then gives it back — due at
once, the attempt not counted, `jobs.released` in the log — and wakes the
other instances, which run it without waiting for its lease. The release
runs after the deadline, on its own clock (at most 3 s), and before the
database closes ([Shutdown](deployment.md#shutdown)). The runner loses
the job (and logs `jobs.lost` with the number of queued jobs). Only a
process that dies leaves its jobs to their lease: another instance takes
them at most 30 seconds later.

### Configuration

| Variable (section `Jobs`) | Default | |
|---|---|---|
| **Durable queue** | | |
| `JOBS__WORKERS` | `10` | jobs handled at once by one instance |
| `JOBS__TIMEOUT` | `1m` | time given to one attempt, unless the kind sets its own; its context is cancelled after it. An instance that dies loses its jobs after 30 s, or twice this time if that is shorter |
| `JOBS__MAX_ATTEMPTS` | `10` | attempts before a job is parked as failed, unless the kind sets its own |
| `JOBS__MIN_BACKOFF` | `1s` | wait before the first retry; doubles with every attempt, with jitter |
| `JOBS__MAX_BACKOFF` | `10m` | the longest wait between two attempts |
| `JOBS__POLL_INTERVAL` | `10s` | how often the queue looks for work when nothing wakes it |
| `JOBS__RETENTION` | `168h` | finished (done, cancelled) jobs are deleted after this time |
| **Runner** | | |
| `JOBS__WORKERS` | `8` | jobs handled at once |
| `JOBS__TIMEOUT`, `JOBS__MAX_ATTEMPTS`, `JOBS__MIN_BACKOFF`, `JOBS__MAX_BACKOFF` | as above | |
| `JOBS__RETENTION` | `1h` | finished jobs are forgotten after this time |

The zero value of both configurations takes these defaults.

## How the durable queue works

`Enqueue` inserts one row into `gosei_jobs` in the transaction of the
caller and sends a PostgreSQL notification, delivered when the
transaction commits. A job with a uniqueness key that a row of the same
kind already has is not inserted (`ON CONFLICT DO NOTHING` on a partial
unique index).

Every instance listens for the notification (`LISTEN`) and looks for work
every `JOBS__POLL_INTERVAL` besides, or earlier when a job falls due. It
**claims in batches**: one statement takes as many due jobs as it has
free workers, oldest due first, with `FOR UPDATE SKIP LOCKED` — instances
never take the same job and never wait for each other — marks them
running, counts the attempt and sets a **lease** of 30 seconds (twice the
timeout of the kind, if that is shorter). Each job runs in its own goroutine, outside any transaction of
the queue. Its outcome is recorded afterwards, only if the row is still
the attempt that was claimed — **in batches**: the outcomes that finish
while one batch is written go together into the next statement.

While a job runs its instance renews the lease every 10 seconds, on a
connection of its own, up to twice the timeout of the kind after the claim.
**If the instance dies**, nothing is recorded and nothing renewed: the lease
runs out at most 30 seconds later, however long the job may take, and
another instance claims the job again, logging `jobs.reclaimed` with the
kind, the job ID, the new attempt and when the lease ended. An instance that
lives but could not reach the database for that long finds, at its next
renewal, that the job was taken, and cancels the context of its handler. An
attempt that never finished counts, so a job that crashes the process every time is parked like any
other failure.

A job is its instance's from the claim until its outcome is written —
its handler running, or returned with the outcome waiting for a slow
database — and that instance **never takes it back**, however long that
takes. Only another instance does, once the lease has run out — for a
handler that ignores its cancelled context, twice its timeout after the
claim. The
outcome of the first, written late, then changes nothing: not the job,
not the end of its group, which still runs once; it is logged as
`jobs.superseded`. `jobs.done`, `jobs.retry` and `jobs.parked` are logged
once the outcome is written, never before.

Claims and outcomes are committed without waiting for the write-ahead log
to reach the disk (`synchronous_commit = off`, for those transactions
only). A crash of the database server may lose the last fraction of a
second of them, which is safe: a lost claim leaves the job to be claimed
again, a lost outcome leaves it running until its lease runs out, and it
runs again. `Enqueue` writes in the caller's transaction, with the
caller's settings.

**Limits across instances.** A kind with a concurrency or rate limit is
claimed in a transaction of its own that first locks the row of the kind
in `gosei_jobs_limits`; the instances therefore apply the limit one after
another, and it holds across all of them.

- *Concurrency*: the jobs of the kind that are running with a lease that
  has not run out are counted; at most the rest is claimed. A finished
  job of such a kind notifies the other instances, so a freed place is
  taken at once.
- *Rate*: the row keeps the claim times of the last period; a claim takes
  at most the limit minus those. This is a sliding window: in **any**
  period of length `per`, at most `n` jobs of the kind are claimed —
  not merely per calendar second. A job starts right after its claim
  (within milliseconds, more on a loaded machine); the limit counts
  claims.

Each instance uses its own clock for due times, leases and rate windows:
keep the clocks of the servers in step (NTP). One that is 20 seconds ahead
takes the running jobs of the others for abandoned.

**Groups.** A group has a row in `gosei_jobs_groups` from its first job
(or its first steering) on: its state — active, paused, cancelled —,
whether it is sealed, and the counts of its jobs the retention deleted.
Steering a group updates that row and nothing else. The claim takes no job
of a group that is not active (an anti-join on the row of its group), and
locks the row of the group of every job it takes, `FOR SHARE SKIP LOCKED`:
a pause, which updates the row, waits for the claims that hold it — they
are short — and a claim skips a group whose row a pause or a seal is
changing. A transaction that moves jobs of a group to a final state — the
record of outcomes, the background cancellation of the waiting jobs of a
cancelled group, `jobs cancel` — locks the row of the group `FOR SHARE`;
unless it found the group not sealed, it then takes an advisory lock of
the group and, in a statement of its own, enqueues the end when the group
is sealed and has no job pending or running: of two transactions that
finish the last two jobs, the second sees the first's outcome, the first
sees the second's job running. A seal, which updates the row, waits for
the transactions that found the group not sealed, then takes the advisory
lock and checks the same way. So the jobs of a group whose fan-out is
still being enqueued are recorded without waiting for each other, and
without failures a group ends once each time it becomes done.

**Schedules.** Every schedule has a row in `gosei_jobs_schedules` with its
next tick not yet enqueued; a dynamic one also holds its job. The scheduler
of every instance reads the due rows of the schedules of its code and the
due dynamic ones of the kinds it handles; when a tick has come, it moves
the row to the following tick — only if nobody moved or changed it
meanwhile — and enqueues the job in the same transaction. The instance that moves the row enqueues the tick; the
others find it moved. The uniqueness key of the job,
`schedule:<name>@<tick>`, makes a second enqueue of one tick impossible
even so.

**Retention.** Jobs that are done or cancelled are deleted after
`JOBS__RETENTION`; failed jobs stay until they are retried or cancelled.
The statement that deletes them adds those of a group to its counts in
`gosei_jobs_groups`, so that the progress of the group stays whole.

The tables belong to the framework; see [Data](data.md#the-queue-of-jobs).

### What is guaranteed

With the durable queue:

- a job enqueued in a transaction is stored if and only if the
  transaction commits;
- every stored job of a kind the application handles runs until it
  succeeds, is parked — after its last attempt or a permanent failure —, or
  is cancelled, across crashes and restarts;
- without failures, every job runs exactly once, whatever the number of
  instances;
- the concurrency and rate limits of a kind hold across all instances of
  one version of the application;
- every tick of a schedule — of the code or dynamic — is enqueued at most
  once; of the ticks missed while no instance ran, the latest is enqueued
  once;
- a pause, a resume, a cancellation, a seal and a dynamic schedule are
  stored if and only if the transaction of the caller commits; once a
  pause or a cancellation is committed, no job of the group is claimed;
- the end of a group is enqueued in the transaction that made it done and
  runs at least once; without failures, once each time the group becomes
  done, whatever the number of instances.

### What is not guaranteed

- **Exactly once.** At least once with the durable queue (a job may run
  again after it did its work — make handlers idempotent); at most once
  with the runner.
- **An order.** Jobs are claimed oldest due first, but run concurrently,
  and a retry comes after the jobs that fell due since.
- **Punctuality.** A job runs when it is due *and* a worker is free *and*
  the limits of its kind allow; a tick runs late when no instance was
  running.
- **Limits during a rolling deployment**, when two versions declare a kind
  with different limits: each version claims by its own. Likewise a
  worker of a version before groups could be steered ignores a pause.
- **Cancelling a running job.** `jobs cancel` refuses it; `Cancel` and
  `CancelGroup` let it finish its attempt.
- **The end of a group exactly once.** A crash between its enqueue and its
  outcome runs it again; it may run again for one completion.
- **The end of a group that is never sealed.**
- **A claim as cheap as before while a large group is paused**: the claim
  skips the due jobs of a paused group one by one (see
  [Steering a large group](#steering-a-large-group)).
- **A job of a kind the application does not handle** is left alone: no
  instance of this application claims it, and `jobs status` lists it.

## Logs

Every step is logged with the kind, the job ID and the attempt — never
the payload:

| Record | Level | |
|---|---|---|
| `jobs.enqueued` | debug | a job was stored (or queued), with when it is due |
| `jobs.done` | info | a job succeeded, with its duration; with the durable queue, once the outcome is recorded |
| `jobs.retry` | warn | a job failed and will be retried, with the error and the wait; with the durable queue, also a failed job of a cancelled group, which is cancelled instead |
| `jobs.cancelled` | warn, debug | the runner: a failed job of a cancelled group was cancelled instead of retried; at debug, `Cancel` with the kind and the key (`unique`) |
| `jobs.group.paused`, `jobs.group.resumed`, `jobs.group.cancelled` | info | the durable queue steered a group |
| `jobs.schedule.stored` | info | the durable queue stored a dynamic schedule |
| `jobs.parked` | error | a job failed for the last time, or for good (`permanent=true`); it waits for `jobs retry` |
| `jobs.released` | info | the durable queue stopped before a claimed job finished: the job is due again at once, the attempt not counted, with the `reason` |
| `jobs.reclaimed` | warn | the durable queue took back a job whose lease ran out — the instance that ran it died or could not reach the database, or its handler ran on for twice its timeout — with `lease_ended`; the attempt it logs is the new one |
| `jobs.superseded` | warn | the durable queue: the outcome of an attempt came after another instance took the job back (or after the job was changed by hand) and was not recorded; with the `outcome` it would have been |
| `jobs.scheduled` | info | a schedule enqueued a tick |
| `jobs.schedule.missed` | warn | a schedule skipped ticks missed while no instance ran |
| `jobs.queue.failed` | warn | the queue could not reach the database; it tries again |
| `jobs.lost` | warn | the runner stopped with jobs still queued |

## The `jobs` command

The application binary has the `jobs` command when it registers the
durable queue, and `gosei jobs` runs it in the project:

```
$ gosei jobs status
KIND                  PENDING  RUNNING  RETRYING  FAILED  DONE
campaigns.send        79500    10       12        3       120475
notifications.notify  0        0        0         0       41

Groups that have not ended, newest first:
GROUP                 STATE   SEALED          WAITING  PAUSED  RUNNING  FAILED  DONE    CANCELLED
campaigns.mailing:42  active  yes             79500    0       10       3       120475  0
campaigns.mailing:41  paused  yes             0        2000    0        0       8000    0
imports.chunk:7       active  no: never ends  0        0       0        0       12      0

Schedules:
SCHEDULE                           CRON         ZONE           JOB                NEXT RUN                 LAST RUN
newsletter:weekly                  0 9 * * MON  Europe/Moscow  newsletter.build   2026-12-14 06:00:00 UTC  2026-12-07 06:00:00 UTC
newsletters.issue-3f2b8c1e (dynamic)  0 9 * * MON  Europe/Moscow  newsletters.issue  2026-12-14 06:00:00 UTC  -

Jobs with errors, newest first:
ID                                    KIND            STATE     ATTEMPTS  NEXT ATTEMPT         LAST ERROR
3f2b8c1e-9d4a-4e6f-a1b2-7c5d9e0f3a18  campaigns.send  retrying  2         2026-12-08 10:15:03  smtp: 421 too many connections
b71e04d9-2c3f-4a58-9e6d-0f1a2b3c4d5e  campaigns.send  failed    5         -                    smtp: 550 mailbox unavailable

$ gosei jobs retry campaigns.send
re-queued 3 failed jobs of campaigns.send

$ gosei jobs cancel 3f2b8c1e-9d4a-4e6f-a1b2-7c5d9e0f3a18
cancelled job 3f2b8c1e-9d4a-4e6f-a1b2-7c5d9e0f3a18

$ gosei jobs pause --group campaigns.mailing:42
group campaigns.mailing:42 is paused

$ gosei jobs run weekly
schedule newsletter:weekly: enqueued job 6c1e…-… (campaigns.send) to run now; a worker of the application runs it
```

- `PENDING` waits for its first attempt (perhaps for a later time),
  `RUNNING` is claimed, `RETRYING` failed at least once and will be tried
  again, `FAILED` is parked, `DONE` succeeded and is not yet deleted.
  `LAST ERROR` is the first line of the error, cut at 80 characters;
  `jobs status --wide` shows it whole, and the log has all of it. Times
  are in UTC.
- `jobs retry` runs every failed job again, from attempt 1;
  `jobs retry <kind>` those of one kind, `jobs retry <id>` one job. Fix
  the cause first.
- `jobs cancel <id>` cancels a job that waits — pending, retrying or
  failed —, for good: a parked job that can never succeed is dropped so.
  It is never run again, and is deleted with the retention like a job
  done. A running job cannot be cancelled.
- `jobs run <schedule>` enqueues one run of a schedule now — of the code
  (`jobs.Every`, named `<module>:<name>`; the name alone does when one
  module has it) or dynamic — the way its tick does: the job of the
  schedule, with now (to the second) as its tick
  (`jobs.InfoFrom(ctx).RunAt`) and the uniqueness key of that tick, so a
  tick of the same second is not run twice. The schedule's next tick does
  not move. A worker of a running application runs the job: to try a
  scheduled job in development without editing its cron expression, or
  for an operator's run by hand.
- `jobs pause --group <kind>:<key>`, `jobs resume --group …` and
  `jobs cancel --group …` steer a group as `PauseGroup`, `ResumeGroup` and
  `CancelGroup` do — for an operator; the module that owns the group keeps
  its own state, so prefer its own operation where it has one. A cancelled
  group stays cancelled.
- The groups listed are those that have not ended: with jobs waiting or
  running, or not sealed, newest first, 20 at most. `WAITING` is pending
  and retrying jobs of an active group, `PAUSED` those of a paused one.
- A kind the application no longer handles is listed as
  `(not handled in this application)`: jobs enqueued by an instance of
  another version. Within one application a job without a handler cannot
  be enqueued: `Enqueue` returns an error naming the kind, where an event
  without a subscriber is published to nobody (`events.unheard`, see
  `events.md`). `gosei modules` lists the kinds of jobs each module
  executes — those it declares a type with `JobName` for.

The command connects to the database itself, like `migrate`; it works
while the application runs.

## Metrics

With the web module, `/metrics` serves the state of the durable queue,
read from its table when it is scraped, by kind — the kinds of the code,
so the series are few:

| Metric | Type | |
|---|---|---|
| `jobs_queued{kind,state}` | gauge | jobs `pending`, `running`, `retrying`, `parked` (failed, waiting for `jobs retry` or `jobs cancel`) |
| `jobs_late_seconds{kind}` | gauge | how long the job due the longest, pending or retrying, has waited past its time; 0 for none |
| `jobs_outcomes_total{kind,outcome}` | counter | outcomes this instance recorded: `done`, `retried`, `parked` |

The gauges are read from the database, so every instance serves the same
value: aggregate them with `max`, not `sum`. The counters are of each
instance: `sum` them. For example:

```
max by (kind) (jobs_queued{state="parked"}) > 0     # a job is parked
max by (kind) (jobs_late_seconds) > 600             # jobs wait 10 minutes past their time
```

A job of a paused group that is due counts as late. The in-memory runner
has no metrics. A store that cannot be read is left out of that scrape,
with a `web.metrics.failed` warning in the log.

## Testing

**A module that enqueues**: give it a `jobstest.Recorder` and assert what
it enqueued, with the options:

```go
rec := &jobstest.Recorder{}
c := webtest.New(t, []gosei.Module{db, campaigns.New(db, rec)})
c.Post("/v1/campaigns/42/start", nil).RequireStatus(http.StatusAccepted)

prepared := jobstest.Enqueued[campaigns.Prepare](rec)
if len(prepared) != 1 || rec.Calls()[0].Options.Unique != "campaign-42" { … }
```

The recorder checks every job as a real implementation does — a valid
name, an encoding to JSON — and runs nothing.

`rec.Cancels()` lists what was cancelled by key.

**A handler**: run it synchronously with `jobstest.Run`; to show it is
idempotent, run one job twice with `jobstest.RunWith` and one `jobs.Info`:

```go
for attempt := 1; attempt <= 2; attempt++ {
	err := jobstest.RunWith(ctx, campaigns.New(db, rec), campaigns.Send{Campaign: 42, Batch: 7},
		jobs.Info{ID: "4f6c2a8e-55d1-4c1e-9b7a-3d2f1e0a9c88", Attempt: attempt})
	…
}
// the batch was sent once
```

**Delays and schedules**: give the runner (or the queue) a
`jobstest.Clock` and move it — no sleeping:

```go
clock := jobstest.NewClock(time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)) // a Sunday
runner := jobs.NewRunner(jobs.RunnerConfig{}, jobs.WithClock(clock))
goseitest.Run(t, goseitest.New().Use(newsletter.New(db), runner))

clock.Set(time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC)) // Monday 09:00 in Moscow
if err := runner.Wait(ctx); err != nil { … }
// the newsletter was built once
```

`jobqueue.WithClock(clock)` does the same for the durable queue; every
instance in a test shares one clock.

**A rate limit**: the limit counts claims at the time the clock shows, so
with a `jobstest.Clock` that stands still the number of jobs that run is
exactly what the rate allows, whatever the delays between a claim and its
handler — no tolerance for jitter, no sleeping:

```go
clock := jobstest.NewClock(start)
runner := jobs.NewRunner(jobs.RunnerConfig{}, jobs.WithClock(clock)) // or jobqueue.WithClock
// … 25 jobs of a kind with jobs.Rate(10, time.Minute)
runner.Wait(ctx)           // 10 ran
clock.Advance(time.Minute)
runner.Wait(ctx)           // 20 ran
```

A test that measures handler start times on the system clock — what
reaches a fake server — sees the slight bunching described under
[Handling jobs](#handling-jobs): it asserts the total time, not the most
starts in one window.

**Groups and schedules**: `jobstest.Recorder` is also a `jobs.Groups` and
a `jobs.Scheduler`. It remembers what it was told — `rec.GroupState(kind,
key)` (`Paused`, `Cancelled`, `Sealed`), `rec.Schedules()` — and counts the
recorded jobs of a group as pending, paused or cancelled. The handler of
the end of a group runs synchronously with
`jobstest.RunGroupDone(ctx, module, jobs.GroupDone{Group: …, Counts: …})`,
like `jobstest.Run` for a job.

**Everything, through the database**: run the application with the real
queue and wait until it has done everything with `Wait`:

```go
db := datatest.DB(t, migrations.Files())
queue := jobqueue.New(db, jobqueue.Config{})
c := webtest.New(t, []gosei.Module{db, campaigns.New(db, queue), queue})
…
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
if err := queue.Wait(ctx); err != nil {
	t.Fatal(err)
}
```

`Wait` (of both implementations) returns when no job is running, due or
waiting for a retry, and no schedule is due; a job enqueued for later
that is not yet due is not waited for. When a job is parked it returns
`jobs.ErrParked`, naming the job and its error, so that a job that failed
fails the test; a test of a failure expects it with `errors.Is`
([Work that failed](testing.md#work-that-failed)). It also sets `jobqueue.Config{MaxAttempts: 2, MinBackoff: time.Millisecond}`
so that it does not wait for the real backoff.

## Throughput

Measured with `go test -run '^$' -bench Throughput -benchtime 1x
./jobqueue/` in `data/`: 50 000 trivial jobs, all in one group, enqueued
in transactions of 1 000, then drained by 1 or 4 instances in one process,
with 10 or 100 workers each. The machine was an Apple M5 laptop with
PostgreSQL 18 in Docker on the same machine, with a load average of 5 – 11
from other work; three runs, alternating with the queue as it was before
groups could be steered (the second column), on the same server.

| Instances × workers | Jobs run per second | Before groups were steered |
|---|---|---|
| 1 × 10 (the default) | 5 400 – 7 800 | 4 500 – 12 100 |
| 4 × 10 | 13 600 – 16 200 | 19 100 – 23 700 |
| 1 × 100 | 28 100 – 37 500 | 21 200 – 50 600 |
| 4 × 100 | 33 600 – 34 900 | 50 300 – 68 900 |

The difference — a third less, give or take the noise — is the price of
a pause that holds and of an end that is enqueued once: every claim locks
the row of the group of the jobs it takes (`FOR SHARE`), so that a pause
waits for the claims under way, and every record of outcomes locks it too,
so that a seal waits for the outcomes being recorded. All the jobs of the
benchmark are in one group, so every claim and every record of every
instance meets on that one row. Jobs of many groups, or of none, do not;
with real handlers — milliseconds to seconds each — the handlers decide
long before the queue does.

Enqueueing ran at 7 600 – 8 700 jobs a second with `Enqueue` — one
statement, one round trip, per job (9 200 – 10 000 before groups were
steered: a job of a group also makes sure its group has a row).
`EnqueueMany` in batches of 1 000 (`BenchmarkEnqueueMany`) ran at 125 000
jobs a second, before and after: about fifteen times as fast.

### Steering a large group

Measured with `go test -run '^$' -bench SteerAGroup -benchtime 1x
./jobqueue/` in `data/`, on the same machine with a load average of 17
(other test suites running), two runs: a group of 100 000 due jobs, no
worker running.

| | Time |
|---|---|
| `PauseGroup` | 5 – 20 ms |
| `ResumeGroup` | 6 – 29 ms |
| `CancelGroup` | 5 – 21 ms |
| `SealGroup` | 33 ms |
| `Progress` of the group | 34 – 60 ms (it counts the rows of the group, paused or not) |
| the rows of the cancelled group moved to `cancelled` by one instance, in the background | 6.1 s (1 000 a transaction) |
| a claim of 10 jobs | 5 – 37 ms |
| a claim of the 10 jobs due **after** the 100 000 of the paused group | 72 – 127 ms |

Steering costs the same for a group of ten jobs. What a paused group does
cost is in the claim: the claim reads the queue oldest due first and skips
the jobs of a group that is not active one by one (an anti-join on the row
of the group; the plan is an index scan of `gosei_jobs_due` with a nested
loop on `gosei_jobs_groups_pkey`), so while a paused group has many due
jobs ahead of the others, every claim walks past them — 100 000 of them
added some 70 ms to each claim. A group paused for long, with many jobs,
is cheaper cancelled; its rows then leave the queue's index.

### What bounds it

A worker takes a new job only after the last one
finished, and every round costs two round trips to the database — the
claim and the record of the outcome, each shared by all the jobs that
are claimed or finish at the same moment. With trivial jobs, more
workers mean bigger batches and more jobs per round trip; with real
handlers — sending an e-mail takes milliseconds to seconds — the handlers
themselves, the number of workers (`JOBS__WORKERS` × instances) and the
limits of the kind decide long before the queue does. A handler that uses
the database holds a connection of the pool while it does, so raise
`DATABASE__MAX_CONNS` with `JOBS__WORKERS`.
