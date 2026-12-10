package outbox

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ifzenelse-team/gosei"
)

// Commands implements gosei.CommandProvider: the "events" command.
func (o *Outbox) Commands() []gosei.Command {
	return []gosei.Command{{
		Name:    "events",
		Summary: "inspect the deliveries of events and retry the failed ones (status, retry [subscriber]); the contract of the public events (contract [--write|--check])",
		Run:     o.command,
	}}
}

const usage = `Usage: events <action>

Actions:
  status                the deliveries of every subscriber: pending, retrying, failed;
                        the events published while no module subscribed to them;
                        with a broker, the events published to it and received from it
                        and the messages it sent that the application could not take;
                        then the deliveries that failed, with their last error
  retry                 deliver every failed delivery again, from attempt 1
  retry <subscriber>    the same for one subscriber ("notifications:orders.created")
                        or every subscription of one module ("notifications");
                        "broker" for the events relayed to the broker
  contract              print the contract of the public events (WithBroker in main.go):
                        the JSON Schema of their data, which consumers check against
  contract --write      write it to events.json, refusing a change that breaks a consumer
  contract --check      fail when events.json is not what the code publishes
`

func (o *Outbox) command(ctx context.Context, out io.Writer, args []string) error {
	fs := flag.NewFlagSet("events", flag.ContinueOnError)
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
		return o.db.Connected(ctx, func(ctx context.Context) error { return o.status(ctx, out) })
	case "retry":
		return o.db.Connected(ctx, func(ctx context.Context) error { return o.retry(ctx, out, fs.Arg(1)) })
	case "contract":
		return o.contract(out, fs.Args()[1:])
	case "":
		fmt.Fprint(out, usage)
		return errors.New("events: an action is required")
	default:
		fmt.Fprint(out, usage)
		return fmt.Errorf("events: unknown action %q", fs.Arg(0))
	}
}

type counts struct{ pending, retrying, failed, delivered int }

func (o *Outbox) status(ctx context.Context, out io.Writer) error {
	rows, err := o.db.Pool().Query(ctx, `SELECT subscriber,
		count(*) FILTER (WHERE state = 'pending' AND attempts = 0),
		count(*) FILTER (WHERE state = 'pending' AND attempts > 0),
		count(*) FILTER (WHERE state = 'failed'),
		count(*) FILTER (WHERE state = 'delivered')
		FROM gosei_outbox_deliveries GROUP BY subscriber`)
	if err != nil {
		return wrap("read the deliveries", err)
	}
	bySub := map[string]counts{}
	for rows.Next() {
		var name string
		var c counts
		if err := rows.Scan(&name, &c.pending, &c.retrying, &c.failed, &c.delivered); err != nil {
			rows.Close()
			return wrap("read the deliveries", err)
		}
		bySub[name] = c
	}
	if err := rows.Err(); err != nil {
		return wrap("read the deliveries", err)
	}

	names := append(append([]string(nil), o.names...), o.toBroker...)
	slices.Sort(names)
	var unknown []string
	for name := range bySub {
		if !slices.Contains(names, name) {
			unknown = append(unknown, name)
		}
	}
	slices.Sort(unknown)

	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "SUBSCRIBER\tPENDING\tRETRYING\tFAILED\tDELIVERED")
	if len(names)+len(unknown) == 0 {
		fmt.Fprintln(w, "(no module subscribes to events)\t\t\t\t")
	}
	for _, name := range names {
		c := bySub[name]
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\n", name, c.pending, c.retrying, c.failed, c.delivered)
	}
	for _, name := range unknown {
		c := bySub[name]
		fmt.Fprintf(w, "%s (not subscribed in this application)\t%d\t%d\t%d\t%d\n", name, c.pending, c.retrying, c.failed, c.delivered)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if len(unknown) > 0 {
		fmt.Fprintln(out, "\nDeliveries to a subscriber that is not in this application are left alone: an instance of\n"+
			"another version may still handle them. If the subscription was removed, delete them with\n"+
			"DELETE FROM gosei_outbox_deliveries WHERE subscriber = '<subscriber>'.")
	}
	if err := o.unheardStatus(ctx, out); err != nil {
		return err
	}
	if err := o.brokerStatus(ctx, out); err != nil {
		return err
	}
	return o.errorList(ctx, out)
}

// unheardStatus prints the events published while no module subscribed to
// them, within the retention: delivered to nobody.
func (o *Outbox) unheardStatus(ctx context.Context, out io.Writer) error {
	rows, err := o.db.Pool().Query(ctx, `SELECT name, count(*), max(published_at)
		FROM gosei_outbox_unheard GROUP BY name ORDER BY name`)
	if err != nil {
		return wrap("read the events published to nobody", err)
	}
	defer rows.Close()
	var w *tabwriter.Writer
	for rows.Next() {
		var name string
		var n int
		var last time.Time
		if err := rows.Scan(&name, &n, &last); err != nil {
			return wrap("read the events published to nobody", err)
		}
		if w == nil {
			fmt.Fprintf(out, "\nPublished while no module subscribed to them, so delivered to nobody (within EVENTS__RETENTION, %s):\n", o.cfg.Retention)
			w = tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "EVENT\tPUBLISHED\tLAST")
		}
		fmt.Fprintf(w, "%s\t%d\t%s\n", name, n, last.UTC().Format("2006-01-02 15:04:05"))
	}
	if err := rows.Err(); err != nil {
		return wrap("read the events published to nobody", err)
	}
	if w == nil {
		return nil
	}
	if err := w.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(out, "A subscriber added later gets only the events published after it is deployed.")
	return nil
}

// brokerStatus prints what crosses the broker: the events published to it,
// the events received from it, and the messages it sent that the
// application could not take.
func (o *Outbox) brokerStatus(ctx context.Context, out io.Writer) error {
	var rejected int
	if err := o.db.Pool().QueryRow(ctx, "SELECT count(*) FROM gosei_outbox_rejected").Scan(&rejected); err != nil {
		return wrap("read the rejected messages", err)
	}
	if o.broker == nil && rejected == 0 {
		return nil
	}
	received := map[string]int{}
	rows, err := o.db.Pool().Query(ctx, "SELECT name, count(*) FROM gosei_outbox_events WHERE source <> '' GROUP BY name")
	if err != nil {
		return wrap("read the received events", err)
	}
	for rows.Next() {
		var name string
		var n int
		if err := rows.Scan(&name, &n); err != nil {
			rows.Close()
			return wrap("read the received events", err)
		}
		received[name] = n
	}
	if err := rows.Err(); err != nil {
		return wrap("read the received events", err)
	}

	if o.broker != nil {
		fmt.Fprintf(out, "\nBroker (source and consumer group %q):\n", o.app)
		w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "DIRECTION\tEVENT\tSUBJECT\tRECEIVED")
		if len(o.publicNames)+len(o.foreign) == 0 {
			fmt.Fprintln(w, "(no event is published to or received from the broker)\t\t\t")
		}
		for _, name := range o.publicNames {
			fmt.Fprintf(w, "out\t%s\t%s\t-\n", name, o.broker.Subject(name))
		}
		for _, name := range o.foreign {
			fmt.Fprintf(w, "in\t%s\t%s\t%d\n", name, o.broker.Subject(name), received[name])
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
	if rejected == 0 {
		return nil
	}
	list, err := o.db.Pool().Query(ctx, `SELECT id, received_at, subject, event, source, error FROM gosei_outbox_rejected ORDER BY id DESC LIMIT $1`, listed)
	if err != nil {
		return wrap("read the rejected messages", err)
	}
	defer list.Close()
	fmt.Fprintln(out, "\nMessages of the broker the application could not take, newest first:")
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tRECEIVED\tSUBJECT\tEVENT\tSOURCE\tERROR")
	for list.Next() {
		var id int64
		var at time.Time
		var subject, event, source, reason string
		if err := list.Scan(&id, &at, &subject, &event, &source, &reason); err != nil {
			return wrap("read the rejected messages", err)
		}
		if len(reason) > 80 {
			reason = reason[:77] + "..."
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\n", id, at.UTC().Format("2006-01-02 15:04:05"), subject, dash(event), dash(source), reason)
	}
	if err := list.Err(); err != nil {
		return wrap("read the rejected messages", err)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if rejected > listed {
		fmt.Fprintf(out, "… and %d more\n", rejected-listed)
	}
	fmt.Fprintln(out, "They stay in gosei_outbox_rejected, with their data, until you delete them:\n"+
		"DELETE FROM gosei_outbox_rejected WHERE id = <id> (or all of them).")
	return nil
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

const listed = 20

// errorList prints the deliveries that are retrying or failed, newest
// first.
func (o *Outbox) errorList(ctx context.Context, out io.Writer) error {
	var total int
	if err := o.db.Pool().QueryRow(ctx,
		"SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'failed' OR (state = 'pending' AND attempts > 0)").Scan(&total); err != nil {
		return wrap("read the deliveries", err)
	}
	if total == 0 {
		return nil
	}
	rows, err := o.db.Pool().Query(ctx, `SELECT e.id::text, e.name, d.subscriber, d.state, d.attempts, d.next_attempt_at, coalesce(d.last_error, '')
		FROM gosei_outbox_deliveries d JOIN gosei_outbox_events e ON e.id = d.event_id
		WHERE d.state = 'failed' OR (d.state = 'pending' AND d.attempts > 0)
		ORDER BY d.id DESC LIMIT $1`, listed)
	if err != nil {
		return wrap("read the deliveries", err)
	}
	defer rows.Close()

	fmt.Fprintln(out, "\nDeliveries with errors, newest first:")
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "EVENT ID\tEVENT\tSUBSCRIBER\tSTATE\tATTEMPTS\tNEXT ATTEMPT\tLAST ERROR")
	for rows.Next() {
		var id, name, sub, state, lastErr string
		var attempts int
		var next time.Time
		if err := rows.Scan(&id, &name, &sub, &state, &attempts, &next, &lastErr); err != nil {
			return wrap("read the deliveries", err)
		}
		when := "-"
		if state == "pending" {
			state = "retrying"
			when = next.UTC().Format("2006-01-02 15:04:05")
		}
		if len(lastErr) > 80 {
			lastErr = lastErr[:77] + "..."
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", id, name, sub, state, attempts, when, lastErr)
	}
	if err := rows.Err(); err != nil {
		return wrap("read the deliveries", err)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if total > listed {
		fmt.Fprintf(out, "… and %d more\n", total-listed)
	}
	return nil
}

// retry puts the failed deliveries of one subscriber, one module or all
// back in the queue, from attempt 1, and wakes the relays.
func (o *Outbox) retry(ctx context.Context, out io.Writer, who string) error {
	if who != "" && !o.known(ctx, who) {
		return fmt.Errorf("events retry: no subscriber or module %q; \"events status\" lists the subscribers", who)
	}
	var n int64
	err := pgx.BeginFunc(ctx, o.db.Pool(), func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE gosei_outbox_deliveries SET state = 'pending', attempts = 0, next_attempt_at = now()
			WHERE state = 'failed' AND ($1 = '' OR subscriber = $1 OR split_part(subscriber, ':', 1) = $1)`, who)
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		_, err = tx.Exec(ctx, notify)
		return err
	})
	if err != nil {
		return wrap("re-queue the failed deliveries", err)
	}
	subject := "failed deliveries"
	if who != "" {
		subject += " of " + who
	}
	if n == 1 {
		subject = strings.Replace(subject, "deliveries", "delivery", 1)
	}
	fmt.Fprintf(out, "re-queued %d %s\n", n, subject)
	return nil
}

// known reports whether who names a subscription or a module, of this
// application or in the table.
func (o *Outbox) known(ctx context.Context, who string) bool {
	if len(o.toBroker) > 0 && (who == BrokerSubscriber || slices.Contains(o.toBroker, who)) {
		return true
	}
	for _, s := range o.subs {
		if s.Name == who || s.Module == who {
			return true
		}
	}
	var found bool
	_ = o.db.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM gosei_outbox_deliveries
		WHERE subscriber = $1 OR split_part(subscriber, ':', 1) = $1)`, who).Scan(&found)
	return found
}
