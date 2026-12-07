// target: internal/c4reviewer/handler (package handler_test)
//
// The internal listener in package serve: served only with a token, only
// the lifecycle handler on it, never the app's router, and nothing of it on
// the app's main port.
package handler_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/access"
	"github.com/uppertoe/vps-app-kit/device"
	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/c4reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/internal/signedid"
	"github.com/uppertoe/vps-app-kit/router"
	"github.com/uppertoe/vps-app-kit/serve"
)

const origin = "https://lifedemo.example.org"

// appRouter is the app's public router, with a catch-all public route that
// answers anything, as a static-files or not-found page might.
func appRouter(t *testing.T) *router.Router {
	t.Helper()
	k := signedid.Generate()
	v, err := gateway.NewVerifier(gateway.VerifierOptions{Mode: gateway.AssertionEnforce, App: "lifedemo",
		Keys: gateway.KeySet{k.KID: k.Public()}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	// An app with workspaces gives the router its device Jar (workspaces C3).
	jar, err := device.NewJar("0123456789abcdef0123456789abcdef-c4reviewer", origin)
	if err != nil {
		t.Fatal(err)
	}
	rt := router.New(router.Options{PublicOrigin: origin, App: "lifedemo", Assertion: v, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Jar: jar})
	rt.HandleFunc("/", access.Public("catch-all page"), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"tenant":"app-router","tables":{},"total":0}`)
	})
	return rt
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

type running struct {
	main, internal string
	log            *syncBuf
	stop           func() error
}

// start serves the app with RunWith. internalAddr "" leaves InternalAddr
// unset so the default (KIT_INTERNAL_ADDR) applies.
func start(t *testing.T, internal http.Handler, internalAddr string) running {
	t.Helper()
	mainLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	buf := &syncBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- serve.RunWith(ctx, serve.Options{
			Listener: mainLn, Handler: appRouter(t),
			Internal: internal, InternalAddr: internalAddr,
			DrainDelay: -1, ShutdownTimeout: time.Second,
			Log: slog.New(slog.NewTextHandler(buf, nil)),
		})
	}()
	stopped := false
	stop := func() error {
		if stopped {
			return nil
		}
		stopped = true
		cancel()
		select {
		case err := <-errc:
			return err
		case <-time.After(5 * time.Second):
			return errors.New("RunWith did not return")
		}
	}
	t.Cleanup(func() { stop() })
	waitListening(t, mainLn.Addr().String())
	return running{main: mainLn.Addr().String(), internal: internalAddr, log: buf, stop: stop}
}

func waitListening(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("nothing listening on %s", addr)
}

func listening(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func httpPost(t *testing.T, addr, path, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", "http://"+addr+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// With the token set, the internal listener answers, and the app's main
// port never does: not even through a catch-all route, which the router
// must answer 404 for anything under /_kit/. (Finding: the design relies on
// kitgate for this; a runtime refusal is cheaper and cannot be skipped.)
func TestInternalListenerOnlyOnItsOwnPort(t *testing.T) {
	e := setup(t)
	addr := freeAddr(t)
	srv := start(t, e.h, addr)
	waitListening(t, addr)

	if code, body := httpPost(t, addr, usagePath, "tenant="+fixture.Target); code != 200 || !strings.Contains(body, `"total"`) {
		t.Errorf("internal usage: %d %q", code, body)
	}
	before := fixture.Rows(t, e.db)
	for _, path := range []string{usagePath, expirePath, "/_kit/", "/_kit/tenant/"} {
		code, body := httpPost(t, srv.main, path, "tenant="+fixture.Target)
		if code != http.StatusNotFound {
			t.Errorf("main port %s: %d %q, want 404 whatever routes the app registers", path, code, body)
		}
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), "requests to the main port")

	// The app's router is not on the internal port.
	res, err := http.Get("http://" + addr + "/")
	if err == nil {
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if strings.Contains(string(b), "app-router") {
			t.Error("the internal port serves the app's router")
		}
	}
	if strings.Contains(srv.log.String(), token[6:30]) {
		t.Error("serve's log contains the token")
	}
}

// With KIT_TENANT_TOKEN unset there is no listener at all, and the log of
// an app that declares tenancy says that lifecycle is off.
func TestNoTokenMeansNoListener(t *testing.T) {
	p, _ := fixture.Setup(t)
	t.Setenv(fixture.TokenEnv, "")
	hlog := &syncBuf{}
	h, _ := fixture.NewHandler(p, slog.New(slog.NewTextHandler(hlog, nil)))
	addr := freeAddr(t)
	srv := start(t, h, addr)
	time.Sleep(300 * time.Millisecond)
	if listening(addr) {
		t.Error("the internal listener is up although KIT_TENANT_TOKEN is empty")
	}
	logs := hlog.String() + srv.log.String()
	if !strings.Contains(logs, "KIT_TENANT_TOKEN") && !strings.Contains(strings.ToLower(logs), "lifecycle") {
		t.Errorf("no log line says that lifecycle is off: %q", logs)
	}
}

// Stricter: a configured token shorter than 32 bytes is a start-up error
// or no listener, never a working credential. (Finding: the design states
// the minimum but not what happens below it.)
func TestAShortConfiguredTokenIsNeverAccepted(t *testing.T) {
	for _, short := range []string{"x", "short-token", strings.Repeat("a", 31), "   " + strings.Repeat("a", 30) + "   "} {
		p, db := fixture.Setup(t)
		t.Setenv(fixture.TokenEnv, short)
		h, ok := fixture.NewHandler(p, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if !ok {
			continue
		}
		before := fixture.Rows(t, db)
		r := post(expirePath, "tenant="+fixture.Target)
		r.Header.Set("Authorization", "Bearer "+short)
		w := httptestDo(h, r)
		if w.Code == http.StatusOK {
			t.Errorf("a %d-byte configured token was accepted", len(short))
		}
		fixture.CheckUnchanged(t, before, fixture.Rows(t, db), "short token")
	}
}

// KIT_INTERNAL_ADDR is the default address when InternalAddr is empty.
func TestInternalAddrDefaultsFromTheEnvironment(t *testing.T) {
	e := setup(t)
	addr := freeAddr(t)
	t.Setenv(fixture.InternalAddrEnv, addr)
	start(t, e.h, "")
	waitListening(t, addr)
	if code, _ := httpPost(t, addr, usagePath, "tenant=ws-b"); code != 200 {
		t.Errorf("status %d on KIT_INTERNAL_ADDR", code)
	}
}

// The internal listener closes when the server shuts down.
func TestInternalListenerClosesOnShutdown(t *testing.T) {
	e := setup(t)
	addr := freeAddr(t)
	srv := start(t, e.h, addr)
	waitListening(t, addr)
	if err := srv.stop(); err != nil {
		t.Fatal(err)
	}
	if listening(addr) {
		t.Error("the internal listener is still up after shutdown")
	}
}
