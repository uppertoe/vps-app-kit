package filesexample_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/teamstore"
	"github.com/uppertoe/vps-app-kit/testkit"
)

// brokenRefusal keeps the real router's refusal and introduces one observable
// mistake behind it. Every request still passes through the signed router.
func brokenRefusal(t *testing.T, o testkit.Options, seededMarker *string, bug string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hasAssertion := r.Header.Get(gateway.HeaderAssertion) != ""
		unsigned := !hasAssertion && r.Header.Get(gateway.HeaderUser) == ""
		resp := httptest.NewRecorder()
		o.Handler.ServeHTTP(resp, r)
		stale := resp.Code == http.StatusConflict
		badAssertion := resp.Code == http.StatusUnauthorized && hasAssertion
		// The foreign-file cases run as an admitted TeamA member. Only the
		// deliberately broken fixture writes the refused record into TeamB.
		switch {
		case bug == "stale-error" && stale, bug == "signature-error" && badAssertion:
			http.Error(w, "fixture failure", http.StatusInternalServerError)
			return
		case bug == "stale-body" && stale:
			resp.Body.WriteString(*seededMarker)
		case bug == "stale-write" && stale, bug == "signature-onbehalf" && badAssertion,
			bug == "unsigned-write" && unsigned && resp.Code >= 400:
			putRequest(t, o, teamstore.NewID(), r.PostFormValue("body"))
		case bug == "stale-close" && stale:
			fixture := testkit.Identity{Team: testkit.TeamA, Email: "owner@example.org"}
			if err := o.TeamStore.Tx(fixture.Context(t.Context()), func(tx *sql.Tx) error {
				_, err := tx.Exec(`UPDATE requests SET body = 'closed' WHERE id = ?`, strings.Split(r.URL.Path, "/")[2])
				return err
			}); err != nil {
				t.Errorf("setting up refused close: %v", err)
			}
		case bug == "stale-edit" && stale:
			putRequest(t, o, strings.Split(r.URL.Path, "/")[2], "copied on refusal")
		case bug == "signature-child" && badAssertion:
			fixture := testkit.Identity{Team: testkit.TeamA, Email: "owner@example.org"}
			parent := strings.Split(r.URL.Path, "/")[2]
			if err := o.TeamStore.Tx(fixture.Context(t.Context()), func(tx *sql.Tx) error {
				_, err := tx.Exec(`INSERT INTO comments VALUES (?, ?, ?)`, teamstore.NewID(), parent, r.PostFormValue("body"))
				return err
			}); err != nil {
				t.Errorf("setting up refused child: %v", err)
			}
		}
		for k, values := range resp.Header() {
			w.Header()[k] = values
		}
		w.WriteHeader(resp.Code)
		_, _ = w.Write(resp.Body.Bytes())
	})
}

func putRequest(t *testing.T, o testkit.Options, key, body string) {
	t.Helper()
	fixture := testkit.Identity{Team: testkit.TeamB, Email: "outsider@example.org"}
	if err := o.TeamStore.Tx(fixture.Context(t.Context()), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO requests VALUES (?, ?, ?, ?)`, key, fixture.Email, fixture.Email, body)
		return err
	}); err != nil {
		t.Errorf("setting up refused request: %v", err)
	}
}
