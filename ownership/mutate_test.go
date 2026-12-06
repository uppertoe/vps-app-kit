//go:build ownership_mutate

package ownership

import "testing"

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
