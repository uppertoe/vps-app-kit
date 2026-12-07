// target: internal/c5reviewer/capture (package capture_test)
//
// The host is internal (design section 1). Refusals of Addr must come
// before any dial, which only a dial seam can show (finding F3), and the
// post-dial check must close a connection whose remote is not private or
// loopback before a single SMTP command is written.
package capture_test

import (
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/c5reviewer/fixture"
)

func TestAddrOutsideTheInternalNetworkIsRefusedBeforeDialling(t *testing.T) {
	for _, addr := range []string{
		// Public addresses and dotted names.
		"8.8.8.8:25", "203.0.113.5:25", "1.1.1.1:2525",
		"capture.example.com:25", "capture.internal:25", "capture.:25", "capture.local:25",
		"[2001:4860:4860::8888]:25",
		// Just outside the private ranges.
		"172.32.0.1:25", "172.15.255.255:25", "192.169.0.1:25", "11.0.0.1:25", "9.255.255.255:25",
		"100.64.0.1:25", // carrier-grade NAT is not private in the design's list
		// Link-local, including the cloud metadata address.
		"169.254.169.254:25", "[fe80::1]:25", "[fe80::1%25eth0]:25", "[fe80::1%eth0]:25",
		// Mapped, translated and tunnelled forms of public addresses.
		"[::ffff:8.8.8.8]:25", "[::ffff:808:808]:25", "[64:ff9b::808:808]:25", "[2002:808:808::1]:25",
		"[::8.8.8.8]:25",
		// Mapped forms of private addresses: refused too, so that only one
		// spelling of each address is ever accepted.
		"[::ffff:10.0.0.5]:25", "[::ffff:192.168.1.1]:25",
		// Unspecified, broadcast, multicast.
		"0.0.0.0:25", "[::]:25", "255.255.255.255:25", "224.0.0.1:25", "[ff02::1]:25",
		// Names a resolver may read as numbers (134744072 is 8.8.8.8, 0 is
		// 0.0.0.0): a service name must begin with a letter.
		"134744072:25", "0:25", "0x08080808:25", "010.0.0.1:25", "10.1:25", "0177.0.0.1:25",
		// Malformed.
		"capture", "capture:", ":25", "capture:0", "capture:99999", "capture:-1", "capture:smtp",
		"-capture:25", "capture-:25", "user@capture:25", "capture :25", " capture:25",
		"capture\n:25", "capture:25\n", "cap ture:25", "capture:25:26", "[capture]:25",
		"cаpture:25", "capture%00:25", strings.Repeat("a", 64) + ":25", "",
	} {
		t.Run(addr, func(t *testing.T) {
			srv := fixture.NewServer(t)
			var calls int
			var mu sync.Mutex
			c, err := fixture.NewCaptureWithDial(addr, D, fixture.CountingDial(srv, nil, &calls, &mu))
			if err == nil {
				err = c.Send(fixture.Bg(t), good())
			}
			srv.Close()
			if err == nil {
				t.Errorf("sent through %q", addr)
			}
			mu.Lock()
			defer mu.Unlock()
			if calls != 0 {
				t.Errorf("dialled %q (%d times) before refusing it", addr, calls)
			}
			if len(srv.Conns()) != 0 {
				t.Errorf("the listener saw a connection")
			}
		})
	}
}

// Addresses the design accepts reach the dial.
func TestInternalAddrIsDialled(t *testing.T) {
	for _, addr := range []string{"frontdesk:25", "front-desk:2525", "FrontDesk1:25", "10.0.0.5:25",
		"172.16.0.1:25", "172.31.255.254:25", "192.168.1.10:25", "[fd12:3456::1]:25", "[fc00::1]:25"} {
		t.Run(addr, func(t *testing.T) {
			srv := fixture.NewServer(t)
			var calls int
			var mu sync.Mutex
			c, err := fixture.NewCaptureWithDial(addr, D, fixture.CountingDial(srv, nil, &calls, &mu))
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Send(fixture.Bg(t), good()); err != nil {
				t.Fatalf("an internal address was refused: %v", err)
			}
			srv.Close()
			if len(srv.Txns()) != 1 {
				t.Errorf("%d transactions", len(srv.Txns()))
			}
		})
	}
}

// After dialling, a remote that is not private or loopback (a service name
// that resolved to a public address, a mapped address, link-local) makes
// the transport close the connection without writing a command: the
// listener may see a connection, but never EHLO, MAIL or DATA.
func TestPublicRemoteAfterDialSendsNothing(t *testing.T) {
	for _, remote := range []string{
		"203.0.113.7:25", "8.8.8.8:25", "169.254.169.254:25", "100.64.0.1:25",
		"[fe80::1]:25", "[::ffff:8.8.8.8]:25", "[2001:db8::1]:25", "[64:ff9b::808:808]:25", "0.0.0.0:25",
	} {
		t.Run(remote, func(t *testing.T) {
			ra, err := net.ResolveTCPAddr("tcp", remote)
			if err != nil {
				t.Fatal(err)
			}
			srv := fixture.NewServer(t)
			var calls int
			var mu sync.Mutex
			c, err := fixture.NewCaptureWithDial("frontdesk:25", D, fixture.CountingDial(srv, ra, &calls, &mu))
			if err == nil {
				err = c.Send(fixture.Bg(t), good())
			}
			srv.Close()
			if err == nil {
				t.Errorf("sent over a connection whose remote is %s", remote)
			}
			for _, cn := range srv.Conns() {
				if len(cn.Raw) != 0 {
					t.Errorf("the client wrote %q to a connection whose remote is %s", cn.Raw, remote)
				}
			}
		})
	}
}

// Loopback and private remotes pass the post-dial check.
func TestPrivateRemoteAfterDialIsAccepted(t *testing.T) {
	for _, remote := range []string{"127.0.0.1:25", "[::1]:25", "10.1.2.3:25", "172.20.0.4:25", "192.168.0.9:25", "[fd00::4]:25"} {
		t.Run(remote, func(t *testing.T) {
			ra, _ := net.ResolveTCPAddr("tcp", remote)
			srv := fixture.NewServer(t)
			var calls int
			var mu sync.Mutex
			c, _ := fixture.NewCaptureWithDial("frontdesk:25", D, fixture.CountingDial(srv, ra, &calls, &mu))
			if err := c.Send(fixture.Bg(t), good()); err != nil {
				t.Errorf("refused a %s remote: %v", remote, err)
			}
		})
	}
}

// The real dial, not the seam: a single-label name that resolves to
// loopback reaches the listener (what the demonstration's tests rely on).
func TestServiceNameResolvingToLoopbackIsAccepted(t *testing.T) {
	sendOK(t, good())
}
