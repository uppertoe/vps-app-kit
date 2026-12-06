package main

import (
	"strings"
	"testing"
)

const lendGo = `package web

import (
	"encoding/json"
	"net/http"

	"github.com/uppertoe/vps-app-kit/ownership"
)

var onLoan = ownership.Unrestricted("loans", "An administrator records each loan")

func (s *Server) lend(w http.ResponseWriter, r *http.Request) {
	email, ok := address(r.FormValue("borrower_email"))
	_ = ok
	s.store.Lend(r.Context(), onLoan.CreateFor(email))
}

func (s *Server) lendJSON(w http.ResponseWriter, r *http.Request) {
	var in struct{ Email string }
	_ = json.NewDecoder(r.Body).Decode(&in)
	s.store.Lend(r.Context(), onLoan.CreateUnderFor(r.PathValue("id"), in.Email))
}

func (s *Server) direct(w http.ResponseWriter, r *http.Request) {
	s.store.Lend(r.Context(), onLoan.CreateFor(r.URL.Query().Get("to")))
}
`

const jobGo = `package web

import "context"

// A scheduled job names the owner from the app's own data: no warning.
func (s *Server) remind(ctx context.Context, email string) {
	s.store.Lend(ctx, onLoan.CreateFor(email))
}

// CreateFor on something that is not an Unrestricted value: no warning.
func (s *Server) other(r *http.Request) {
	s.thing.CreateFor(r.FormValue("x"))
}
`

func TestOwnerFromRequest(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/web/lend.go", lendGo)
	write(t, root, "internal/web/job.go", jobGo)
	write(t, root, "internal/web/lend_test.go", strings.Replace(lendGo, "package web", "package web\n\n// tests may", 1))
	fs := checkOwnerFromRequest(root, recordsManifest())
	got := map[string]bool{}
	for _, f := range fs {
		got[f.pos] = true
		if f.rule != "ownership" || !strings.Contains(f.msg, "create: on_behalf:<role>") {
			t.Errorf("%s: %s", f.pos, f.msg)
		}
	}
	for _, want := range []string{"internal/web/lend.go:15:28", "internal/web/lend.go:21:28", "internal/web/lend.go:25:28"} {
		if !got[want] {
			t.Errorf("no warning at %s; got %v", want, fs)
		}
	}
	if len(fs) != 3 {
		t.Errorf("%d warnings, want 3: %v", len(fs), fs)
	}
}
