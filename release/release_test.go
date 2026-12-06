package release

import "testing"

func TestPickTakesTheFirstValidToken(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{[]string{"", "", ""}, "dev"},
		{[]string{"env-1", "link", "vcs"}, "env-1"},
		{[]string{"", "a1b2c3d4e5f6", "vcs"}, "a1b2c3d4e5f6"},
		{[]string{"", "", "0123456789ab-dirty"}, "0123456789ab-dirty"},
		{[]string{"v1.2.3+build.4", "x"}, "v1.2.3+build.4"},
		// Anything that could split a header or a log line is passed over.
		{[]string{"bad\r\nSet-Cookie: x=1", "good"}, "good"},
		{[]string{"has space", "-leading-dash", ".dot", "ok"}, "ok"},
		{[]string{string(make([]byte, 65)), "a"}, "a"},
		{[]string{"x1234567890123456789012345678901234567890123456789012345678901234"}, "dev"},
	}
	for _, c := range cases {
		if got := pick(c.in...); got != c.want {
			t.Errorf("pick(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCurrentIsAlwaysAValidToken(t *testing.T) {
	if got := Current(); !valid.MatchString(got) {
		t.Fatalf("Current() = %q, which is not a valid token", got)
	}
}
