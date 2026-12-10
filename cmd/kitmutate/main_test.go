package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/uppertoe/vps-app-kit/manifest"
)

// The end-to-end runs build and run test apps several times, so they run in
// the kit's mutation workflow (KIT_MUTATION_E2E=1), weekly, on each release
// and on pull requests that change the mutation, rather than on every push.
func e2e(t *testing.T) {
	t.Helper()
	if os.Getenv("KIT_MUTATION_E2E") != "1" {
		t.Skip("set KIT_MUTATION_E2E=1 to run the mutation end to end")
	}
}

// tableRuns leaves out the signature run.
func tableRuns(res []result) []result {
	var out []result
	for _, r := range res {
		if !r.signature {
			out = append(out, r)
		}
	}
	return out
}

func outcomes(res []result) map[string]outcome {
	out := map[string]outcome{}
	for _, r := range res {
		out[r.mutation.String()] = r.outcome
	}
	return out
}

func TestMutationCatchesEachTable(t *testing.T) {
	e2e(t)
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "testkit/testdata/app.yaml", pkg: "./testkit/", run: "^TestExampleApp$"}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 3 {
		t.Fatalf("%d runs, want drafts, notes and the signature", len(res))
	}
	for _, r := range res {
		if r.outcome != caught {
			t.Errorf("%s was %s, not caught", r.mutation, r.outcome)
		}
	}
	// A run whose tests hold no matrix never reaches a check, and kitmutate
	// must say that it missed.
	out.Reset()
	res, err = mutate(options{dir: "../..", manifest: "testkit/testdata/app.yaml", pkg: "./testkit/", run: "^TestIdentities$"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range tableRuns(res) {
		if r.outcome != missed || !strings.Contains(r.message, "no test reached") {
			t.Errorf("%s was %s (%s) under tests that hold no matrix", r.mutation, r.outcome, r.message)
		}
	}
}

// Each operation switched off alone must be caught, or be unused where the
// example has no page that does it.
func TestMutationCatchesEachOperation(t *testing.T) {
	e2e(t)
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "testkit/testdata/app.yaml", pkg: "./testkit/", run: "^TestExampleApp$", ops: true}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	got := outcomes(res)
	for name, want := range map[string]outcome{
		"drafts": caught, "drafts read": caught, "drafts list": caught, "drafts edit": caught,
		// The route admits only people with the user role, and every one of
		// them may add a draft, so the create check is behind the guard.
		"drafts create": guarded,
		"notes":         caught, "notes edit": caught, "notes create": unused, "notes role": caught,
		// The example app's matrix runs signed, so a forged signature is
		// sent with every admitted request.
		"signed identity signature": caught,
	} {
		if got[name] != want {
			t.Errorf("%s was %s, want %s", name, got[name], want)
		}
	}
	if len(got) != 10 {
		t.Errorf("%d runs: %v", len(got), got)
	}
}

// A table whose pages the route already guards with the role its modes
// name has checks that no request can get past the guard to test. kitmutate
// must call that guarded, not missed.
func TestMutationGuardedByTheRoute(t *testing.T) {
	e2e(t)
	var out bytes.Buffer
	res, err := mutate(options{dir: "../..", manifest: "cmd/kitmutate/testdata/guarded/app.yaml", pkg: "./cmd/kitmutate/testdata/guarded/", ops: true}, &out)
	t.Log("\n" + out.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(res) == 0 {
		t.Fatal("no runs")
	}
	for _, r := range res {
		want := guarded
		if r.op == "create" || r.op == "read" || r.signature { // the app has no such page, or runs unsigned
			want = unused
		}
		if r.outcome != want {
			t.Errorf("%s was %s, want %s: %s", r.mutation, r.outcome, want, r.message)
		}
	}
}

func TestTables(t *testing.T) {
	m := mustManifest(t)
	got := tables(m)
	if len(got) != 1 || got[0] != "drafts" {
		t.Fatalf("%v; a table public both ways has no check to switch off", got)
	}
}

func TestMutations(t *testing.T) {
	m, err := manifest.Parse([]byte(`name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - {name: moderator, label: Moderator}
records:
  - {table: drafts, label: Drafts, owner: author_email, read: private, change: private}
  - {table: ideas, label: Ideas, owner: author_email, read: public, change: managed:moderator, reason: Everyone reads the ideas}
  - {table: notes, label: Notes, read: public, change: public, reason: Shared by everyone}
  - {table: inbox, label: Inbox, read: role:moderator, change: role:moderator, create: public, reason: Visitors send suggestions}
`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, mu := range mutations(m, true) {
		got = append(got, strings.TrimPrefix(mu.env()[0], "KIT_OWNERSHIP_DISABLE="))
	}
	want := "drafts drafts:read drafts:list drafts:edit drafts:create ideas ideas:edit ideas:create ideas:role inbox inbox:read inbox:list inbox:edit inbox:role"
	if strings.Join(got, " ") != want {
		t.Errorf("%v\nwant %s", got, want)
	}
	if n := len(mutations(m, false)); n != 3 {
		t.Errorf("%d runs without -ops, want one per table with a check", n)
	}
}

func TestClassify(t *testing.T) {
	fail := errors.New("exit status 1")
	matrixFail := "--- FAIL: TestApp\n    run.go:12: access matrix: `draft.read` by peer on owner's record was allowed (200); the matrix says own\n"
	whole, op := mutation{table: "drafts"}, mutation{table: "drafts", op: "edit"}
	for name, c := range map[string]struct {
		m      mutation
		err    error
		out    string
		report []reached
		want   outcome
		says   string
	}{
		"caught":             {whole, fail, matrixFail, []reached{{"read", "peer@example.org", true, "", ""}}, caught, "1 matrix failures"},
		"two files leak":     {mutation{table: "requests", op: "team"}, fail, "files_test.go:12: access matrix: two files: GET /requests as tenant-b shows tenant-a's record", nil, caught, "shows tenant-a's record"},
		"two files fixture":  {op, fail, "files_test.go:12: two files: no route showed tenant-a its own record", nil, missed, "not on the access matrix"},
		"team store fixture": {op, fail, "files_test.go:12: matrix fixture: POST /requests as owner answered 409", nil, missed, "not on the access matrix"},
		"failed elsewhere":   {whole, fail, "panic: boom\n", nil, missed, "not on the access matrix"},
		"never reached":      {whole, nil, "ok\n", nil, missed, "register an Action"},
		"operation unused":   {op, nil, "ok\n", nil, unused, "no page that does it"},
		"guarded":            {op, nil, "ok\n", []reached{{"edit", "admin@example.org", false, "", ""}}, guarded, "route's guard already refuses"},
		"widened, unnoticed": {op, nil, "ok\n", []reached{{"edit", "peer@example.org", true, "", ""}, {"edit", "peer@example.org", true, "", ""}, {"edit", "the network", true, "", ""}}, missed, "peer@example.org, the network reached records"},
	} {
		r := classify(c.m, c.err, c.out, c.report)
		if r.outcome != c.want || !strings.Contains(r.message, c.says) {
			t.Errorf("%s: %s, %q; want %s saying %q", name, r.outcome, r.message, c.want, c.says)
		}
	}
}

func TestReadReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report")
	if got, err := readReport(path); err != nil || got != nil {
		t.Fatalf("a missing report: %v, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("drafts\tread\tpeer@example.org\ttrue\nbroken line\ndrafts\tlist\tthe network\tfalse\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readReport(path)
	if err != nil || len(got) != 2 || !got[0].widened || got[1].who != "the network" || got[1].widened {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestMutationsWithTeams(t *testing.T) {
	m, err := manifest.Parse([]byte(`name: demo
title: Demo
subdomain: demo
data_class: personal
teams: {label: Team}
records:
  - {table: drafts, label: Drafts, owner: author_email, team: team, read: private, change: private}
  - {table: notes, label: Notes, team: team, read: public, change: public, reason: Shared within the team}
`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, mu := range mutations(m, true) {
		got = append(got, strings.TrimSuffix(mu.table+":"+mu.op, ":"))
	}
	want := "drafts drafts:read drafts:list drafts:edit drafts:create drafts:team notes notes:team"
	if strings.Join(got, " ") != want {
		t.Errorf("%v\nwant %s", got, want)
	}
}

func TestMutationsWithTeamFiles(t *testing.T) {
	m, err := manifest.Parse([]byte(`name: demo
title: Demo
subdomain: demo
data_class: personal
teams: {label: Team, storage: files}
records:
  - {table: drafts, label: Drafts, owner: author_email, read: private, change: private}
  - {table: notes, label: Notes, read: public, change: public, reason: Shared within the team}
  - {table: categories, label: Categories, scope: app, reason: One list for every team, read: public, change: public}
`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, mu := range mutations(m, true) {
		got = append(got, strings.TrimSuffix(mu.table+":"+mu.op, ":"))
	}
	// The team arm is the file the lookup opens; the app-scope table has none.
	want := "drafts drafts:read drafts:list drafts:edit drafts:create drafts:team notes notes:team"
	if strings.Join(got, " ") != want {
		t.Errorf("%v\nwant %s", got, want)
	}
}
