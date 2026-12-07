// target: internal/c6reviewer/fixture (package fixture)
//
// A recording endpoint standing in for the Front desk. It records every
// byte each connection sends, as well as each parsed request, and can be
// told to answer slowly, with any status, with a redirect, with a cookie, or
// with a body that never ends.
package fixture

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Request is one request the endpoint received.
type Request struct {
	Method     string
	RequestURI string
	Proto      string
	Host       string
	Header     http.Header
	Body       []byte
	At         time.Time
}

// Behaviour says how the endpoint answers. The zero value answers 204.
type Behaviour struct {
	Status    int           // default 204
	Delay     time.Duration // before the status line
	Location  string        // sent with a 3xx
	SetCookie string        // sent as Set-Cookie
	Body      []byte        // a fixed body
	Endless   bool          // after the headers, write without end
	Trickle   bool          // after the headers, write one byte a second without end
	Hang      bool          // never answer; return when the client goes away
}

// Endpoint is the recording server.
type Endpoint struct {
	t       *testing.T
	ln      *recListener
	srv     *http.Server
	mu      sync.Mutex
	reqs    []Request
	b       Behaviour
	written atomic.Int64 // body bytes written by Endless or Trickle
	URL     string       // http://127.0.0.1:<port>/events/in
	Addr    string       // 127.0.0.1:<port>
}

// NewEndpoint starts a recording endpoint that answers as b says.
func NewEndpoint(t *testing.T, b Behaviour) *Endpoint {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e := &Endpoint{t: t, ln: &recListener{Listener: l}, b: b}
	e.Addr = l.Addr().String()
	e.URL = "http://" + e.Addr + "/events/in"
	e.srv = &http.Server{Handler: http.HandlerFunc(e.serve), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = e.srv.Serve(e.ln) }()
	t.Cleanup(e.Close)
	return e
}

// Close stops the endpoint.
func (e *Endpoint) Close() { _ = e.srv.Close() }

func (e *Endpoint) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	e.mu.Lock()
	e.reqs = append(e.reqs, Request{Method: r.Method, RequestURI: r.RequestURI, Proto: r.Proto, Host: r.Host,
		Header: r.Header.Clone(), Body: body, At: time.Now()})
	b := e.b
	e.mu.Unlock()
	if b.Hang {
		<-r.Context().Done()
		return
	}
	if b.Delay > 0 {
		select {
		case <-time.After(b.Delay):
		case <-r.Context().Done():
			return
		}
	}
	if b.SetCookie != "" {
		w.Header().Set("Set-Cookie", b.SetCookie)
	}
	if b.Location != "" {
		w.Header().Set("Location", b.Location)
	}
	st := b.Status
	if st == 0 {
		st = http.StatusNoContent
	}
	if b.Endless || b.Trickle {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.WriteHeader(st)
	if b.Body != nil {
		_, _ = w.Write(b.Body)
	}
	f, _ := w.(http.Flusher)
	switch {
	case b.Endless:
		chunk := bytes.Repeat([]byte("x"), 64<<10)
		for {
			n, err := w.Write(chunk)
			e.written.Add(int64(n))
			if err != nil {
				return
			}
		}
	case b.Trickle:
		for {
			n, err := w.Write([]byte("x"))
			e.written.Add(int64(n))
			if err != nil {
				return
			}
			if f != nil {
				f.Flush()
			}
			select {
			case <-time.After(time.Second):
			case <-r.Context().Done():
				return
			}
		}
	}
}

// Requests returns the requests received so far.
func (e *Endpoint) Requests() []Request {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Request(nil), e.reqs...)
}

// Conns returns how many connections were accepted.
func (e *Endpoint) Conns() int { return int(e.ln.accepted.Load()) }

// Raw returns every byte every connection sent, joined.
func (e *Endpoint) Raw() []byte { return e.ln.raw() }

// Written returns how many body bytes an Endless or Trickle answer wrote
// before the client went away.
func (e *Endpoint) Written() int64 { return e.written.Load() }

type recListener struct {
	net.Listener
	accepted atomic.Int64
	mu       sync.Mutex
	conns    []*recConn
}

func (l *recListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.accepted.Add(1)
	rc := &recConn{Conn: c}
	l.mu.Lock()
	l.conns = append(l.conns, rc)
	l.mu.Unlock()
	return rc, nil
}

func (l *recListener) raw() []byte {
	l.mu.Lock()
	defer l.mu.Unlock()
	var b bytes.Buffer
	for _, c := range l.conns {
		c.mu.Lock()
		b.Write(c.buf.Bytes())
		c.mu.Unlock()
	}
	return b.Bytes()
}

type recConn struct {
	net.Conn
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *recConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.mu.Lock()
		c.buf.Write(p[:n])
		c.mu.Unlock()
	}
	return n, err
}

// ClosedAddr returns a loopback address on which nothing listens.
func ClosedAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := l.Addr().String()
	l.Close()
	return a
}

// SetLocation changes the Location the endpoint sends with a 3xx.
func (e *Endpoint) SetLocation(loc string) {
	e.mu.Lock()
	e.b.Location = loc
	e.mu.Unlock()
}
