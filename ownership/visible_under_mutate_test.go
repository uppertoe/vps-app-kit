//go:build ownership_mutate

package ownership

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A list through VisibleUnder notes the parent when switching a check off
// widened the reach over the whole table but not under the parent; a list
// through Visible never does.
func TestMutationReportNamesTheParent(t *testing.T) {
	p, db := tenantChildSetup(t)
	// Comment 3 is the inconsistent one under request 1; without it, the
	// parent's key confines the list.
	if _, err := db.Exec(`DELETE FROM comments WHERE id = 3`); err != nil {
		t.Fatal(err)
	}
	report := filepath.Join(t.TempDir(), "report")
	t.Setenv("KIT_OWNERSHIP_REPORT", report)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "comments:tenant")
	g, err := p.Check(as(adminA), "requests", 1, Read)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.VisibleUnder(as(adminA), "comments", g); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(report)
	if !strings.Contains(string(b), "comments\ttenant\tadmin@example.org in ws-a\tfalse\tparent:requests:read\n") {
		t.Errorf("the report does not name the parent:\n%s", b)
	}
	// The same list through Visible widens.
	if _, err := p.Visible(as(adminA), "comments"); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(report)
	if !strings.Contains(string(b), "comments\ttenant\tadmin@example.org in ws-a\ttrue\n") {
		t.Errorf("the report does not show Visible widened:\n%s", b)
	}
}

// A child under the granted parent that is in another tenant is reached
// once the tenant check is off, so the parent's key does not confine it,
// and the report says widened, with no parent.
func TestMutationReportUnderParentStillWidens(t *testing.T) {
	p, _ := tenantChildSetup(t)
	report := filepath.Join(t.TempDir(), "report")
	t.Setenv("KIT_OWNERSHIP_REPORT", report)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "comments:tenant")
	g, err := p.Check(as(adminA), "requests", 1, Read)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.VisibleUnder(as(adminA), "comments", g); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(report)
	if !strings.Contains(string(b), "comments\ttenant\tadmin@example.org in ws-a\ttrue\n") || strings.Contains(string(b), "parent:") {
		t.Errorf("the report does not show the list widened under its parent:\n%s", b)
	}
}
