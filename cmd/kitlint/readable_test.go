package main

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

const catalogueGo = `package store

import "context"

// categoryName reads a table everyone may read: no warning.
func (s *Store) categoryName(ctx context.Context, id int64) (string, error) {
	var n string
	err := s.db.QueryRowContext(ctx, "SELECT name FROM categories WHERE id = ?", id).Scan(&n)
	return n, err
}

// countInspections reads a child of that table that leaves reading to it: no warning.
func (s *Store) countInspections(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "SELECT count(*) FROM inspections")
	return err
}

// renameCategory changes the table, which only administrators may: a warning.
func (s *Store) renameCategory(ctx context.Context, id int64, name string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE categories SET name = ? WHERE id = ?", name, id)
	return err
}

// loanCount reads a table that is not open to everyone: a warning.
func (s *Store) loanCount(ctx context.Context) error {
	_, err := s.db.QueryContext(ctx, "SELECT count(*) FROM loans")
	return err
}
`

func TestReadableByAllNeedsNoScope(t *testing.T) {
	m := &manifest.Manifest{Name: "demo", Records: []manifest.Record{
		{Table: "categories", Label: "Categories", Read: "public", Change: "role:admin", Reason: "Everyone sees them"},
		{Table: "inspections", Label: "Inspections", ChildOf: "categories", Parent: "category_id"},
		{Table: "loans", Label: "Loans", Owner: "borrower_email", Read: "managed:admin", Change: "role:admin"},
		{Table: "notes", Label: "Notes", ChildOf: "loans", Parent: "loan_id", Read: "public"},
	}}
	open := readableByAll(m)
	if !open["categories"] || !open["inspections"] || open["loans"] || open["notes"] {
		t.Fatalf("%v", open)
	}
	root := t.TempDir()
	write(t, root, "internal/store/catalogue.go", catalogueGo)
	fs := must(checkOwnershipCode(root, m))
	var got []string
	for _, f := range fs {
		got = append(got, f.pos+" "+f.msg)
	}
	if len(fs) != 2 || !strings.Contains(got[0]+got[1], "renameCategory") || !strings.Contains(got[0]+got[1], "loanCount") {
		t.Fatalf("%d warnings, want renameCategory and loanCount:\n%s", len(fs), strings.Join(got, "\n"))
	}
}
