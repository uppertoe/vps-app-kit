package main

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

func recordsManifest() *manifest.Manifest {
	return &manifest.Manifest{Name: "demo", Records: []manifest.Record{
		{Table: "drafts", Label: "Drafts", Owner: "author_email", Read: "private", Change: "private"},
	}}
}

const storeGo = `package store

import (
	"context"
	"database/sql"

	own "github.com/uppertoe/vps-app-kit/ownership"
)

var everyone = own.Unrestricted("drafts", "Counts every draft")

type Store struct{ db *sql.DB }

func (s *Store) Drafts(ctx context.Context, sc own.Scope) error {
	_, err := s.db.QueryContext(ctx, "SELECT id FROM drafts WHERE x")
	return err
}

func (s *Store) Delete(ctx context.Context, g *own.Grant) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM drafts WHERE id = ?")
	return err
}

func (s *Store) Count(ctx context.Context) error {
	_, err := s.db.QueryContext(ctx, "SELECT count(*) FROM drafts WHERE "+everyone.Scope().String())
	return err
}

func (s *Store) Leak(ctx context.Context, id int64) error {
	_, err := s.db.QueryContext(ctx, ` + "`SELECT body FROM \"drafts\" WHERE id = ?`" + `, id)
	return err
}

func (s *Store) Inline(ctx context.Context) error {
	sc := own.Unrestricted("drafts", "Inside a function")
	_ = sc
	return nil
}

func (s *Store) Other(ctx context.Context) error {
	_, err := s.db.QueryContext(ctx, "SELECT id FROM notes; -- not drafts_archive")
	return err
}
`

func TestOwnershipCode(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/store/drafts.go", storeGo)
	write(t, root, "internal/store/drafts_test.go", strings.Replace(storeGo, "package store", "package store // test", 1))
	fs := must(checkOwnershipCode(root, recordsManifest()))
	got := rules(fs)
	if len(fs) != 2 {
		t.Fatalf("want two warnings, got:\n%s", got)
	}
	if !strings.Contains(got, "reaches drafts") || !strings.Contains(got, "in Leak, which takes no ownership.Grant") {
		t.Errorf("the unchecked function is not named:\n%s", got)
	}
	if !strings.Contains(got, "called inside a function") || !strings.Contains(fs[0].pos+fs[1].pos, "drafts.go:") {
		t.Errorf("the inline Unrestricted is not flagged:\n%s", got)
	}
}

func TestOwnerColumns(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/store/migrations/0001_init.sql", `-- owner of nothing: a comment
CREATE TABLE drafts (
    id INTEGER PRIMARY KEY,
    author_email TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS "votes" (
    id INTEGER PRIMARY KEY,
    body TEXT CHECK (length(body) > 0),
    voter_email TEXT NOT NULL,
    UNIQUE (voter_email, body)
);
CREATE TABLE settings (id INTEGER PRIMARY KEY, value TEXT);
`)
	write(t, root, "internal/store/migrations/0002_notes.sql", "ALTER TABLE settings ADD COLUMN created_by TEXT;\n")
	fs := checkOwnerColumns(root, recordsManifest())
	got := rules(fs)
	if len(fs) != 2 {
		t.Fatalf("want two warnings, got:\n%s", got)
	}
	if fs[0].pos != "internal/store/migrations/0001_init.sql:9" || !strings.Contains(fs[0].msg, "votes.voter_email") {
		t.Errorf("first: %+v", fs[0])
	}
	if fs[1].pos != "internal/store/migrations/0002_notes.sql:1" || !strings.Contains(fs[1].msg, "settings.created_by") {
		t.Errorf("second: %+v", fs[1])
	}
}

func TestOwnershipNeedsAMatrix(t *testing.T) {
	root := t.TempDir()
	m := recordsManifest()
	// Only the matrix warning is wanted here; the page check runs the app.
	fs := must(checkOwnership(root, m))
	if !strings.Contains(rules(fs), "no access matrix") {
		t.Fatalf("no warning for a missing matrix:\n%s", rules(fs))
	}
	if fs := must(checkOwnership(root, demo())); len(fs) != 0 {
		t.Fatalf("an app without records was warned:\n%s", rules(fs))
	}
}

const keyOnlyGo = `package store

import (
	"context"
	"database/sql"

	o "github.com/uppertoe/vps-app-kit/ownership"
)

type Store struct{ db *sql.DB }

func (s *Store) Delete(ctx context.Context, g o.Grant) error {
	id, err := g.Record("drafts", o.Edit)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, "DELETE FROM drafts WHERE id = ?", id)
	return err
}

func (s *Store) Show(ctx context.Context, g o.Grant) error {
	_, err := g.Record("drafts", o.Read)
	return err
}

func (s *Store) Edit(ctx context.Context, g o.Grant) error {
	cond, args, err := g.Where("drafts", o.Edit)
	if err != nil {
		return err
	}
	return o.Changed(s.db.ExecContext(ctx, "UPDATE drafts SET body = '' WHERE "+cond, args...))
}
`

func TestKeyOnlyChange(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/store/drafts.go", keyOnlyGo)
	fs := must(checkOwnershipCode(root, recordsManifest()))
	got := rules(fs)
	if len(fs) != 1 || !strings.Contains(got, "Grant.Where") || !strings.Contains(fs[0].pos, "drafts.go:13:") {
		t.Fatalf("want one warning, on the key-only change at line 13, got:\n%s", got)
	}
}

const aliasGo = `package store

import (
	"context"
	"database/sql"

	"github.com/uppertoe/vps-app-kit/ownership"
)

type Store struct{ db *sql.DB }

func (s *Store) Aliased(ctx context.Context, sc ownership.Scope) error {
	cond, args, _ := sc.Where("drafts")
	_, err := s.db.QueryContext(ctx, "SELECT d.id FROM drafts d JOIN people p ON p.email = d.author_email WHERE "+cond, args...)
	return err
}

func (s *Store) WithAs(ctx context.Context, sc ownership.Scope) error {
	cond, args, _ := sc.Where("drafts")
	_, err := s.db.QueryContext(ctx, "SELECT id FROM drafts AS \"x\" WHERE "+cond, args...)
	return err
}

func (s *Store) Fine(ctx context.Context, sc ownership.Scope) error {
	cond, args, _ := sc.Where("drafts")
	_, err := s.db.QueryContext(ctx, "SELECT id FROM drafts WHERE "+cond+" ORDER BY id", args...)
	return err
}

func (s *Store) FineAs(ctx context.Context, sc ownership.Scope) error {
	cond, args, _ := sc.WhereAs("drafts", "d")
	_, err := s.db.QueryContext(ctx, "SELECT d.id FROM drafts d WHERE "+cond, args...)
	return err
}

func (s *Store) Both(ctx context.Context, sc ownership.Scope) error {
	cond, args, _ := sc.Where("drafts")
	_, _ = s.db.QueryContext(ctx, "SELECT id FROM drafts WHERE "+cond, args...)
	acond, aargs, _ := sc.WhereAs("drafts", "d")
	_, err := s.db.QueryContext(ctx, "SELECT d.id FROM drafts d WHERE "+acond, aargs...)
	return err
}

func (s *Store) Joined(ctx context.Context, sc ownership.Scope) error {
	cond, args, _ := sc.Where("drafts")
	_, err := s.db.QueryContext(ctx, "SELECT drafts.id FROM drafts JOIN people ON people.email = drafts.author_email WHERE "+cond, args...)
	return err
}
`

// SQL that gives a table another name, while its condition comes from
// Where, is warned about; WhereAs and a plain name are not.
func TestOwnershipAliases(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/store/drafts.go", aliasGo)
	fs := must(checkOwnershipCode(root, recordsManifest()))
	got := rules(fs)
	if len(fs) != 2 {
		t.Fatalf("want two warnings, got:\n%s", got)
	}
	for _, want := range []string{`calls drafts "d"`, `calls drafts "x"`, `WhereAs("drafts", ..., "d")`} {
		if !strings.Contains(got, want) {
			t.Errorf("the warnings lack %q:\n%s", want, got)
		}
	}
}

func TestOwnershipContextAliases(t *testing.T) {
	root := t.TempDir()
	src := strings.NewReplacer(".Where(", ".WhereContext(ctx, ", ".WhereAs(", ".WhereAsContext(ctx, ").Replace(aliasGo)
	write(t, root, "internal/store/drafts.go", src)
	fs := must(checkOwnershipCode(root, recordsManifest()))
	if got := rules(fs); len(fs) != 2 || !strings.Contains(got, `calls drafts "d"`) || !strings.Contains(got, `calls drafts "x"`) {
		t.Errorf("context-aware alias findings: %s", got)
	}
}

const scopeChangeGo = `package store

import (
	"context"
	"database/sql"

	"github.com/uppertoe/vps-app-kit/ownership"
)

type Store struct{ db *sql.DB }

func (s *Store) ListDrafts(ctx context.Context, sc ownership.Scope) error {
	cond, args, _ := sc.Where("drafts")
	_, err := s.db.QueryContext(ctx, "SELECT id FROM drafts WHERE "+cond, args...)
	return err
}

func (s *Store) ClearDrafts(ctx context.Context, sc ownership.Scope) error {
	cond, args, _ := sc.Where("drafts")
	_, err := s.db.ExecContext(ctx, "DELETE FROM drafts WHERE "+cond, args...)
	return err
}

func (s *Store) CloseDrafts(ctx context.Context, sc ownership.Scope) error {
	cond, args, _ := sc.Where("drafts")
	_, err := s.db.ExecContext(ctx, "UPDATE drafts SET closed = 1 WHERE "+cond, args...)
	return err
}

func (s *Store) EditDraft(ctx context.Context, g ownership.Grant) error {
	cond, args, _ := g.Where("drafts", ownership.Edit)
	return ownership.Changed(s.db.ExecContext(ctx, "UPDATE drafts SET body = '' WHERE "+cond, args...))
}
`

func TestScopeFeedsAChange(t *testing.T) {
	root := t.TempDir()
	write(t, root, "internal/store/drafts.go", scopeChangeGo)
	fs := must(checkOwnershipCode(root, recordsManifest()))
	got := rules(fs)
	if len(fs) != 2 || !strings.Contains(got, "ClearDrafts takes an ownership.Scope") || !strings.Contains(got, "CloseDrafts takes an ownership.Scope") {
		t.Fatalf("want two warnings, on the DELETE and the UPDATE built from a Scope, got:\n%s", got)
	}
}
