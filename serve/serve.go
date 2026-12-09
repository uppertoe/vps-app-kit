// Package serve runs an app's HTTP server: JSON logs to stdout, a request
// log that records no personal data, the /readyz readiness probe, the
// X-Release header, graceful shutdown, and the -healthcheck probe a
// distroless image uses in place of curl.
//
// /healthz (registered by the router) says only that the process is alive;
// the container's healthcheck uses it. /readyz says whether the app can
// serve now; a deploy waits for it before sending traffic to a new
// container, and it turns unready first when the container is asked to
// stop.
package serve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/release"
)

// Logger returns a JSON logger on stdout, which journald collects and the
// platform's log export ships. Log named fields only: never a header, a
// body, a query string or a secret.
func Logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// RequestLog logs one line per request: method, the matched route pattern
// (not the raw path, which may hold identifiers), status and duration. It
// logs no address, no identity and no query string.
func RequestLog(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		route := r.Pattern
		if route == "" {
			route = "unmatched"
		}
		if r.URL.Path == "/healthz" || r.URL.Path == ReadyPath {
			return
		}
		log.Info("request", "method", r.Method, "route", route, "status", sw.status,
			"ms", time.Since(start).Milliseconds())
	})
}

// Run serves h on addr until SIGINT or SIGTERM, then shuts down gracefully
// with the default deadlines. It is RunWith with no readiness check.
func Run(log *slog.Logger, addr string, h http.Handler) error {
	return RunWith(context.Background(), Options{Addr: addr, Handler: h, Log: log})
}

// Options configure RunWith.
type Options struct {
	// Addr is the address to listen on, such as ":8080".
	Addr string
	// Listener, if set, is used in place of listening on Addr.
	Listener net.Listener
	// Handler is the app's router.
	Handler http.Handler
	// Log receives the server's own lines. Default Logger().
	Log *slog.Logger
	// Ready reports whether the app can serve requests now: the database
	// answers, every migration has run, required settings are present and
	// the start-up checks passed. /readyz calls it with a two-second
	// deadline. Nil means ready whenever the server is not draining.
	Ready func(context.Context) error
	// OnDrain is called once when shutdown begins, after /readyz has
	// turned unready. Stop starting background work here.
	OnDrain func()
	// DrainDelay is how long the server keeps accepting new requests after
	// /readyz turns unready, so that a proxy still sending to it is not
	// refused. Default one second; a negative value means none.
	DrainDelay time.Duration
	// ShutdownTimeout is how long requests already running may take to
	// finish once the listener closes. Default eight seconds, which with
	// DrainDelay stays inside Docker's default ten-second stop grace
	// period. Raise stop_grace_period in the compose file before raising it.
	ShutdownTimeout time.Duration
	// AfterShutdown runs once no request is running, with what is left of
	// the shutdown deadline, to wait for background work to stop.
	AfterShutdown func(context.Context) error
	// Internal, when set, is served on a second listener of its own, at
	// InternalAddr, which Caddy does not proxy: the coordinator's lifecycle
	// handler (package teams). Nil means no second listener.
	Internal http.Handler
	// InternalAddr is the internal listener's address. Default
	// KIT_INTERNAL_ADDR, and ":8081" when that is unset.
	InternalAddr string
	// InternalListener, if set, is used in place of listening on
	// InternalAddr.
	InternalListener net.Listener
}

// EnvInternalAddr names the setting for the internal listener's address.
const EnvInternalAddr = "KIT_INTERNAL_ADDR"

// readyTimeout bounds one readiness check. The app's database has a single
// connection, so a check can wait behind a slow query.
const readyTimeout = 2 * time.Second

// probe answers /readyz and remembers the last answer, so the log records a
// change in readiness rather than every probe.
//
// Only one check runs at a time. A probe that arrives while one is running
// gets the last answer, so a burst of probes cannot queue work on the
// database's single connection.
type probe struct {
	log      *slog.Logger
	ready    func(context.Context) error
	draining atomic.Bool
	checking atomic.Bool
	mu       sync.Mutex
	last     string
	lastErr  error
}

var errNotChecked = errors.New("no readiness check has finished yet")

func (p *probe) check(ctx context.Context) error {
	if p.draining.Load() {
		return errors.New("draining")
	}
	// A key set for the gateway's signed identity that does not load makes
	// the app unready, so a deploy with a broken file fails here, while an
	// app already running keeps the keys it loaded before.
	if err := gateway.KeysReady(); err != nil {
		return err
	}
	if p.ready == nil {
		return nil
	}
	if !p.checking.CompareAndSwap(false, true) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.last == "" {
			return errNotChecked
		}
		return p.lastErr
	}
	defer p.checking.Store(false)
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	return p.ready(ctx)
}

func (p *probe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	err := p.check(r.Context())
	now := "ready"
	if err != nil {
		now = "not ready: " + err.Error()
	}
	p.mu.Lock()
	changed := now != p.last
	p.last, p.lastErr = now, err
	p.mu.Unlock()
	if changed {
		// The reason goes to the log only, never to the response.
		if err != nil {
			p.log.Warn("not ready", "reason", err.Error())
		} else {
			p.log.Info("ready")
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("not ready\n"))
		return
	}
	_, _ = w.Write([]byte("ready\n"))
}

// ReadyPath is answered by the server itself, before the app's router, so
// no access level or gateway guard can stand in its way. The generated
// Caddy snippet does not forward it unless the app registers a route that
// covers it, and even then it says only "ready" or "not ready".
const ReadyPath = "/readyz"

// handler wraps the app's router: the release header on every response,
// the request log, and /readyz.
func handler(log *slog.Logger, p *probe, app http.Handler) http.Handler {
	rel := release.Current()
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == ReadyPath {
			p.ServeHTTP(w, r)
			return
		}
		app.ServeHTTP(w, r)
	})
	logged := RequestLog(log, inner)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(release.Header, rel)
		if r.URL.Path == "/healthz" || r.URL.Path == ReadyPath {
			// The mode the router actually runs in, for the healthcheck,
			// set as the response is written, after the router has run.
			w = &modeWriter{ResponseWriter: w}
		}
		logged.ServeHTTP(w, r)
	})
}

// RunWith serves until ctx is done or the process receives SIGINT or
// SIGTERM, then shuts down in this order:
//
//  1. /readyz answers 503, and OnDrain runs;
//  2. for DrainDelay the server still accepts and serves new requests;
//  3. the listener closes, and requests already running have until
//     ShutdownTimeout to finish; any still running then are cut off;
//  4. AfterShutdown runs with what is left of that deadline.
//
// Timeouts are set so a slow client cannot hold a connection open.
func RunWith(ctx context.Context, o Options) error {
	if o.Log == nil {
		o.Log = Logger()
	}
	if o.DrainDelay == 0 {
		o.DrainDelay = time.Second
	}
	if o.ShutdownTimeout == 0 {
		o.ShutdownTimeout = 8 * time.Second
	}
	log := o.Log
	p := &probe{log: log, ready: o.Ready}
	srv := &http.Server{
		Addr:              o.Addr,
		Handler:           handler(log, p, o.Handler),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	ln := o.Listener
	if ln == nil {
		var err error
		if ln, err = net.Listen("tcp", o.Addr); err != nil {
			return err
		}
	}
	if err := refuseBuild(ln.Addr()); err != nil {
		_ = ln.Close()
		return err
	}
	var internal *http.Server
	if o.Internal != nil {
		iln := o.InternalListener
		if iln == nil {
			addr := o.InternalAddr
			if addr == "" {
				addr = os.Getenv(EnvInternalAddr)
			}
			if addr == "" {
				addr = ":8081"
			}
			var err error
			if iln, err = net.Listen("tcp", addr); err != nil {
				_ = ln.Close()
				return fmt.Errorf("serve: the internal listener: %w", err)
			}
		}
		if err := refuseBuild(ln.Addr(), iln.Addr()); err != nil {
			_ = ln.Close()
			_ = iln.Close()
			return err
		}
		internal = &http.Server{
			Handler:           o.Internal,
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       10 * time.Second,
			WriteTimeout:      60 * time.Second,
			IdleTimeout:       30 * time.Second,
			MaxHeaderBytes:    8 << 10,
			ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		}
		go func() {
			log.Info("internal listener", "addr", iln.Addr().String())
			if err := internal.Serve(iln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				log.Error("internal listener stopped", "err", err)
			}
		}()
	}
	errc := make(chan error, 1)
	go func() {
		log.Info("listening", "addr", ln.Addr().String(), "release", release.Current())
		errc <- srv.Serve(ln)
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	stop() // a second signal now ends the process at once

	log.Info("draining", "drain_delay_ms", o.DrainDelay.Milliseconds(), "shutdown_timeout_ms", o.ShutdownTimeout.Milliseconds())
	p.draining.Store(true)
	if o.OnDrain != nil {
		o.OnDrain()
	}
	if o.DrainDelay > 0 {
		time.Sleep(o.DrainDelay)
	}

	sctx, cancel := context.WithTimeout(context.Background(), o.ShutdownTimeout)
	defer cancel()
	if internal != nil {
		if err := internal.Shutdown(sctx); err != nil {
			_ = internal.Close()
		}
	}
	var shutdownErr error
	if err := srv.Shutdown(sctx); err != nil {
		// The deadline passed with requests still running: cut them off.
		_ = srv.Close()
		shutdownErr = fmt.Errorf("serve: requests still running at the shutdown deadline were cut off: %w", err)
		log.Error("shutdown deadline passed", "err", err)
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) && shutdownErr == nil {
		shutdownErr = err
	}
	gateway.FlushReports()
	if o.AfterShutdown != nil {
		if err := o.AfterShutdown(sctx); err != nil {
			log.Error("background work did not stop cleanly", "err", err)
			if shutdownErr == nil {
				shutdownErr = err
			}
		}
	}
	if shutdownErr == nil {
		log.Info("stopped")
	}
	return shutdownErr
}

// Healthcheck requests /healthz on the local listener and exits 0 or 1.
// The compose healthcheck runs the binary with -healthcheck.
//
// It also prints one line to stdout, gateway-assertion=<off|warn|enforce>,
// the mode the running server's router uses, from the X-Gateway-Assertion
// header on /healthz. Docker keeps it in the container's health log, where
// the host's collector reads it. No line is printed when the server does
// not answer or names no valid mode.
func Healthcheck(addr string) {
	os.Exit(HealthcheckTo(addr, os.Stdout, os.Stderr))
}

// HealthcheckTo is Healthcheck writing to stdout and stderr and returning
// the exit status, for tests.
func HealthcheckTo(addr string, stdout, stderr io.Writer) int {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		fmt.Fprintln(stderr, "healthcheck:", err)
		return 1
	}
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://127.0.0.1:" + port + "/healthz")
	if err != nil {
		fmt.Fprintln(stderr, "healthcheck:", err)
		return 1
	}
	resp.Body.Close()
	switch mode := resp.Header.Values(gateway.HeaderAssertionMode); {
	case len(mode) == 1 && (mode[0] == "off" || mode[0] == "warn" || mode[0] == "enforce"):
		fmt.Fprintf(stdout, "gateway-assertion=%s\n", mode[0])
	}
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintln(stderr, "healthcheck: status", resp.StatusCode)
		return 1
	}
	return 0
}

// modeWriter sets the assertion-mode header just before the response is
// written.
type modeWriter struct {
	http.ResponseWriter
	done bool
}

func (m *modeWriter) set() {
	if !m.done {
		m.done = true
		m.Header().Set(gateway.HeaderAssertionMode, gateway.EffectiveMode().String())
	}
}

func (m *modeWriter) WriteHeader(code int) { m.set(); m.ResponseWriter.WriteHeader(code) }

func (m *modeWriter) Write(b []byte) (int, error) { m.set(); return m.ResponseWriter.Write(b) }

func (m *modeWriter) Unwrap() http.ResponseWriter { return m.ResponseWriter }
