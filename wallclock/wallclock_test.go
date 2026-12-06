package wallclock

import (
	"errors"
	"testing"
	"time"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := Zone(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestZone(t *testing.T) {
	for _, bad := range []string{"", "Local", "Australia/Nowhere"} {
		if _, err := Zone(bad); err == nil {
			t.Errorf("Zone(%q) was accepted", bad)
		}
	}
	if loc := zone(t, " Australia/Melbourne "); loc.String() != "Australia/Melbourne" {
		t.Errorf("%v", loc)
	}
}

// Melbourne's clocks go forward from 02:00 to 03:00 on 6 October 2030,
// and back from 03:00 to 02:00 on 7 April 2030.
func TestParseAcrossTheChanges(t *testing.T) {
	mel := zone(t, "Australia/Melbourne")
	for _, c := range []struct {
		date, clock string
		choice      Choice
		want        string // UTC, or the error
	}{
		{"2030-10-06", "01:59", Refuse, "2030-10-05T15:59:00Z"},
		{"2030-10-06", "02:00", Refuse, "skip"},
		{"2030-10-06", "02:30", Refuse, "skip"},
		{"2030-10-06", "02:30", Earlier, "2030-10-05T15:30:00Z"}, // 01:30 AEST
		{"2030-10-06", "02:30", Later, "2030-10-05T16:30:00Z"},   // 03:30 AEDT
		{"2030-10-06", "03:00", Refuse, "2030-10-05T16:00:00Z"},
		{"2030-04-07", "01:59", Refuse, "2030-04-06T14:59:00Z"},
		{"2030-04-07", "02:00", Refuse, "twice"},
		{"2030-04-07", "02:30", Refuse, "twice"},
		{"2030-04-07", "02:30", Earlier, "2030-04-06T15:30:00Z"}, // AEDT
		{"2030-04-07", "02:30", Later, "2030-04-06T16:30:00Z"},   // AEST
		{"2030-04-07", "03:00", Refuse, "2030-04-06T17:00:00Z"},
		{"2030-04-07", "24:00", Refuse, "2030-04-07T14:00:00Z"},
		{"2030-04-07", "2:30", Refuse, "format"},
		{"2030-04-07", "24:30", Refuse, "format"},
		{"7/4/2030", "02:30", Refuse, "format"},
	} {
		got, err := Parse(mel, c.date, c.clock, c.choice)
		var s string
		switch {
		case errors.Is(err, ErrSkipped):
			s = "skip"
		case errors.Is(err, ErrRepeated):
			s = "twice"
		case errors.Is(err, ErrFormat):
			s = "format"
		case err != nil:
			s = err.Error()
		default:
			s = Stamp(got)
		}
		if s != c.want {
			t.Errorf("Parse(%s %s, %d) = %s, want %s", c.date, c.clock, c.choice, s, c.want)
		}
	}
}

// Lord Howe Island moves its clocks by half an hour, so the skipped and
// repeated times are half an hour long.
func TestHalfHourChange(t *testing.T) {
	lh := zone(t, "Australia/Lord_Howe")
	if _, err := Parse(lh, "2030-10-06", "02:15", Refuse); !errors.Is(err, ErrSkipped) {
		t.Errorf("02:15 on the morning the clocks go forward: %v", err)
	}
	if _, err := Parse(lh, "2030-10-06", "02:30", Refuse); err != nil {
		t.Errorf("02:30 exists: %v", err)
	}
	if c := Candidates(lh, 2030, time.April, 7, 1, 45); len(c) != 2 || c[1].Sub(c[0]) != 30*time.Minute {
		t.Errorf("01:45 when the clocks go back: %v", c)
	}
}

// A day is 23 or 25 hours long when the clocks change, and starts at 01:00
// in a zone that skips midnight.
func TestDay(t *testing.T) {
	mel := zone(t, "Australia/Melbourne")
	for date, hours := range map[string]time.Duration{"2030-10-06": 23, "2030-04-07": 25, "2030-06-01": 24} {
		start, end, err := Day(mel, date)
		if err != nil || end.Sub(start) != hours*time.Hour {
			t.Errorf("%s: %v to %v (%v), want %d hours", date, start, end, err, hours)
		}
		if Date(mel, start) != date || Date(mel, end.Add(-time.Second)) != date {
			t.Errorf("%s: the day's ends fall on %s and %s", date, Date(mel, start), Date(mel, end.Add(-time.Second)))
		}
	}
	scl := zone(t, "America/Santiago")
	start, end, err := Day(scl, "2024-09-08")
	if err != nil || start.In(scl).Hour() != 1 || end.Sub(start) != 23*time.Hour {
		t.Errorf("Santiago skips midnight on 8 September 2024: %v to %v (%v)", start.In(scl), end.In(scl), err)
	}
}

// A duration is counted in real hours: a shift from 22:00 to 08:00 across
// each change is nine hours or eleven.
func TestDurationInRealHours(t *testing.T) {
	mel := zone(t, "Australia/Melbourne")
	for _, c := range []struct {
		from, to string
		hours    time.Duration
	}{{"2030-10-05", "2030-10-06", 9}, {"2030-04-06", "2030-04-07", 11}, {"2030-06-01", "2030-06-02", 10}} {
		a, _ := Parse(mel, c.from, "22:00", Refuse)
		b, _ := Parse(mel, c.to, "08:00", Refuse)
		if b.Sub(a) != c.hours*time.Hour {
			t.Errorf("%s 22:00 to %s 08:00 is %v, want %d hours", c.from, c.to, b.Sub(a), c.hours)
		}
	}
}

func TestStampAndICS(t *testing.T) {
	mel := zone(t, "Australia/Melbourne")
	a, _ := Parse(mel, "2030-10-06", "01:00", Refuse)
	b, _ := Parse(mel, "2030-10-06", "04:00", Refuse)
	if Stamp(a) != "2030-10-05T15:00:00Z" || ICS(b) != "20301005T170000Z" {
		t.Errorf("%s %s", Stamp(a), ICS(b))
	}
	if !(Stamp(a) < Stamp(b)) {
		t.Error("stamps do not sort as their instants")
	}
	back, err := ParseStamp(Stamp(b))
	if err != nil || !back.Equal(b) {
		t.Errorf("ParseStamp: %v %v", back, err)
	}
	// Ten in the morning in Melbourne is the evening before in UTC: the
	// stamp sorts by instant, not by the local date.
	x, _ := Parse(mel, "2030-06-02", "09:00", Refuse)
	y, _ := Parse(mel, "2030-06-01", "23:00", Refuse)
	if !(Stamp(y) < Stamp(x)) {
		t.Errorf("%s should sort before %s", Stamp(y), Stamp(x))
	}
}
