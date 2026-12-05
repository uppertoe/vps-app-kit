package secure

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientAddr returns the visitor's address, for keying a rate limit on a
// route where nobody is signed in, such as a form that takes a code. It is
// never an identity and must not be logged with what the visitor sent.
//
// The app is reached only through Caddy, which faces the internet directly
// and sets X-Forwarded-For with the address it saw as the last entry,
// ignoring the header's earlier entries from an untrusted client. So the last
// entry is the visitor's, and anything before it may be made up. Without the
// header (a local run, or a test) it is the connection's own address. It
// returns the zero Addr when neither parses.
//
// Everyone inside an organisation's network reaches the server through the
// organisation's NAT, so they share one address. Key a limit on the device
// cookie, or on what is being guessed, as well, and keep the limit per
// address generous enough for a whole site.
func ClientAddr(r *http.Request) netip.Addr {
	if vs := r.Header.Values("X-Forwarded-For"); len(vs) > 0 {
		last := vs[len(vs)-1]
		if i := strings.LastIndexByte(last, ','); i >= 0 {
			last = last[i+1:]
		}
		if a, err := netip.ParseAddr(strings.TrimSpace(last)); err == nil {
			return a.Unmap()
		}
		return netip.Addr{}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return a.Unmap()
}
