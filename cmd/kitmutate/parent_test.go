package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A report line with a fifth field names the parent; one with any other
// fifth field is kept, marked malformed.
func TestReadReportParent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "report")
	if err := os.WriteFile(path, []byte("comments\ttenant\ta@example.org\tfalse\tparent:requests:read\n"+
		"comments\ttenant\tb@example.org\ttrue\tsomething\n"+
		"comments\tlist\tc@example.org\ttrue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readReport(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].parent != "requests:read" || got[1].parent != "" || got[1].malformed != "something" || !got[1].widened {
		t.Errorf("%+v", got)
	}
}

var errExit = errors.New("exit status 1")

func TestClassifyUnderParent(t *testing.T) {
	m := mutation{table: "comments", op: "tenant"}
	r := classify(m, nil, "ok\n", []reached{{op: "list", who: "admin@example.org", widened: false, parent: "requests:read"}})
	if r.outcome != guardedByParent || len(r.under) != 1 || r.under[0] != "requests:read" {
		t.Errorf("%+v", r)
	}
	// A widened line anywhere in the run is MISSED, whatever else it says.
	r = classify(m, nil, "ok\n", []reached{{op: "list", who: "admin@example.org", widened: false, parent: "requests:read"}, {op: "list", who: "peer@example.org", widened: true, parent: ""}})
	if r.outcome != missed {
		t.Errorf("a widened run was %s", r.outcome)
	}
	// A matrix failure is caught, whatever the report says.
	r = classify(m, errExit, "access matrix: x\n", []reached{{op: "list", who: "admin@example.org", widened: false, parent: "requests:read"}})
	if r.outcome != caught {
		t.Errorf("a failed matrix was %s", r.outcome)
	}
}

// Any fifth field that does not parse makes the run MISSED, even with no
// line widened: never guarded, never guarded by parent.
func TestClassifyMalformedFieldIsMissed(t *testing.T) {
	m := mutation{table: "comments", op: "list"}
	for _, bad := range []string{"parent:requests", "parent:requests:delete", "parent::read", "parent:requests:read:extra", "Parent:requests:read", "requests:read", "something"} {
		path := filepath.Join(t.TempDir(), "report")
		if err := os.WriteFile(path, []byte("comments\tlist\tadmin@example.org\tfalse\t"+bad+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		lines, err := readReport(path)
		if err != nil {
			t.Fatal(err)
		}
		r := classify(m, nil, "ok\n", lines)
		if r.outcome != missed || !strings.Contains(r.message, bad) {
			t.Errorf("%q: %s: %s, want MISSED naming the field", bad, r.outcome, r.message)
		}
	}
}

func TestResolve(t *testing.T) {
	ops := map[string]bool{"requests": true, "requests read": true, "requests edit": true, "requests tenant": true,
		"comments": true, "comments tenant": true, "comments list": true, "replies": true, "replies tenant": true}
	plain := map[string]bool{"requests": true, "comments": true}
	done := func(kv map[string]outcome) map[string]result {
		out := map[string]result{}
		for k, o := range kv {
			out[k] = result{outcome: o}
		}
		return out
	}
	child := func(op, under string) *result {
		return &result{mutation: mutation{table: "comments", op: op}, outcome: guardedByParent, under: []string{under}}
	}
	allCaught := map[string]outcome{"requests": caught, "requests read": caught, "requests edit": caught, "requests tenant": caught}
	for name, c := range map[string]struct {
		r      *result
		listed map[string]bool
		done   map[string]outcome
		want   outcome
		says   string
	}{
		"every parent run caught": {child("tenant", "requests:read"), ops, allCaught, guardedByParent, "whose own check the matrix catches"},
		"without -ops, the whole table": {&result{mutation: mutation{table: "comments"}, outcome: guardedByParent, under: []string{"requests:read"}},
			plain, map[string]outcome{"requests": caught}, guardedByParent, ""},
		"the parent's read run missed": {child("tenant", "requests:read"), ops,
			map[string]outcome{"requests": caught, "requests read": missed, "requests tenant": caught}, missed, "requests read (MISSED)"},
		"the parent's read run unused": {child("list", "requests:read"), ops,
			map[string]outcome{"requests": caught, "requests read": unused, "requests tenant": caught}, missed, "requests read (unused)"},
		"the parent's run only guarded by the route": {child("list", "requests:edit"), ops,
			map[string]outcome{"requests": caught, "requests edit": guarded, "requests tenant": caught}, missed, "requests edit (guarded)"},
		"the parent's tenant run missed, for the child's tenant run": {child("tenant", "requests:read"), ops,
			map[string]outcome{"requests": caught, "requests read": caught, "requests tenant": missed}, missed, "requests tenant (MISSED)"},
		"the parent's tenant run does not count for the child's list run": {child("list", "requests:read"), ops,
			map[string]outcome{"requests": caught, "requests read": caught, "requests tenant": missed}, guardedByParent, ""},
		"the parent's whole-table run missed": {child("tenant", "requests:read"), ops,
			map[string]outcome{"requests": missed, "requests read": caught, "requests tenant": caught}, missed, "requests (MISSED)"},
		"a parent that was never run": {child("tenant", "nosuch:read"), ops, allCaught, missed, "nosuch (never run)"},
		"a grandchild under a parent guarded by its own parent": {&result{mutation: mutation{table: "replies", op: "tenant"}, outcome: guardedByParent, under: []string{"comments:read"}},
			ops, map[string]outcome{"comments": caught, "comments tenant": guardedByParent}, guardedByParent, ""},
	} {
		t.Run(name, func(t *testing.T) {
			if !resolve(c.r, done(c.done), c.listed) {
				t.Fatal("resolve waited")
			}
			if c.r.outcome != c.want || !strings.Contains(c.r.message, c.says) {
				t.Errorf("%s: %s, want %s saying %q", c.r.outcome, c.r.message, c.want, c.says)
			}
		})
	}
	// A parent run that is listed but not yet decided waits.
	if resolve(child("tenant", "requests:read"), done(map[string]outcome{"requests": caught}), ops) {
		t.Error("resolve decided before the parent's runs were known")
	}
}
