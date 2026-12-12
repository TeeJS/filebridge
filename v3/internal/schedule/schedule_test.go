package schedule

import (
	"testing"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/model"
)

const denverName = "America/Denver"

// In 2026 Denver springs forward on 8 March (02:00 MST becomes 03:00 MDT) and falls
// back on 1 November (02:00 MDT becomes 01:00 MST).
func denver(t *testing.T) *time.Location {
	t.Helper()
	zone, err := time.LoadLocation(denverName)
	if err != nil {
		t.Fatalf("time zone data is required for these tests: %v", err)
	}
	return zone
}

func cron(expression string) model.Schedule {
	return model.Schedule{Kind: KindCron, Cron: expression, TimeZone: denverName, MissedPolicy: PolicyOnce}
}

func every(minutes int) model.Schedule {
	return model.Schedule{Kind: KindInterval, EveryMinutes: minutes, TimeZone: denverName, MissedPolicy: PolicyOnce}
}

func utc(value string) time.Time {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		panic(err)
	}
	return parsed
}

// anchor is a configuration time well before every instant used below.
var anchor = utc("2026-01-01T00:00:00Z")

func mustNext(t *testing.T, s model.Schedule, from, after time.Time) time.Time {
	t.Helper()
	next, ok, err := NextAfter(s, from, after)
	if err != nil || !ok {
		t.Fatalf("NextAfter(%s): ok=%v err=%v", after.Format(time.RFC3339), ok, err)
	}
	return next
}

func wantInstant(t *testing.T, got time.Time, want string) {
	t.Helper()
	if !got.Equal(utc(want)) {
		t.Fatalf("got %s, want %s", got.UTC().Format(time.RFC3339Nano), want)
	}
}

func TestManualScheduleIsNeverDue(t *testing.T) {
	manual := model.Schedule{Kind: KindManual, TimeZone: denverName, MissedPolicy: PolicyOnce}
	if next, ok, err := NextAfter(manual, anchor, anchor.AddDate(1, 0, 0)); err != nil || ok || !next.IsZero() {
		t.Fatalf("manual: %v %v %v", next, ok, err)
	}
	decision, err := Decide(manual, anchor, anchor, anchor.AddDate(5, 0, 0), "", time.Minute)
	if err != nil || decision.Emit || decision.HasNext || decision.Skipped {
		t.Fatalf("manual decision: %+v %v", decision, err)
	}
	if _, err := OccurrenceKey(manual, anchor); err == nil {
		t.Fatalf("a manual schedule must not have occurrence keys")
	}
}

func TestIntervalIsElapsedTimeFromTheAnchor(t *testing.T) {
	start := utc("2026-12-12T10:00:00.5Z")
	s := every(15)
	cases := []struct{ after, want string }{
		{"2026-12-12T09:00:00Z", "2026-12-12T10:15:00.5Z"},           // before the anchor
		{"2026-12-12T10:00:00.5Z", "2026-12-12T10:15:00.5Z"},         // at the anchor: first due is one interval later
		{"2026-12-12T10:15:00.499999999Z", "2026-12-12T10:15:00.5Z"}, // one nanosecond before a due time
		{"2026-12-12T10:15:00.5Z", "2026-12-12T10:30:00.5Z"},         // exactly at a due time: strictly after
		{"2026-12-12T10:15:00.500000001Z", "2026-12-12T10:30:00.5Z"},
		{"2026-12-12T10:29:59Z", "2026-12-12T10:30:00.5Z"},
		{"2026-12-12T10:30:00Z", "2026-12-12T10:30:00.5Z"}, // same second, before the anchor's fraction
	}
	for _, tc := range cases {
		wantInstant(t, mustNext(t, s, start, utc(tc.after)), tc.want)
	}
	if got := mustNext(t, s, start, start); got.Location() != time.UTC {
		t.Fatalf("interval times must be UTC, got %s", got.Location())
	}

	// An interval ignores daylight saving: 24 hours of elapsed time across the spring change.
	daily := every(1440)
	spring := utc("2026-03-07T19:00:00Z") // 12:00 MST
	wantInstant(t, mustNext(t, daily, spring, spring), "2026-03-08T19:00:00Z")
}

func TestIntervalAfterAVeryLongOutage(t *testing.T) {
	start := utc("2026-12-12T10:00:00.25Z")
	for _, minutes := range []int{1, 7, 60, 1440, MaxIntervalMinutes} {
		s := every(minutes)
		step := time.Duration(minutes) * time.Minute
		for _, after := range []time.Time{start.AddDate(10, 0, 3), start.AddDate(400, 5, 0), utc("9000-06-01T00:00:00Z")} {
			due := mustNext(t, s, start, after)
			if !due.After(after) {
				t.Fatalf("every %d: %s is not after %s", minutes, due, after)
			}
			// Compared in whole seconds: 400 years does not fit a time.Duration.
			gap := due.Unix() - after.Unix()
			if gap < 0 || gap > int64(step/time.Second) {
				t.Fatalf("every %d: next due is %d s after the outage, more than one interval", minutes, gap)
			}
			if (due.Unix()-start.Unix())%int64(step/time.Second) != 0 || due.Nanosecond() != start.Nanosecond() {
				t.Fatalf("every %d: %s is not a whole number of intervals from the anchor", minutes, due)
			}
		}
	}
}

func TestIntervalRejectsBadInput(t *testing.T) {
	for _, minutes := range []int{0, -1, -1440, MaxIntervalMinutes + 1, 1 << 40} {
		if _, ok, err := NextAfter(every(minutes), anchor, anchor); err == nil || ok {
			t.Errorf("every %d minutes: want an error, got ok=%v", minutes, ok)
		}
	}
	if _, _, err := NextAfter(every(5), time.Time{}, anchor); err == nil {
		t.Errorf("a missing anchor must be an error")
	}
	// The next time would fall past year 9999.
	late := utc("9999-12-31T23:00:00Z")
	if _, ok, err := NextAfter(every(MaxIntervalMinutes), late, late); err == nil || ok {
		t.Errorf("an out-of-range result must be an error, got ok=%v", ok)
	}
	if _, _, err := NextAfter(model.Schedule{Kind: "hourly", TimeZone: denverName}, anchor, anchor); err == nil {
		t.Errorf("an unknown kind must be an error")
	}
}

func TestCronUsesItsOwnZone(t *testing.T) {
	zone := denver(t)
	daily := cron("30 2 * * *")
	// 1 July is MDT (UTC-6); 1 December is MST (UTC-7).
	wantInstant(t, mustNext(t, daily, anchor, utc("2026-07-01T00:00:00Z")), "2026-07-01T08:30:00Z")
	wantInstant(t, mustNext(t, daily, anchor, utc("2026-12-01T00:00:00Z")), "2026-12-01T09:30:00Z")
	got := mustNext(t, daily, anchor, utc("2026-07-01T00:00:00Z"))
	if got.Location().String() != zone.String() || got.Hour() != 2 || got.Minute() != 30 {
		t.Fatalf("cron times must be in the schedule's zone: %s", got)
	}
	// The caller's zone does not matter.
	tokyo := time.FixedZone("elsewhere", 9*3600)
	wantInstant(t, mustNext(t, daily, anchor.In(tokyo), utc("2026-07-01T00:00:00Z").In(tokyo)), "2026-07-01T08:30:00Z")
}

func TestCronExactBoundaries(t *testing.T) {
	hourly := cron("0 * * * *")
	due := "2026-07-01T15:00:00Z"
	wantInstant(t, mustNext(t, hourly, anchor, utc("2026-07-01T14:59:59.999999999Z")), due)
	wantInstant(t, mustNext(t, hourly, anchor, utc(due)), "2026-07-01T16:00:00Z") // strictly after
	wantInstant(t, mustNext(t, hourly, anchor, utc("2026-07-01T15:00:00.000000001Z")), "2026-07-01T16:00:00Z")
	// Nothing is due at or before the configuration time, whatever `after` says.
	configured := utc("2026-07-01T15:30:00Z")
	wantInstant(t, mustNext(t, hourly, configured, utc("2026-07-01T08:00:00Z")), "2026-07-01T16:00:00Z")
	onTheHour := utc("2026-07-01T15:00:00Z")
	wantInstant(t, mustNext(t, hourly, onTheHour, utc("2026-07-01T08:00:00Z")), "2026-07-01T16:00:00Z")
}

func TestCronSpringForwardSkipsTheMissingHour(t *testing.T) {
	daily := cron("30 2 * * *")
	// 02:30 on 7 March (MST) has passed; 02:30 on 8 March does not exist.
	after := utc("2026-03-07T10:00:00Z")
	wantInstant(t, mustNext(t, daily, anchor, after), "2026-03-09T08:30:00Z") // 02:30 MDT on the 9th

	// A time outside the gap is unaffected on the day of the change.
	later := utc("2026-03-07T12:00:00Z")                                                   // 05:00 MST on the 7th
	wantInstant(t, mustNext(t, cron("30 3 * * *"), anchor, later), "2026-03-08T09:30:00Z") // 03:30 MDT
	wantInstant(t, mustNext(t, cron("30 1 * * *"), anchor, later), "2026-03-08T08:30:00Z") // 01:30 MST

	// Every minute: 01:59 MST is followed by 03:00 MDT, one real minute later.
	wantInstant(t, mustNext(t, cron("* * * * *"), anchor, utc("2026-03-08T08:59:00Z")), "2026-03-08T09:00:00Z")
}

func TestCronFallBackRunsTheRepeatedMinuteOnce(t *testing.T) {
	daily := cron("30 1 * * *")
	first := mustNext(t, daily, anchor, utc("2026-10-31T18:00:00Z"))
	wantInstant(t, first, "2026-11-01T07:30:00Z") // 01:30 MDT, the first of the two
	// The second 01:30 (MST, 08:30Z the same day) is not due; the next is the following day.
	second := mustNext(t, daily, anchor, first)
	wantInstant(t, second, "2026-11-02T08:30:00Z")
	// Asking from between the two instants gives the same answer.
	wantInstant(t, mustNext(t, daily, anchor, utc("2026-11-01T08:00:00Z")), "2026-11-02T08:30:00Z")

	// Both instants of the repeated minute share one key; other days differ.
	keyFirst, err := OccurrenceKey(daily, first)
	if err != nil {
		t.Fatal(err)
	}
	keyRepeat, err := OccurrenceKey(daily, utc("2026-11-01T08:30:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	if keyFirst != "cron:2026-11-01T01:30@America/Denver" || keyRepeat != keyFirst {
		t.Fatalf("repeated minute keys: %q and %q", keyFirst, keyRepeat)
	}
	if keyNext, _ := OccurrenceKey(daily, second); keyNext != "cron:2026-11-02T01:30@America/Denver" {
		t.Fatalf("unexpected key %q", keyNext)
	}

	// Every minute: after 01:59 MDT the whole repeated hour is passed over.
	wantInstant(t, mustNext(t, cron("* * * * *"), anchor, utc("2026-11-01T07:59:00Z")), "2026-11-01T09:00:00Z") // 02:00 MST
	// Hourly: 01:00 MDT runs, the repeated 01:00 MST does not.
	wantInstant(t, mustNext(t, cron("0 * * * *"), anchor, utc("2026-11-01T06:30:00Z")), "2026-11-01T07:00:00Z")
	wantInstant(t, mustNext(t, cron("0 * * * *"), anchor, utc("2026-11-01T07:00:00Z")), "2026-11-01T09:00:00Z")
	// A time just outside the repeated hour is unaffected.
	wantInstant(t, mustNext(t, cron("30 0 * * *"), anchor, utc("2026-10-31T18:00:00Z")), "2026-11-01T06:30:00Z")
	wantInstant(t, mustNext(t, cron("30 2 * * *"), anchor, utc("2026-10-31T18:00:00Z")), "2026-11-01T09:30:00Z")
}

func TestCronDayOfMonthOrDayOfWeek(t *testing.T) {
	zone := denver(t)
	// With both fields restricted, either one matching is enough: the 13th, or any Friday.
	s := cron("0 9 13 * 5")
	local := func(month time.Month, day int) time.Time { return time.Date(2026, month, day, 9, 0, 0, 0, zone) }
	steps := []struct{ after, want time.Time }{
		{time.Date(2026, 2, 1, 0, 0, 0, 0, zone), local(2, 6)}, // first Friday of February
		{local(2, 6), local(2, 13)},                            // a Friday that is also the 13th, once
		{local(2, 13), local(2, 20)},
		{local(4, 10), local(4, 13)}, // Monday the 13th, by day of month
		{local(4, 13), local(4, 17)}, // back to Fridays
	}
	for _, step := range steps {
		if got := mustNext(t, s, anchor, step.after); !got.Equal(step.want) {
			t.Fatalf("after %s: got %s, want %s", step.after, got, step.want)
		}
	}
	// With the day of week left open, only the day of month counts.
	if got := mustNext(t, cron("0 9 13 * *"), anchor, local(2, 6)); !got.Equal(local(2, 13)) {
		t.Fatalf("day of month only: got %s", got)
	}
}

func TestCronRejectsBadInput(t *testing.T) {
	bad := []model.Schedule{
		{Kind: KindCron, Cron: "0 9 * * *", TimeZone: "Mars/Olympus_Mons"},
		{Kind: KindCron, Cron: "0 9 * * *", TimeZone: ""},
		{Kind: KindCron, Cron: "0 9 * * *", TimeZone: "Local"},
		{Kind: KindCron, Cron: "61 9 * * *", TimeZone: denverName},
		{Kind: KindCron, Cron: "0 9 * *", TimeZone: denverName},
		{Kind: KindCron, Cron: "0 0 9 * * *", TimeZone: denverName},
		{Kind: KindCron, Cron: "@hourly", TimeZone: denverName},
		{Kind: KindCron, Cron: "TZ=UTC 0 9 * * *", TimeZone: denverName},
		{Kind: KindCron, Cron: "", TimeZone: denverName},
	}
	for _, s := range bad {
		if _, ok, err := NextAfter(s, anchor, anchor); err == nil || ok {
			t.Errorf("cron %q in %q: want an error, got ok=%v", s.Cron, s.TimeZone, ok)
		}
	}
	for _, zone := range []string{"Mars/Olympus_Mons", "", "Local"} {
		if _, err := OccurrenceKey(model.Schedule{Kind: KindCron, Cron: "0 9 * * *", TimeZone: zone}, anchor); err == nil {
			t.Errorf("zone %q: a key needs a valid zone", zone)
		}
	}
	if _, err := OccurrenceKey(cron("0 9 * * *"), time.Time{}); err == nil {
		t.Errorf("a key needs a due time")
	}
	// A valid expression that never matches is not an error; it simply has no next time.
	if next, ok, err := NextAfter(cron("0 0 31 2 *"), anchor, anchor); err != nil || ok || !next.IsZero() {
		t.Errorf("31 February: %v %v %v", next, ok, err)
	}
}

func TestIntervalKeysAreUTCInstants(t *testing.T) {
	s := every(15)
	due := utc("2026-11-01T07:30:00.5Z")
	key, err := OccurrenceKey(s, due.In(denver(t)))
	if err != nil || key != "interval:2026-11-01T07:30:00.5Z" {
		t.Fatalf("interval key: %q %v", key, err)
	}
	// One hour later is the same wall-clock minute in Denver, but a different interval occurrence.
	other, _ := OccurrenceKey(s, due.Add(time.Hour))
	if other == key {
		t.Fatalf("interval keys must differ across the repeated hour")
	}
}

func TestDecideOnTime(t *testing.T) {
	hourly := cron("0 * * * *")
	due := utc("2026-07-01T15:00:00Z")
	for _, policy := range []string{PolicyOnce, PolicySkip, ""} {
		hourly.MissedPolicy = policy
		// Nothing is due yet.
		early, err := Decide(hourly, anchor, utc("2026-07-01T14:59:00Z"), utc("2026-07-01T14:59:59Z"), "", time.Minute)
		if err != nil || early.Emit || early.Skipped || !early.HasNext || !early.Next.Equal(due) {
			t.Fatalf("%q before due: %+v %v", policy, early, err)
		}
		// Exactly at the due instant, and a little late: emitted either way.
		for _, now := range []time.Time{due, due.Add(20 * time.Second), due.Add(time.Minute)} {
			got, err := Decide(hourly, anchor, utc("2026-07-01T14:59:00Z"), now, "", time.Minute)
			if err != nil || !got.Emit || got.Missed || got.Skipped || !got.Due.Equal(due) || got.Key != "cron:2026-07-01T09:00@America/Denver" {
				t.Fatalf("%q at %s: %+v %v", policy, now, got, err)
			}
			if !got.HasNext || !got.Next.Equal(due.Add(time.Hour)) {
				t.Fatalf("%q at %s: next is %s", policy, now, got.Next)
			}
		}
	}
}

func TestDecideNeverEmitsTheSameOccurrenceTwice(t *testing.T) {
	hourly := cron("0 * * * *")
	due := utc("2026-07-01T15:00:00Z")
	first, err := Decide(hourly, anchor, utc("2026-07-01T14:59:30Z"), due.Add(5*time.Second), "", time.Minute)
	if err != nil || !first.Emit {
		t.Fatalf("first look: %+v %v", first, err)
	}
	// The cursor was not saved (a crash, say) but the key was: the occurrence is not repeated.
	again, err := Decide(hourly, anchor, utc("2026-07-01T14:59:30Z"), due.Add(35*time.Second), first.Key, time.Minute)
	if err != nil || again.Emit || !again.Duplicate {
		t.Fatalf("second look: %+v %v", again, err)
	}
	// With the cursor saved, nothing is due at all.
	later, err := Decide(hourly, anchor, due.Add(5*time.Second), due.Add(35*time.Second), first.Key, time.Minute)
	if err != nil || later.Emit || later.Duplicate || later.Skipped {
		t.Fatalf("third look: %+v %v", later, err)
	}

	// The repeated fall-back minute: an engine that restarts between the two 01:30s
	// with only the key saved still runs it once.
	daily := cron("30 1 * * *")
	firstInstant := utc("2026-11-01T07:30:00Z")
	ran, err := Decide(daily, anchor, firstInstant.Add(-time.Minute), firstInstant, "", time.Minute)
	if err != nil || !ran.Emit || ran.Key != "cron:2026-11-01T01:30@America/Denver" {
		t.Fatalf("first 01:30: %+v %v", ran, err)
	}
	repeat, err := Decide(daily, anchor, firstInstant.Add(-time.Minute), utc("2026-11-01T08:30:10Z"), ran.Key, time.Minute)
	if err != nil || repeat.Emit || !repeat.Duplicate {
		t.Fatalf("the repeated 01:30 ran again: %+v %v", repeat, err)
	}
	if !repeat.HasNext || !repeat.Next.Equal(utc("2026-11-02T08:30:00Z")) {
		t.Fatalf("next after the repeat: %s", repeat.Next)
	}
}

func TestDecideAfterALongOutage(t *testing.T) {
	cursor := utc("2026-07-01T15:00:30Z")
	now := utc("2026-09-15T15:20:00Z") // eleven weeks later, twenty minutes past the hour

	// Catch up once: one emission for the whole backlog, and the next time is past now.
	once := cron("0 * * * *")
	got, err := Decide(once, anchor, cursor, now, "", time.Minute)
	if err != nil || !got.Emit || !got.Missed || got.Skipped {
		t.Fatalf("once: %+v %v", got, err)
	}
	if !got.Due.Equal(utc("2026-07-01T16:00:00Z")) {
		t.Fatalf("once: the missed occurrence should be the oldest one, got %s", got.Due)
	}
	if !got.HasNext || !got.Next.Equal(utc("2026-09-15T16:00:00Z")) {
		t.Fatalf("once: next is %s", got.Next)
	}
	// The caller stores now as its cursor; the following look finds nothing more.
	after, err := Decide(once, anchor, now, now.Add(30*time.Second), got.Key, time.Minute)
	if err != nil || after.Emit || after.Skipped || after.Duplicate {
		t.Fatalf("once, next look: %+v %v", after, err)
	}

	// Skip: nothing is emitted for the backlog.
	skip := cron("0 * * * *")
	skip.MissedPolicy = PolicySkip
	got, err = Decide(skip, anchor, cursor, now, "", time.Minute)
	if err != nil || got.Emit || !got.Skipped {
		t.Fatalf("skip: %+v %v", got, err)
	}
	if !got.HasNext || !got.Next.Equal(utc("2026-09-15T16:00:00Z")) {
		t.Fatalf("skip: next is %s", got.Next)
	}

	// Coming back just as an occurrence is due: that one is on time under either policy.
	onTheHour := utc("2026-09-15T16:00:20Z")
	for _, s := range []model.Schedule{once, skip} {
		got, err = Decide(s, anchor, cursor, onTheHour, "", time.Minute)
		if err != nil || !got.Emit || got.Missed || !got.Due.Equal(utc("2026-09-15T16:00:00Z")) {
			t.Fatalf("%s on resume at the hour: %+v %v", s.MissedPolicy, got, err)
		}
	}

	// Intervals behave the same way, over a span too long for a time.Duration.
	start := utc("2026-01-01T00:00:00Z")
	farNow := start.AddDate(350, 0, 0).Add(10 * time.Minute)
	interval := every(60)
	got, err = Decide(interval, start, start, farNow, "", time.Minute)
	if err != nil || !got.Emit || !got.Missed || !got.Due.Equal(start.Add(time.Hour)) {
		t.Fatalf("interval once: %+v %v", got, err)
	}
	if !got.HasNext || !got.Next.After(farNow) || got.Next.Unix()-farNow.Unix() > 3600 {
		t.Fatalf("interval once: next is %s", got.Next)
	}
	interval.MissedPolicy = PolicySkip
	got, err = Decide(interval, start, start, farNow, "", time.Minute)
	if err != nil || got.Emit || !got.Skipped {
		t.Fatalf("interval skip: %+v %v", got, err)
	}
}

func TestDecideEdges(t *testing.T) {
	hourly := cron("0 * * * *")
	// A cursor before the anchor is treated as the anchor: nothing before configuration is due.
	configured := utc("2026-07-01T15:30:00Z")
	got, err := Decide(hourly, configured, utc("2026-07-01T10:00:00Z"), utc("2026-07-01T15:45:00Z"), "", time.Minute)
	if err != nil || got.Emit || got.Skipped || !got.Next.Equal(utc("2026-07-01T16:00:00Z")) {
		t.Fatalf("cursor before anchor: %+v %v", got, err)
	}
	// The clock went backwards: nothing is due, and nothing fails.
	got, err = Decide(hourly, anchor, utc("2026-07-01T15:00:30Z"), utc("2026-07-01T14:10:00Z"), "", time.Minute)
	if err != nil || got.Emit || got.Skipped {
		t.Fatalf("clock moved back: %+v %v", got, err)
	}
	// Zero grace: only the exact instant is on time.
	skip := cron("0 * * * *")
	skip.MissedPolicy = PolicySkip
	due := utc("2026-07-01T15:00:00Z")
	got, err = Decide(skip, anchor, due.Add(-time.Minute), due, "", 0)
	if err != nil || !got.Emit || got.Missed {
		t.Fatalf("zero grace at the instant: %+v %v", got, err)
	}
	got, err = Decide(skip, anchor, due.Add(-time.Minute), due.Add(time.Second), "", 0)
	if err != nil || got.Emit || !got.Skipped {
		t.Fatalf("zero grace one second late: %+v %v", got, err)
	}
	// Bad input.
	if _, err = Decide(hourly, anchor, anchor, due, "", -time.Second); err == nil {
		t.Errorf("a negative grace period must be an error")
	}
	odd := cron("0 * * * *")
	odd.MissedPolicy = "always"
	if _, err = Decide(odd, anchor, anchor, due, "", time.Minute); err == nil {
		t.Errorf("an unknown missed-run policy must be an error")
	}
	if _, err = Decide(cron("not a cron"), anchor, anchor, due, "", time.Minute); err == nil {
		t.Errorf("an invalid expression must be an error")
	}
}

func TestRepeatedWallTime(t *testing.T) {
	zone := denver(t)
	cases := map[string]bool{
		"2026-11-01T07:30:00Z": false, // 01:30 MDT, first
		"2026-11-01T08:30:00Z": true,  // 01:30 MST, repeat
		"2026-11-01T08:00:00Z": true,  // 01:00 MST, repeat
		"2026-11-01T08:59:00Z": true,  // 01:59 MST, repeat
		"2026-11-01T07:59:00Z": false, // 01:59 MDT
		"2026-11-01T09:00:00Z": false, // 02:00 MST, happens once
		"2026-11-01T06:59:00Z": false, // 00:59 MDT
		"2026-03-08T09:00:00Z": false, // 03:00 MDT, after the spring change
		"2026-07-01T15:00:00Z": false,
	}
	for value, want := range cases {
		if got := repeatedWallTime(utc(value).In(zone)); got != want {
			t.Errorf("%s: repeated=%v, want %v", value, got, want)
		}
	}
	// A zone with no changes never repeats.
	if repeatedWallTime(utc("2026-11-01T08:30:00Z")) {
		t.Errorf("UTC never repeats a wall time")
	}
}
