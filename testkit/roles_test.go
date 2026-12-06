package testkit

import (
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

func TestParseRoleColumns(t *testing.T) {
	src := "| Action | Owner | Another person | Moderator | `role:editor` | Not signed in | Network | Break-glass card |\n" +
		"|---|---|---|---|---|---|---|---|\n" +
		"| Delete `a.delete` | own | own | own | yes | no | no | no |\n"
	m, err := ParseMatrix(src)
	if err != nil {
		t.Fatal(err)
	}
	r := m.Rows[0]
	want := []string{Owner, Peer, "role:moderator", "role:editor", Anonymous, Network, Card}
	if strings.Join(r.Columns, ",") != strings.Join(want, ",") {
		t.Fatalf("columns %v, want %v", r.Columns, want)
	}
	if r.Cells["role:editor"] != Yes || r.Cells["role:moderator"] != Own {
		t.Errorf("%+v", r.Cells)
	}
	// Without a required identity the table is not a matrix.
	if _, err := ParseMatrix("| Action | Owner | Moderator | Not signed in | Network | Break-glass card |\n|---|---|---|---|---|---|\n| x `a` | no | no | no | no | no |\n"); err == nil {
		t.Error("a table without Another person was read as a matrix")
	}
	// Administrator and role columns may sit together.
	if _, err := ParseMatrix(header[:len(header)-len("\n|---|---|---|---|---|---|---|\n")] + " Moderator |\n|---|---|---|---|---|---|---|---|\n| x `a` | no | no | no | no | no | no | yes |\n"); err != nil {
		t.Errorf("Administrator beside a role column: %v", err)
	}
}

func TestRoleIdentity(t *testing.T) {
	m, err := manifest.Parse([]byte("name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\nroles:\n  - {name: admin, label: Administrator}\n  - {name: moderator, label: Moderator}\n  - {name: night, label: Night desk, card: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	o := Options{Manifest: m}
	id, err := roleIdentity(o, "role:moderator")
	if err != nil || !id.Named() || id.Roles[len(id.Roles)-1] != "moderator" || id.Roles[0] != "user" {
		t.Errorf("moderator: %+v, %v", id, err)
	}
	if id, err := roleIdentity(o, "role:night desk"); err != nil || id.Named() || id.CardLabel == "" || len(id.Roles) != 1 {
		t.Errorf("card role: %+v, %v", id, err)
	}
	if _, err := roleIdentity(o, "role:boss"); err == nil || !strings.Contains(err.Error(), "names no role") {
		t.Errorf("an unknown role: %v", err)
	}
	if _, err := roleIdentity(o, "role:administrator"); err == nil || !strings.Contains(err.Error(), "head it Administrator") {
		t.Errorf("the admin role as a role column: %v", err)
	}
}
