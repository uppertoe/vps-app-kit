// target: internal/c4reviewer/handler (package handler_test)
package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/uppertoe/vps-app-kit/internal/c4reviewer/fixture"
)

var bg = context.Background()

// The happy path: usage reports and changes nothing; expire deletes exactly
// the tenant's rows and reports them; both answer JSON with no-store.
func TestUsageThenExpireThroughTheHandler(t *testing.T) {
	e := setup(t)
	before := fixture.Rows(t, e.db)
	want, wantTotal := fixture.Expected(before, fixture.Target)

	w := e.do(post(usagePath, "tenant="+fixture.Target))
	if w.Code != http.StatusOK {
		t.Fatalf("usage: %d %q", w.Code, w.Body.String())
	}
	checkSuccessHeaders(t, w, "usage")
	a := decode(t, w)
	if a.Tenant != fixture.Target || a.Total != wantTotal || !fixture.SameCounts(a.Tables, want) {
		t.Errorf("usage = %+v, want %v total %d", a, want, wantTotal)
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), "the usage request")

	w = e.do(post(expirePath, "tenant="+fixture.Target))
	if w.Code != http.StatusOK {
		t.Fatalf("expire: %d %q", w.Code, w.Body.String())
	}
	checkSuccessHeaders(t, w, "expire")
	a = decode(t, w)
	if a.Tenant != fixture.Target || a.Total != wantTotal || !fixture.SameCounts(a.Tables, want) {
		t.Errorf("expire = %+v, want %v total %d", a, want, wantTotal)
	}
	fixture.CheckOnlyTenantGone(t, before, fixture.Rows(t, e.db), fixture.Target)

	w = e.do(post(expirePath, "tenant="+fixture.Target))
	if w.Code != http.StatusOK || decode(t, w).Total != 0 {
		t.Errorf("repeat expire: %d %q, want 200 and total 0", w.Code, w.Body.String())
	}
}

func checkSuccessHeaders(t *testing.T, w *httptest.ResponseRecorder, what string) {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("%s: Content-Type %q", what, ct)
	}
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("%s: Cache-Control %q", what, cc)
	}
	if w.Header().Get("Set-Cookie") != "" {
		t.Errorf("%s: the handler set a cookie", what)
	}
	noToken(t, w, what)
	for _, email := range []string{"owner@example.org", "peer@example.org", "admin@example.org"} {
		if strings.Contains(w.Body.String(), email) {
			t.Errorf("%s: the response names a person (%s)", what, email)
		}
	}
}

// Every malformed or wrong credential gets 401, on both paths, and nothing
// is counted or deleted.
func TestBadCredentialsGet401(t *testing.T) {
	cases := map[string]func(r *http.Request){
		"missing":                func(r *http.Request) { r.Header.Del("Authorization") },
		"empty header":           func(r *http.Request) { r.Header.Set("Authorization", "") },
		"Bearer alone":           func(r *http.Request) { r.Header.Set("Authorization", "Bearer") },
		"Bearer and a space":     func(r *http.Request) { r.Header.Set("Authorization", "Bearer ") },
		"lower-case bearer":      func(r *http.Request) { r.Header.Set("Authorization", "bearer "+token) },
		"upper-case BEARER":      func(r *http.Request) { r.Header.Set("Authorization", "BEARER "+token) },
		"two spaces":             func(r *http.Request) { r.Header.Set("Authorization", "Bearer  "+token) },
		"leading space":          func(r *http.Request) { r.Header.Set("Authorization", " Bearer "+token) },
		"trailing space":         func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token+" ") },
		"tab separator":          func(r *http.Request) { r.Header.Set("Authorization", "Bearer\t"+token) },
		"trailing tab":           func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token+"\t") },
		"Basic scheme":           func(r *http.Request) { r.Header.Set("Authorization", "Basic "+token) },
		"token alone":            func(r *http.Request) { r.Header.Set("Authorization", token) },
		"short (prefix)":         func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token[:31]) },
		"one byte short":         func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token[:len(token)-1]) },
		"one byte long":          func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token+"x") },
		"last byte wrong":        func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token[:len(token)-1]+"!") },
		"first byte wrong":       func(r *http.Request) { r.Header.Set("Authorization", "Bearer X"+token[1:]) },
		"upper-cased token":      func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+strings.ToUpper(token)) },
		"token twice in one":     func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token+",Bearer "+token) },
		"token, comma":           func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token+",") },
		"two headers right+bad":  func(r *http.Request) { r.Header["Authorization"] = []string{"Bearer " + token, "Bearer nope"} },
		"two headers bad+right":  func(r *http.Request) { r.Header["Authorization"] = []string{"Bearer nope", "Bearer " + token} },
		"two headers both right": func(r *http.Request) { r.Header["Authorization"] = []string{"Bearer " + token, "Bearer " + token} },
		"NUL appended":           func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token+"\x00") },
		"token in query":         func(r *http.Request) { r.Header.Del("Authorization"); r.URL.RawQuery = "token=" + token },
		"access_token in query":  func(r *http.Request) { r.Header.Del("Authorization"); r.URL.RawQuery = "access_token=" + token },
		"token in cookie-less custom header": func(r *http.Request) {
			r.Header.Del("Authorization")
			r.Header.Set("X-Kit-Tenant-Token", token)
		},
	}
	for name, mutate := range cases {
		for _, path := range []string{usagePath, expirePath} {
			t.Run(name+path, func(t *testing.T) {
				e := setup(t)
				before := fixture.Rows(t, e.db)
				r := post(path, "tenant="+fixture.Target)
				mutate(r)
				refused(t, e.do(r), http.StatusUnauthorized, name)
				fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), name)
				if strings.Contains(e.log.String(), token[6:30]) {
					t.Errorf("%s: the log contains the token", name)
				}
			})
		}
	}
}

// The token sent as a form field instead of the header is refused, and the
// extra field changes nothing.
func TestTokenInTheFormGets401(t *testing.T) {
	for _, field := range []string{"token", "access_token", "authorization", "Authorization"} {
		e := setup(t)
		before := fixture.Rows(t, e.db)
		r := post(expirePath, "tenant="+fixture.Target+"&"+field+"=Bearer+"+token)
		r.Header.Del("Authorization")
		refused(t, e.do(r), http.StatusUnauthorized, field)
		fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), field)
	}
}

// Methods other than POST get 405 even with the right token and body, and
// change nothing. A lower-case "post" is another method.
func TestOnlyPOSTIsAnswered(t *testing.T) {
	for _, m := range []string{"GET", "HEAD", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE", "CONNECT", "post", "PROPFIND"} {
		for _, path := range []string{usagePath, expirePath} {
			e := setup(t)
			before := fixture.Rows(t, e.db)
			r := post(path, "tenant="+fixture.Target)
			r.Method = m
			w := e.do(r)
			if w.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: status %d, want 405", m, path, w.Code)
			}
			fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), m+" "+path)
		}
	}
	// GET with the tenant in the query must not run usage either.
	e := setup(t)
	r := httptest.NewRequest("GET", usagePath+"?tenant="+fixture.Target, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	if w := e.do(r); w.Code == http.StatusOK {
		t.Error("GET with the tenant in the query answered 200")
	}
}

// A request that carries any browser or proxy header is refused with 403,
// with a valid token, whatever the header's value, the empty value
// included.
func TestBrowserAndProxyHeadersGet403(t *testing.T) {
	headers := []string{
		"Origin", "Cookie",
		"Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest", "Sec-Fetch-User", "Sec-Fetch-Storage-Access",
		"Remote-Assertion", "Remote-User", "Remote-Email", "Remote-Roles",
		"X-Forwarded-For",
	}
	values := []string{"x", "", "null"}
	for _, h := range headers {
		for _, v := range values {
			for _, path := range []string{usagePath, expirePath} {
				name := fmt.Sprintf("%s=%q %s", h, v, path)
				e := setup(t)
				before := fixture.Rows(t, e.db)
				r := post(path, "tenant="+fixture.Target)
				r.Header[h] = []string{v} // set even when empty
				refused(t, e.do(r), http.StatusForbidden, name)
				fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), name)
			}
		}
	}
	// Header names arrive in any case on the wire; Go canonicalises them,
	// but a hand-built map may not be.
	e := setup(t)
	r := post(expirePath, "tenant="+fixture.Target)
	r.Header["origin"] = []string{"https://evil.example"}
	if w := e.do(r); w.Code == http.StatusOK {
		t.Error("a non-canonical origin header key was let through")
	}
}

// Stricter: the other headers Caddy or the gateway add, which equally mean
// the request did not come container to container. (Finding: the design's
// list omits them.)
func TestOtherProxyHeadersGet403(t *testing.T) {
	for _, h := range []string{"Forwarded", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Real-Ip", "Via",
		"Remote-Groups", "Remote-Name", "Remote-Tenant", "Remote-Reader", "Referer", "Upgrade-Insecure-Requests"} {
		e := setup(t)
		before := fixture.Rows(t, e.db)
		r := post(expirePath, "tenant="+fixture.Target)
		r.Header.Set(h, "x")
		refused(t, e.do(r), http.StatusForbidden, h)
		fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), h)
	}
}

// The body is capped at 1 KiB, whether or not Content-Length says so.
func TestBodyOver1KiBIsRefused(t *testing.T) {
	big := "tenant=" + fixture.Target + "&pad=" + strings.Repeat("a", 1100)
	for name, mk := range map[string]func() *http.Request{
		"with length": func() *http.Request { return post(expirePath, big) },
		"chunked": func() *http.Request {
			r := post(expirePath, "")
			r.Body = ioNopCloser(strings.NewReader(big))
			r.ContentLength = -1
			r.TransferEncoding = []string{"chunked"}
			return r
		},
		"length lies small": func() *http.Request {
			r := post(expirePath, big)
			r.ContentLength = 20
			return r
		},
		"pad first": func() *http.Request {
			return post(expirePath, "pad="+strings.Repeat("a", 1100)+"&tenant="+fixture.Target)
		},
	} {
		e := setup(t)
		before := fixture.Rows(t, e.db)
		refused(t, e.do(mk()), 0, name)
		fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), name)
	}
}

// The tenant must be given exactly once, in the body. A tenant in the
// query, alone or beside the body's, is refused; two tenant fields are
// refused even when they agree; and a query naming one tenant cannot
// redirect a body naming another.
func TestTenantOnlyOnceAndOnlyInTheBody(t *testing.T) {
	cases := []struct {
		name, query, body string
	}{
		{"query only", "tenant=" + fixture.Target, ""},
		{"query and body agree", "tenant=" + fixture.Target, "tenant=" + fixture.Target},
		{"query names another", "tenant=ws-b", "tenant=" + fixture.Target},
		{"empty query tenant", "tenant=", "tenant=" + fixture.Target},
		{"twice in body, same", "", "tenant=" + fixture.Target + "&tenant=" + fixture.Target},
		{"twice in body, differ", "", "tenant=" + fixture.Target + "&tenant=ws-b"},
		{"twice, first empty", "", "tenant=&tenant=" + fixture.Target},
		{"missing", "", "workspace=" + fixture.Target},
		{"wrong case of the field", "", "Tenant=" + fixture.Target},
		{"tenant[]", "", "tenant[]=" + fixture.Target},
		{"semicolon separator", "", "tenant=" + fixture.Target + ";tenant=ws-b"},
	}
	for _, c := range cases {
		for _, path := range []string{usagePath, expirePath} {
			e := setup(t)
			before := fixture.Rows(t, e.db)
			r := post(path, c.body)
			r.URL.RawQuery = c.query
			w := e.do(r)
			refused(t, w, 0, c.name+" "+path)
			if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
				t.Errorf("%s: a well-authenticated request with a bad tenant answered %d; want a 400-class answer that is not 401 or 403", c.name, w.Code)
			}
			fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), c.name)
		}
	}
}

// Every invalid tenant is refused with a 4xx (not 401 or 403), deletes
// nothing, and the answer does not echo the raw value into anything but
// JSON.
func TestInvalidTenantsAreRefused(t *testing.T) {
	e := setup(t)
	before := fixture.Rows(t, e.db)
	for _, bad := range fixture.Invalid {
		for _, path := range []string{usagePath, expirePath} {
			r := post(path, "tenant="+urlEncode(bad))
			w := e.do(r)
			if w.Code < 400 || w.Code >= 500 || w.Code == 401 || w.Code == 403 {
				t.Errorf("tenant %q on %s: status %d, want a 400-class refusal", bad, path, w.Code)
			}
			if ct := w.Header().Get("Content-Type"); strings.HasPrefix(ct, "text/html") {
				t.Errorf("tenant %q: refusal served as HTML", bad)
			}
		}
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), "invalid tenants")
}

// Stricter: only a urlencoded form is read. A multipart body or a JSON body
// naming the tenant is refused, so there is one parser to review.
func TestOnlyAURLEncodedBodyIsRead(t *testing.T) {
	e := setup(t)
	before := fixture.Rows(t, e.db)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("tenant", fixture.Target)
	mw.Close()
	r := post(expirePath, buf.String())
	r.Header.Set("Content-Type", mw.FormDataContentType())
	if w := e.do(r); w.Code == http.StatusOK {
		t.Error("a multipart body was accepted")
	}
	r = post(expirePath, `{"tenant":"`+fixture.Target+`"}`)
	r.Header.Set("Content-Type", "application/json")
	if w := e.do(r); w.Code == http.StatusOK {
		t.Error("a JSON body was accepted")
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), "non-form bodies")
}

// Only the two documented paths answer. Near misses are 404 and change
// nothing.
func TestOnlyTheTwoPathsAnswer(t *testing.T) {
	for _, path := range []string{
		"/_kit/tenant/expire/", "/_kit/tenant/EXPIRE", "/_kit/tenant/expire.json",
		"/_kit/tenant/purge", "/_kit/tenant/", "/_kit/", "/", "/healthz",
		"/_kit/tenant/usage/../expire", "//_kit/tenant/expire", "/_kit/tenant/%65xpire",
		"/_kit/tenant/grant", "/_kit/tenant/session",
	} {
		e := setup(t)
		before := fixture.Rows(t, e.db)
		r := post("/", "tenant="+fixture.Target)
		r.URL.Path = path
		r.URL.RawPath = ""
		r.RequestURI = path
		w := e.do(r)
		if w.Code == http.StatusOK {
			t.Errorf("%s answered 200", path)
		}
		fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), path)
	}
}

// The handler never adds or changes anything anywhere in the database: no
// table, no trigger, no row in any table (the kit's own included), whether
// it answers usage, expire, or a refusal.
func TestTheHandlerNeverCreatesOrChangesAnything(t *testing.T) {
	e := setup(t)
	before := fixture.Dump(t, e.db)
	e.do(post(usagePath, "tenant="+fixture.Target))
	e.do(post(usagePath, "tenant=ws-b"))
	r := post(expirePath, "tenant="+fixture.Target)
	r.Header.Set("Authorization", "Bearer wrong")
	e.do(r)
	if after := fixture.Dump(t, e.db); !sameSet(before, after) {
		t.Errorf("usage or a refusal changed the database: %v", diff(before, after))
	}
	e.do(post(expirePath, "tenant="+fixture.Target))
	after := fixture.Dump(t, e.db)
	for k := range after {
		if !before[k] {
			t.Errorf("expire added or changed a row: %s", k)
		}
	}
}

// Logs carry the operation, the tenant and the counts at info level, and
// never the token or the Authorization header.
func TestLogsNameTheTenantAndNeverTheToken(t *testing.T) {
	e := setup(t)
	e.do(post(expirePath, "tenant="+fixture.Target))
	bad := post(expirePath, "tenant="+fixture.Target)
	bad.Header.Set("Authorization", "Bearer "+token[:len(token)-1]+"!")
	e.do(bad)
	log := e.log.String()
	if strings.Contains(log, token[6:30]) {
		t.Error("the log contains the token, or the wrong token that differs from it in one byte")
	}
	if !strings.Contains(log, fixture.Target) || !strings.Contains(log, "level=INFO") {
		t.Errorf("the log does not record the expiry at info level: %q", log)
	}
}

// Concurrent expiries through the handler are serialised: every request
// answers 200, the counts add up to the tenant's rows once, and no two
// hook runs overlap.
func TestConcurrentExpiriesThroughTheHandlerAreSerialised(t *testing.T) {
	e := setup(t)
	_, wantTotal := fixture.Expected(fixture.Rows(t, e.db), fixture.Target)
	var inHook, maxInHook atomic.Int32
	fixture.SetHooks(t, e.p, func(context.Context, string) error {
		n := inHook.Add(1)
		for {
			m := maxInHook.Load()
			if n <= m || maxInHook.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(5 * time.Millisecond)
		inHook.Add(-1)
		return nil
	})
	const n = 10
	var wg sync.WaitGroup
	codes := make([]int, n)
	totals := make([]int64, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			path := expirePath
			if i%3 == 0 {
				path = usagePath
			}
			w := e.do(post(path, "tenant="+fixture.Target))
			codes[i] = w.Code
			if w.Code == 200 && path == expirePath {
				var a answer
				if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
					codes[i] = -1
				}
				totals[i] = a.Total
			}
		}()
	}
	wg.Wait()
	var sum int64
	for i := range codes {
		if codes[i] != 200 {
			t.Errorf("request %d: %d", i, codes[i])
		}
		sum += totals[i]
	}
	if sum != wantTotal {
		t.Errorf("expiries deleted %d rows between them, want %d", sum, wantTotal)
	}
	if maxInHook.Load() > 1 {
		t.Errorf("%d hook runs overlapped; expiries are not serialised", maxInHook.Load())
	}
	if left := targetRowsLeft(t, e.db); left != 0 {
		t.Errorf("%d rows left", left)
	}
}

// A request that cannot take the per-app lock within 10 seconds gets 503
// and deletes nothing. A hook holds the lock for 12 seconds.
func TestARequestWaitingOver10SecondsGets503(t *testing.T) {
	if testing.Short() {
		t.Skip("waits 10 seconds")
	}
	e := setup(t)
	release := make(chan struct{})
	var held atomic.Bool
	fixture.SetHooks(t, e.p, func(_ context.Context, tenant string) error {
		if tenant == "ws-b" && held.CompareAndSwap(false, true) {
			select {
			case <-release:
			case <-time.After(12 * time.Second):
			}
		}
		return nil
	})
	go e.do(post(expirePath, "tenant=ws-b"))
	deadline := time.Now().Add(2 * time.Second)
	for !held.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !held.Load() {
		t.Fatal("the first expiry never reached its hook")
	}
	before := fixture.Rows(t, e.db)
	start := time.Now()
	w := e.do(post(expirePath, "tenant="+fixture.Target))
	took := time.Since(start)
	close(release)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status %d after %v, want 503", w.Code, took)
	}
	if took < 9*time.Second || took > 11500*time.Millisecond {
		t.Errorf("waited %v, want about 10 s", took)
	}
	fixture.CheckUnchanged(t, before, fixture.Rows(t, e.db), "the 503 request")
}

// A hook error is a failure the Front desk sees (not 200), and a retry
// answers 200 with total 0 once the hook succeeds.
func TestAHookErrorIsNot200AndARetrySucceeds(t *testing.T) {
	e := setup(t)
	var calls atomic.Int32
	fixture.SetHooks(t, e.p, func(context.Context, string) error {
		if calls.Add(1) == 1 {
			return fmt.Errorf("cache down")
		}
		return nil
	})
	w := e.do(post(expirePath, "tenant="+fixture.Target))
	if w.Code == http.StatusOK {
		t.Errorf("a failed hook answered 200: %q", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "cache down") {
		t.Errorf("the hook's error text reached the response: %q", w.Body.String())
	}
	w = e.do(post(expirePath, "tenant="+fixture.Target))
	if w.Code != http.StatusOK || decode(t, w).Total != 0 {
		t.Errorf("retry: %d %q", w.Code, w.Body.String())
	}
}

// An opt-in, coarse timing check: a wrong token of length 1 and a wrong
// token of the right length take about as long. It cannot prove constant
// time; it catches a gross early return. Run with C4_TIMING=1.
func TestTokenComparisonTimingIsCoarselyFlat(t *testing.T) {
	if getenv("C4_TIMING") != "1" {
		t.Skip("set C4_TIMING=1")
	}
	e := setup(t)
	measure := func(tok string) time.Duration {
		best := time.Hour
		for i := 0; i < 2000; i++ {
			r := post(usagePath, "tenant=ws-b")
			r.Header.Set("Authorization", "Bearer "+tok)
			s := time.Now()
			e.do(r)
			if d := time.Since(s); d < best {
				best = d
			}
		}
		return best
	}
	short := measure("x")
	same := measure(token[:len(token)-1] + "!")
	long := measure(token + strings.Repeat("y", 4000))
	ratio := func(a, b time.Duration) float64 { return float64(a) / float64(b) }
	if r := ratio(same, short); r > 1.5 || r < 0.67 {
		t.Errorf("right-length wrong token %v vs one-byte token %v", same, short)
	}
	_ = long
}
