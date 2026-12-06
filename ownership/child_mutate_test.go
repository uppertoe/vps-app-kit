//go:build ownership_mutate

package ownership

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Switching off a child table's link to its parent lets the child's own
// rule decide alone, and the report says that the link was reached and
// widened someone's reach.
func TestMutationParentLink(t *testing.T) {
	p, db := childSetup(t)
	report := filepath.Join(t.TempDir(), "report")
	t.Setenv("KIT_OWNERSHIP_REPORT", report)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "comments:parent")
	if _, err := p.Check(as(peer), "comments", 1, Read); err != nil {
		t.Errorf("the link was switched off but still refused: %v", err)
	}
	if got := list(t, db, p, as(owner), "comments"); len(got) != 2 {
		t.Errorf("the list kept its link: %q", got)
	}
	if _, err := p.CreateUnder(as(peer), "comments", 1); err != nil {
		t.Errorf("CreateUnder kept its link: %v", err)
	}
	if _, err := p.CreateUnder(as(peer), "comments", 99); err == nil {
		t.Error("CreateUnder accepted a missing parent")
	}
	// The notes keep their own rule and their link.
	if _, err := p.Check(as(peer), "notes", 1, Read); err == nil {
		t.Error("switching off the comments' link opened the notes")
	}
	b, _ := os.ReadFile(report)
	if !strings.Contains(string(b), "comments\tparent\tpeer@example.org\ttrue") {
		t.Errorf("the report does not show the link widened:\n%s", b)
	}
	// Without the switch the link holds.
	t.Setenv("KIT_OWNERSHIP_DISABLE", "notes:read")
	if _, err := p.Check(as(peer), "comments", 1, Read); err == nil {
		t.Error("the link failed with nothing switched off")
	}
}
