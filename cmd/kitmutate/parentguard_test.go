package main

// Reviewer's tests for the "guarded by parent" verdict (issue #98), written
// from the design before the build. They drive mutate itself, with a
// stand-in for the go command on PATH that answers each run from a script:
// whether the run's tests pass or fail on the matrix, and the lines package
// ownership would have written to the report. That pins the verdict to the
// report and to the other runs' outcomes, without depending on how the
// build names its internals.

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// parentVerdict is the name the design gives the new verdict.
const parentVerdict = "guarded by parent"

// The three-level manifest: requests, their comments, and the replies to a
// comment. The grandchild is declared first and the parent last, so that a
// verdict that depends on the order of the runs shows up.
const parentGuardManifest = `name: demo
title: Demo
subdomain: demo
data_class: personal
roles:
  - name: admin
    label: Administrator
tenancy:
  label: Workspace
records:
  - table: replies
    label: Replies
    child_of: comments
    parent: comment_id
    tenant: workspace
  - table: comments
    label: Comments
    child_of: requests
    parent: request_id
    tenant: workspace
    read: role:admin
    change: role:admin
  - table: requests
    label: Requests
    owner: author_email
    tenant: workspace
    read: managed:admin
    change: managed:admin
  - table: resources
    label: Resources
    owner: author_email
    tenant: workspace
    read: private
    change: private
`

// run is how one scripted run ends, and the report lines it writes.
type run struct {
	fails bool // the tests fail on the access matrix
	lines []string
}

// line builds one report line; parent "" leaves the old four fields.
func line(table, op, who string, widened bool, parent string) string {
	f := []string{table, op, who, map[bool]string{true: "true", false: "false"}[widened]}
	if parent != "" {
		f = append(f, parent)
	}
	return strings.Join(f, "\t")
}

const fakeGo = `#!/bin/sh
# A stand-in for go test: answers each kitmutate run from scenario/<run>.
key="$KIT_OWNERSHIP_DISABLE"
if [ -n "$KIT_ASSERTION_DISABLE" ]; then key=signature; fi
if [ -z "$key" ]; then echo "ok  	demo	0.01s"; exit 0; fi
f="scenario/$(printf '%s' "$key" | tr ':' '_')"
if [ ! -f "$f" ]; then
  echo "--- FAIL: TestAccessMatrix"
  echo "    matrix_test.go:1: access matrix: default caught for $key"
  exit 1
fi
if [ -s "$f.report" ]; then cp "$f.report" "$KIT_OWNERSHIP_REPORT"; fi
if [ "$(cat "$f")" = fail ]; then
  echo "--- FAIL: TestAccessMatrix"
  echo "    matrix_test.go:1: access matrix: scripted failure for $key"
  exit 1
fi
echo "ok  	demo	0.01s"
exit 0
`

// scripted runs mutate over the manifest with every run answered from
// runs, keyed as KIT_OWNERSHIP_DISABLE names it ("comments", "comments:list").
// A run not in runs fails on the matrix, so it reads as caught.
func scripted(t *testing.T, ops bool, runs map[string]run) (map[string]result, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the go stand-in is a shell script")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	app := filepath.Join(dir, "app")
	for _, d := range []string{bin, filepath.Join(app, "scenario")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fakeGo), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "app.yaml"), []byte(parentGuardManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	for key, r := range runs {
		base := filepath.Join(app, "scenario", strings.ReplaceAll(key, ":", "_"))
		v := "pass"
		if r.fails {
			v = "fail"
		}
		if err := os.WriteFile(base, []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
		if len(r.lines) > 0 {
			if err := os.WriteFile(base+".report", []byte(strings.Join(r.lines, "\n")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GITHUB_ACTIONS", "")
	var out bytes.Buffer
	res, err := mutate(options{dir: app, manifest: "app.yaml", pkg: "./...", ops: ops}, &out)
	if err != nil {
		t.Fatalf("mutate: %v\n%s", err, out.String())
	}
	got := map[string]result{}
	for _, r := range res {
		got[r.mutation.String()] = r
	}
	return got, out.String()
}

// guardedRun is a child run whose every line is confined by the parent's
// grant and widens nobody.
func guardedRun(table, op, parent string) run {
	o := op
	if o == "" {
		o = "list"
	}
	return run{lines: []string{
		line(table, o, "admin@example.org", false, "parent:"+parent),
		line(table, o, "owner@example.org", false, "parent:"+parent),
	}}
}

func wantVerdict(t *testing.T, got map[string]result, out, name, want string) {
	t.Helper()
	r, ok := got[name]
	if !ok {
		t.Fatalf("no run named %q:\n%s", name, out)
	}
	if r.outcome.String() != want {
		t.Errorf("%s was %q, want %q: %s\n%s", name, r.outcome, want, r.message, out)
	}
}

// wantMissedNaming asserts a MISSED verdict whose message names the
// parent's run, so the reader knows which run to fix.
func wantMissedNaming(t *testing.T, got map[string]result, out, name, parentRun string) {
	t.Helper()
	wantVerdict(t, got, out, name, "MISSED")
	if r := got[name]; !strings.Contains(r.message, parentRun) {
		t.Errorf("%s is MISSED, but its message does not name the parent run %q: %s", name, parentRun, r.message)
	}
}

// The positive case: the parent's runs are caught, and the child's lines all
// carry the parent field without widening anyone.
func TestParentGuardWholeTable(t *testing.T) {
	got, out := scripted(t, false, map[string]run{
		"requests": {fails: true, lines: []string{line("requests", "read", "peer@example.org", true, "")}},
		"comments": guardedRun("comments", "", "requests:read"),
	})
	wantVerdict(t, got, out, "comments", parentVerdict)
	wantVerdict(t, got, out, "requests", "caught")
	for name, r := range got {
		if r.outcome == missed {
			t.Errorf("%s was MISSED: %s", name, r.message)
		}
	}
}

// (b) A parent whose own run is MISSED grounds nothing: the child is MISSED
// and says which parent run to fix.
func TestParentGuardParentMissed(t *testing.T) {
	got, out := scripted(t, false, map[string]run{
		"requests": {lines: []string{line("requests", "read", "peer@example.org", true, "")}},
		"comments": guardedRun("comments", "", "requests:read"),
	})
	wantVerdict(t, got, out, "requests", "MISSED")
	wantMissedNaming(t, got, out, "comments", "requests")
}

// A parent whose run is only guarded by the route has not been shown to be
// caught by the matrix, so it cannot ground a child either.
func TestParentGuardParentOnlyRouteGuarded(t *testing.T) {
	got, out := scripted(t, false, map[string]run{
		"requests": {lines: []string{line("requests", "read", "peer@example.org", false, "")}},
		"comments": guardedRun("comments", "", "requests:read"),
	})
	wantVerdict(t, got, out, "requests", "guarded")
	wantMissedNaming(t, got, out, "comments", "requests")
}

// (b) With -ops, a parent operation that no test reached (unused) grounds
// nothing: the child's list run rests on requests read, which never ran.
func TestParentGuardParentOpUnused(t *testing.T) {
	got, out := scripted(t, true, map[string]run{
		"requests:read":   {}, // no report: unused
		"comments":        guardedRun("comments", "", "requests:read"),
		"comments:list":   guardedRun("comments", "list", "requests:read"),
		"requests":        {fails: true},
		"requests:list":   {fails: true},
		"requests:edit":   {fails: true},
		"requests:role":   {fails: true},
		"requests:tenant": {fails: true},
	})
	wantVerdict(t, got, out, "requests read", "unused")
	wantMissedNaming(t, got, out, "comments list", "requests read")
}

// A parent verdict from a different run does not count. The child's line
// rests on an Edit grant, but only the parent's read run was caught; its
// edit run was MISSED.
func TestParentGuardWrongParentOperation(t *testing.T) {
	got, out := scripted(t, true, map[string]run{
		"requests:read": {fails: true},
		"requests:edit": {lines: []string{line("requests", "edit", "peer@example.org", true, "")}},
		"comments:list": guardedRun("comments", "list", "requests:edit"),
	})
	wantVerdict(t, got, out, "requests edit", "MISSED")
	wantMissedNaming(t, got, out, "comments list", "requests edit")
}

// A child's tenant run rests on the parent's tenant run as well. Here the
// parent's read and whole-table runs are caught, but its tenant run is
// MISSED, so the child's tenant run is MISSED.
func TestParentGuardTenantNeedsParentTenantRun(t *testing.T) {
	got, out := scripted(t, true, map[string]run{
		"requests:tenant": {lines: []string{line("requests", "tenant", "admin-b@example.org", true, "")}},
		"comments:tenant": guardedRun("comments", "tenant", "requests:read"),
		"comments:list":   guardedRun("comments", "list", "requests:read"),
	})
	wantVerdict(t, got, out, "requests tenant", "MISSED")
	wantMissedNaming(t, got, out, "comments tenant", "requests tenant")
	// The list run rests on requests and requests read, both caught.
	wantVerdict(t, got, out, "comments list", parentVerdict)
}

// (c) A widened line is never excused, with or without the parent field,
// and lines with no parent field keep the old verdicts.
func TestParentGuardWidenedOrUnmarked(t *testing.T) {
	got, out := scripted(t, true, map[string]run{
		// Widened under the parent: another tenant's rows (design (e)).
		"comments:tenant": {lines: []string{
			line("comments", "tenant", "admin@example.org", false, "parent:requests:read"),
			line("comments", "tenant", "admin-b@example.org", true, "parent:requests:read"),
		}},
		// Plain Visible plus AND request_id = ?: widened, no field (design (a)).
		"comments:list": {lines: []string{line("comments", "list", "owner@example.org", true, "")}},
		// Old four-field lines that widen nobody stay guarded by the route.
		"comments:parent": {lines: []string{line("comments", "parent", "owner@example.org", false, "")}},
	})
	wantVerdict(t, got, out, "comments tenant", "MISSED")
	wantVerdict(t, got, out, "comments list", "MISSED")
	wantVerdict(t, got, out, "comments parent", "guarded")
}

// A key from a different table, or the table's own name (a loop), never
// grounds a child: only the declared parent's grant counts.
func TestParentGuardFieldMustNameTheDeclaredParent(t *testing.T) {
	for name, field := range map[string]string{
		"another table": "parent:resources:read",
		"itself":        "parent:comments:read",
		"grandparent":   "parent:requests:read", // for replies, whose parent is comments
	} {
		t.Run(name, func(t *testing.T) {
			table := "comments"
			if name == "grandparent" {
				table = "replies"
			}
			got, out := scripted(t, false, map[string]run{
				"comments": guardedRun("comments", "", "requests:read"),
				table:      guardedRun(table, "", strings.TrimPrefix(field, "parent:")),
			})
			if v := got[table].outcome.String(); v != "MISSED" {
				t.Errorf("%s resting on %s was %q, want MISSED:\n%s", table, field, v, out)
			}
		})
	}
}

// A malformed fifth field never earns the verdict, and the line it is on
// still counts: its widened field is read, not dropped with the line.
func TestParentGuardMalformedField(t *testing.T) {
	for _, bad := range []string{
		"parent:requests",
		"parent:requests:delete",
		"parent:requests:create",
		"parent::read",
		"parent:requests:read:extra",
		"parent: requests:read",
		"Parent:requests:read",
		"requests:read",
	} {
		t.Run(bad, func(t *testing.T) {
			got, out := scripted(t, false, map[string]run{
				"comments": {lines: []string{
					line("comments", "list", "admin@example.org", false, bad),
				}},
			})
			if v := got["comments"].outcome.String(); v == parentVerdict {
				t.Errorf("the field %q earned %q:\n%s", bad, v, out)
			}
		})
		t.Run(bad+" widened", func(t *testing.T) {
			got, out := scripted(t, false, map[string]run{
				"comments": {lines: []string{
					line("comments", "list", "admin@example.org", false, "parent:requests:read"),
					line("comments", "list", "owner@example.org", true, bad),
				}},
			})
			if v := got["comments"].outcome.String(); v != "MISSED" {
				t.Errorf("a widened line with the field %q was dropped: %q\n%s", bad, v, out)
			}
		})
	}
}

// Old four-field lines still parse: a widened one is MISSED, one that
// widens nobody is guarded by the route, as before.
func TestParentGuardOldLinesUnchanged(t *testing.T) {
	got, out := scripted(t, false, map[string]run{
		"comments":  {lines: []string{line("comments", "list", "owner@example.org", true, "")}},
		"resources": {lines: []string{line("resources", "read", "owner@example.org", false, "")}},
	})
	wantVerdict(t, got, out, "comments", "MISSED")
	wantVerdict(t, got, out, "resources", "guarded")
	wantVerdict(t, got, out, "signed identity signature", "caught")
}

// A grandchild may rest on its parent's verdict when that verdict is itself
// grounded, whatever order the runs come in (the manifest lists the
// grandchild first).
func TestParentGuardGrandchildOnGroundedParent(t *testing.T) {
	got, out := scripted(t, false, map[string]run{
		"comments": guardedRun("comments", "", "requests:read"),
		"replies":  guardedRun("replies", "", "comments:read"),
	})
	wantVerdict(t, got, out, "comments", parentVerdict)
	wantVerdict(t, got, out, "replies", parentVerdict)
}

// When the chain's root is MISSED, every level above it is MISSED, however
// many runs sit in between.
func TestParentGuardGrandchildOnUngroundedChain(t *testing.T) {
	got, out := scripted(t, false, map[string]run{
		"requests": {lines: []string{line("requests", "read", "peer@example.org", true, "")}},
		"comments": guardedRun("comments", "", "requests:read"),
		"replies":  guardedRun("replies", "", "comments:read"),
	})
	wantMissedNaming(t, got, out, "comments", "requests")
	wantMissedNaming(t, got, out, "replies", "comments")
}

// A grandchild cannot rest on a parent whose run was only guarded by the
// route, nor on one whose run was MISSED for its own widened lines.
func TestParentGuardGrandchildOnWidenedParent(t *testing.T) {
	got, out := scripted(t, false, map[string]run{
		"comments": {lines: []string{line("comments", "list", "owner@example.org", true, "parent:requests:read")}},
		"replies":  guardedRun("replies", "", "comments:read"),
	})
	wantVerdict(t, got, out, "comments", "MISSED")
	wantMissedNaming(t, got, out, "replies", "comments")
}

// The new verdict passes the run: kitmutate's exit depends only on MISSED,
// and the printed line says which verdict it was.
func TestParentGuardIsPrinted(t *testing.T) {
	got, out := scripted(t, false, map[string]run{
		"comments": guardedRun("comments", "", "requests:read"),
	})
	if got["comments"].outcome == missed {
		t.Fatalf("comments was MISSED:\n%s", out)
	}
	if !strings.Contains(out, parentVerdict+" comments:") && !strings.Contains(out, parentVerdict+"  comments:") {
		ok := false
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, parentVerdict) && strings.Contains(l, " comments: ") {
				ok = true
			}
		}
		if !ok {
			t.Errorf("no printed line for comments starts with %q:\n%s", parentVerdict, out)
		}
	}
	if !strings.Contains(got["comments"].message, "requests") {
		t.Errorf("the verdict's message does not name the parent: %s", got["comments"].message)
	}
}
