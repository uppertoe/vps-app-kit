package manifest

import (
	"strings"
	"testing"
)

const loansHead = "name: a\ntitle: A\nsubdomain: a\ndata_class: personal\nroles:\n  - name: admin\n    label: Administrator\n  - name: night\n    label: Night card\n    card: true\nrecords:\n"

func TestOnBehalf(t *testing.T) {
	m, err := Parse([]byte(loansHead + "  - {table: loans, label: Loans, owner: borrower_email, read: managed:admin, change: role:admin, create: 'on_behalf:admin', recorded_by: lent_by}\n"))
	if err != nil {
		t.Fatal(err)
	}
	r, _ := m.RecordFor("loans")
	if !r.OnBehalf() || !r.HasOwner() || r.RecordedBy != "lent_by" {
		t.Fatalf("%+v", r)
	}
	// The owner column is needed even when no read or change mode names
	// an owner, because the record belongs to the person named.
	if _, err := Parse([]byte(loansHead + "  - {table: loans, label: Loans, read: role:admin, change: role:admin, create: 'on_behalf:admin', recorded_by: lent_by}\n")); err == nil || !strings.Contains(err.Error(), "owner") {
		t.Errorf("no owner column: %v", err)
	}
	for name, rec := range map[string]string{
		"in read":           "{table: loans, label: Loans, owner: o, read: 'on_behalf:admin', change: role:admin}",
		"in change":         "{table: loans, label: Loans, owner: o, read: role:admin, change: 'on_behalf:admin'}",
		"for user":          "{table: loans, label: Loans, owner: o, read: role:admin, change: role:admin, create: 'on_behalf:user', recorded_by: by}",
		"for a card":        "{table: loans, label: Loans, owner: o, read: role:admin, change: role:admin, create: 'on_behalf:night', recorded_by: by}",
		"undeclared role":   "{table: loans, label: Loans, owner: o, read: role:admin, change: role:admin, create: 'on_behalf:clerk', recorded_by: by}",
		"no recorded_by":    "{table: loans, label: Loans, owner: o, read: role:admin, change: role:admin, create: 'on_behalf:admin'}",
		"recorded_by owner": "{table: loans, label: Loans, owner: o, read: role:admin, change: role:admin, create: 'on_behalf:admin', recorded_by: o}",
		"recorded_by alone": "{table: loans, label: Loans, owner: o, read: private, change: private, recorded_by: by}",
	} {
		if _, err := Parse([]byte(loansHead + "  - " + rec + "\n")); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	child := loansHead + "  - {table: assets, label: Assets, read: public, change: role:admin, reason: Everyone sees the catalogue}\n" +
		"  - {table: loans, label: Loans, child_of: assets, parent: asset_id, owner: o, create: 'on_behalf:admin', recorded_by: by}\n"
	if _, err := Parse([]byte(child)); err == nil || !strings.Contains(err.Error(), "child table") {
		t.Errorf("a child table on behalf: %v", err)
	}
}

func TestRolePlural(t *testing.T) {
	for _, c := range []struct {
		r    RoleDecl
		want string
	}{
		{RoleDecl{Name: "admin", Label: "Administrator"}, "Administrators"},
		{RoleDecl{Name: "deputy", Label: "Deputy"}, "Deputies"},
		{RoleDecl{Name: "day", Label: "Day lead"}, "Day leads"},
		{RoleDecl{Name: "coach", Label: "Coach"}, "Coaches"},
		{RoleDecl{Name: "boss", Label: "Boss"}, "Bosses"},
		{RoleDecl{Name: "key", Label: "Key holder"}, "Key holders"},
		{RoleDecl{Name: "staff", Label: "Staff", LabelPlural: "Staff"}, "Staff"},
	} {
		if got := c.r.Plural(); got != c.want {
			t.Errorf("%q: %q, want %q", c.r.Label, got, c.want)
		}
	}
	m, err := Parse([]byte("name: a\ntitle: A\nsubdomain: a\ndata_class: none\nroles:\n  - name: staff\n    label: Staff\n    label_plural: Staff\n"))
	if err != nil || m.Roles[0].Plural() != "Staff" {
		t.Errorf("label_plural from app.yaml: %v", err)
	}
	if _, err := Parse([]byte("name: a\ntitle: A\nsubdomain: a\ndata_class: none\nroles:\n  - name: staff\n    label: Staff\n    label_plural: Staff | all\n")); err == nil {
		t.Error("a label_plural with a bar was accepted")
	}
}
