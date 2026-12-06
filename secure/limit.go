package secure

import (
	"net/netip"
	"sync"
	"time"
)

// Limiter counts attempts per key in fixed windows, for a public form that
// anyone may send, such as an anonymous suggestion. It keeps its counts in
// memory, so they start again when the app restarts, and holds at most
// MaxKeys keys: once that many are counting, a new key is refused until a
// window ends, while the keys already counting keep their own allowance.
//
//	var suggestLimit = secure.NewLimiter(5, time.Hour)
//
//	if !suggestLimit.Allow(secure.AddrKey(secure.ClientAddr(r))) {
//		http.Error(w, "Too many suggestions from here. Please try again later.", http.StatusTooManyRequests)
//		return
//	}
type Limiter struct {
	mu     sync.Mutex
	n      int
	window time.Duration
	keys   map[string]*count
	now    func() time.Time
	// MaxKeys bounds the memory the limiter uses. Default 10000.
	MaxKeys int
}

type count struct {
	start time.Time
	n     int
}

// NewLimiter allows n attempts per key in each window.
func NewLimiter(n int, window time.Duration) *Limiter {
	if n < 1 || window <= 0 {
		panic("secure: NewLimiter needs at least one attempt and a window longer than zero")
	}
	return &Limiter{n: n, window: window, keys: map[string]*count{}, now: time.Now, MaxKeys: 10000}
}

// Allow records an attempt under key and reports whether it is within the
// limit. An empty key, such as the zero Addr's, shares one allowance.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	c, ok := l.keys[key]
	if ok && now.Sub(c.start) >= l.window {
		c.start, c.n = now, 0
	}
	if !ok {
		if len(l.keys) >= l.MaxKeys {
			l.prune(now)
		}
		if len(l.keys) >= l.MaxKeys {
			return false
		}
		c = &count{start: now}
		l.keys[key] = c
	}
	if c.n >= l.n {
		return false
	}
	c.n++
	return true
}

// prune drops the keys whose window has ended.
func (l *Limiter) prune(now time.Time) {
	for k, c := range l.keys {
		if now.Sub(c.start) >= l.window {
			delete(l.keys, k)
		}
	}
}

// AddrKey is the key for a visitor's address: the address itself for IPv4,
// and its /64 network for IPv6, because one household or phone is given a
// whole /64 and could otherwise change address at will.
func AddrKey(a netip.Addr) string {
	if !a.IsValid() {
		return ""
	}
	if a.Is6() && !a.Is4In6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.Unmap().String()
}
