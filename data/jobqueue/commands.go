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

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei"
)

// Commands implements gosei.CommandProvider: the "jobs" command.
func (q *Queue) Commands() []gosei.Command {
	return []gosei.Command{{
		Name:    "jobs",
		Summary: "inspect the queue of jobs, retry failed jobs, cancel waiting ones (status, retry [kind|id], cancel <id>)",
		Run:     q.command,
	}}
}

const usage = `Usage: jobs <action>

Actions:
  status         the jobs of every kind: pending, running, retrying, failed, done;
                 the schedules with their next tick; the jobs that failed, with their last error
  retry          run every failed job again, from attempt 1
  retry <kind>   the same for one kind ("campaigns.send")
  retry <id>     the same for one job
  cancel <id>    cancel a job that waits — pending, retrying or failed; a running job cannot be cancelled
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
	case "status":
		return q.db.Connected(ctx, func(ctx context.Context) error { return q.status(ctx, out) })
	case "retry":
		return q.db.Connected(ctx, func(ctx context.Context) error { return q.retry(ctx, out, fs.Arg(1)) })
	case "cancel":
		if fs.Arg(1) == "" {
			fmt.Fprint(out, usage)
			return errors.New("jobs cancel: name the job by its ID; \"jobs status\" lists the jobs with errors")
		}
		return q.db.Connected(ctx, func(ctx context.Context) error { return q.cancelJob(ctx, out, fs.Arg(1)) })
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

func (q *Queue) status(ctx context.Context, out io.Writer) error {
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
	if err := q.scheduleList(ctx, out); err != nil {
		return err
	}
	return q.errorList(ctx, out)
}

// scheduleList prints the schedules of the application with their next
// and last tick.
func (q *Queue) scheduleList(ctx context.Context, out io.Writer) error {
	if len(q.scheduled) == 0 {
		return nil
	}
	type row struct{ next, last *time.Time }
	stored := map[string]row{}
	rows, err := q.db.Pool().Query(ctx, `SELECT name, next_tick, last_tick FROM gosei_jobs_schedules WHERE name = ANY($1)`, q.scheduled)
	if err != nil {
		return wrap("read the schedules", err)
	}
	for rows.Next() {
		var name string
		var r row
		if err := rows.Scan(&name, &r.next, &r.last); err != nil {
			rows.Close()
			return wrap("read the schedules", err)
		}
		stored[name] = r
	}
	if err := rows.Err(); err != nil {
		return wrap("read the schedules", err)
	}
	names := append([]string(nil), q.scheduled...)
	slices.Sort(names)
	fmt.Fprintln(out, "\nSchedules:")
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SCHEDULE\tCRON\tZONE\tJOB\tNEXT RUN\tLAST RUN")
	for _, name := range names {
		s := q.schedules[name]
		r, ok := stored[name]
		// Not yet registered by a running instance: its first tick.
		next := s.Next(q.clock.Now()).UTC().Format(timeFormat) + " UTC"
		if ok && r.next != nil {
			next = r.next.UTC().Format(timeFormat) + " UTC"
		}
		last := "-"
		if ok && r.last != nil {
			last = r.last.UTC().Format(timeFormat) + " UTC"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", name, s.Spec, s.Zone, s.Kind, next, last)
	}
	return w.Flush()
}

const listed = 20

// errorList prints the jobs that are retrying or failed, newest first.
func (q *Queue) errorList(ctx context.Context, out io.Writer) error {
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
		if len(lastErr) > 80 {
			lastErr = lastErr[:77] + "..."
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
	err := q.db.Pool().QueryRow(ctx, `WITH old AS (SELECT state FROM gosei_jobs WHERE uid::text = $1 FOR UPDATE),
		upd AS (UPDATE gosei_jobs SET state = 'cancelled', finished_at = $2 WHERE uid::text = $1 AND state IN ('pending', 'failed') RETURNING 1)
		SELECT state FROM old`, id, q.clock.Now()).Scan(&state)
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
