// target: internal/c6reviewer/manifest (package manifest_test)
//
// "manifest.Parse refuses a name outside the vocabulary, a repeat, or
// events in an app that declares no teams" (design, "Declared in
// app.yaml"), and events.New must not trust a manifest Parse never saw.
package manifest_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/c6reviewer/fixture"
)

func parseTeamScoped(eventsYAML string) error {
	_, err := fixture.ParseYAML(fixture.Head + fixture.Teams + fixture.Records + eventsYAML)
	return err
}

func TestEachVocabularyNameAccepted(t *testing.T) {
	for wire := range fixture.Vocabulary() {
		m := fixture.TeamScopedWith(t, "events: ["+wire+"]\n")
		if got := fixture.Declared(m); !reflect.DeepEqual(got, []string{wire}) {
			t.Errorf("declared %v, want [%s]", got, wire)
		}
	}
	m := fixture.TeamScopedWith(t, fixture.AllEvents)
	if got, want := len(fixture.Declared(m)), len(fixture.Vocabulary()); got != want {
		t.Errorf("all %d names declared, %d kept", want, got)
	}
}

// Names outside the kit's vocabulary, including the rest of the roadmap's draft
// vocabulary (Backbar's own events come from elsewhere), near misses, case
// variants, look-alike characters and YAML values that are not names.
func TestUnknownNamesRefused(t *testing.T) {
	for _, line := range []string{
		"events: [visit.started]",
		"events: [backup.verified]",
		"events: [update.applied]",
		"events: [update.held]",
		"events: [booking.Made]",
		"events: [Booking.made]",
		"events: [BOOKING.MADE]",
		"events: [booking_made]",
		"events: [booking-made]",
		"events: [bookingmade]",
		"events: [booking]",
		"events: [booking.]",
		"events: [.made]",
		"events: [booking..made]",
		"events: [booking.made.extra]",
		"events: [booking.mad]",
		"events: [booking.*]",
		`events: ["*"]`,
		`events: [" booking.made"]`,
		`events: ["booking.made "]`,
		`events: ["booking.made\n"]`,
		`events: ["booking.made\t"]`,
		`events: ["booking.made\u0000"]`,
		`events: ["booking.made\u200b"]`, // zero-width space
		`events: ["booKing.made"]`,       // Kelvin sign, which folds to k
		`events: ["bооking.made"]`,       // Cyrillic o
		`events: ["booking․made"]`,       // one-dot leader
		`events: ["booking.madé"]`,
		`events: ["booking%2Emade"]`,
		`events: [""]`,
		"events: [123]",
		"events: [true]",
		"events: [[booking.made]]",
		"events: [{booking.made: true}]",
		"events: booking.made",
		"events: {booking.made: true}",
		"events: [booking.made, free text here]",
	} {
		if err := parseTeamScoped(line + "\n"); err == nil {
			t.Errorf("Parse accepted %s", line)
		}
	}
}

func TestRepeatsRefused(t *testing.T) {
	for _, line := range []string{
		"events: [booking.made, booking.made]",
		"events: [booking.made, booking.cancelled, booking.made]",
		"events: [booking.made, Booking.made]",
		"events:\n  - access.refused\n  - access.refused",
	} {
		if err := parseTeamScoped(line + "\n"); err == nil {
			t.Errorf("Parse accepted a repeat: %q", line)
		}
	}
}

// Every event belongs to a team, so events without teams are refused,
// whatever else the app declares.
func TestEventsWithoutTeamsRefused(t *testing.T) {
	for _, body := range []string{
		fixture.Head + fixture.RecordsPlain + "events: [booking.made]\n",
		fixture.Head + "events: [booking.made]\n",
		fixture.Head + fixture.RecordsPlain + fixture.AllEvents,
	} {
		_, err := fixture.ParseYAML(body)
		if err == nil {
			t.Errorf("Parse accepted events with no teams:\n%s", body)
		} else if !strings.Contains(strings.ToLower(err.Error()), "team") {
			t.Logf("refused, but the message does not mention teams: %v", err)
		}
	}
}

// yaml.v3 drops a null item from a []string without an error, so
// "events: [~]" or "events: [booking.made, ~]" would parse with the null
// silently gone. A list item that is not a name should be refused, not
// dropped (finding: YAML nulls).
func TestNullItemsRefused(t *testing.T) {
	for _, line := range []string{"events: [~]", "events: [null]", "events: [booking.made, ~]", "events:\n  - booking.made\n  -"} {
		if err := parseTeamScoped(line + "\n"); err == nil {
			t.Errorf("Parse accepted %q, dropping the null item", line)
		}
	}
}

// An empty list is the same as no events key (the design does not say;
// see the findings).
func TestEmptyListMeansNoEvents(t *testing.T) {
	for _, line := range []string{"events: []\n", "events:\n", ""} {
		m, err := fixture.ParseYAML(fixture.Head + fixture.RecordsPlain + line)
		if err != nil {
			t.Errorf("Parse refused %q in an app without teams: %v", line, err)
			continue
		}
		if len(fixture.Declared(m)) != 0 {
			t.Errorf("%q declared %v", line, fixture.Declared(m))
		}
	}
}

// events.New checks the manifest again: app code can change a parsed
// manifest, or build one by hand, and New must refuse what Parse refuses.
func TestNewDoesNotTrustAnUncheckedManifest(t *testing.T) {
	ep := fixture.NewEndpoint(t, fixture.Behaviour{})
	o := fixture.Options(ep.URL, fixture.Token)
	for _, tc := range []struct {
		why   string
		names []string
		plain bool
	}{
		{"an unknown name", []string{"visit.started"}, false},
		{"free text", []string{"Alice booked the red dinghy"}, false},
		{"a case variant", []string{"Booking.made"}, false},
		{"a repeat", []string{"booking.made", "booking.made"}, false},
		{"no teams", []string{"booking.made"}, true},
	} {
		var m = fixture.TeamScopedWith(t, "events: [booking.made]\n")
		if tc.plain {
			m.Teams = nil
		}
		fixture.SetDeclared(m, tc.names)
		q, _ := fixture.NewQueue(t, fixture.OpenDB(t), 1)
		if _, err := fixture.New(q, m, o); err == nil {
			t.Errorf("events.New accepted a manifest with %s", tc.why)
		}
	}
}
