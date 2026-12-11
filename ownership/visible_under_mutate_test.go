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
	p, _ := teamChildSetup(t)
	report := filepath.Join(t.TempDir(), "report")
	t.Setenv("KIT_OWNERSHIP_REPORT", report)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "comments:parent")
	g, err := p.Check(as(ownerA), "requests", 1, Read)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.VisibleUnder(as(ownerA), "comments", g); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(report)
	if !strings.Contains(string(b), "comments\tparent\towner@example.org\tfalse\tparent:requests:read\n") {
		t.Errorf("the report does not name the parent:\n%s", b)
	}
	// The same list through Visible widens.
	if _, err := p.Visible(as(ownerA), "comments"); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(report)
	if !strings.Contains(string(b), "comments\tparent\towner@example.org\ttrue\n") {
		t.Errorf("the report does not show Visible widened:\n%s", b)
	}
}
