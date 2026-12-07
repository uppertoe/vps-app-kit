package main

// Reviewer's test for C2 (workspaces contract): kitlint refuses a Network or
// Break-glass card cell other than no in the access matrix of an app with
// workspaces, and leaves an app without them alone.

import (
	"strings"
	"testing"
)

const wsManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
%s
records:
  - table: notes
    label: Notes
    owner: author_email
%s    read: private
    change: private
`

func wsMatrix(network, card string) string {
	return "# Access matrix\n\n| Action | Owner | Another person | Administrator | Another tenant | Not signed in | Network | Break-glass card |\n|---|---|---|---|---|---|---|---|\n" +
		"| Notes `note.list` | own | own | own | no | no | " + network + " | " + card + " |\n"
}

func matrixFindings(t *testing.T, tenanted bool, matrix string) string {
	t.Helper()
	root := t.TempDir()
	m := strings.Replace(strings.Replace(wsManifest, "%s\nrecords", map[bool]string{true: "tenancy:\n  label: Workspace", false: ""}[tenanted]+"\nrecords", 1),
		"%s", map[bool]string{true: "    tenant: workspace\n", false: ""}[tenanted], 1)
	write(t, root, "app.yaml", m)
	write(t, root, "design-docs/access-matrix.md", matrix)
	fs, ws, err := lintAll(root, options{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, f := range append(fs, ws...) {
		if strings.Contains(strings.ToLower(f.msg), "network") || strings.Contains(strings.ToLower(f.msg), "card") {
			out = append(out, f.rule+": "+f.msg)
		}
	}
	return strings.Join(out, "\n")
}

func TestKitlintRefusesNetworkAndCardCellsWithWorkspaces(t *testing.T) {
	for _, c := range [][2]string{{"yes", "no"}, {"no", "yes"}, {"own", "no"}} {
		got := matrixFindings(t, true, wsMatrix(c[0], c[1]))
		if got == "" || !strings.Contains(strings.ToLower(got), "workspace") {
			t.Errorf("network %s, card %s on an app with workspaces: no finding saying why:\n%s", c[0], c[1], got)
		}
	}
	if got := matrixFindings(t, true, wsMatrix("no", "no")); strings.Contains(strings.ToLower(got), "workspace") {
		t.Errorf("a good matrix was flagged:\n%s", got)
	}
	if got := matrixFindings(t, false, strings.Replace(strings.Replace(wsMatrix("yes", "yes"), " Another tenant |", "", 1), "| no | no | yes | yes |", "| no | yes | yes |", 1)); strings.Contains(strings.ToLower(got), "workspace") {
		t.Errorf("an app without workspaces was flagged:\n%s", got)
	}
}
