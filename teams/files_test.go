package teams

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/ownership"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

// The lifecycle handler counts, deletes and restores a team that keeps its
// records in a file: expire leaves a tombstone, and only clear removes it.
func TestLifecycleForTeamFiles(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	t.Setenv(gateway.EnvAssertion, "enforce")
	t.Setenv(ownership.SettingTeam, "true")
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	st, err := teamstore.New(teamstore.Options{DataDir: t.TempDir(), Migrations: fstest.MapFS{
		"0001_t.sql": {Data: []byte(`CREATE TABLE requests (id TEXT PRIMARY KEY, author_email TEXT NOT NULL)`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m, err := manifest.Parse([]byte("name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nteams: {label: Team, storage: files}\nrecords:\n  - {table: requests, label: Requests, owner: author_email, read: private, change: private}\n"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := verified.Mark(context.Background(), "ws-a")
	if err := st.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	p, err := ownership.NewWithStore(context.Background(), db, st, m)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO requests VALUES ('r1', 'a@example.org')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h, err := Handler(p, Options{Token: token})
	if err != nil {
		t.Fatal(err)
	}
	call := func(path string) (int, string) {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(url.Values{"team": {"ws-a"}}.Encode()))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if code, body := call(PathUsage); code != 200 || !strings.Contains(body, `"total":1`) {
		t.Errorf("usage: %d %s", code, body)
	}
	if code, body := call(PathExpire); code != 200 || !strings.Contains(body, `"total":1`) {
		t.Errorf("expire: %d %s", code, body)
	}
	if err := st.Ensure(ctx); err == nil {
		t.Error("the removed team's file was made again")
	}
	if code, _ := call(PathClear); code != 200 {
		t.Errorf("clear: %d", code)
	}
	if err := st.Ensure(ctx); err != nil {
		t.Errorf("after clear: %v", err)
	}
}
