// Target package: github.com/uppertoe/vps-app-kit/internal/c7reviewer/framing
//
// BUILT_URL: one https URL with no user info, or nothing.
package framing

import "testing"

func TestBuiltURLAcceptedAndReturned(t *testing.T) {
	for _, v := range []string{"https://docs.backbar.run/how-this-was-built", "https://github.com/backbar-dev/examples"} {
		if _, _, err := startup(t, cfg{BuiltURL: val(v)}); err != nil {
			t.Fatalf("BUILT_URL=%q refused: %v", v, err)
		}
		if got := builtURL(); got != v {
			t.Fatalf("frame.BuiltURL() = %q, want %q", got, v)
		}
	}
}

func TestBuiltURLUnsetIsEmpty(t *testing.T) {
	if _, _, err := startup(t, cfg{}); err != nil {
		t.Fatal(err)
	}
	if got := builtURL(); got != "" {
		t.Fatalf("frame.BuiltURL() = %q with BUILT_URL unset", got)
	}
}

// A refused value stops the app (revision, finding 13).
func TestBuiltURLRefusedAtStartUp(t *testing.T) {
	for _, v := range builtURLRefusals {
		t.Run(v, func(t *testing.T) {
			if _, _, err := startup(t, cfg{BuiltURL: val(v)}); err == nil {
				t.Fatalf("BUILT_URL=%q started the app (BuiltURL() = %q)", v, builtURL())
			}
		})
	}
}

var builtURLRefusals = []string{
	"http://docs.backbar.run/built",
	"javascript:alert(1)",
	"JavaScript:alert(1)",
	"data:text/html,<script>alert(1)</script>",
	"vbscript:x",
	"//docs.backbar.run/built",
	"/built",
	"docs.backbar.run/built",
	"https://",
	"https:///built",
	"https:docs.backbar.run",
	"https://user@docs.backbar.run/built",
	"https://user:pw@docs.backbar.run/built",
	"https://docs.backbar.run/a https://evil.example",
	"https://docs.backbar.run/a,https://evil.example",
	" https://docs.backbar.run/built",
	"https://docs.backbar.run/built\n",
	"https://docs.backbar.run/built\r\nX: y",
	"https://docs.backbar.run/\"><script>alert(1)</script>",
	"https://[::1]:x/",
	"https://127.0.0.1/built",
	"https://docs.backbar.run/b\\uilt",
	"https://docs.backbar.run/'built'",
	"https://docs.backbar.run/<built>",
	"https://docs.bäckbar.run/built",
	"https://docs.backbar.run/bü",
	"https://evil.example;x.backbar.run/",
	"  ",
}
