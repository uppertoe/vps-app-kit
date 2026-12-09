package schedule

import (
	"errors"
	"fmt"
	"time"

	"github.com/uppertoe/vps-app-kit/wallclock"
)

// A Rule says when a schedule is due. Next gives the first due instant
// strictly after t, or the zero time when the rule has no later instant.
type Rule interface {
	Next(t time.Time) time.Time
	String() string
}

// Daily is due once a day at a wall-clock time in a zone.
//
// Two days a year the clocks make that time unusual, and the rule is fixed
// in advance rather than left to chance:
//
//   - When the clocks go forward past the time (02:30 in Melbourne on the
//     first Sunday of October, when 02:00 becomes 03:00), the occurrence is
//     due when the clock would have read that time had it not skipped, which
//     is 03:30, half an hour after the gap ends at 03:00. The day still has
//     one occurrence and it never runs before its time.
//   - When the clocks go back over the time (02:30 on the first Sunday of
//     April), the occurrence is due at the first of the two, so the day
//     has one occurrence, not two.
type Daily struct {
	Loc  *time.Location
	Hour int
	Min  int
}

// NewDaily reads "HH:MM" in the named zone.
func NewDaily(clock, zone string) (Daily, error) {
	loc, err := wallclock.Zone(zone)
	if err != nil {
		return Daily{}, err
	}
	var h, m int
	if _, err := fmt.Sscanf(clock, "%d:%d", &h, &m); err != nil || h < 0 || h > 23 || m < 0 || m > 59 || len(clock) != 5 {
		return Daily{}, fmt.Errorf("schedule: the time %q must be HH:MM, such as 02:30", clock)
	}
	return Daily{Loc: loc, Hour: h, Min: m}, nil
}

// Validate refuses a Daily with no zone or a time off the clock.
func (d Daily) Validate() error {
	if d.Loc == nil {
		return errors.New("schedule: Daily needs a zone; use NewDaily")
	}
	if d.Hour < 0 || d.Hour > 23 || d.Min < 0 || d.Min > 59 {
		return fmt.Errorf("schedule: the time %02d:%02d is not on the clock", d.Hour, d.Min)
	}
	return nil
}

func (d Daily) String() string { return fmt.Sprintf("daily %02d:%02d %s", d.Hour, d.Min, d.Loc) }

// on is the instant the rule is due on a local calendar day.
func (d Daily) on(y int, mo time.Month, day int) time.Time {
	c := wallclock.Candidates(d.Loc, y, mo, day, d.Hour, d.Min)
	if len(c) > 0 {
		return c[0] // one instant, or the first of two
	}
	t, err := wallclock.At(d.Loc, y, mo, day, d.Hour, d.Min, wallclock.Later)
	if err != nil {
		return time.Time{}
	}
	return t
}

// Next is the first instant after t at which the rule is due.
func (d Daily) Next(t time.Time) time.Time {
	if d.Validate() != nil {
		return time.Time{}
	}
	local := t.In(d.Loc)
	for off := -1; off <= 2; off++ {
		y, mo, day := local.AddDate(0, 0, off).Date()
		if c := d.on(y, mo, day); c.After(t) {
			return c
		}
	}
	return time.Time{}
}

// Every is due at fixed intervals counted from the Unix epoch, so the
// instants do not depend on when the process started. A zone and its
// daylight saving do not matter to it.
type Every struct{ Interval time.Duration }

// Validate refuses an interval under MinInterval.
func (e Every) Validate() error {
	if e.Interval < MinInterval {
		return fmt.Errorf("schedule: an interval of %s is under the minimum of %s", e.Interval, MinInterval)
	}
	return nil
}

func (e Every) String() string { return "every " + e.Interval.String() }

func (e Every) Next(t time.Time) time.Time {
	if e.Interval <= 0 {
		return time.Time{}
	}
	n := t.UnixNano()/int64(e.Interval) + 1
	return time.Unix(0, n*int64(e.Interval)).UTC()
}
