package secure

import (
	"net/http/httptest"
	"testing"
)

func TestClientAddr(t *testing.T) {
	cases := []struct {
		name   string
		remote string
		xff    []string
		want   string
	}{
		{"caddy's header", "172.18.0.3:41000", []string{"203.0.113.9"}, "203.0.113.9"},
		{"forged entries before caddy's", "172.18.0.3:41000", []string{"10.0.0.1, 198.51.100.7, 203.0.113.9"}, "203.0.113.9"},
		{"a forged header line before caddy's", "172.18.0.3:41000", []string{"10.0.0.1", "203.0.113.9"}, "203.0.113.9"},
		{"ipv6", "172.18.0.3:41000", []string{"2001:db8::1"}, "2001:db8::1"},
		{"ipv4 mapped", "172.18.0.3:41000", []string{"::ffff:203.0.113.9"}, "203.0.113.9"},
		{"garbage last entry", "172.18.0.3:41000", []string{"203.0.113.9, nonsense"}, "invalid IP"},
		{"no header", "192.0.2.4:5000", nil, "192.0.2.4"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := ClientAddr(r).String(); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}
