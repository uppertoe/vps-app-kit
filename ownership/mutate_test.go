//go:build ownership_mutate

package ownership

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Under the mutation build, the table named in KIT_OWNERSHIP_DISABLE is
// open to everyone, and every other table keeps its checks.
func TestMutationOpensOneTable(t *testing.T) {
	p, db := setup(t)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "drafts")
	if _, err := p.Check(as(card), "drafts", 2, Edit); err != nil {
		t.Errorf("the disabled table still refused: %v", err)
	}
	if got := list(t, db, p, as(owner), "drafts"); len(got) != 2 {
		t.Errorf("the disabled table's list: %q", got)
	}
	if _, err := p.Check(as(owner), "cases", 2, Edit); err == nil {
		t.Error("a table that was not disabled lost its check")
	}
}

// One operation can be switched off alone, and the others keep their
// checks.
func TestMutationOneOperation(t *testing.T) {
	p, db := setup(t)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "drafts:read")
	if _, err := p.Check(as(peer), "drafts", 1, Read); err != nil {
		t.Errorf("read was switched off but still refused: %v", err)
	}
	if _, err := p.Check(as(peer), "drafts", 1, Edit); err == nil {
		t.Error("switching off read also switched off edit")
	}
	if got := list(t, db, p, as(owner), "drafts"); len(got) != 1 {
		t.Errorf("switching off read also switched off the list: %q", got)
	}
	t.Setenv("KIT_OWNERSHIP_DISABLE", "drafts:list")
	if got := list(t, db, p, as(owner), "drafts"); len(got) != 2 {
		t.Errorf("the list was switched off but still scoped: %q", got)
	}
	t.Setenv("KIT_OWNERSHIP_DISABLE", "drafts:create")
	if _, err := p.Create(context.Background(), "drafts"); err != nil {
		t.Errorf("create was switched off but still refused a visitor: %v", err)
	}
	t.Setenv("KIT_OWNERSHIP_DISABLE", "drafts")
	if _, err := p.Create(context.Background(), "drafts"); err != nil {
		t.Errorf("every check on drafts was switched off but create still refused: %v", err)
	}
}

// Switching off the role check lets every signed-in person act as a holder
// of the role, and nobody else.
func TestMutationRole(t *testing.T) {
	p, _ := setup(t)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "cases:role")
	if _, err := p.Check(as(peer), "cases", 1, Edit); err != nil {
		t.Errorf("a signed-in person did not count as holding the role: %v", err)
	}
	if _, err := p.Check(as(card), "cases", 1, Read); err == nil {
		t.Error("a card counted as holding a person's role")
	}
	t.Setenv("KIT_OWNERSHIP_DISABLE", "wardlist:role")
	if _, err := p.Create(as(peer), "wardlist"); err != nil {
		t.Errorf("a signed-in person could not add under role:admin with the role switched off: %v", err)
	}
}

// The report says which checks were reached, and whether switching them off
// let anyone reach a record the check would have refused.
func TestMutationReport(t *testing.T) {
	p, _ := setup(t)
	report := filepath.Join(t.TempDir(), "report")
	t.Setenv("KIT_OWNERSHIP_REPORT", report)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "drafts:read")
	_, _ = p.Check(as(owner), "drafts", 1, Read)   // their own: not widened
	_, _ = p.Check(as(owner), "drafts", 1, Read)   // the same again: one line
	_, _ = p.Check(as(peer), "drafts", 1, Read)    // another person's: widened
	_, _ = p.Check(as(network), "drafts", 9, Read) // no such record: not widened
	_, _ = p.Check(as(peer), "drafts", 1, Edit)    // not switched off: not reported
	_, _ = p.Check(as(peer), "cases", 1, Read)     // another table: not reported
	b, err := os.ReadFile(report)
	if err != nil {
		t.Fatal(err)
	}
	want := "drafts\tread\towner@example.org\tfalse\n" +
		"drafts\tread\tpeer@example.org\ttrue\n" +
		"drafts\tread\tthe network\tfalse\n"
	if string(b) != want {
		t.Errorf("the report reads\n%s\nwant\n%s", b, want)
	}
	// Under a role mode, a holder of the role reaches everything anyway, so
	// switching the check off widens nothing for them.
	report2 := filepath.Join(t.TempDir(), "report")
	t.Setenv("KIT_OWNERSHIP_REPORT", report2)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "wardlist")
	_, _ = p.Visible(as(wardCard), "wardlist")
	_, _ = p.Visible(as(peer), "wardlist")
	b, _ = os.ReadFile(report2)
	if want := "wardlist\tlist\ta break-glass card\tfalse\nwardlist\tlist\tpeer@example.org\ttrue\n"; string(b) != want {
		t.Errorf("the report reads\n%s\nwant\n%s", b, want)
	}
}

func TestMutationRefusesAnUnknownOperation(t *testing.T) {
	t.Setenv("KIT_OWNERSHIP_DISABLE", "drafts:delete")
	defer func() {
		if recover() == nil {
			t.Error("an unknown operation was accepted")
		}
	}()
	guardMutation()
}

// A flagged record is open to every reader, so reaching one with the read
// check switched off lets nobody through; an unflagged one, or one whose
// flag is NULL, does.
func TestMutationReportReadFlag(t *testing.T) {
	p, _ := flagSetup(t)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "recipes:read")
	for id, want := range map[int]string{4: "false", 3: "true", 5: "true", 6: "true"} {
		report := filepath.Join(t.TempDir(), "report")
		t.Setenv("KIT_OWNERSHIP_REPORT", report)
		if _, err := p.Check(as(owner), "recipes", id, Read); err != nil {
			t.Errorf("recipe %d: %v", id, err)
		}
		b, _ := os.ReadFile(report)
		if got := "recipes\tread\towner@example.org\t" + want + "\n"; string(b) != got {
			t.Errorf("recipe %d: the report reads %q, want %q", id, b, got)
		}
	}
	report := filepath.Join(t.TempDir(), "report")
	t.Setenv("KIT_OWNERSHIP_REPORT", report)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "suggestions:list")
	if _, err := p.Visible(as(owner), "suggestions"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(report); string(b) != "suggestions\tlist\towner@example.org\ttrue\n" {
		t.Errorf("an unpublished suggestion was not counted: %q", b)
	}
}

// Switching off the create check opens the create mode, not the change
// mode, and a visitor let in where the create mode refuses counts as let
// through, while one let in where it is public does not.
func TestMutationCreateMode(t *testing.T) {
	p := boxPolicy(t)
	report := filepath.Join(t.TempDir(), "report")
	t.Setenv("KIT_OWNERSHIP_REPORT", report)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "tips:create")
	if _, err := p.Create(context.Background(), "tips"); err != nil {
		t.Errorf("the create check on tips was switched off but still refused a visitor: %v", err)
	}
	if b, _ := os.ReadFile(report); string(b) != "tips\tcreate\tanonymous\ttrue\n" {
		t.Errorf("the report reads %q", b)
	}
	report = filepath.Join(t.TempDir(), "report")
	t.Setenv("KIT_OWNERSHIP_REPORT", report)
	t.Setenv("KIT_OWNERSHIP_DISABLE", "suggestions:create")
	if _, err := p.Create(context.Background(), "suggestions"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(report); string(b) != "suggestions\tcreate\tanonymous\tfalse\n" {
		t.Errorf("a public create mode counted a visitor as let through: %q", b)
	}
}

// The operation's old name, tenant, still names the team operation in the
// mutation build, as the new name does.
func TestTheTenantOperationIsTheTeamOperation(t *testing.T) {
	t.Setenv("KIT_OWNERSHIP_DISABLE", "drafts:tenant")
	if !switchedOff("drafts", opTeam) {
		t.Error("drafts:tenant did not switch off the team condition")
	}
	if switchedOff("drafts", "read") {
		t.Error("drafts:tenant switched off the read check")
	}
}
