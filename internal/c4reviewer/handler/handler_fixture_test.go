// target: internal/c4reviewer/handler (package handler_test)
//
// Reviewer tests for C4: the internal handler from package teams, and the
// internal listener in package serve. This binary loads a teams manifest,
// so it is kept apart from internal/c4reviewer/plain.
package handler_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/uppertoe/vps-app-kit/internal/c4reviewer/fixture"
	"github.com/uppertoe/vps-app-kit/ownership"
)

// token is the Front desk's credential: 48 bytes.
const token = "c4rev-Q2hpY2tlbi1hbmQtbGVla3MtYXJlLWdvb2QtZm9yLXlvdQ"

const (
	usagePath  = "/_kit/team/usage"
	expirePath = "/_kit/team/expire"
)

// syncBuf is a log sink safe for concurrent writes.
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type env struct {
	p   *ownership.Policy
	db  *fixture.Dataset
	h   http.Handler
	log *syncBuf
}

// setup builds the seeded teams app with KIT_TEAM_TOKEN set and the
// handler built from it.
func setup(t *testing.T) env {
	t.Helper()
	p, db := fixture.Setup(t)
	t.Setenv(fixture.TokenEnv, token)
	buf := &syncBuf{}
	h, ok := fixture.NewHandler(p, slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if !ok {
		t.Fatal("no handler although KIT_TEAM_TOKEN is set")
	}
	return env{p, db, h, buf}
}

// post builds a request the way the Front desk sends it: POST, a form
// body, the bearer token, and none of the browser or proxy headers.
func post(path, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Authorization", "Bearer "+token)
	// httptest sets RemoteAddr to 192.0.2.1:1234 and nothing else.
	return r
}

func (e env) do(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

type answer struct {
	Team   string           `json:"team"`
	Tenant string           `json:"tenant"`
	Tables map[string]int64 `json:"tables"`
	Total  int64            `json:"total"`
}

func decode(t *testing.T, w *httptest.ResponseRecorder) answer {
	t.Helper()
	var a answer
	dec := json.NewDecoder(bytes.NewReader(w.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		t.Fatalf("body %q is not the documented JSON: %v", w.Body.String(), err)
	}
	return a
}

// refused fails unless w is the given status (or any 4xx/5xx when status is
// 0) and is not the success JSON.
func refused(t *testing.T, w *httptest.ResponseRecorder, status int, what string) {
	t.Helper()
	if status != 0 && w.Code != status {
		t.Errorf("%s: status %d, want %d (body %q)", what, w.Code, status, w.Body.String())
	}
	if w.Code < 400 {
		t.Errorf("%s: status %d, want a refusal", what, w.Code)
	}
	if strings.Contains(w.Body.String(), `"total"`) {
		t.Errorf("%s: a refusal carried counts: %q", what, w.Body.String())
	}
	if cc := w.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("%s: refusal Cache-Control %q, want no-store", what, cc)
	}
	noToken(t, w, what)
}

// noToken fails if the token appears anywhere in the response.
func noToken(t *testing.T, w *httptest.ResponseRecorder, what string) {
	t.Helper()
	if strings.Contains(w.Body.String(), token) || strings.Contains(w.Body.String(), token[6:30]) {
		t.Errorf("%s: response body contains the token", what)
	}
	for k, vs := range w.Header() {
		for _, v := range vs {
			if strings.Contains(v, token[6:30]) {
				t.Errorf("%s: header %s contains the token", what, k)
			}
		}
	}
}

// targetRowsLeft counts the target team's rows in the declared tables.
func targetRowsLeft(t *testing.T, db *fixture.Dataset) int64 {
	t.Helper()
	_, n := fixture.Expected(fixture.Rows(t, db), fixture.Target)
	return n
}
