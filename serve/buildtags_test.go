package serve

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"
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

// Build real executables so the checks read the tags and test status of the
// program that actually serves. Both listeners are exercised through RunWith.
func TestServerBinaryBuildTags(t *testing.T) {
	const loop = "127.0.0.1:0"
	const wild = "0.0.0.0:0"
	binDir := t.TempDir()
	bins := map[string]string{}
	for _, tc := range []struct {
		name, tags, public, internal, refusal string
	}{
		{"ordinary", "", loop, "", ""},
		{"seed", "kitseed", loop, "", "will not serve"},
		{"test", "kittest", loop, "", "will not serve"},
		{"dev loopback", "dev", loop, loop, ""},
		{"dev public wildcard", "dev", wild, "", "loopback"},
		{"dev internal wildcard", "dev", loop, wild, "loopback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := bins[tc.tags]
			if bin == "" {
				bin = filepath.Join(binDir, "serveapp-"+tc.tags)
				cmd := exec.Command("go", "build", "-tags", tc.tags, "-o", bin, "./serve/testdata/serveapp")
				cmd.Dir = ".."
				cmd.Env = append(os.Environ(), "GOFLAGS=")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("build: %v\n%s", err, out)
				}
				bins[tc.tags] = bin
			}
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, bin, tc.public, tc.internal).CombinedOutput()
			output := string(out)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(output, tc.refusal) || strings.Contains(output, "HTTP 204") {
					t.Fatalf("wanted refusal %q before serving HTTP, got %v\n%s", tc.refusal, err, out)
				}
				return
			}
			if err != nil || !strings.Contains(output, "public HTTP 204") ||
				(tc.internal != "" && !strings.Contains(output, "internal HTTP 204")) {
				t.Fatalf("wanted HTTP responses, got %v\n%s", err, out)
			}
		})
	}
}
