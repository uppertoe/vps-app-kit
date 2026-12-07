// target: internal/c5reviewer/fixture (package fixture)
//
// A fake SMTP listener on 127.0.0.1 that records every byte the client
// writes. It is deliberately strict about line endings when it parses (a
// command ends at CRLF, the data ends at CRLF.CRLF) and keeps the raw
// stream, so a test can also ask how a lenient server would have read it.
package fixture

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// Txn is one mail transaction as the server parsed it.
type Txn struct {
	MailFrom string   // the path inside MAIL FROM:<...>, as sent
	Rcpts    []string // each path inside RCPT TO:<...>, as sent
	Data     []byte   // the raw data section, dot-stuffed, before CRLF.CRLF
	Accepted bool     // the server answered 250 to the end of data
}

// Conn is one client connection.
type Conn struct {
	Raw      []byte   // every byte the client wrote
	Commands []string // each command line, without CRLF
	Txns     []Txn
}

// Server is the fake listener.
type Server struct {
	t  *testing.T
	ln net.Listener

	// Ext are the EHLO extensions advertised. Default: STARTTLS, AUTH
	// PLAIN LOGIN, 8BITMIME, so a client that would use them, does.
	Ext []string
	// Reply, if set, may override the reply to a command. verb is the
	// upper-case verb ("GREETING" for the banner, "DATA-END" for the end
	// of data), n counts that verb on this connection from 1. Return "" for
	// the default reply, or "-" to close the connection without replying.
	Reply func(verb string, n int) string
	// Silent makes the server accept connections and never speak.
	Silent bool

	mu    sync.Mutex
	conns []*Conn
	wg    sync.WaitGroup
}

// NewServer starts a fake SMTP server on 127.0.0.1.
func NewServer(t *testing.T) *Server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{t: t, ln: ln, Ext: []string{"STARTTLS", "AUTH PLAIN LOGIN", "8BITMIME"}}
	s.wg.Add(1)
	go s.accept()
	t.Cleanup(func() { s.Close() })
	return s
}

// Port is the listener's port.
func (s *Server) Port() string {
	_, p, _ := net.SplitHostPort(s.ln.Addr().String())
	return p
}

// Addr is the address a capture transport is given: a single-label name
// (Docker service style), which the design allows, that resolves to
// loopback, which the post-dial check allows. An IP literal 127.0.0.1 is
// not in the design's pre-dial list (finding F8).
func (s *Server) Addr() string { return "localhost:" + s.Port() }

// Close stops the listener and waits for every connection.
func (s *Server) Close() {
	_ = s.ln.Close()
	s.wg.Wait()
}

// Conns returns a copy of the recorded connections.
func (s *Server) Conns() []Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Conn, len(s.conns))
	for i, c := range s.conns {
		out[i] = *c
		out[i].Raw = append([]byte(nil), c.Raw...)
	}
	return out
}

// Txns returns every transaction on every connection.
func (s *Server) Txns() []Txn {
	var out []Txn
	for _, c := range s.Conns() {
		out = append(out, c.Txns...)
	}
	return out
}

// AllRaw is every byte any client wrote.
func (s *Server) AllRaw() []byte {
	var b bytes.Buffer
	for _, c := range s.Conns() {
		b.Write(c.Raw)
	}
	return b.Bytes()
}

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		nc, err := s.ln.Accept()
		if err != nil {
			return
		}
		c := &Conn{}
		s.mu.Lock()
		s.conns = append(s.conns, c)
		s.mu.Unlock()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.serve(nc, c)
		}()
	}
}

type recorder struct {
	s *Server
	c *Conn
	r io.Reader
}

func (r recorder) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.s.mu.Lock()
	r.c.Raw = append(r.c.Raw, p[:n]...)
	r.s.mu.Unlock()
	return n, err
}

func (s *Server) serve(nc net.Conn, c *Conn) {
	defer nc.Close()
	_ = nc.SetDeadline(time.Now().Add(20 * time.Second))
	if s.silent() {
		_, _ = io.Copy(io.Discard, recorder{s, c, nc})
		return
	}
	br := bufio.NewReader(recorder{s, c, nc})
	counts := map[string]int{}
	reply := func(verb, def string) bool {
		counts[verb]++
		r := def
		if f := s.reply(); f != nil {
			if o := f(verb, counts[verb]); o != "" {
				r = o
			}
		}
		if r == "-" {
			return false
		}
		_, err := io.WriteString(nc, r+"\r\n")
		return err == nil
	}
	if !reply("GREETING", "220 capture.test ESMTP fake") {
		return
	}
	var cur *Txn
	for {
		line, err := readCRLF(br)
		if err != nil {
			return
		}
		s.mu.Lock()
		c.Commands = append(c.Commands, line)
		s.mu.Unlock()
		verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		if i := strings.IndexByte(verb, ':'); i >= 0 {
			verb = verb[:i]
		}
		switch verb {
		case "EHLO":
			lines := append([]string{"capture.test"}, s.ext()...)
			var b strings.Builder
			for i, l := range lines {
				sep := "-"
				if i == len(lines)-1 {
					sep = " "
				}
				fmt.Fprintf(&b, "250%s%s\r\n", sep, l)
			}
			counts[verb]++
			if r := s.reply(); r != nil {
				if o := r(verb, counts[verb]); o != "" {
					if o == "-" {
						return
					}
					b.Reset()
					b.WriteString(o + "\r\n")
				}
			}
			if _, err := io.WriteString(nc, b.String()); err != nil {
				return
			}
		case "HELO":
			if !reply(verb, "250 capture.test") {
				return
			}
		case "MAIL":
			cur = &Txn{MailFrom: path(line)}
			if !reply(verb, "250 ok") {
				return
			}
		case "RCPT":
			if cur != nil {
				cur.Rcpts = append(cur.Rcpts, path(line))
			}
			if !reply(verb, "250 ok") {
				return
			}
		case "DATA":
			if !reply(verb, "354 go ahead") {
				return
			}
			data, err := readData(br)
			if err != nil {
				return
			}
			t := Txn{}
			if cur != nil {
				t = *cur
			}
			t.Data = data
			counts["DATA-END"]++
			r := "250 queued"
			if f := s.reply(); f != nil {
				if o := f("DATA-END", counts["DATA-END"]); o != "" {
					r = o
				}
			}
			t.Accepted = strings.HasPrefix(r, "250")
			s.mu.Lock()
			c.Txns = append(c.Txns, t)
			s.mu.Unlock()
			cur = nil
			if r == "-" {
				return
			}
			if _, err := io.WriteString(nc, r+"\r\n"); err != nil {
				return
			}
		case "RSET":
			cur = nil
			if !reply(verb, "250 ok") {
				return
			}
		case "QUIT":
			reply(verb, "221 bye")
			return
		case "STARTTLS":
			// Never actually negotiated: a client that asks has already
			// broken the capture transport's rules, and the test says so.
			if !reply(verb, "454 TLS not available") {
				return
			}
		case "AUTH":
			if !reply(verb, "535 no") {
				return
			}
		default:
			if !reply(verb, "250 ok") {
				return
			}
		}
	}
}

// readCRLF reads one line ending in CRLF and returns it without the CRLF.
// A line ending in a bare LF is returned with the LF kept, so a test sees it.
func readCRLF(br *bufio.Reader) (string, error) {
	line, err := br.ReadString('\n')
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(line, "\r\n") {
		return line[:len(line)-2], nil
	}
	return line, nil
}

// readData reads the data section up to and excluding CRLF.CRLF.
func readData(br *bufio.Reader) ([]byte, error) {
	var b bytes.Buffer
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return nil, err
		}
		if bytes.Equal(line, []byte(".\r\n")) && (b.Len() == 0 || bytes.HasSuffix(b.Bytes(), []byte("\r\n"))) {
			return b.Bytes(), nil
		}
		b.Write(line)
	}
}

func path(line string) string {
	i, j := strings.IndexByte(line, '<'), strings.LastIndexByte(line, '>')
	if i < 0 || j < i {
		return line
	}
	return line[i+1 : j]
}

// Unstuff removes SMTP dot-stuffing from a data section.
func Unstuff(data []byte) []byte {
	lines := bytes.SplitAfter(data, []byte("\r\n"))
	var b bytes.Buffer
	for _, l := range lines {
		if bytes.HasPrefix(l, []byte("..")) {
			l = l[1:]
		}
		b.Write(l)
	}
	return b.Bytes()
}

// BareLineBreaks reports whether b holds an LF not preceded by CR, or a CR
// not followed by LF: what SMTP smuggling relies on.
func BareLineBreaks(b []byte) bool {
	for i, c := range b {
		if c == '\n' && (i == 0 || b[i-1] != '\r') {
			return true
		}
		if c == '\r' && (i+1 >= len(b) || b[i+1] != '\n') {
			return true
		}
	}
	return false
}

// CountingDial is a dial seam that counts calls and connects to the fake
// server whatever address it is given, reporting remote as the remote
// address (nil keeps the real one).
func CountingDial(s *Server, remote net.Addr, calls *int, mu *sync.Mutex) Dialer {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		*calls++
		mu.Unlock()
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", s.ln.Addr().String())
		if err != nil {
			return nil, err
		}
		if remote == nil {
			return c, nil
		}
		return remoteConn{c, remote}, nil
	}
}

type remoteConn struct {
	net.Conn
	remote net.Addr
}

func (r remoteConn) RemoteAddr() net.Addr { return r.remote }

// Bg is a context with a test-sized deadline.
func Bg(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// The settings are read by the server's goroutines, so a test changes them
// through these setters, under the server's lock.

// SetReply sets Reply.
func (s *Server) SetReply(f func(verb string, n int) string) { s.mu.Lock(); s.Reply = f; s.mu.Unlock() }

// SetSilent sets Silent.
func (s *Server) SetSilent(v bool) { s.mu.Lock(); s.Silent = v; s.mu.Unlock() }

// SetExt sets Ext.
func (s *Server) SetExt(v []string) { s.mu.Lock(); s.Ext = v; s.mu.Unlock() }

func (s *Server) reply() func(string, int) string { s.mu.Lock(); defer s.mu.Unlock(); return s.Reply }
func (s *Server) silent() bool                    { s.mu.Lock(); defer s.mu.Unlock(); return s.Silent }
func (s *Server) ext() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.Ext...)
}
