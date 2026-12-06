package secure

import (
	"fmt"
	"net/netip"
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	l := NewLimiter(2, time.Minute)
	now := time.Unix(1000, 0)
	l.now = func() time.Time { return now }
	for i, want := range []bool{true, true, false} {
		if got := l.Allow("a"); got != want {
			t.Fatalf("attempt %d: %v, want %v", i+1, got, want)
		}
	}
	if !l.Allow("b") {
		t.Fatal("another key shared a's allowance")
	}
	now = now.Add(time.Minute)
	if !l.Allow("a") {
		t.Fatal("a new window did not start afresh")
	}
}

func TestLimiterBoundsItsKeys(t *testing.T) {
	l := NewLimiter(1, time.Minute)
	l.MaxKeys = 3
	now := time.Unix(1000, 0)
	l.now = func() time.Time { return now }
	for i := range 3 {
		if !l.Allow(fmt.Sprint(i)) {
			t.Fatalf("key %d refused", i)
		}
	}
	if l.Allow("new") {
		t.Fatal("a fourth key was counted beyond MaxKeys")
	}
	if len(l.keys) != 3 {
		t.Fatalf("%d keys held", len(l.keys))
	}
	now = now.Add(time.Minute)
	if !l.Allow("new") {
		t.Fatal("a new key was refused after the old windows ended")
	}
	if len(l.keys) != 1 {
		t.Fatalf("%d keys held after pruning", len(l.keys))
	}
}

func TestAddrKey(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":          "203.0.113.7",
		"::ffff:203.0.113.7":   "203.0.113.7",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1": "2001:db8:1:2::/64",
	} {
		if got := AddrKey(netip.MustParseAddr(in)); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
	if AddrKey(netip.Addr{}) != "" {
		t.Error("the zero Addr has a key")
	}
}
