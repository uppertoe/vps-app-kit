package main

// One run's own Compose project, test network and ports, and the sweep of
// stacks left behind by runs that ended without tidying up.

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// testRange holds each run's /24 for the network stand-in: 198.18.0.0/15,
// set aside for benchmarking (RFC 2544), which no real network routes.
var testRange = netip.MustParsePrefix("198.18.0.0/15")

// newRun names this run's project, picks its test network's /24, and gives
// Caddy and the forwarder free local ports unless -port or -inside-port was
// given.
func newRun() error {
	project = runProject(os.Getpid(), randHex(3))
	if err := pickSubnet(takenPrefixes()); err != nil {
		return err
	}
	set := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
	for name, p := range map[string]*int{"port": port, "inside-port": insidePort} {
		if set[name] {
			continue
		}
		free, err := freePort()
		if err != nil {
			return err
		}
		*p = free
	}
	return nil
}

// runProject is the Compose project name for one run: lower-case letters,
// digits and hyphens, as Compose requires.
func runProject(pid int, suffix string) string {
	return fmt.Sprintf("kitgate-%d-%s", pid, suffix)
}

var runProjectRe = regexp.MustCompile(`^kitgate-(\d+)-[0-9a-f]+$`)

// freePort asks the system for a local port no one is listening on.
func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// pickSubnet chooses a /24 in testRange that overlaps none of taken, at
// random, so that two runs rarely try the same one.
func pickSubnet(taken []netip.Prefix) error {
	free := []netip.Prefix{}
	base := testRange.Addr().As4()
	for i := 0; i < 512; i++ {
		a := base
		a[1] += byte(i / 256)
		a[2] = byte(i % 256)
		p := netip.PrefixFrom(netip.AddrFrom4(a), 24)
		clash := false
		for _, t := range taken {
			if t.Overlaps(p) {
				clash = true
				break
			}
		}
		if !clash {
			free = append(free, p)
		}
	}
	if len(free) == 0 {
		return errors.New("every /24 in 198.18.0.0/15 overlaps a Docker network or a local address")
	}
	n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(free))))
	p := free[n.Int64()]
	a := p.Addr().As4()
	insideSubnet = p.String()
	insideAddr = fmt.Sprintf("%d.%d.%d.10", a[0], a[1], a[2])
	return nil
}

// takenPrefixes lists the subnets of Docker's networks and the addresses of
// this machine's interfaces. A failure to read either leaves it out: the
// retry in up covers what it misses.
func takenPrefixes() []netip.Prefix {
	var out []netip.Prefix
	if ids, err := exec.Command("docker", "network", "ls", "-q").Output(); err == nil && len(strings.TrimSpace(string(ids))) > 0 {
		args := append([]string{"network", "inspect", "--format", "{{range .IPAM.Config}}{{.Subnet}} {{end}}"}, strings.Fields(string(ids))...)
		if subs, err := exec.Command("docker", args...).Output(); err == nil {
			for _, f := range strings.Fields(string(subs)) {
				if p, err := netip.ParsePrefix(f); err == nil {
					out = append(out, p)
				}
			}
		}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				out = append(out, p.Masked())
			}
		}
	}
	return out
}

// up starts the stack. When Docker refuses the test network because its
// subnet overlaps another, as a run started at the same moment may cause,
// it picks another /24 and tries once more.
func (t *tester) up() error {
	err := t.compose("up", "-d", "--wait", "--wait-timeout", "120")
	if err == nil || !t.network || !strings.Contains(strings.ToLower(err.Error()), "overlap") {
		return err
	}
	oldSubnet, oldAddr := insideSubnet, insideAddr
	if perr := pickSubnet(append(takenPrefixes(), netip.MustParsePrefix(oldSubnet))); perr != nil {
		return err
	}
	path := filepath.Join(t.dir, "compose.yml")
	b, rerr := os.ReadFile(path)
	if rerr != nil {
		return err
	}
	c := strings.NewReplacer(oldSubnet, insideSubnet, oldAddr+"/32", insideAddr+"/32", "ipv4_address: "+oldAddr+"\n", "ipv4_address: "+insideAddr+"\n").Replace(string(b))
	if werr := os.WriteFile(path, []byte(c), 0o644); werr != nil {
		return err
	}
	_ = t.compose("down", "-v", "--remove-orphans")
	return t.compose("up", "-d", "--wait", "--wait-timeout", "120")
}

// staleAfter is how old a stack must be before a sweep may remove it, so
// that a run whose process this machine cannot see, such as one in another
// container sharing the Docker daemon, is never taken down mid-run. A run
// takes a few minutes.
const staleAfter = time.Hour

// sweep removes the stacks of earlier runs whose process has ended and
// whose containers are more than staleAfter old. A stack kept with -keep is
// never removed.
func sweep() {
	out, err := exec.Command("docker", "compose", "ls", "-a", "--format", "json").Output()
	if err != nil {
		return
	}
	var stacks []struct{ Name string }
	if json.Unmarshal(out, &stacks) != nil {
		return
	}
	for _, s := range stacks {
		if !stale(s.Name, os.Getpid(), alive, created) || kept(s.Name) {
			continue
		}
		fmt.Println("kitgate: removing the stack of an earlier run that ended without removing it:", s.Name)
		_ = exec.Command("docker", "compose", "-p", s.Name, "down", "-v", "--remove-orphans").Run()
	}
}

// stale decides whether a project is an ended run's stack: a kitgate run's
// name, not this run, its process gone, and its containers old enough.
func stale(name string, self int, alive func(int) bool, created func(string) (time.Time, bool)) bool {
	m := runProjectRe.FindStringSubmatch(name)
	if m == nil {
		return false
	}
	pid, err := strconv.Atoi(m[1])
	if err != nil || pid == self || alive(pid) {
		return false
	}
	at, ok := created(name)
	return ok && time.Since(at) > staleAfter
}

// kept reports whether any container of project carries keepLabel, from a
// run given -keep. A failure to ask reads as kept, so nothing is removed on
// a guess.
func kept(project string) bool {
	out, err := exec.Command("docker", "ps", "-a", "-q", "--filter", "label=com.docker.compose.project="+project,
		"--filter", "label="+keepLabel).Output()
	return err != nil || strings.TrimSpace(string(out)) != ""
}

// alive reports whether a process with pid exists on this machine.
func alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// created is when the newest container of project was created.
func created(project string) (time.Time, bool) {
	out, err := exec.Command("docker", "ps", "-a", "--filter", "label=com.docker.compose.project="+project,
		"--format", "{{.CreatedAt}}").Output()
	if err != nil {
		return time.Time{}, false
	}
	var newest time.Time
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		// Docker prints "2006-01-02 15:04:05 -0700 MST".
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		at, err := time.Parse("2006-01-02 15:04:05 -0700", strings.Join(f[:3], " "))
		if err != nil {
			return time.Time{}, false
		}
		if at.After(newest) {
			newest = at
		}
	}
	return newest, !newest.IsZero()
}
