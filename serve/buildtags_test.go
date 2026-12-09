package serve

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

func TestBuildTags(t *testing.T) {
	got := buildTags([]debug.BuildSetting{{Key: "-tags", Value: "perf,kitseed"}, {Key: "vcs", Value: "git"}})
	if !got["perf"] || !got["kitseed"] || got["dev"] {
		t.Errorf("%v", got)
	}
}

func TestRefuseBuild(t *testing.T) {
	loop := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8080}
	loop6 := &net.TCPAddr{IP: net.ParseIP("::1"), Port: 8080}
	wild := &net.TCPAddr{IP: net.IPv6unspecified, Port: 8080}
	lan := &net.TCPAddr{IP: net.ParseIP("192.168.1.5"), Port: 8080}
	old := buildInfo
	defer func() { buildInfo = old }()
	for _, c := range []struct {
		name  string
		tags  string
		addrs []net.Addr
		want  string // "" means served
	}{
		{"an ordinary build", "", []net.Addr{wild}, ""},
		{"perf only", "perf", []net.Addr{wild}, ""},
		{"kittest", "kittest", []net.Addr{loop}, "kittest"},
		{"kitseed with others", "perf,kitseed", []net.Addr{loop}, "kitseed"},
		{"dev on loopback", "dev", []net.Addr{loop}, ""},
		{"dev on IPv6 loopback", "dev", []net.Addr{loop6}, ""},
		{"dev on every interface", "dev", []net.Addr{wild}, "loopback"},
		{"dev on a LAN address", "dev", []net.Addr{loop, lan}, "loopback"},
	} {
		buildInfo = func() (*debug.BuildInfo, bool) {
			return &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "-tags", Value: c.tags}}}, true
		}
		// A test binary is exempt, so the check is exercised through the
		// function that holds the rule.
		err := refuseBuildIn(false, c.addrs...)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want a refusal naming %q", c.name, err, c.want)
		}
	}
	// And a test binary itself is exempt.
	buildInfo = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "-tags", Value: "kittest"}}}, true
	}
	if err := refuseBuild(loop); err != nil {
		t.Errorf("a test binary was refused: %v", err)
	}
}

// A real binary, not a test, built with the tag refuses to serve, and without
// it serves (here, until the program stops itself).
func TestServerBinaryRefusesATestTag(t *testing.T) {
	run := func(tags string) (string, error) {
		bin := filepath.Join(t.TempDir(), "serveapp")
		args := []string{"build", "-o", bin}
		if tags != "" {
			args = append(args, "-tags", tags)
		}
		cmd := exec.Command("go", append(args, "./serve/testdata/serveapp")...)
		cmd.Dir = ".."
		cmd.Env = append(os.Environ(), "GOFLAGS=")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build: %v\n%s", err, out)
		}
		out, err := exec.Command(bin).CombinedOutput()
		return string(out), err
	}
	if out, err := run("kitseed"); err == nil || !strings.Contains(out, "will not serve") {
		t.Errorf("kitseed: %v\n%s", err, out)
	}
	if out, err := run("kittest"); err == nil || !strings.Contains(out, "will not serve") {
		t.Errorf("kittest: %v\n%s", err, out)
	}
	if out, err := run(""); err != nil || !strings.Contains(out, "serving") {
		t.Errorf("no tag: %v\n%s", err, out)
	}
}
