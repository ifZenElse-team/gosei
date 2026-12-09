package jobs

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Cron is a parsed cron expression: five fields — minute, hour, day of the
// month, month, day of the week — or one of the shortcuts @yearly
// (@annually), @monthly, @weekly, @daily (@midnight) and @hourly.
//
//	┌───────────── minute        0–59
//	│ ┌─────────── hour          0–23
//	│ │ ┌───────── day of month  1–31
//	│ │ │ ┌─────── month         1–12 or JAN–DEC
//	│ │ │ │ ┌───── day of week   0–7 or SUN–SAT (0 and 7 are Sunday)
//	│ │ │ │ │
//	0 9 * * MON
//
// A field is a list of items separated by commas; an item is * (every
// value), a value, a range a-b, or either of them followed by /step:
// */15, 10-50/20, 5/10 (from 5 to the end, every 10). Names are not case
// sensitive. When both the day of the month and the day of the week are
// restricted (neither starts with *), a day matches when either does, as
// in every cron since Vixie's; otherwise both must match.
//
// A cron expression describes wall-clock times in a time zone; see Next for
// what happens when the clocks change.
type Cron struct {
	spec    string
	minute  uint64 // bit i: minute i
	hour    uint64
	dom     uint64 // bits 1–31
	month   uint64 // bits 1–12
	dow     uint64 // bits 0–6
	domStar bool
	dowStar bool
}

var shortcuts = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

var (
	monthNames = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
	dayNames   = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}
)

// ParseCron parses a cron expression. The error says which field is wrong
// and why. An expression that can never fire, like "0 0 30 2 *", is an
// error too.
func ParseCron(spec string) (*Cron, error) {
	expr := strings.TrimSpace(spec)
	if strings.HasPrefix(expr, "@") {
		full, ok := shortcuts[strings.ToLower(expr)]
		if !ok {
			return nil, fmt.Errorf("cron %q: unknown shortcut; use @yearly, @annually, @monthly, @weekly, @daily, @midnight or @hourly", spec)
		}
		expr = full
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron %q: %d fields; want five — minute, hour, day of month, month, day of week — e.g. \"0 9 * * MON\"", spec, len(fields))
	}
	c := &Cron{spec: spec}
	var err error
	if c.minute, err = parseField(fields[0], "minute", 0, 59, nil); err != nil {
		return nil, fmt.Errorf("cron %q: %w", spec, err)
	}
	if c.hour, err = parseField(fields[1], "hour", 0, 23, nil); err != nil {
		return nil, fmt.Errorf("cron %q: %w", spec, err)
	}
	if c.dom, err = parseField(fields[2], "day of month", 1, 31, nil); err != nil {
		return nil, fmt.Errorf("cron %q: %w", spec, err)
	}
	if c.month, err = parseField(fields[3], "month", 1, 12, monthNames); err != nil {
		return nil, fmt.Errorf("cron %q: %w", spec, err)
	}
	if c.dow, err = parseField(fields[4], "day of week", 0, 7, dayNames); err != nil {
		return nil, fmt.Errorf("cron %q: %w", spec, err)
	}
	if c.dow&(1<<7) != 0 { // 7 is Sunday too
		c.dow = c.dow&^(1<<7) | 1
	}
	c.domStar = strings.HasPrefix(fields[2], "*")
	c.dowStar = strings.HasPrefix(fields[4], "*")
	if c.dowStar && !c.possibleDay() {
		return nil, fmt.Errorf("cron %q: no month of the expression has a day of the expression; it would never fire", spec)
	}
	return c, nil
}

// possibleDay reports whether some month of the expression has some day of
// the month of the expression (February counting 29 days).
func (c *Cron) possibleDay() bool {
	for m := 1; m <= 12; m++ {
		if c.month&(1<<m) == 0 {
			continue
		}
		last := daysIn(time.Month(m), 2000) // a leap year
		for d := 1; d <= last; d++ {
			if c.dom&(1<<d) != 0 {
				return true
			}
		}
	}
	return false
}

func parseField(field, what string, lo, hi int, names map[string]int) (uint64, error) {
	var bits uint64
	for item := range strings.SplitSeq(field, ",") {
		if item == "" {
			return 0, fmt.Errorf("the %s field %q has an empty item", what, field)
		}
		rng, stepText, hasStep := strings.Cut(item, "/")
		step := 1
		if hasStep {
			n, err := strconv.Atoi(stepText)
			if err != nil || n <= 0 {
				return 0, fmt.Errorf("the %s field %q has the step %q; a step is a positive number", what, field, stepText)
			}
			step = n
		}
		var from, to int
		switch {
		case rng == "*":
			from, to = lo, hi
		case strings.Contains(rng, "-"):
			a, b, _ := strings.Cut(rng, "-")
			var err error
			if from, err = value(a, what, lo, hi, names); err != nil {
				return 0, err
			}
			if to, err = value(b, what, lo, hi, names); err != nil {
				return 0, err
			}
			if from > to {
				return 0, fmt.Errorf("the %s field has the range %q, which ends before it starts", what, rng)
			}
		default:
			n, err := value(rng, what, lo, hi, names)
			if err != nil {
				return 0, err
			}
			from, to = n, n
			if hasStep {
				to = hi // 5/10: from 5 to the end, every 10
			}
		}
		for v := from; v <= to; v += step {
			bits |= 1 << v
		}
	}
	return bits, nil
}

func value(s, what string, lo, hi int, names map[string]int) (int, error) {
	if n, ok := names[strings.ToLower(s)]; ok {
		return n, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("the %s field has %q, which is not a number%s", what, s, nameHint(names))
	}
	if n < lo || n > hi {
		return 0, fmt.Errorf("the %s field has %d, outside %d–%d", what, n, lo, hi)
	}
	return n, nil
}

func nameHint(names map[string]int) string {
	switch len(names) {
	case 12:
		return " or a month name (JAN–DEC)"
	case 7:
		return " or a day name (SUN–SAT)"
	}
	return ""
}

// String returns the expression as it was given.
func (c *Cron) String() string { return c.spec }

func (c *Cron) dayMatches(y int, m time.Month, d int) bool {
	inDom := c.dom&(1<<d) != 0
	inDow := c.dow&(1<<int(time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Weekday())) != 0
	if c.domStar || c.dowStar {
		return inDom && inDow
	}
	return inDom || inDow
}

// Next returns the first time strictly after after at which the expression
// fires in loc, or the zero time if it does not fire within eight years.
//
// The expression is matched against the wall clock of loc. When the clocks
// change:
//
//   - a wall-clock time that does not exist that day (skipped when the
//     clocks go forward) fires once, at the moment the clocks jump: a daily
//     "30 2 * * *" fires at 03:00 on the day the clocks go from 02:00 to
//     03:00, and every matching time inside the gap fires that once;
//   - a wall-clock time that occurs twice (when the clocks go back) fires
//     once, at its first occurrence: "30 2 * * *" fires at 02:30 summer
//     time, not again an hour later, and "*/15 * * * *" does not fire
//     during the repeated hour.
func (c *Cron) Next(after time.Time, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	w := after.In(loc)
	// Wall-clock fields, starting at the minute after the wall time of after.
	y, mo, d, h, mi := w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute()+1
	limit := w.Year() + 8
	for y <= limit {
		if mi > 59 {
			mi, h = 0, h+1
		}
		if h > 23 {
			h, d = 0, d+1
		}
		if d > daysIn(mo, y) {
			d, mo = 1, mo+1
		}
		if mo > 12 {
			mo, y = 1, y+1
			continue
		}
		switch {
		case c.month&(1<<mo) == 0:
			mo, d, h, mi = mo+1, 1, 0, 0
		case !c.dayMatches(y, mo, d):
			d, h, mi = d+1, 0, 0
		case c.hour&(1<<h) == 0:
			h, mi = h+1, 0
		case c.minute&(1<<mi) == 0:
			mi++
		default:
			if t := resolve(y, mo, d, h, mi, loc); t.After(after) {
				return t
			}
			mi++
		}
	}
	return time.Time{}
}

// resolve returns the instant of a wall-clock time in loc: its first
// occurrence when it occurs twice, the end of the gap when it does not
// occur at all.
func resolve(y int, mo time.Month, d, h, mi int, loc *time.Location) time.Time {
	t := time.Date(y, mo, d, h, mi, 0, 0, loc)
	if t.Day() != d || t.Hour() != h || t.Minute() != mi {
		// In a gap: the clocks jumped over this time. Fire when they jump.
		start, _ := t.ZoneBounds()
		return start
	}
	// The same wall time an offset earlier, in the period before t's, is
	// its first occurrence if the clocks went back in between.
	start, _ := t.ZoneBounds()
	if start.IsZero() {
		return t
	}
	_, before := start.Add(-time.Nanosecond).Zone()
	_, now := t.Zone()
	if before > now {
		earlier := t.Add(-time.Duration(before-now) * time.Second)
		if earlier.Before(start) {
			if e := earlier.In(loc); e.Day() == d && e.Hour() == h && e.Minute() == mi {
				return earlier
			}
		}
	}
	return t
}

func daysIn(m time.Month, y int) int {
	return time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day()
}
