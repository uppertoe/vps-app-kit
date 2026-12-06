// Package wallclock turns the dates and times people type, in the
// organisation's time zone, into instants, and back again, without
// guessing across a change of the clocks.
//
// The rules an app follows:
//
//   - Store instants in UTC, written with Stamp, so that comparing the text
//     compares the instants, in SQL as in Go.
//   - Read a date and time a person typed with Parse, in the app's zone,
//     which Zone loads. A time the clocks skip, or a time they pass twice,
//     is refused, unless the app has chosen which instant it means.
//   - Show an instant in the app's zone with t.In(zone).
//   - Count a duration as end.Sub(start), in real hours. A night shift
//     across the change from daylight saving is nine hours or eleven, not
//     ten.
//   - Write a time in a calendar file in UTC, with ICS.
//
// Importing the package embeds the time-zone database (time/tzdata), so a
// distroless image, which has none, still finds every zone.
package wallclock

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // the zone database, for an image that has none
)

// Zone loads the named IANA time zone, such as "Australia/Melbourne". It
// refuses "Local", whose meaning depends on the server, and an empty name.
func Zone(name string) (*time.Location, error) {
	switch strings.TrimSpace(name) {
	case "", "Local":
		return nil, fmt.Errorf("wallclock: the time zone must be named, such as Australia/Melbourne, not %q", name)
	}
	loc, err := time.LoadLocation(strings.TrimSpace(name))
	if err != nil {
		return nil, fmt.Errorf("wallclock: unknown time zone %q", name)
	}
	return loc, nil
}

// Choice says which instant Parse gives for a wall-clock time that the
// clocks skip or pass twice. The meanings follow JavaScript's Temporal.
type Choice int

const (
	// Refuse returns ErrSkipped or ErrRepeated. It is the default, because
	// a person who typed the time should be asked which they meant.
	Refuse Choice = iota
	// Earlier takes the first of a repeated time. For a skipped time it
	// takes the instant read with the offset in force after the change,
	// which falls before it: 02:30 on the morning the clocks go forward
	// from 02:00 to 03:00 is read as 01:30.
	Earlier
	// Later takes the second of a repeated time. For a skipped time it
	// takes the instant read with the offset in force before the change,
	// which falls after it: 02:30 is read as 03:30.
	Later
)

var (
	// ErrSkipped is returned for a wall-clock time that does not exist in
	// the zone, because the clocks go forward past it.
	ErrSkipped = errors.New("wallclock: the clocks skip that time on that day")
	// ErrRepeated is returned for a wall-clock time that happens twice in
	// the zone, because the clocks go back over it.
	ErrRepeated = errors.New("wallclock: that time happens twice on that day")
	// ErrFormat is returned for a date that is not YYYY-MM-DD or a time
	// that is not HH:MM.
	ErrFormat = errors.New("wallclock: the date must be YYYY-MM-DD and the time HH:MM")
)

// Parse reads a date ("2006-01-02") and a wall-clock time ("15:04") in loc
// as an instant. "24:00" is midnight at the end of the date. For a time the
// clocks skip or repeat, choice decides; with Refuse, Parse returns
// ErrSkipped or ErrRepeated.
func Parse(loc *time.Location, date, clock string, choice Choice) (time.Time, error) {
	d, err := time.Parse(time.DateOnly, strings.TrimSpace(date))
	if err != nil {
		return time.Time{}, ErrFormat
	}
	h, m, err := hhmm(clock)
	if err != nil {
		return time.Time{}, err
	}
	return At(loc, d.Year(), d.Month(), d.Day(), h, m, choice)
}

// At is Parse for a date and time already read: hour h and minute m on the
// given day in loc. Hour 24, minute 0, is midnight at the end of the day.
func At(loc *time.Location, year int, month time.Month, day, h, m int, choice Choice) (time.Time, error) {
	if h < 0 || h > 24 || m < 0 || m > 59 || (h == 24 && m != 0) {
		return time.Time{}, ErrFormat
	}
	if h == 24 {
		h, day = 0, day+1
	}
	c := Candidates(loc, year, month, day, h, m)
	switch {
	case len(c) == 1:
		return c[0], nil
	case len(c) > 1:
		switch choice {
		case Earlier:
			return c[0], nil
		case Later:
			return c[len(c)-1], nil
		}
		return time.Time{}, ErrRepeated
	}
	// Skipped: read the time with the offsets either side of the change.
	naive := time.Date(year, month, day, h, m, 0, 0, time.UTC)
	before, after := offsetAt(loc, naive.Add(-36*time.Hour)), offsetAt(loc, naive.Add(36*time.Hour))
	switch choice {
	case Earlier:
		return naive.Add(-time.Duration(after) * time.Second).In(loc), nil
	case Later:
		return naive.Add(-time.Duration(before) * time.Second).In(loc), nil
	}
	return time.Time{}, ErrSkipped
}

// Candidates lists, earliest first, every instant at which the clocks in
// loc read the given day, hour and minute: none for a time they skip, two
// for a time they pass twice, and one otherwise. It assumes no more than
// one change of the clocks within a day and a half either side, which
// holds for every zone in use.
func Candidates(loc *time.Location, year int, month time.Month, day, h, m int) []time.Time {
	naive := time.Date(year, month, day, h, m, 0, 0, time.UTC)
	want := naive.Format("2006-01-02T15:04")
	seen := map[int]bool{}
	var out []time.Time
	for _, probe := range []time.Duration{-36 * time.Hour, 0, 36 * time.Hour} {
		off := offsetAt(loc, naive.Add(probe))
		if seen[off] {
			continue
		}
		seen[off] = true
		t := naive.Add(-time.Duration(off) * time.Second).In(loc)
		if t.Format("2006-01-02T15:04") == want {
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	for i := 1; i < len(out); i++ {
		if out[i].Equal(out[i-1]) {
			out = append(out[:i], out[i+1:]...)
			i--
		}
	}
	return out
}

func offsetAt(loc *time.Location, t time.Time) int {
	_, off := t.In(loc).Zone()
	return off
}

func hhmm(clock string) (int, int, error) {
	a, b, ok := strings.Cut(strings.TrimSpace(clock), ":")
	if !ok || len(a) != 2 || len(b) != 2 {
		return 0, 0, ErrFormat
	}
	h, err1 := strconv.Atoi(a)
	m, err2 := strconv.Atoi(b)
	if err1 != nil || err2 != nil {
		return 0, 0, ErrFormat
	}
	return h, m, nil
}

// Day returns the instants at which the date ("2006-01-02") starts and
// ends in loc. A day is 23 or 25 hours long when the clocks change, and a
// zone that changes its clocks at midnight starts the day at 01:00.
func Day(loc *time.Location, date string) (start, end time.Time, err error) {
	d, err := time.Parse(time.DateOnly, strings.TrimSpace(date))
	if err != nil {
		return time.Time{}, time.Time{}, ErrFormat
	}
	start = firstInstant(loc, d.Year(), d.Month(), d.Day())
	end = firstInstant(loc, d.Year(), d.Month(), d.Day()+1)
	return start, end, nil
}

// firstInstant is the first instant of the day in loc: midnight, or the
// moment the clocks jump to when they skip midnight.
func firstInstant(loc *time.Location, year int, month time.Month, day int) time.Time {
	t, _ := At(loc, year, month, day, 0, 0, Earlier)
	if c := Candidates(loc, year, month, day, 0, 0); len(c) == 0 {
		t, _ = At(loc, year, month, day, 0, 0, Later)
	}
	return t
}

// Date is the calendar date ("2006-01-02") of t in loc.
func Date(loc *time.Location, t time.Time) string { return t.In(loc).Format(time.DateOnly) }

// stampLayout is the one layout Stamp writes: UTC, whole seconds, a fixed
// width, so that comparing two stamps as text compares the instants.
const stampLayout = "2006-01-02T15:04:05Z"

// Stamp writes t in UTC, to the second, for storing. Stamps sort as text
// in the order of their instants, so SQL can compare them directly:
//
//	WHERE starts_at < ? AND ends_at > ?
func Stamp(t time.Time) string { return t.UTC().Truncate(time.Second).Format(stampLayout) }

// ParseStamp reads a time written by Stamp.
func ParseStamp(s string) (time.Time, error) { return time.Parse(stampLayout, s) }

// ICS writes t for a DTSTART or DTEND line in a calendar file (RFC 5545),
// in UTC, such as 20301005T150000Z. A calendar program shows it in the
// reader's own zone, which avoids sending a VTIMEZONE with the file.
func ICS(t time.Time) string { return t.UTC().Format("20060102T150405Z") }
