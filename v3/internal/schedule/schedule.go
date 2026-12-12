// Package schedule is the pure arithmetic of job schedules: when a schedule is next
// due, what identifies one occurrence, and what to do about occurrences that came due
// while the engine was not looking. It reads no clock, stores nothing and starts
// nothing; the engine supplies every instant and owns persistence and queueing.
package schedule

import (
	"errors"
	"fmt"
	"time"

	"github.com/TeeJS/filebridge/v3/internal/model"
)

const (
	KindManual   = "manual"
	KindInterval = "interval"
	KindCron     = "cron"

	PolicyOnce = "once"
	PolicySkip = "skip"

	// MaxIntervalMinutes is one year, the same bound the job model enforces.
	MaxIntervalMinutes = 525600

	// A zone change repeats at most a few hours of wall time; this bounds the walk past
	// repeated minutes for an every-minute schedule with a wide margin.
	maxRepeatedMinutes = 1500
)

// NextAfter returns the first time the schedule is due strictly after `after`.
// The boolean is false when the schedule has no such time: a manual schedule, or a
// cron expression that never matches (such as 31 February).
//
// anchor is when the schedule was configured. Nothing is due at or before it.
//   - interval: due at anchor + n × EveryMinutes for n ≥ 1, as elapsed time, so a
//     daylight-saving change does not move it. Results are in UTC.
//   - cron: model.Cron evaluated in the schedule's own IANA zone. A wall-clock time
//     skipped by a spring-forward change does not occur that day. A wall-clock minute
//     repeated by a fall-back change is due once, at its first occurrence. Results are
//     in the schedule's zone.
func NextAfter(s model.Schedule, anchor, after time.Time) (time.Time, bool, error) {
	if anchor.IsZero() {
		return time.Time{}, false, errors.New("schedule: the configuration time is required")
	}
	switch s.Kind {
	case KindManual:
		return time.Time{}, false, nil
	case KindInterval:
		due, err := nextInterval(s.EveryMinutes, anchor, after)
		return due, err == nil, err
	case KindCron:
		zone, err := zoneOf(s)
		if err != nil {
			return time.Time{}, false, err
		}
		spec, err := model.Cron(s)
		if err != nil {
			return time.Time{}, false, fmt.Errorf("schedule: %w", err)
		}
		start := after
		if anchor.After(start) {
			start = anchor
		}
		for range maxRepeatedMinutes {
			next := spec.Next(start)
			if next.IsZero() {
				return time.Time{}, false, nil
			}
			next = next.In(zone)
			if !repeatedWallTime(next) {
				return next, true, nil
			}
			start = next
		}
		return time.Time{}, false, errors.New("schedule: no usable time found after a time zone change")
	default:
		return time.Time{}, false, fmt.Errorf("schedule: unknown kind %q", s.Kind)
	}
}

// OccurrenceKey identifies one due time of a schedule, so the same occurrence is never
// queued twice.
//   - interval: the UTC instant.
//   - cron: the local date and minute plus the zone name, with no UTC offset, so the
//     two instants of a repeated fall-back minute share one key.
func OccurrenceKey(s model.Schedule, due time.Time) (string, error) {
	if due.IsZero() {
		return "", errors.New("schedule: a due time is required")
	}
	switch s.Kind {
	case KindInterval:
		return "interval:" + due.UTC().Format(time.RFC3339Nano), nil
	case KindCron:
		zone, err := zoneOf(s)
		if err != nil {
			return "", err
		}
		return "cron:" + due.In(zone).Format("2006-01-02T15:04") + "@" + s.TimeZone, nil
	case KindManual:
		return "", errors.New("schedule: a manual schedule has no occurrences")
	default:
		return "", fmt.Errorf("schedule: unknown kind %q", s.Kind)
	}
}

// Decision is what Decide concluded for one look at the clock.
type Decision struct {
	// Emit is true when one occurrence should be queued now: Due, with Key.
	Emit bool
	Due  time.Time
	Key  string
	// Missed is true when the emitted occurrence came due longer ago than the grace
	// period, which means it is a catch-up after an outage or pause.
	Missed bool
	// Skipped is true when something came due but the skip policy dropped it.
	Skipped bool
	// Duplicate is true when the due occurrence has the key that was already queued.
	Duplicate bool
	// Next is the first due time strictly after now, when HasNext is true. The caller
	// stores now as its new cursor in every case, so a backlog is never walked.
	Next    time.Time
	HasNext bool
}

// Decide looks at everything that came due after cursor and up to now, and emits at
// most one occurrence however long that span is.
//
// cursor is the instant the caller last decided at (the anchor before the first
// decision). lastKey is the key of the occurrence it last queued, or "". grace is how
// late an occurrence may be and still count as on time; it should be a little more
// than the caller's polling period.
//
//   - An occurrence due within grace of now is on time and is emitted under either
//     policy.
//   - Otherwise the oldest overdue occurrence is a missed one. "once" emits it, marked
//     Missed; "skip" emits nothing and sets Skipped.
//   - An occurrence whose key equals lastKey is never emitted again.
func Decide(s model.Schedule, anchor, cursor, now time.Time, lastKey string, grace time.Duration) (Decision, error) {
	var out Decision
	if grace < 0 {
		return out, errors.New("schedule: the grace period cannot be negative")
	}
	policy := s.MissedPolicy
	if policy == "" {
		policy = PolicyOnce
	}
	if policy != PolicyOnce && policy != PolicySkip {
		return out, fmt.Errorf("schedule: unknown missed-run policy %q", s.MissedPolicy)
	}
	next, ok, err := NextAfter(s, anchor, now)
	if err != nil {
		return out, err
	}
	out.Next, out.HasNext = next, ok
	if s.Kind == KindManual {
		return out, nil
	}
	if cursor.Before(anchor) {
		cursor = anchor
	}
	first, ok, err := NextAfter(s, anchor, cursor)
	if err != nil {
		return out, err
	}
	if !ok || first.After(now) {
		return out, nil // nothing came due
	}

	// Prefer an occurrence that is on time over the oldest one of a backlog.
	due := first
	if window := now.Add(-grace); window.After(cursor) {
		recent, ok, err := NextAfter(s, anchor, window.Add(-time.Nanosecond))
		if err != nil {
			return out, err
		}
		if ok && !recent.After(now) {
			due = recent
		}
	}
	missed := now.Sub(due) > grace
	if missed && policy == PolicySkip {
		out.Skipped = true
		return out, nil
	}
	key, err := OccurrenceKey(s, due)
	if err != nil {
		return out, err
	}
	if key == lastKey {
		out.Duplicate = true
		return out, nil
	}
	out.Emit, out.Due, out.Key, out.Missed = true, due, key, missed
	return out, nil
}

func zoneOf(s model.Schedule) (*time.Location, error) {
	// "" would silently mean UTC and "Local" the host's zone; a schedule names its own.
	if s.TimeZone == "" || s.TimeZone == "Local" {
		return nil, errors.New("schedule: an explicit IANA time zone is required")
	}
	zone, err := time.LoadLocation(s.TimeZone)
	if err != nil {
		return nil, fmt.Errorf("schedule: unknown time zone %q", s.TimeZone)
	}
	return zone, nil
}

// nextInterval works in whole seconds so that an outage of any length cannot overflow
// a time.Duration, and keeps the anchor's sub-second part on every result.
func nextInterval(minutes int, anchor, after time.Time) (time.Time, error) {
	if minutes < 1 || minutes > MaxIntervalMinutes {
		return time.Time{}, fmt.Errorf("schedule: the interval must be 1 to %d minutes", MaxIntervalMinutes)
	}
	step := int64(minutes) * 60
	base := anchor.Unix()
	count := int64(1)
	if after.After(anchor) {
		if count = (after.Unix() - base) / step; count < 1 {
			count = 1
		}
	}
	for {
		due := time.Unix(base+count*step, int64(anchor.Nanosecond())).UTC()
		if due.Year() > 9999 {
			return time.Time{}, errors.New("schedule: the next interval time is out of range")
		}
		if due.After(after) {
			return due, nil
		}
		count++
	}
}

// repeatedWallTime reports whether t is the second occurrence of its wall-clock minute,
// which happens when a zone's offset has just decreased (clocks set back).
func repeatedWallTime(t time.Time) bool {
	_, offset := t.Zone()
	_, before := t.Add(-6 * time.Hour).Zone()
	if before <= offset {
		return false
	}
	earlier := t.Add(-time.Duration(before-offset) * time.Second)
	_, earlierOffset := earlier.Zone()
	return earlierOffset == before &&
		earlier.Year() == t.Year() && earlier.YearDay() == t.YearDay() &&
		earlier.Hour() == t.Hour() && earlier.Minute() == t.Minute()
}
