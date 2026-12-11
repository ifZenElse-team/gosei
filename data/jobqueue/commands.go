package jobqueue

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei"
	"github.com/ifzenelse-team/gosei/jobs"
)

// Commands implements gosei.CommandProvider: the "jobs" command.
func (q *Queue) Commands() []gosei.Command {
	return []gosei.Command{{
		Name:    "jobs",
		Summary: "inspect the queue of jobs, retry failed jobs, cancel waiting ones, steer groups, run a schedule now (status, retry [kind|id], cancel <id>|--group <group>, pause|resume --group <group>, run <schedule>)",
		Run:     q.command,
	}}
}

const usage = `Usage: jobs <action>

Actions:
  status                   the jobs of every kind: pending, running, retrying, failed, done;
                           the groups that have not ended, with their state; the schedules
                           with their next tick; the jobs that failed, with their last error
                           cut at 80 characters
  status --wide            the same, with every error whole
  retry                    run every failed job again, from attempt 1
  retry <kind>             the same for one kind ("campaigns.send")
  retry <id>               the same for one job
  cancel <id>              cancel a job that waits — pending, retrying or failed (parked), for good;
                           a running job cannot be cancelled
  cancel --group <group>   cancel the waiting jobs of a group, for good ("campaigns.mailing:42")
  pause --group <group>    keep the waiting jobs of a group from starting
  resume --group <group>   let the jobs of a paused group start again
  run <schedule>           enqueue one run of a schedule now — of the code (jobs.Every) or
                           dynamic — as its tick would, with now as its tick; its next ticks
                           stay as they are
`

func (q *Queue) command(ctx context.Context, out io.Writer, args []string) error {
	fs := flag.NewFlagSet("jobs", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprint(out, usage) }
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	switch fs.Arg(0) {
	case "pause", "resume", "cancel":
		group, err := groupFlag(out, fs.Arg(0), fs.Args()[1:])
		switch {
		case err != nil:
			return err
		case group != nil:
			return q.db.Connected(ctx, func(ctx context.Context) error { return q.steerCommand(ctx, out, fs.Arg(0), *group) })
		case fs.Arg(0) != "cancel":
			fmt.Fprint(out, usage)
			return fmt.Errorf("jobs %s: name the group with --group <kind>:<key>; \"jobs status\" lists the groups", fs.Arg(0))
		}
		if fs.Arg(1) == "" {
			fmt.Fprint(out, usage)
			return errors.New("jobs cancel: name the job by its ID, or a group with --group; \"jobs status\" lists the jobs with errors and the groups")
		}
		return q.db.Connected(ctx, func(ctx context.Context) error { return q.cancelJob(ctx, out, fs.Arg(1)) })
	case "status":
		wide := false
		for _, a := range fs.Args()[1:] {
			if a != "--wide" && a != "-wide" {
				return fmt.Errorf("jobs status: unknown argument %q; --wide shows every error whole", a)
			}
			wide = true
		}
		return q.db.Connected(ctx, func(ctx context.Context) error { return q.status(ctx, out, wide) })
	case "run":
		if fs.Arg(1) == "" {
			fmt.Fprint(out, usage)
			return errors.New("jobs run: name the schedule; \"jobs status\" lists them")
		}
		return q.db.Connected(ctx, func(ctx context.Context) error { return q.runSchedule(ctx, out, fs.Arg(1)) })
	case "retry":
		return q.db.Connected(ctx, func(ctx context.Context) error { return q.retry(ctx, out, fs.Arg(1)) })
	case "":
		fmt.Fprint(out, usage)
		return errors.New("jobs: an action is required")
	default:
		fmt.Fprint(out, usage)
		return fmt.Errorf("jobs: unknown action %q", fs.Arg(0))
	}
}

type counts struct{ pending, running, retrying, failed, done int }

const timeFormat = "2006-01-02 15:04:05"

func (q *Queue) status(ctx context.Context, out io.Writer, wide bool) error {
	rows, err := q.db.Pool().Query(ctx, `SELECT kind,
		count(*) FILTER (WHERE state = 'pending' AND attempts = 0),
		count(*) FILTER (WHERE state = 'running'),
		count(*) FILTER (WHERE state = 'pending' AND attempts > 0),
		count(*) FILTER (WHERE state = 'failed'),
		count(*) FILTER (WHERE state = 'done')
		FROM gosei_jobs GROUP BY kind`)
	if err != nil {
		return wrap("read the jobs", err)
	}
	byKind := map[string]counts{}
	for rows.Next() {
		var kind string
		var c counts
		if err := rows.Scan(&kind, &c.pending, &c.running, &c.retrying, &c.failed, &c.done); err != nil {
			rows.Close()
			return wrap("read the jobs", err)
		}
		byKind[kind] = c
	}
	if err := rows.Err(); err != nil {
		return wrap("read the jobs", err)
	}

	names := append([]string(nil), q.names...)
	slices.Sort(names)
	var unknown []string
	for kind := range byKind {
		if q.kinds[kind] == nil {
			unknown = append(unknown, kind)
		}
	}
	slices.Sort(unknown)

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "KIND\tPENDING\tRUNNING\tRETRYING\tFAILED\tDONE")
	if len(names)+len(unknown) == 0 {
		fmt.Fprintln(w, "(no module handles jobs)\t\t\t\t\t")
	}
	for _, kind := range names {
		c := byKind[kind]
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%d\n", kind, c.pending, c.running, c.retrying, c.failed, c.done)
	}
	for _, kind := range unknown {
		c := byKind[kind]
		fmt.Fprintf(w, "%s (not handled in this application)\t%d\t%d\t%d\t%d\t%d\n", kind, c.pending, c.running, c.retrying, c.failed, c.done)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if len(unknown) > 0 {
		fmt.Fprintln(out, "\nJobs of a kind this application does not handle are left alone: an instance of another\n"+
			"version may still run them. If the kind was removed, cancel them or delete them with\n"+
			"DELETE FROM gosei_jobs WHERE kind = '<kind>'.")
	}
	if err := q.groupList(ctx, out); err != nil {
		return err
	}
	if err := q.scheduleList(ctx, out); err != nil {
		return err
	}
	return q.errorList(ctx, out, wide)
}

// groupFlag reads the --group of a pause, resume or cancel; nil without
// one.
func groupFlag(out io.Writer, action string, args []string) (*jobs.GroupID, error) {
	fs := flag.NewFlagSet("jobs "+action, flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprint(out, usage) }
	name := fs.String("group", "", "the group: <kind>:<key>")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if *name == "" {
		return nil, nil
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("jobs %s: --group and a job ID together; name one", action)
	}
	g, err := jobs.ParseGroup(*name)
	if err != nil {
		return nil, fmt.Errorf("jobs %s: %w", action, err)
	}
	return &g, nil
}

// steerCommand pauses, resumes or cancels a group.
func (q *Queue) steerCommand(ctx context.Context, out io.Writer, action string, g jobs.GroupID) error {
	var err error
	switch action {
	case "pause":
		err = q.PauseGroup(ctx, g.Kind, g.Key)
	case "resume":
		err = q.ResumeGroup(ctx, g.Kind, g.Key)
	default:
		err = q.CancelGroup(ctx, g.Kind, g.Key)
	}
	if err != nil {
		return err
	}
	var state string
	if err := q.db.Pool().QueryRow(ctx, `SELECT state FROM gosei_jobs_groups WHERE group_key = $1`, g.String()).Scan(&state); err != nil {
		return wrap("read group "+g.String(), err)
	}
	if want := map[string]string{"pause": "paused", "resume": "active", "cancel": "cancelled"}[action]; state != want {
		fmt.Fprintf(out, "group %s is %s: a cancelled group stays cancelled\n", g, state)
		return nil
	}
	fmt.Fprintf(out, "group %s is %s\n", g, state)
	return nil
}

// groupList prints the groups that have not ended — with jobs waiting or
// running, or not sealed —, newest first.
func (q *Queue) groupList(ctx context.Context, out io.Writer) error {
	const open = `g.sealed_at IS NULL OR EXISTS (SELECT 1 FROM gosei_jobs j WHERE j.group_key = g.group_key AND j.state IN ('pending', 'running'))`
	var total int
	if err := q.db.Pool().QueryRow(ctx, `SELECT count(*) FROM gosei_jobs_groups g WHERE `+open).Scan(&total); err != nil {
		return wrap("read the groups", err)
	}
	if total == 0 {
		return nil
	}
	rows, err := q.db.Pool().Query(ctx, `SELECT g.group_key, g.state, g.sealed_at IS NOT NULL,
		count(j.id) FILTER (WHERE j.state = 'pending' AND g.state = 'active'),
		count(j.id) FILTER (WHERE j.state = 'pending' AND g.state = 'paused'),
		count(j.id) FILTER (WHERE j.state = 'running'),
		count(j.id) FILTER (WHERE j.state = 'failed'),
		count(j.id) FILTER (WHERE j.state = 'done') + g.done,
		count(j.id) FILTER (WHERE j.state = 'cancelled' OR (j.state = 'pending' AND g.state = 'cancelled')) + g.cancelled
		FROM gosei_jobs_groups g LEFT JOIN gosei_jobs j ON j.group_key = g.group_key
		WHERE `+open+`
		GROUP BY g.group_key ORDER BY g.created_at DESC, g.group_key LIMIT $1`, listed)
	if err != nil {
		return wrap("read the groups", err)
	}
	defer rows.Close()
	fmt.Fprintln(out, "\nGroups that have not ended, newest first:")
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "GROUP\tSTATE\tSEALED\tWAITING\tPAUSED\tRUNNING\tFAILED\tDONE\tCANCELLED")
	for rows.Next() {
		var key, state string
		var sealed bool
		var waiting, paused, running, failed, done, cancelled int
		if err := rows.Scan(&key, &state, &sealed, &waiting, &paused, &running, &failed, &done, &cancelled); err != nil {
			return wrap("read the groups", err)
		}
		seal := "yes"
		if !sealed {
			seal = "no: never ends"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\n", key, state, seal, waiting, paused, running, failed, done, cancelled)
	}
	if err := rows.Err(); err != nil {
		return wrap("read the groups", err)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if total > listed {
		fmt.Fprintf(out, "… and %d more\n", total-listed)
	}
	return nil
}

// scheduleList prints the schedules of the application with their next
// and last tick: those of the code, then the dynamic ones, soonest first.
func (q *Queue) scheduleList(ctx context.Context, out io.Writer) error {
	var dynamic int
	if err := q.db.Pool().QueryRow(ctx, `SELECT count(*) FROM gosei_jobs_schedules WHERE dynamic`).Scan(&dynamic); err != nil {
		return wrap("read the schedules", err)
	}
	if len(q.scheduled)+dynamic == 0 {
		return nil
	}
	names := append([]string(nil), q.scheduled...)
	slices.Sort(names)
	var list []jobs.ScheduleInfo
	for _, name := range names {
		info, err := q.Scheduled(ctx, name)
		if err != nil {
			return err
		}
		list = append(list, info)
	}
	rows, err := q.db.Pool().Query(ctx, `SELECT name, spec, zone, kind, next_tick, coalesce(last_tick, 'epoch'::timestamptz)
		FROM gosei_jobs_schedules WHERE dynamic ORDER BY next_tick, name LIMIT $1`, listed)
	if err != nil {
		return wrap("read the schedules", err)
	}
	dyn, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (jobs.ScheduleInfo, error) {
		i := jobs.ScheduleInfo{Dynamic: true}
		err := row.Scan(&i.Name, &i.Spec, &i.Zone, &i.Kind, &i.Next, &i.Last)
		if i.Last.Equal(time.Unix(0, 0)) {
			i.Last = time.Time{}
		}
		return i, err
	})
	if err != nil {
		return wrap("read the schedules", err)
	}
	list = append(list, dyn...)
	fmt.Fprintln(out, "\nSchedules:")
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SCHEDULE\tCRON\tZONE\tJOB\tNEXT RUN\tLAST RUN")
	for _, s := range list {
		name := s.Name
		if s.Dynamic {
			name += " (dynamic)"
		}
		last := "-"
		if !s.Last.IsZero() {
			last = s.Last.UTC().Format(timeFormat) + " UTC"
		}
		kind := s.Kind
		if q.kinds[kind] == nil {
			kind += " (not handled)"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", name, s.Spec, s.Zone, kind, s.Next.UTC().Format(timeFormat)+" UTC", last)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if dynamic > listed {
		fmt.Fprintf(out, "… and %d more dynamic schedules\n", dynamic-listed)
	}
	return nil
}

const listed = 20

// errorList prints the jobs that are retrying or failed, newest first.
func (q *Queue) errorList(ctx context.Context, out io.Writer, wide bool) error {
	const where = "state = 'failed' OR (state = 'pending' AND attempts > 0)"
	var total int
	if err := q.db.Pool().QueryRow(ctx, "SELECT count(*) FROM gosei_jobs WHERE "+where).Scan(&total); err != nil {
		return wrap("read the jobs", err)
	}
	if total == 0 {
		return nil
	}
	rows, err := q.db.Pool().Query(ctx, `SELECT uid::text, kind, state, attempts, run_at, coalesce(last_error, '')
		FROM gosei_jobs WHERE `+where+` ORDER BY id DESC LIMIT $1`, listed)
	if err != nil {
		return wrap("read the jobs", err)
	}
	defer rows.Close()

	cutAny := false
	fmt.Fprintln(out, "\nJobs with errors, newest first:")
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tKIND\tSTATE\tATTEMPTS\tNEXT ATTEMPT\tLAST ERROR")
	for rows.Next() {
		var id, kind, state, lastErr string
		var attempts int
		var next time.Time
		if err := rows.Scan(&id, &kind, &state, &attempts, &next, &lastErr); err != nil {
			return wrap("read the jobs", err)
		}
		when := "-"
		if state == "pending" {
			state = "retrying"
			when = next.UTC().Format(timeFormat)
		}
		if !wide && utf8.RuneCountInString(lastErr) > 80 {
			lastErr, cutAny = string([]rune(lastErr)[:77])+"...", true
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\t%s\n", id, kind, state, attempts, when, lastErr)
	}
	if err := rows.Err(); err != nil {
		return wrap("read the jobs", err)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if total > listed {
		fmt.Fprintf(out, "… and %d more\n", total-listed)
	}
	if cutAny {
		fmt.Fprintln(out, `An error ending in "..." is cut: "jobs status --wide" shows it whole.`)
	}
	return nil
}

// retry puts the failed jobs of one kind, one job or all back in the
// queue, from attempt 1, and wakes the workers.
func (q *Queue) retry(ctx context.Context, out io.Writer, who string) error {
	id, byID := parseID(who)
	if who != "" && !byID && !q.knownKind(ctx, who) {
		return fmt.Errorf("jobs retry: no kind of job %q; \"jobs status\" lists the kinds", who)
	}
	var n int64
	err := pgx.BeginFunc(ctx, q.db.Pool(), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE gosei_jobs SET state = 'pending', attempts = 0, run_at = $4, finished_at = NULL
			WHERE state = 'failed' AND ($1 = '' OR kind = $1 OR ($2 AND uid::text = $3))`, who, byID, id, q.clock.Now())
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		_, err = tx.Exec(ctx, `SELECT pg_notify('`+notifyChannel+`', '')`)
		return err
	})
	if err != nil {
		return wrap("re-queue the failed jobs", err)
	}
	switch {
	case byID && n == 0:
		return fmt.Errorf("jobs retry: job %s is not failed (or does not exist); only a failed job is retried", id)
	case byID:
		fmt.Fprintf(out, "re-queued job %s\n", id)
	default:
		subject := "failed jobs"
		if n == 1 {
			subject = "failed job"
		}
		if who != "" {
			subject += " of " + who
		}
		fmt.Fprintf(out, "re-queued %d %s\n", n, subject)
	}
	return nil
}

// cancelJob cancels a job that waits.
func (q *Queue) cancelJob(ctx context.Context, out io.Writer, arg string) error {
	id, ok := parseID(arg)
	if !ok {
		return fmt.Errorf("jobs cancel: %q is not the ID of a job; \"jobs status\" lists the jobs with errors", arg)
	}
	var state string
	err := pgx.BeginFunc(ctx, q.db.Pool(), func(tx pgx.Tx) error {
		now := q.clock.Now()
		var row int64
		err := tx.QueryRow(ctx, `WITH old AS (SELECT id, state FROM gosei_jobs WHERE uid::text = $1 FOR UPDATE),
			upd AS (UPDATE gosei_jobs SET state = 'cancelled', finished_at = $2 WHERE uid::text = $1 AND state IN ('pending', 'failed') RETURNING 1)
			SELECT id, state FROM old`, id, now).Scan(&row, &state)
		if err != nil || (state != "pending" && state != "failed") {
			return err
		}
		// The group of the job may be done by it.
		if _, err := tx.Exec(ctx, lockGroups, []int64{row}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, endGroupsOfJobs, []int64{row}, q.hooked, now)
		return err
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("jobs cancel: no job %s (a finished job is deleted after the retention)", id)
	case err != nil:
		return wrap("cancel the job", err)
	case state == "running":
		return fmt.Errorf("jobs cancel: job %s is running; a running job cannot be cancelled", id)
	case state == "done" || state == "cancelled":
		return fmt.Errorf("jobs cancel: job %s is already %s", id, state)
	}
	fmt.Fprintf(out, "cancelled job %s\n", id)
	return nil
}

// jobID matches the ID of a job, a UUID.
var jobID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// parseID returns s in the form the table shows a job ID in, and whether
// it is one.
func parseID(s string) (string, bool) {
	if !jobID.MatchString(s) {
		return "", false
	}
	return strings.ToLower(s), true
}

// knownKind reports whether kind is handled in this application or has
// jobs in the table.
func (q *Queue) knownKind(ctx context.Context, kind string) bool {
	if q.kinds[kind] != nil {
		return true
	}
	var found bool
	_ = q.db.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gosei_jobs WHERE kind = $1)`, kind).Scan(&found)
	return found
}

// runSchedule enqueues one run of a schedule now, the way a tick does: the
// job of the schedule, with now as its tick and the uniqueness key of that
// tick, so that a tick of the same second is not run twice. The row of the
// schedule is not moved: its next ticks come as before.
func (q *Queue) runSchedule(ctx context.Context, out io.Writer, name string) error {
	s := q.schedules[name]
	if s == nil {
		// A schedule of the code is named after its module, "newsletter:weekly";
		// "weekly" names it when one module alone has it.
		var found []string
		for _, n := range q.scheduled {
			if strings.HasSuffix(n, ":"+name) {
				found = append(found, n)
			}
		}
		if len(found) > 1 {
			slices.Sort(found)
			return fmt.Errorf("jobs run: %q names several schedules (%s): give the whole name", name, strings.Join(found, ", "))
		}
		if len(found) == 1 {
			name, s = found[0], q.schedules[found[0]]
		}
	}
	var kind *string
	var spec, zone string
	var payload []byte
	err := q.db.Pool().QueryRow(ctx, `SELECT spec, zone, kind, payload FROM gosei_jobs_schedules WHERE name = $1 AND dynamic`, name).
		Scan(&spec, &zone, &kind, &payload)
	switch {
	case err == nil:
		if s, err = jobs.RestoreSchedule(name, spec, zone, *kind, payload); err != nil {
			return fmt.Errorf("jobs run: %w", err)
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return wrap("read schedule "+name, err)
	case s == nil:
		known := append([]string(nil), q.scheduled...)
		slices.Sort(known)
		return fmt.Errorf("jobs run: no schedule %q: not in the code of the application (%s) nor a dynamic one; \"jobs status\" lists them",
			name, strings.Join(known, ", "))
	}
	if q.kinds[s.Kind] == nil {
		return fmt.Errorf("jobs run: schedule %q enqueues %q, which no module of this application handles", name, s.Kind)
	}
	now := q.clock.Now()
	tick := now.Truncate(time.Second)
	var r jobRows
	id := r.add(s.Kind, s.Payload, tick, s.UniqueKey(tick), "")
	if _, err := q.db.Pool().Exec(ctx, insertJobs, r.args(ctx, now)...); err != nil {
		return wrap("enqueue a run of schedule "+name, err)
	}
	var stored bool
	if err := q.db.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gosei_jobs WHERE uid = $1::uuid)`, id).Scan(&stored); err != nil {
		return wrap("enqueue a run of schedule "+name, err)
	}
	if !stored {
		fmt.Fprintf(out, "schedule %s: a run of this second (%s) is queued already; nothing added\n", name, tick.UTC().Format(timeFormat))
		return nil
	}
	q.log.InfoContext(ctx, "jobs.scheduled", "schedule", name, "kind", s.Kind, "tick", tick, "manual", true)
	fmt.Fprintf(out, "schedule %s: enqueued job %s (%s) to run now; a worker of the application runs it\n", name, id, s.Kind)
	return nil
}
