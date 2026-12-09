package jobs_test

import (
	"strings"
	"testing"
	"time"

	"github.com/ifzenelse-team/gosei/jobs"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// ticks returns the first n times spec fires after from, in loc.
func ticks(t *testing.T, spec string, loc *time.Location, from time.Time, n int) []time.Time {
	t.Helper()
	c, err := jobs.ParseCron(spec)
	if err != nil {
		t.Fatalf("ParseCron(%q): %v", spec, err)
	}
	var out []time.Time
	for range n {
		from = c.Next(from, loc)
		out = append(out, from)
	}
	return out
}

func TestCronFieldForms(t *testing.T) {
	utc := time.UTC
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, utc) // a Thursday
	at := func(s string) time.Time {
		tt, err := time.ParseInLocation("2006-01-02 15:04", s, utc)
		if err != nil {
			t.Fatal(err)
		}
		return tt
	}
	for _, tc := range []struct {
		spec string
		want []string
	}{
		{"* * * * *", []string{"2026-01-01 00:01", "2026-01-01 00:02", "2026-01-01 00:03"}},
		{"5 * * * *", []string{"2026-01-01 00:05", "2026-01-01 01:05", "2026-01-01 02:05"}},
		{"0 9 * * *", []string{"2026-01-01 09:00", "2026-01-02 09:00", "2026-01-03 09:00"}},
		{"*/15 * * * *", []string{"2026-01-01 00:15", "2026-01-01 00:30", "2026-01-01 00:45", "2026-01-01 01:00"}},
		{"10-50/20 * * * *", []string{"2026-01-01 00:10", "2026-01-01 00:30", "2026-01-01 00:50", "2026-01-01 01:10"}},
		{"45/10 * * * *", []string{"2026-01-01 00:45", "2026-01-01 00:55", "2026-01-01 01:45"}},
		{"1-3 0 * * *", []string{"2026-01-01 00:01", "2026-01-01 00:02", "2026-01-01 00:03", "2026-01-02 00:01"}},
		{"0,30 12 * * *", []string{"2026-01-01 12:00", "2026-01-01 12:30", "2026-01-02 12:00"}},
		{"0 0 1,15 * *", []string{"2026-01-15 00:00", "2026-02-01 00:00", "2026-02-15 00:00"}},
		{"0 0 1 jan,JUL *", []string{"2026-07-01 00:00", "2027-01-01 00:00"}},
		{"0 0 1 3-5 *", []string{"2026-03-01 00:00", "2026-04-01 00:00", "2026-05-01 00:00", "2027-03-01 00:00"}},
		{"0 8 * * MON-FRI", []string{"2026-01-01 08:00", "2026-01-02 08:00", "2026-01-05 08:00"}},
		{"0 8 * * sat,sun", []string{"2026-01-03 08:00", "2026-01-04 08:00", "2026-01-10 08:00"}},
		{"0 0 * * 7", []string{"2026-01-04 00:00", "2026-01-11 00:00"}}, // 7 is Sunday
		{"0 0 * * 0", []string{"2026-01-04 00:00", "2026-01-11 00:00"}},
		{"0 0 * * 5-7", []string{"2026-01-02 00:00", "2026-01-03 00:00", "2026-01-04 00:00", "2026-01-09 00:00"}},
		{"0 0 */10 * *", []string{"2026-01-11 00:00", "2026-01-21 00:00", "2026-01-31 00:00", "2026-02-01 00:00"}},
		// Both days restricted: either matches (the 13th, or a Friday).
		{"0 0 13 * FRI", []string{"2026-01-02 00:00", "2026-01-09 00:00", "2026-01-13 00:00", "2026-01-16 00:00"}},
		// Day of week restricted, day of month a star: both must match.
		{"0 0 * * FRI", []string{"2026-01-02 00:00", "2026-01-09 00:00"}},
		{"0 0 */2 * FRI", []string{"2026-01-09 00:00", "2026-01-23 00:00", "2026-02-13 00:00"}},
		{"@yearly", []string{"2027-01-01 00:00", "2028-01-01 00:00"}},
		{"@annually", []string{"2027-01-01 00:00"}},
		{"@monthly", []string{"2026-02-01 00:00", "2026-03-01 00:00"}},
		{"@weekly", []string{"2026-01-04 00:00", "2026-01-11 00:00"}},
		{"@daily", []string{"2026-01-02 00:00", "2026-01-03 00:00"}},
		{"@midnight", []string{"2026-01-02 00:00"}},
		{"@hourly", []string{"2026-01-01 01:00", "2026-01-01 02:00"}},
		{"  @DAILY ", []string{"2026-01-02 00:00"}},
	} {
		got := ticks(t, tc.spec, utc, start, len(tc.want))
		for i, w := range tc.want {
			if !got[i].Equal(at(w)) {
				t.Errorf("%q: tick %d is %s, want %s", tc.spec, i+1, got[i].Format("2006-01-02 15:04 Mon"), w)
			}
		}
	}
}

func TestCronInvalidSpecs(t *testing.T) {
	for _, tc := range []struct{ spec, want string }{
		{"", "0 fields; want five"},
		{"* * * *", "4 fields; want five"},
		{"* * * * * *", "6 fields; want five"},
		{"60 * * * *", "the minute field has 60, outside 0–59"},
		{"* 24 * * *", "the hour field has 24, outside 0–23"},
		{"* * 0 * *", "the day of month field has 0, outside 1–31"},
		{"* * 32 * *", "outside 1–31"},
		{"* * * 13 *", "the month field has 13, outside 1–12"},
		{"* * * 0 *", "outside 1–12"},
		{"* * * * 8", "the day of week field has 8, outside 0–7"},
		{"*/0 * * * *", `the step "0"; a step is a positive number`},
		{"*/x * * * *", `the step "x"`},
		{"*/-1 * * * *", `the step "-1"`},
		{"5-1 * * * *", `the range "5-1", which ends before it starts`},
		{"a * * * *", `"a", which is not a number`},
		{"* * * foo *", "or a month name (JAN–DEC)"},
		{"* * * * funday", "or a day name (SUN–SAT)"},
		{"1,,2 * * * *", "has an empty item"},
		{"1- * * * *", `"", which is not a number`},
		{"@every 5m", "unknown shortcut"},
		{"@reboot", "unknown shortcut"},
		{"0 0 30 2 *", "it would never fire"},
		{"0 0 31 4,6,9,11 *", "it would never fire"},
	} {
		_, err := jobs.ParseCron(tc.spec)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ParseCron(%q) = %v; want an error with %q", tc.spec, err, tc.want)
		}
	}
	// Possible on a weekday even if not on that date: not refused.
	if _, err := jobs.ParseCron("0 0 30 2 MON"); err != nil {
		t.Errorf("February 30th or a Monday: %v", err)
	}
}

func TestCronNextAcrossMonthEndsAndLeapYears(t *testing.T) {
	utc := time.UTC
	for _, tc := range []struct {
		spec string
		from time.Time
		want []time.Time
	}{
		{"0 0 31 * *", time.Date(2026, 4, 15, 0, 0, 0, 0, utc), []time.Time{
			time.Date(2026, 5, 31, 0, 0, 0, 0, utc), time.Date(2026, 7, 31, 0, 0, 0, 0, utc), time.Date(2026, 8, 31, 0, 0, 0, 0, utc),
		}},
		{"0 0 29 2 *", time.Date(2025, 3, 1, 0, 0, 0, 0, utc), []time.Time{
			time.Date(2028, 2, 29, 0, 0, 0, 0, utc), time.Date(2032, 2, 29, 0, 0, 0, 0, utc),
		}},
		{"0 0 1 * *", time.Date(2026, 12, 31, 23, 59, 0, 0, utc), []time.Time{
			time.Date(2027, 1, 1, 0, 0, 0, 0, utc), time.Date(2027, 2, 1, 0, 0, 0, 0, utc),
		}},
		{"59 23 28-31 2 *", time.Date(2027, 2, 27, 0, 0, 0, 0, utc), []time.Time{
			time.Date(2027, 2, 28, 23, 59, 0, 0, utc), time.Date(2028, 2, 28, 23, 59, 0, 0, utc), time.Date(2028, 2, 29, 23, 59, 0, 0, utc),
		}},
		// From the middle of a minute: the next minute, never the same one.
		{"* * * * *", time.Date(2026, 1, 1, 10, 0, 30, 0, utc), []time.Time{
			time.Date(2026, 1, 1, 10, 1, 0, 0, utc),
		}},
		{"0 10 * * *", time.Date(2026, 1, 1, 10, 0, 0, 0, utc), []time.Time{
			time.Date(2026, 1, 2, 10, 0, 0, 0, utc),
		}},
	} {
		got := ticks(t, tc.spec, utc, tc.from, len(tc.want))
		for i := range tc.want {
			if !got[i].Equal(tc.want[i]) {
				t.Errorf("%q from %s: tick %d is %s, want %s", tc.spec, tc.from, i+1, got[i], tc.want[i])
			}
		}
	}
}

func TestCronInATimeZone(t *testing.T) {
	moscow := zone(t, "Europe/Moscow")
	// Tuesday 2026-12-08: the next Monday 09:00 in Moscow is 06:00 UTC.
	got := ticks(t, "0 9 * * MON", moscow, time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC), 2)
	want := []time.Time{time.Date(2026, 12, 14, 6, 0, 0, 0, time.UTC), time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)}
	for i := range want {
		if !got[i].Equal(want[i]) {
			t.Errorf("tick %d: %s, want %s", i+1, got[i].UTC(), want[i])
		}
	}
	// A nil location is UTC.
	c, _ := jobs.ParseCron("0 9 * * *")
	if got := c.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), nil); !got.Equal(time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("nil location: %s", got)
	}
	if got := c.String(); got != "0 9 * * *" {
		t.Errorf("String: %q", got)
	}
}

// In Berlin the clocks go forward on 2026-03-29 at 02:00 CET (01:00 UTC)
// to 03:00 CEST, and back on 2026-10-25 at 03:00 CEST (01:00 UTC) to 02:00
// CET.
func TestCronAcrossDaylightSavingChanges(t *testing.T) {
	berlin := zone(t, "Europe/Berlin")
	utc := func(mo time.Month, d, h, mi int) time.Time { return time.Date(2026, mo, d, h, mi, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name string
		spec string
		from time.Time
		want []time.Time
	}{
		{"a daily time in the gap fires when the clocks jump", "30 2 * * *", utc(3, 28, 12, 0), []time.Time{
			utc(3, 29, 1, 0),  // 03:00 CEST, the moment of the jump
			utc(3, 30, 0, 30), // 02:30 CEST
		}},
		{"times in the gap fire once", "*/15 * * * *", utc(3, 29, 0, 40), []time.Time{
			utc(3, 29, 0, 45), // 01:45 CET
			utc(3, 29, 1, 0),  // 02:00–02:45 do not exist: 03:00 CEST
			utc(3, 29, 1, 15), // 03:15 CEST
		}},
		{"a time after the gap is unaffected", "0 3 * * *", utc(3, 28, 12, 0), []time.Time{
			utc(3, 29, 1, 0), // 03:00 CEST
			utc(3, 30, 1, 0),
		}},
		{"a repeated daily time fires once, at its first occurrence", "30 2 * * *", utc(10, 24, 12, 0), []time.Time{
			utc(10, 25, 0, 30), // 02:30 CEST
			utc(10, 26, 1, 30), // 02:30 CET the next day, not 02:30 CET on the 25th
		}},
		{"the repeated hour does not fire again", "*/30 * * * *", utc(10, 24, 23, 40), []time.Time{
			utc(10, 25, 0, 0),  // 02:00 CEST
			utc(10, 25, 0, 30), // 02:30 CEST
			utc(10, 25, 2, 0),  // 03:00 CET: 02:00 and 02:30 CET are not repeated
		}},
		{"from inside the repeated hour", "*/30 * * * *", utc(10, 25, 1, 10), []time.Time{ // 02:10 CET, the second time
			utc(10, 25, 2, 0), // 03:00 CET
		}},
		{"an hourly schedule across the change back", "0 * * * *", utc(10, 24, 23, 30), []time.Time{
			utc(10, 25, 0, 0), // 02:00 CEST
			utc(10, 25, 2, 0), // 03:00 CET
		}},
	} {
		got := ticks(t, tc.spec, berlin, tc.from, len(tc.want))
		for i := range tc.want {
			if !got[i].Equal(tc.want[i]) {
				t.Errorf("%s (%q): tick %d is %s (%s), want %s (%s)", tc.name, tc.spec, i+1,
					got[i].UTC().Format(time.DateTime), got[i].In(berlin).Format("15:04 MST"),
					tc.want[i].Format(time.DateTime), tc.want[i].In(berlin).Format("15:04 MST"))
			}
		}
	}
}
