package main

import (
	"net/netip"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestLevelsAndAdmission(t *testing.T) {
	user := &person{email: "u@example.org", role: "user"}
	admin := &person{email: "a@example.org", role: "admin"}
	outsider := &person{email: "o@example.net"}
	anon := &person{}
	cases := []struct {
		level string
		p     *person
		want  bool
	}{
		{"public (landing page)", anon, true},
		{"webhook (github pushes)", anon, true},
		{"role user", anon, false},
		{"role user", outsider, false},
		{"role user", user, true},
		{"role user", admin, true},
		{"role admin", admin, true},
		{"role admin", user, false},
		{"role admin", outsider, false},
		{"role user or network", anon, false},
		{"role user or network", outsider, false},
		{"role user or network", user, true},
		{"role user or network", admin, true},
		{"card role emergency", anon, false},
		{"card role emergency", outsider, false},
		{"card role emergency", user, true},
		{"card role emergency", admin, true},
	}
	for _, c := range cases {
		if got := c.p.admitted(parseLevel(c.level)); got != c.want {
			t.Errorf("%q admits %s (%q): %v, want %v", c.level, c.p.email, c.p.role, got, c.want)
		}
	}
	for _, s := range []string{"something new", "group members", "domain example.org", "signed in", "role a b", "role admin or network", "card role user", "card role a b"} {
		if parseLevel(s).kind != "unknown" {
			t.Errorf("%q must not be guessed", s)
		}
	}
}

func TestConcrete(t *testing.T) {
	for in, want := range map[string]string{"/{$}": "/", "/p/{id}/edit": "/p/x/edit", "/files/{rest...}": "/files/x", "/notes": "/notes"} {
		if got := concrete(in); got != want {
			t.Errorf("concrete(%q) = %q, want %q", in, got, want)
		}
	}
}

// The RFC 6238 test vector for SHA-1 at 59 s, cut to six digits.
func TestTOTPCode(t *testing.T) {
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" // "12345678901234567890" in base32
	got, err := totpCode(secret, time.Unix(59, 0))
	if err != nil || got != "287082" {
		t.Fatalf("%q %v, want 287082", got, err)
	}
}

// Two runs on one machine must not share a Compose project, a test network
// or a local port, or one run's teardown would take down the other's stack.
func TestRunsDoNotCollide(t *testing.T) {
	valid := regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	seen := map[string]bool{}
	for range 50 {
		if err := newRun(); err != nil {
			t.Fatal(err)
		}
		if !valid.MatchString(project) || project == "kitgate" {
			t.Fatalf("project %q is not a run's own Compose project name", project)
		}
		if seen[project] {
			t.Fatalf("project %q was given to two runs", project)
		}
		seen[project] = true
		if *port == *insidePort || *port == 18443 && *insidePort == 18444 {
			t.Fatalf("ports %d and %d are not free ports of the run's own", *port, *insidePort)
		}
	}
	if runProject(1, "abc") == runProject(2, "abc") || runProject(1, "abc") == runProject(1, "abd") {
		t.Fatal("the project name ignores the process or the random part")
	}
}

func TestKitAtLeast(t *testing.T) {
	for v, want := range map[string]bool{
		"v0.13.0": true, "v0.13.2": true, "v1.0.0": true, "(devel)": true,
		"v0.12.0": false, "v0.12.9": false, "v0.13.0-rc.1": false,
		"v0.12.1-0.20261207000000-abcdef123456": false, "v0.13.1-0.20261207000000-abcdef123456": true,
		"": false, "garbage": false,
	} {
		if got := kitAtLeast(v, 0, 13, 0); got != want {
			t.Errorf("%q: %v, want %v", v, got, want)
		}
	}
}

func TestSweepTakesOnlyEndedOldRuns(t *testing.T) {
	old := func(string) (time.Time, bool) { return time.Now().Add(-2 * time.Hour), true }
	fresh := func(string) (time.Time, bool) { return time.Now().Add(-time.Minute), true }
	dead := func(int) bool { return false }
	live := func(int) bool { return true }
	for _, c := range []struct {
		name    string
		alive   func(int) bool
		created func(string) (time.Time, bool)
		want    bool
	}{
		{"kitgate-111-abc123", dead, old, true},
		{"kitgate-111-abc123", live, old, false},
		{"kitgate-111-abc123", dead, fresh, false},
		{"kitgate-222-abc123", dead, old, false}, // this run
		{"kitgate", dead, old, false},
		{"myapp-111-abc123", dead, old, false},
		{"kitgate-111-ABC", dead, old, false},
	} {
		if got := stale(c.name, 222, c.alive, c.created); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if !alive(os.Getpid()) {
		t.Error("this process reads as ended")
	}
}

func TestPickSubnetAvoidsTakenRanges(t *testing.T) {
	// Everything but one /24 is taken.
	var taken []netip.Prefix
	for i := 0; i < 512; i++ {
		if i == 300 {
			continue
		}
		taken = append(taken, netip.PrefixFrom(netip.AddrFrom4([4]byte{198, 18 + byte(i/256), byte(i % 256), 0}), 24))
	}
	if err := pickSubnet(taken); err != nil {
		t.Fatal(err)
	}
	if insideSubnet != "198.19.44.0/24" || insideAddr != "198.19.44.10" {
		t.Fatalf("%s %s, want the one free /24, 198.19.44.0/24", insideSubnet, insideAddr)
	}
	if err := pickSubnet([]netip.Prefix{netip.MustParsePrefix("198.18.0.0/15")}); err == nil {
		t.Fatal("picked a /24 inside a taken range")
	}
	if err := pickSubnet(nil); err != nil || !testRange.Contains(netip.MustParseAddr(insideAddr)) {
		t.Fatalf("%v %s", err, insideAddr)
	}
}

// A kept stack's every service carries the label the sweep looks for.
func TestKeptStacksAreLabelled(t *testing.T) {
	in := "services:\n  caddy:\n    image: caddy\n  auth:\n    image: auth\n  app:\n    image: app\n  inside-door:\n    image: socat\n"
	out := withKeepLabel(in)
	if n := strings.Count(out, "labels: [\""+keepLabel+"\"]"); n != 4 {
		t.Fatalf("%d of 4 services labelled:\n%s", n, out)
	}
}

// An app with no roles, such as one whose every page is public, renders a
// manifest that declares no app, on which the gateway refuses to start.
// kitgate declares a stand-in app beside it; a manifest that declares the
// app is passed through unchanged.
func TestGatewayManifestForAnAppWithoutRoles(t *testing.T) {
	for _, rendered := range []string{"", "# Rendered by render-app-roles.sh\n", "# no trailing newline"} {
		got := gatewayManifest(rendered)
		if !strings.HasPrefix(got, rendered) || !strings.Contains(got, "\n"+standInApp+"\tuser\tUser\t"+standInApp+".{$DOMAIN}\n") {
			t.Errorf("gatewayManifest(%q) =\n%s", rendered, got)
		}
	}
	declared := "monitor\tuser\tUser\tmonitor.{$DOMAIN}\n@label\tmonitor\tMonitor\n"
	if got := gatewayManifest(declared); got != declared {
		t.Errorf("a manifest that declares the app was changed:\n%s", got)
	}
}
