package manifest

import (
	"strings"
	"testing"
)

func TestRemovedTeamKeysAreRefusedWithoutRelaxingUnknownFields(t *testing.T) {
	const head = "name: demo\ntitle: Demo\nsubdomain: demo\ndata_class: personal\n"
	for _, source := range []string{
		"tenancy: {label: Team}\n",
		"tenancy: null\n",
		"teams: {label: Team}\ntenancy: {label: Team}\n",
		"records: [{table: a, label: A, owner: o, tenant: w, read: private, change: private}]\n",
		"records: [{table: a, label: A, owner: o, team: w, tenant: w, read: private, change: private}]\n",
	} {
		if _, err := Parse([]byte(head + source)); err == nil || !strings.Contains(err.Error(), "removed in v0.30.0") {
			t.Fatalf("removed key accepted or unclear error: %v", err)
		}
	}
	if _, err := Parse([]byte(head + "teems: {label: Team}\n")); err == nil {
		t.Fatal("unknown field accepted")
	}
	m, err := Parse([]byte(head + "teams: {label: Team}\nrecords: [{table: a, label: A, owner: o, team: w, read: private, change: private}]\n"))
	if err != nil || !m.TeamScoped() || len(m.Deprecated) != 0 || m.Resolve() != nil {
		t.Fatalf("canonical manifest: %v, %v", m, err)
	}
}
