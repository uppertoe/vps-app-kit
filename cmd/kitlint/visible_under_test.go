package main

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

const underStoreGo = `package store

import (
	"context"
	"database/sql"

	"github.com/uppertoe/vps-app-kit/ownership"
)

type Store struct{ db *sql.DB }

// thread lists the comments under a request through VisibleUnder: no
// warning.
func thread(ctx context.Context, db *sql.DB, p *ownership.Policy, id string) error {
	g, err := p.Check(ctx, "requests", id, ownership.Read)
	if err != nil {
		return err
	}
	sc, err := p.VisibleUnder(ctx, "comments", g)
	if err != nil {
		return err
	}
	cond, args, err := sc.Where("comments")
	if err != nil {
		return err
	}
	_, err = db.QueryContext(ctx, "SELECT body FROM comments WHERE "+cond, args...)
	return err
}

// rewrite reads under the same scope and then changes the comments: a
// scope from VisibleUnder is no proof that the person may change them, so
// a warning.
func rewrite(ctx context.Context, db *sql.DB, p *ownership.Policy, id string) error {
	g, err := p.Check(ctx, "requests", id, ownership.Read)
	if err != nil {
		return err
	}
	if _, err := p.VisibleUnder(ctx, "comments", g); err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, "UPDATE comments SET body = '' WHERE request_id = ?", 1)
	return err
}
`

// A policy's VisibleUnder ties a function to the child table for reading
// only, as Visible does.
func TestOwnershipVisibleUnderIsForReading(t *testing.T) {
	m := &manifest.Manifest{Name: "requests", Records: []manifest.Record{
		{Table: "requests", Label: "Requests", Owner: "requester_email", Read: "managed:admin", Change: "managed:admin"},
		{Table: "comments", Label: "Comments", ChildOf: "requests", Parent: "request_id"},
	}}
	root := t.TempDir()
	write(t, root, "internal/store/store.go", underStoreGo)
	fs := checkOwnershipCode(root, m)
	var got []string
	for _, f := range fs {
		got = append(got, f.pos+" "+f.msg)
	}
	all := strings.Join(got, "\n")
	if len(fs) != 1 || !strings.Contains(all, "in rewrite") {
		t.Fatalf("want one warning, in rewrite:\n%s", all)
	}
}

// A Network or card cell other than no in a tenanted matrix is a failure,
// not a warning.
func TestWorkspaceMatrixCellsFail(t *testing.T) {
	root := t.TempDir()
	write(t, root, "app.yaml", "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\ntenancy:\n  label: Workspace\nrecords:\n  - table: notes\n    label: Notes\n    owner: author_email\n    tenant: workspace\n    read: private\n    change: private\n")
	write(t, root, "design-docs/access-matrix.md", "# Access matrix\n\n| Action | Owner | Another person | Administrator | Another tenant | Not signed in | Network | Break-glass card |\n|---|---|---|---|---|---|---|---|\n| Notes `note.list` | own | own | own | no | no | yes | no |\n")
	fs, _, err := lintAll(root, options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fs {
		if f.rule == "workspaces" {
			return
		}
	}
	t.Errorf("no workspaces failure among %v", fs)
}
