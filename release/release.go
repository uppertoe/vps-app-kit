// Package release names the build an app is running, so that a deploy can
// tell which version answered a request. Every response, public pages
// included, carries it in the X-Release header (package serve adds it).
// The header is there for the deploy's smoke test, which confirms through
// Caddy which version answered. The value is only a commit or a tag of the
// app.
//
// The release ID comes from the first of these that is a valid token:
//
//  1. the RELEASE_ID environment variable;
//  2. ID, set when the binary is linked:
//     go build -ldflags "-X github.com/uppertoe/vps-app-kit/release.ID=$(git rev-parse --short=12 HEAD)"
//  3. the commit Go records when it builds inside a git checkout;
//  4. "dev".
//
// A Docker build usually has no .git folder, so the image build passes the
// commit as an ldflag or a build argument.
package release

import (
	"os"
	"regexp"
	"runtime/debug"
	"sync"
)

// Header is the response header that carries the release ID.
const Header = "X-Release"

// ID is set at link time with -ldflags "-X". Leave it empty in source.
var ID string

// valid admits a short token: a commit, a tag or an image digest's prefix.
// Nothing else reaches a header or a log.
var valid = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)

var current = sync.OnceValue(func() string {
	return pick(os.Getenv("RELEASE_ID"), ID, vcsRevision())
})

// Current returns the release ID. It is worked out once, at the first call.
func Current() string { return current() }

func pick(candidates ...string) string {
	for _, c := range candidates {
		if valid.MatchString(c) {
			return c
		}
	}
	return "dev"
}

func vcsRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	var rev string
	dirty := false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if rev != "" && dirty {
		rev += "-dirty"
	}
	return rev
}
