package outbox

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
)

// Commands implements gosei.CommandProvider: the "events" command.
func (o *Outbox) Commands() []gosei.Command {
	return []gosei.Command{{
		Name:    "events",
		Summary: "inspect the deliveries of events, retry or discard the failed ones (status [--wide], retry [subscriber], discard <event ID|subscriber>); the contract of the public events (contract [--write|--check])",
		Run:     o.command,
	}}
}

const usage = `Usage: events <action>

Actions:
  status                the deliveries of every subscriber: pending, retrying, failed;
                        the events published while no module subscribed to them;
                        with a broker, the events published to it and received from it
                        and the messages it sent that the application could not take;
                        then the deliveries that failed, with their last error cut
                        at 80 characters
  status --wide         the same, with every error whole
  retry                 deliver every failed delivery again, from attempt 1
  retry <subscriber>    the same for one subscriber ("notifications:orders.created")
                        or every subscription of one module ("notifications");
                        "broker" for the events relayed to the broker
  discard <event ID>    delete the failed (parked) deliveries of one event, for good:
                        lists them and asks; --yes without a terminal
  discard <subscriber>  the same for every failed delivery of one subscriber or module,
                        and every delivery to a subscriber not in this application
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
		wide := false
		for _, a := range fs.Args()[1:] {
			if a != "--wide" && a != "-wide" {
				return fmt.Errorf("events status: unknown argument %q; --wide shows every error whole", a)
			}
			wide = true
		}
		return o.db.Connected(ctx, func(ctx context.Context) error { return o.status(ctx, out, wide) })
	case "discard":
		return o.db.Connected(ctx, func(ctx context.Context) error { return o.discard(ctx, out, fs.Args()[1:]) })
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

func (o *Outbox) status(ctx context.Context, out io.Writer, wide bool) error {
	rows, err := o.db.Pool().Query(ctx, `SELECT subscriber,
		count(*) FILTER (WHERE state = 'pending' AND last_error IS NULL),
		count(*) FILTER (WHERE state = 'pending' AND last_error IS NOT NULL),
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
			"events discard <subscriber>.")
	}
	if err := o.unheardStatus(ctx, out); err != nil {
		return err
	}
	if err := o.brokerStatus(ctx, out, wide); err != nil {
		return err
	}
	return o.errorList(ctx, out, wide)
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
func (o *Outbox) brokerStatus(ctx context.Context, out io.Writer, wide bool) error {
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
		reason = cut(reason, wide)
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
func (o *Outbox) errorList(ctx context.Context, out io.Writer, wide bool) error {
	var total int
	if err := o.db.Pool().QueryRow(ctx,
		"SELECT count(*) FROM gosei_outbox_deliveries WHERE state = 'failed' OR (state = 'pending' AND last_error IS NOT NULL)").Scan(&total); err != nil {
		return wrap("read the deliveries", err)
	}
	if total == 0 {
		return nil
	}
	rows, err := o.db.Pool().Query(ctx, `SELECT e.id::text, e.name, d.subscriber, d.state, d.attempts, d.next_attempt_at, coalesce(d.last_error, '')
		FROM gosei_outbox_deliveries d JOIN gosei_outbox_events e ON e.id = d.event_id
		WHERE d.state = 'failed' OR (d.state = 'pending' AND d.last_error IS NOT NULL)
		ORDER BY d.id DESC LIMIT $1`, listed)
	if err != nil {
		return wrap("read the deliveries", err)
	}
	defer rows.Close()

	cutAny := false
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
		if short := cut(lastErr, wide); short != lastErr {
			lastErr, cutAny = short, true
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
	if !wide && cutAny {
		fmt.Fprintln(out, `An error ending in "..." is cut: "events status --wide" shows it whole.`)
	}
	return nil
}

// cut shortens an error to 80 characters for the table, unless wide.
func cut(s string, wide bool) string {
	if wide || utf8.RuneCountInString(s) <= 80 {
		return s
	}
	return string([]rune(s)[:77]) + "..."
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

// eventID matches the ID of an event, a UUID.
var eventID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// discard deletes failed deliveries for good — of one event, or of one
// subscriber or module —, after saying which and asking. The deliveries to
// a subscriber this application does not have are deleted whatever their
// state: nothing here delivers them.
func (o *Outbox) discard(ctx context.Context, out io.Writer, args []string) error {
	var who string
	yes := false
	for _, a := range args {
		switch {
		case a == "--yes" || a == "-yes" || a == "-y":
			yes = true
		case who == "" && !strings.HasPrefix(a, "-"):
			who = a
		default:
			return fmt.Errorf("events discard: unexpected argument %q; name one event ID or one subscriber, and --yes to confirm without a terminal", a)
		}
	}
	if who == "" {
		return errors.New("events discard: name the event ID or the subscriber of the failed deliveries; \"events status\" lists them")
	}
	subscribed := append(append([]string{}, o.names...), o.toBroker...)
	byEvent := eventID.MatchString(who)
	if byEvent {
		who = strings.ToLower(who)
	} else if !o.known(ctx, who) {
		return fmt.Errorf("events discard: no event ID, subscriber or module %q; \"events status\" lists the failed deliveries", who)
	}
	rows, err := o.db.Pool().Query(ctx, `SELECT d.id, e.id::text, e.name, d.subscriber, d.attempts, coalesce(d.last_error, '')
		FROM gosei_outbox_deliveries d JOIN gosei_outbox_events e ON e.id = d.event_id
		WHERE (d.state = 'failed' OR d.state = 'pending' AND NOT d.subscriber = ANY($3))
		AND (CASE WHEN $2 THEN e.id::text = $1 ELSE d.subscriber = $1 OR split_part(d.subscriber, ':', 1) = $1 END)
		ORDER BY d.id`, who, byEvent, subscribed)
	if err != nil {
		return wrap("read the failed deliveries", err)
	}
	type failed struct {
		id                        int64
		event, name, sub, lastErr string
		attempts                  int
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (failed, error) {
		var f failed
		err := r.Scan(&f.id, &f.event, &f.name, &f.sub, &f.attempts, &f.lastErr)
		return f, err
	})
	if err != nil {
		return wrap("read the failed deliveries", err)
	}
	if len(list) == 0 {
		fmt.Fprintf(out, "no failed delivery of %s: nothing to discard\n", who)
		return nil
	}
	noun := "failed deliveries"
	if len(list) == 1 {
		noun = "failed delivery"
	}
	for _, f := range list {
		if !slices.Contains(subscribed, f.sub) {
			noun = strings.Replace(noun, "failed ", "", 1) + " (failed, or to a subscriber not in this application)"
			break
		}
	}
	fmt.Fprintf(out, "Discarding deletes %d %s of %s for good: they are never delivered again.\n", len(list), noun, who)
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "EVENT ID\tEVENT\tSUBSCRIBER\tATTEMPTS\tLAST ERROR")
	for i, f := range list {
		if i == listed {
			break
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%s\n", f.event, f.name, f.sub, f.attempts, cut(f.lastErr, false))
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if len(list) > listed {
		fmt.Fprintf(out, "… and %d more\n", len(list)-listed)
	}
	if !yes {
		ok, err := gosei.Confirm(ctx, out, "Delete them?")
		if err != nil {
			return fmt.Errorf("events discard: %w", err)
		}
		if !ok {
			fmt.Fprintln(out, "nothing deleted")
			return nil
		}
	}
	ids := make([]int64, len(list))
	for i, f := range list {
		ids[i] = f.id
	}
	// Only what was listed, and only while it is still failed (or not
	// this application's): a delivery retried meanwhile is left alone.
	tag, err := o.db.Pool().Exec(ctx, `DELETE FROM gosei_outbox_deliveries
		WHERE id = ANY($1) AND (state = 'failed' OR state = 'pending' AND NOT subscriber = ANY($2))`, ids, subscribed)
	if err != nil {
		return wrap("delete the failed deliveries", err)
	}
	fmt.Fprintf(out, "deleted %d of them\n", tag.RowsAffected())
	return nil
}
