package ownership

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/uppertoe/vps-app-kit/gateway"
	"github.com/uppertoe/vps-app-kit/internal/teamfiles"
	"github.com/uppertoe/vps-app-kit/internal/verified"
	"github.com/uppertoe/vps-app-kit/jobs"
	"github.com/uppertoe/vps-app-kit/manifest"
	"github.com/uppertoe/vps-app-kit/sqlitex"
	"github.com/uppertoe/vps-app-kit/teamstore"
)

const filesManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
teams:
  label: Team
records:
  - table: requests
    label: Requests
    owner: author_email
    read: managed:admin
    change: managed:admin
  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
  - table: categories
    label: Categories
    scope: app
    reason: The categories are the same list for every team
    read: public
    change: role:admin
`

func TestRecordsPageListsOnlyTeamFileTablesUnderTeamHeading(t *testing.T) {
	m, err := manifest.Parse([]byte(filesManifest))
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(Page(m), "## Records kept apart for each team\n\n")
	if !ok {
		t.Fatal("missing team heading")
	}
	rows, _, _ := strings.Cut(after, "\n\n")
	if rows != "- Requests\n- Comments" {
		t.Fatalf("team tables: %q", rows)
	}
}

var filesMigrations = fstest.MapFS{
	"0001_requests.sql": {Data: []byte(`
CREATE TABLE requests (id TEXT PRIMARY KEY, author_email TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE comments (id TEXT PRIMARY KEY, request_id TEXT NOT NULL REFERENCES requests(id) ON DELETE CASCADE, body TEXT NOT NULL);`)},
}

// filesSetup builds the policy over a store and an app database that holds
// the one app table, with a team file for each of the teams.
func filesSetup(t *testing.T, teams ...string) (*Policy, *teamstore.Store, *sql.DB) {
	t.Helper()
	return filesSetupFor(t, filesManifest, filesMigrations, teams...)
}

func filesSetupFor(t *testing.T, declaration string, migrations fs.FS, teams ...string) (*Policy, *teamstore.Store, *sql.DB) {
	t.Helper()
	teamsEnv(t)
	resetRegistry(t)
	t.Cleanup(teamfiles.Clear)
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "app.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE categories (id TEXT PRIMARY KEY, label TEXT)`); err != nil {
		t.Fatal(err)
	}
	st, err := teamstore.New(teamstore.Options{DataDir: t.TempDir(), Migrations: migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m, err := manifest.Parse([]byte(declaration))
	if err != nil {
		t.Fatal(err)
	}
	for _, team := range teams {
		if err := st.Ensure(as(gateway.Identity{Team: team})); err != nil {
			t.Fatal(err)
		}
	}
	p, err := NewWithStore(context.Background(), db, st, m)
	if err != nil {
		t.Fatal(err)
	}
	return p, st, db
}

func addRequest(t *testing.T, st *teamstore.Store, id gateway.Identity, key, body string) {
	t.Helper()
	ctx := as(id)
	if err := st.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO requests(id, author_email, body) VALUES (?, ?, ?)`, key, id.Email, body)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFilesCheckReadsTheTeamsOwnFile(t *testing.T) {
	p, st, _ := filesSetup(t, "ws-a", "ws-b")
	addRequest(t, st, ownerA, "r1", "a's request")
	addRequest(t, st, ownerB, "r2", "b's request")
	for _, c := range []struct {
		name string
		ctx  context.Context
		id   string
		a    Action
		want error
	}{
		{"owner reads own request", as(ownerA), "r1", Read, nil},
		{"admin of the team edits it", as(adminA), "r1", Edit, nil},
		{"peer in the team may not", as(peerA), "r1", Read, ErrNotFound},
		// The records of another team are not in this team's file at all.
		{"owner asks for the other team's key", as(ownerA), "r2", Read, ErrNotFound},
		{"admin of another team asks for the key", as(adminB), "r1", Read, ErrNotFound},
		{"admin of another team reads its own", as(adminB), "r2", Read, nil},
		{"a person with no team", as(noTeam), "r1", Read, teamstore.ErrNoTeam},
		{"no identity at all", context.Background(), "r1", Read, teamstore.ErrNoTeam},
	} {
		_, err := p.Check(c.ctx, "requests", c.id, c.a)
		if !errors.Is(err, c.want) && !(c.want == nil && err == nil) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

func TestFilesScopeCountsOnlyTheTeamsFile(t *testing.T) {
	p, st, _ := filesSetup(t, "ws-a", "ws-b")
	addRequest(t, st, ownerA, "r1", "a1")
	addRequest(t, st, peerA, "r2", "a2")
	addRequest(t, st, ownerB, "r3", "b1")
	count := func(id gateway.Identity) int {
		ctx := as(id)
		sc, err := p.Visible(ctx, "requests")
		if err != nil {
			t.Fatal(err)
		}
		cond, args, err := sc.Where("requests")
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := st.Read(ctx, func(r teamstore.Reader) error {
			return r.QueryRowContext(ctx, `SELECT count(*) FROM requests WHERE `+cond, args...).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := count(ownerA); got != 1 {
		t.Errorf("a's owner sees %d, want 1", got)
	}
	// An administrator reaches every record of the team, and the team's file
	// holds only the team's: no condition on a team is involved.
	if got := count(adminA); got != 2 {
		t.Errorf("a's admin sees %d, want 2", got)
	}
	if got := count(adminB); got != 1 {
		t.Errorf("b's admin sees %d, want 1", got)
	}
	// A leak that no condition prevents: an unconditioned query, run on a
	// team's handle, still reaches only that team.
	ctx := as(adminB)
	var n int
	if err := st.Read(ctx, func(r teamstore.Reader) error {
		return r.QueryRowContext(ctx, `SELECT count(*) FROM requests`).Scan(&n)
	}); err != nil || n != 1 {
		t.Errorf("an unconditioned query on b's handle counts %d, %v, want 1", n, err)
	}
}

func TestFilesAppScopeTableIsInTheAppDatabase(t *testing.T) {
	p, _, db := filesSetup(t, "ws-a")
	if _, err := db.Exec(`INSERT INTO categories(id, label) VALUES ('c1', 'Facilities')`); err != nil {
		t.Fatal(err)
	}
	// A public app table is read by anyone, with a team or without.
	for _, ctx := range []context.Context{as(ownerA), as(noTeam), context.Background()} {
		if _, err := p.Check(ctx, "categories", "c1", Read); err != nil {
			t.Errorf("reading the app table: %v", err)
		}
	}
	if _, err := p.Check(as(ownerA), "categories", "c1", Edit); !errors.Is(err, ErrNotFound) {
		t.Errorf("a person without the admin role editing it: %v", err)
	}
	if _, err := p.Check(as(adminA), "categories", "c1", Edit); err != nil {
		t.Errorf("an administrator editing it: %v", err)
	}
}

func TestFilesChildCheckUsesTheTeamsFile(t *testing.T) {
	p, st, _ := filesSetup(t, "ws-a", "ws-b")
	addRequest(t, st, ownerA, "r1", "a1")
	ctx := as(ownerA)
	if err := st.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO comments(id, request_id, body) VALUES ('k1', 'r1', 'hello')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Check(as(adminA), "comments", "k1", Read); err != nil {
		t.Errorf("the team's admin reading a comment: %v", err)
	}
	if _, err := p.Check(as(adminB), "comments", "k1", Read); !errors.Is(err, ErrNotFound) {
		t.Errorf("another team's admin reading it: %v", err)
	}
}

func TestNewWithStoreRefusals(t *testing.T) {
	teamsEnv(t)
	resetRegistry(t)
	t.Cleanup(teamfiles.Clear)
	m, err := manifest.Parse([]byte(filesManifest))
	if err != nil {
		t.Fatal(err)
	}
	open := func(app ...string) (*sql.DB, *teamstore.Store) {
		db, err := sqlitex.Open(filepath.Join(t.TempDir(), "app.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		for _, q := range app {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		st, err := teamstore.New(teamstore.Options{DataDir: t.TempDir(), Migrations: filesMigrations})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		return db, st
	}
	ctx := context.Background()
	// An undeclared table in the app database stops the app, before it serves.
	db, st := open(`CREATE TABLE categories (id TEXT PRIMARY KEY)`, `CREATE TABLE notes (id TEXT PRIMARY KEY)`)
	if _, err := NewWithStore(ctx, db, st, m); err == nil || !strings.Contains(err.Error(), "notes") {
		t.Errorf("an undeclared table: %v", err)
	}
	if teamfiles.On() {
		t.Error("the router would serve a store whose policy was refused")
	}
	// A team column in the app-scope table.
	db, st = open(`CREATE TABLE categories (id TEXT PRIMARY KEY, team TEXT)`)
	if _, err := NewWithStore(ctx, db, st, m); err == nil || !strings.Contains(err.Error(), "looks like a team") {
		t.Errorf("a team column in the app table: %v", err)
	}
	// The settings a team app needs.
	db, st = open(`CREATE TABLE categories (id TEXT PRIMARY KEY)`)
	t.Setenv(gateway.EnvAssertion, "off")
	if _, err := NewWithStore(ctx, db, st, m); err == nil || !strings.Contains(err.Error(), gateway.EnvAssertion) {
		t.Errorf("without enforce: %v", err)
	}
	t.Setenv(gateway.EnvAssertion, "enforce")
	t.Setenv(SettingTeam, "")
	t.Setenv("GATEWAY_SENDS_TENANT", "")
	if _, err := NewWithStore(ctx, db, st, m); err == nil || !strings.Contains(err.Error(), SettingTeam) {
		t.Errorf("without the team setting: %v", err)
	}
	t.Setenv(SettingTeam, "true")
	// The ways to call it wrong.
	if _, err := NewWithStore(ctx, db, nil, m); err == nil {
		t.Error("no store accepted")
	}
	if _, err := New(ctx, db, m); err == nil || !strings.Contains(err.Error(), "NewWithStore") {
		t.Errorf("New on a files app: %v", err)
	}
	// And it works when everything is declared.
	if _, err := NewWithStore(ctx, db, st, m); err != nil {
		t.Errorf("a correct app: %v", err)
	}
	if !teamfiles.On() || !gateway.TeamsRequired() {
		t.Error("the router was not told that teams keep their records in files")
	}
}

func TestFilesUsageExpireClear(t *testing.T) {
	p, st, db := filesSetup(t, "ws-a", "ws-b")
	dir := st.DataDir()
	addRequest(t, st, ownerA, "r1", "a1")
	addRequest(t, st, peerA, "r2", "a2")
	addRequest(t, st, ownerB, "r3", "b1")
	bg := context.Background()
	u, err := p.Usage(bg, "ws-a")
	if err != nil || u.Total != 2 || u.Tables["requests"] != 2 || u.Tables["comments"] != 0 {
		t.Fatalf("Usage: %+v, %v", u, err)
	}
	if _, ok := u.Tables["categories"]; ok {
		t.Error("an app-scope table was counted")
	}
	if u, err := p.Usage(bg, "ws-none"); err != nil || u.Total != 0 {
		t.Errorf("Usage of a team with no file: %+v, %v", u, err)
	}
	if _, err := p.Usage(bg, "Bad Team"); !errors.Is(err, ErrNoTeam) {
		t.Errorf("Usage of a bad team: %v", err)
	}
	u, err = p.Expire(bg, "ws-a")
	if err != nil || u.Total != 2 {
		t.Fatalf("Expire: %+v, %v", u, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "teams", "ws-a")); !os.IsNotExist(err) {
		t.Errorf("the team's folder remains: %v", err)
	}
	// The other team is untouched, and the deleted team stays deleted.
	if u, _ := p.Usage(bg, "ws-b"); u.Total != 1 {
		t.Errorf("ws-b after: %+v", u)
	}
	if err := st.Ensure(as(ownerA)); !errors.Is(err, teamstore.ErrTombstoned) {
		t.Errorf("a claim after expiry: %v", err)
	}
	if _, err := p.Check(as(ownerA), "requests", "r1", Read); !errors.Is(err, teamstore.ErrTombstoned) {
		t.Errorf("a read after expiry: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM kit_team_tombstone WHERE team = 'ws-a'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("tombstone rows %d, %v", n, err)
	}
	// Idempotent.
	if u, err := p.Expire(bg, "ws-a"); err != nil || u.Total != 0 {
		t.Errorf("second Expire: %+v, %v", u, err)
	}
	// Only Clear brings the team back, with an empty file.
	if _, err := p.Clear(bg, "ws-a"); err != nil {
		t.Fatal(err)
	}
	if err := st.Ensure(as(ownerA)); err != nil {
		t.Fatalf("a claim after Clear: %v", err)
	}
	if u, _ := p.Usage(bg, "ws-a"); u.Total != 0 {
		t.Errorf("a cleared team holds %+v", u)
	}
}

func TestFilesExpireStopsJobsAndRunsHooks(t *testing.T) {
	p, _, db := filesSetup(t, "ws-a")
	q, err := jobs.New(context.Background(), db, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := verified.Mark(context.Background(), "ws-a")
	if _, _, err := q.Enqueue(ctx, "k", nil); err != nil {
		t.Fatal(err)
	}
	var hooked string
	p.OnExpire(func(_ context.Context, team string) error { hooked = team; return nil })
	if _, err := p.Expire(context.Background(), "ws-a"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM kit_jobs`).Scan(&n); err != nil || n != 0 {
		t.Errorf("jobs left: %d, %v", n, err)
	}
	if hooked != "ws-a" {
		t.Errorf("hook ran for %q", hooked)
	}
}

func TestFilesExpireWaitsForARequest(t *testing.T) {
	p, st, _ := filesSetup(t, "ws-a")
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- st.Read(as(ownerA), func(r teamstore.Reader) error {
			close(started)
			<-release
			var n int
			return r.QueryRowContext(context.Background(), `SELECT count(*) FROM requests`).Scan(&n)
		})
	}()
	<-started
	expired := make(chan error, 1)
	go func() { _, err := p.Expire(context.Background(), "ws-a"); expired <- err }()
	select {
	case err := <-expired:
		t.Fatalf("Expire finished while a request held the file: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Errorf("the running request: %v", err)
	}
	if err := <-expired; err != nil {
		t.Errorf("Expire: %v", err)
	}
}

func TestFilesStartUpSweepsATombstonedTeamsFolder(t *testing.T) {
	p, st, db := filesSetup(t, "ws-a", "ws-b")
	if _, err := db.Exec(`INSERT INTO kit_team_tombstone(team, at) VALUES ('ws-a', 'x')`); err != nil {
		t.Fatal(err)
	}
	m, _ := manifest.Parse([]byte(filesManifest))
	if _, err := NewWithStore(context.Background(), db, st, m); err != nil {
		t.Fatal(err)
	}
	_ = p
	if teams, _ := st.Teams(); len(teams) != 1 || teams[0] != "ws-b" {
		t.Errorf("teams after the sweep: %v", teams)
	}
}

func TestFilesEnqueueEachTeamListsTheFolders(t *testing.T) {
	p, _, db := filesSetup(t, "ws-a", "ws-b")
	q, err := jobs.New(context.Background(), db, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	// Neither team holds a record: a team with a file still gets a job.
	n, err := p.EnqueueEachTeam(context.Background(), q, "weekly", nil)
	if err != nil || n != 2 {
		t.Fatalf("queued %d, %v", n, err)
	}
	if _, err := p.EnqueueEachTeam(verified.Mark(context.Background(), "ws-a"), q, "weekly", nil); !errors.Is(err, ErrTeamContext) {
		t.Errorf("from a team's context: %v", err)
	}
	if _, err := p.Expire(context.Background(), "ws-b"); err != nil {
		t.Fatal(err)
	}
	if n, _ := p.EnqueueEachTeam(context.Background(), q, "later", nil); n != 1 {
		t.Errorf("after expiring ws-b: %d", n)
	}
}

// A second process sharing the data directory, such as the other release in a
// deploy overlap, must not recreate a team that the first deleted.
func TestFilesTombstoneHoldsAcrossProcesses(t *testing.T) {
	p, st, db := filesSetup(t, "ws-a")
	if _, err := p.Expire(context.Background(), "ws-a"); err != nil {
		t.Fatal(err)
	}
	st2, err := teamstore.New(teamstore.Options{DataDir: st.DataDir(), Migrations: filesMigrations})
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	m, _ := manifest.Parse([]byte(filesManifest))
	p2, err := NewWithStore(context.Background(), db, st2, m)
	if err != nil {
		t.Fatal(err)
	}
	// As if it had loaded its set of dead teams before the expiry.
	st2.SetDead(verified.LifecycleKey, nil)
	if err := st2.Ensure(as(ownerA)); !errors.Is(err, teamstore.ErrTombstoned) {
		t.Errorf("the second process recreated the team: %v", err)
	}
	if teams, _ := st2.Teams(); len(teams) != 0 {
		t.Errorf("a file exists: %v", teams)
	}
	if _, err := p2.Clear(context.Background(), "ws-a"); err != nil {
		t.Fatal(err)
	}
	if err := st2.Ensure(as(ownerA)); err != nil {
		t.Errorf("after clear: %v", err)
	}
}

func TestFilesExpireDeletesJobsQueuedWhileItWaited(t *testing.T) {
	p, st, db := filesSetup(t, "ws-a")
	q, err := jobs.New(context.Background(), db, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- st.Read(as(ownerA), func(r teamstore.Reader) error {
			close(started)
			<-release
			return nil
		})
	}()
	<-started
	expired := make(chan error, 1)
	go func() { _, err := p.Expire(context.Background(), "ws-a"); expired <- err }()
	time.Sleep(150 * time.Millisecond)
	// The request that still holds the file queues a job.
	if _, _, err := q.Enqueue(verified.Mark(context.Background(), "ws-a"), "late", nil); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	if err := <-expired; err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM kit_jobs`).Scan(&n); err != nil || n != 0 {
		t.Errorf("jobs left: %d, %v", n, err)
	}
}
