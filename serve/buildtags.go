package serve

import (
	"fmt"
	"net"
	"runtime/debug"
	"strings"
	"testing"
)

// buildInfo is debug.ReadBuildInfo, replaced by a test.
var buildInfo = debug.ReadBuildInfo

// buildTags returns the build tags the running binary was compiled with.
func buildTags(settings []debug.BuildSetting) map[string]bool {
	tags := map[string]bool{}
	for _, s := range settings {
		if s.Key == "-tags" {
			for _, t := range strings.FieldsFunc(s.Value, func(r rune) bool { return r == ',' || r == ' ' }) {
				tags[t] = true
			}
		}
	}
	return tags
}

// refuseBuild returns an error when the binary was built with a tag that a
// server must never carry, and nil otherwise:
//
//   - kittest and kitseed let a context act as a verified team that nothing
//     verified (testkit, seed.As), so a binary built with either does not serve;
//   - dev adds the sign-in stand-in, so a binary built with it serves only on
//     loopback addresses, which is how make run starts it.
//
// A test binary is exempt, since go test -tags kittest ./... runs the server's
// own tests. The check is on the serve path and not in router.New, so
// go run -tags kitseed ./cmd/seed, which builds no server, still works.
func refuseBuild(addrs ...net.Addr) error { return refuseBuildIn(testing.Testing(), addrs...) }

func refuseBuildIn(isTest bool, addrs ...net.Addr) error {
	if isTest {
		return nil
	}
	info, ok := buildInfo()
	if !ok {
		return nil
	}
	tags := buildTags(info.Settings)
	for _, t := range []string{"kittest", "kitseed"} {
		if tags[t] {
			return fmt.Errorf("serve: this binary was built with -tags %s, which lets code act as a team that nothing verified, so it will not serve; build the server without it", t)
		}
	}
	if tags["dev"] {
		for _, a := range addrs {
			if !loopback(a) {
				return fmt.Errorf("serve: this binary was built with -tags dev, which contains the sign-in stand-in, so it serves only on a loopback address such as 127.0.0.1, and %s is not one", a)
			}
		}
	}
	return nil
}

func loopback(a net.Addr) bool {
	t, ok := a.(*net.TCPAddr)
	return ok && t.IP != nil && t.IP.IsLoopback()
}
